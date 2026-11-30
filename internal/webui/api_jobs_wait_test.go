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

type waitV struct {
	Position      int32
	ExpectedStart *time.Time
	Reason        string
	Placing       bool
	Groups        []struct {
		Clusters []string
		Error    string
		Parts    []struct {
			Role     string
			GPUs     int64
			Fits     *bool
			Machines []struct {
				Name    string
				GPU     int64
				Picks   int32
				RoomAt  *time.Time
				Holders []struct {
					What, ID, Owner string
					Until           *time.Time
				}
			}
		}
	}
}

func getWait(t *testing.T, p *placeRig, auth any, id string, want int) waitV {
	t.Helper()
	srv := httptest.NewServer(p.s.Routes())
	defer srv.Close()
	out := apiCall(t, srv, "GET", "/api/jobs/"+id+"/wait", auth, "", want)
	var v waitV
	b, _ := json.Marshal(out)
	_ = json.Unmarshal(b, &v)
	return v
}

// The job the planner is placing: its part, the machine with nothing
// free, when it has room (the running job's limit) and what holds it.
func TestJobWait(t *testing.T) {
	p, clock := queueRig(t, "jw", "jw-alice")
	first := startedJob(t, p, "jw-alice", 8, false)
	second := submit(t, p, "jw-alice", 1, 8, nil)
	roundsUntil(t, p, "the second job placed", func() bool {
		j := jobNow(t, second)
		return j.Status.Phase == devpodv1alpha1.JobQueued && j.Status.Reason == "capacity"
	})
	v := getWait(t, p, p.as("jw-alice"), second, http.StatusOK)
	if !v.Placing || len(v.Groups) != 1 || len(v.Groups[0].Parts) != 1 || v.Position != 1 {
		t.Fatalf("%+v", v)
	}
	part := v.Groups[0].Parts[0]
	if part.Fits == nil || *part.Fits || part.GPUs != 8 || len(part.Machines) != 1 {
		t.Fatalf("part %+v", part)
	}
	m := part.Machines[0]
	end := clock.Add(2 * time.Hour)
	if m.Name != p.n1 || m.GPU != 0 || m.RoomAt == nil || m.RoomAt.Before(end.Add(-time.Minute)) || m.RoomAt.After(end.Add(time.Minute)) {
		t.Fatalf("machine %+v (room expected about %s)", m, end)
	}
	if len(m.Holders) != 1 || m.Holders[0].What != "job" || m.Holders[0].ID != first || m.Holders[0].Owner != "jw-alice" || m.Holders[0].Until == nil {
		t.Fatalf("holders %+v", m.Holders)
	}
}

// A job behind the one being placed: what its machines have free, no
// more; a job not waiting has no picture.
func TestJobWaitNotPlacing(t *testing.T) {
	p, _ := queueRig(t, "jn", "jn-alice")
	first := startedJob(t, p, "jn-alice", 8, false)
	two := []string{submit(t, p, "jn-alice", 1, 8, nil), submit(t, p, "jn-alice", 1, 8, nil)}
	// one of the two is placed, the other waits behind it (which: their
	// submission's second, then their ids)
	var behind string
	roundsUntil(t, p, "one job behind the other", func() bool {
		a, b := jobNow(t, two[0]), jobNow(t, two[1])
		switch {
		case a.Status.Reason == "capacity" && b.Status.Phase == devpodv1alpha1.JobQueued && b.Status.Reason == "behind":
			behind = two[1]
		case b.Status.Reason == "capacity" && a.Status.Phase == devpodv1alpha1.JobQueued && a.Status.Reason == "behind":
			behind = two[0]
		}
		return behind != ""
	})
	v := getWait(t, p, p.as("jn-alice"), behind, http.StatusOK)
	if v.Placing || len(v.Groups) != 1 || len(v.Groups[0].Parts) != 1 {
		t.Fatalf("%+v", v)
	}
	part := v.Groups[0].Parts[0]
	if part.Fits != nil || len(part.Machines) != 1 || part.Machines[0].RoomAt != nil || part.Machines[0].Picks != 0 {
		t.Fatalf("part %+v", part)
	}
	if out := getWait(t, p, p.as("jn-alice"), first, http.StatusConflict); out.Placing {
		t.Fatalf("a running job: %+v", out)
	}
}

