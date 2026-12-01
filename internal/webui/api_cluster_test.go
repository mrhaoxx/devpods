// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

type clusterHolder struct {
	What, ID, Owner string
	Mine            bool
	GPUs            int64
}
type clusterMachine struct {
	Name     string
	GPU      int64
	GPUTotal int64
	Holders  []clusterHolder
}

func getCluster(t *testing.T, srv *httptest.Server, auth any, want int) map[string]clusterMachine {
	t.Helper()
	out, _ := getClusters(t, srv, auth, want)
	return out
}

// getClusters: the machines by name, and how many cluster items came.
func getClusters(t *testing.T, srv *httptest.Server, auth any, want int) (map[string]clusterMachine, int) {
	t.Helper()
	v := apiCall(t, srv, "GET", "/api/cluster", auth, "", want)
	out := map[string]clusterMachine{}
	if want != http.StatusOK {
		return out, 0
	}
	raw, _ := json.Marshal(v)
	var body struct {
		Items []struct{ Machines []clusterMachine }
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	for _, c := range body.Items {
		for _, m := range c.Machines {
			out[m.Name] = m
		}
	}
	return out, len(body.Items)
}

// GET /api/cluster: each machine one may use, what is free there and whose
// work holds it; a machine the rules keep one off is not there at all; a
// token reads it with jobs:read.
func TestClusterEndpoint(t *testing.T) {
	p, _ := queueRig(t, "cs", "cs-alice")
	startedJob(t, p, "cs-alice", 4, false)
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	n1 := getCluster(t, srv, p.as("cs-bob"), http.StatusOK)[p.n1]
	if len(n1.Holders) != 1 || n1.Holders[0].What != "job" || n1.Holders[0].Owner != "cs-alice" || n1.Holders[0].Mine || n1.Holders[0].GPUs != 4 || n1.GPU != n1.GPUTotal-4 {
		t.Fatalf("bob sees n1 %+v", n1)
	}
	if h := getCluster(t, srv, p.as("cs-alice"), http.StatusOK)[p.n1].Holders; len(h) != 1 || !h[0].Mine {
		t.Fatalf("alice sees %+v", h)
	}
	setRules(t, devpodv1alpha1.AccessRule{Machines: []string{p.n1}, Subject: &devpodv1alpha1.AccessSubject{Kind: "some", Users: []string{"cs-carol"}}})
	// the cluster is still hers to see: its machine, not it, is left out
	if carol, items := getClusters(t, srv, p.as("cs-carol"), http.StatusOK); len(carol) != 0 || items != 1 {
		t.Fatalf("carol, kept off n1 (the one reservable machine), is told of it: %+v (%d clusters)", carol, items)
	}
	if _, there := getCluster(t, srv, p.as("cs-bob"), http.StatusOK)[p.n1]; !there {
		t.Fatal("bob, whom the rule does not keep off, is not told of n1")
	}
	read := apiCall(t, srv, "POST", "/api/me/tokens", p.as("cs-alice"), `{"name":"r","scopes":["jobs:read"]}`, http.StatusCreated)["token"].(string)
	write := apiCall(t, srv, "POST", "/api/me/tokens", p.as("cs-alice"), `{"name":"w","scopes":["jobs:write"]}`, http.StatusCreated)["token"].(string)
	getCluster(t, srv, read, http.StatusOK)
	getCluster(t, srv, write, http.StatusForbidden)
}

// The picture is kept a few seconds, as the waiting job's is: a page open
// in many tabs, each asking every 10 s, does not rebuild it each time.
func TestClusterViewKept(t *testing.T) {
	p, clock := queueRig(t, "ck", "ck-alice")
	startedJob(t, p, "ck-alice", 4, false)
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	if h := getCluster(t, srv, p.as("ck-bob"), http.StatusOK)[p.n1].Holders; len(h) != 1 {
		t.Fatalf("first look %+v", h)
	}
	startedJob(t, p, "ck-alice", 4, false)
	if h := getCluster(t, srv, p.as("ck-bob"), http.StatusOK)[p.n1].Holders; len(h) != 1 {
		t.Fatalf("a moment later, the kept picture: %+v", h)
	}
	*clock = clock.Add(6 * time.Second)
	if h := getCluster(t, srv, p.as("ck-bob"), http.StatusOK)[p.n1].Holders; len(h) != 2 {
		t.Fatalf("once it is old, a new one: %+v", h)
	}
}

// A cluster that goes away is said so — not dropped without a word — and
// the others still draw.
func TestClusterAway(t *testing.T) {
	w := partitionWorld(t, "ca", map[string]int64{"ca-a1": 8}, map[string]int64{"ca-b1": 8})
	clusters := func() map[string]map[string]any {
		code, out, _ := w.call("ca-alice", "GET", "/api/cluster", "")
		if code != http.StatusOK {
			t.Fatalf("cluster: %d %v", code, out)
		}
		got := map[string]map[string]any{}
		for _, it := range out["items"].([]any) {
			c := it.(map[string]any)
			got[c["cluster"].(string)] = c
		}
		return got
	}
	if got := clusters(); len(got["a"]["machines"].([]any)) != 1 || len(got["b"]["machines"].([]any)) != 1 {
		t.Fatalf("both there: %v", got)
	}
	w.stopB()
	w.until("b is stale", func() bool { _, stale := w.s.Clusters.Stale("b"); return stale })
	got := clusters()
	if b, ok := got["b"]; !ok || b["away"] == nil || len(b["machines"].([]any)) != 0 {
		t.Fatalf("b away: %v", got["b"])
	}
	if len(got["a"]["machines"].([]any)) != 1 {
		t.Fatalf("a carries on: %v", got["a"])
	}
}

// A change heard is not answered from a picture older than it: the kept
// one is as old as the change count it was made at.
func TestClusterViewNotOlderThanAChange(t *testing.T) {
	p, _ := queueRig(t, "cn", "cn-alice")
	startedJob(t, p, "cn-alice", 4, false)
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	if h := getCluster(t, srv, p.as("cn-bob"), http.StatusOK)[p.n1].Holders; len(h) != 1 {
		t.Fatalf("first look %+v", h)
	}
	startedJob(t, p, "cn-alice", 4, false)
	p.s.NotifyChangeForTest()
	if h := getCluster(t, srv, p.as("cn-bob"), http.StatusOK)[p.n1].Holders; len(h) != 2 {
		t.Fatalf("after a change was said, at once: %+v", h)
	}
}