// A waiting job's picture is said by the viewer's sight: one the rules keep
// off a machine is not told of it (its machines are judged for the job's
// owner); an admin sees it and whose work holds it.
func TestJobWaitHolderSight(t *testing.T) {
	p, _ := queueRig(t, "js", "js-alice")
	startedJob(t, p, "js-alice", 8, false)
	second := submit(t, p, "js-alice", 1, 8, nil)
	roundsUntil(t, p, "the second job placed", func() bool { return jobNow(t, second).Status.Reason == "capacity" })
	// carol may not use the machine the job is held on (n1), but is shown
	// the cluster (n2 is hers), so she may read the job
	setRules(t, devpodv1alpha1.AccessRule{Machines: []string{p.n1}, Subject: &devpodv1alpha1.AccessSubject{Kind: "some", Users: []string{"js-carol"}}})
	v := getWait(t, p, p.as("js-carol"), second, http.StatusOK)
	if ms := v.Groups[0].Parts[0].Machines; len(ms) != 0 {
		t.Fatalf("carol, kept off n1, is told of it: %+v", ms)
	}
	v = getWait(t, p, forge(p.sm, "js-root", true), second, http.StatusOK)
	if h := v.Groups[0].Parts[0].Machines[0].Holders; len(h) != 1 || h[0].Owner != "js-alice" {
		t.Fatalf("an admin sees %+v", h)
	}
}

// A token reads it with jobs:read.
func TestJobWaitToken(t *testing.T) {
	p, _ := queueRig(t, "jt", "jt-alice")
	startedJob(t, p, "jt-alice", 8, false)
	second := submit(t, p, "jt-alice", 1, 8, nil)
	roundsUntil(t, p, "the second job placed", func() bool { return jobNow(t, second).Status.Reason == "capacity" })
	srv := httptest.NewServer(p.s.Routes())
	defer srv.Close()
	read := apiCall(t, srv, "POST", "/api/me/tokens", p.as("jt-alice"), `{"name":"r","scopes":["jobs:read"]}`, http.StatusCreated)["token"].(string)
	write := apiCall(t, srv, "POST", "/api/me/tokens", p.as("jt-alice"), `{"name":"w","scopes":["jobs:write"]}`, http.StatusCreated)["token"].(string)
	apiCall(t, srv, "GET", "/api/jobs/"+second+"/wait", read, "", http.StatusOK)
	apiCall(t, srv, "GET", "/api/jobs/"+second+"/wait", write, "", http.StatusForbidden)
}

// Several pictures asked for at once share one cluster's view: its access
// checks, filled as they are asked, must not race.
func TestJobWaitConcurrent(t *testing.T) {
	p, _ := queueRig(t, "jc", "jc-alice")
	startedJob(t, p, "jc-alice", 8, false)
	ids := []string{submit(t, p, "jc-alice", 1, 8, nil), submit(t, p, "jc-alice", 1, 4, nil), submit(t, p, "jc-alice", 1, 2, nil)}
	roundsUntil(t, p, "all three waiting", func() bool {
		for _, id := range ids {
			if j := jobNow(t, id); j.Status.Phase != devpodv1alpha1.JobQueued || j.Status.Reason == "" {
				return false
			}
		}
		return true
	})
	srv := httptest.NewServer(p.s.Routes())
	defer srv.Close()
	apiCall(t, srv, "GET", "/api/jobs/"+ids[0]+"/wait", p.as("jc-alice"), "", http.StatusOK) // the view, cached
	done := make(chan struct{})
	for i := 0; i < 9; i++ {
		go func(id string) {
			defer func() { done <- struct{}{} }()
			req, _ := http.NewRequest("GET", srv.URL+"/api/jobs/"+id+"/wait", nil)
			req.AddCookie(p.as("jc-alice"))
			if resp, err := srv.Client().Do(req); err == nil {
				_ = resp.Body.Close()
			}
		}(ids[i%3])
	}
	for i := 0; i < 9; i++ {
		<-done
	}
}
