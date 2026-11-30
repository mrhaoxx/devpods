// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/render"
)

// A machine the access rules keep a user off is not theirs to know of
// (the product owner: 没有权限的机器，用户不应该知道): not where another's
// job runs, not in a waiting job's picture, not the free cards counted for
// another, not in a DevPod shared with them, not by how a guessed name is
// answered.

func keepOff(t *testing.T, node, user string) {
	t.Helper()
	setRules(t, devpodv1alpha1.AccessRule{Machines: []string{node}, Subject: &devpodv1alpha1.AccessSubject{Kind: "some", Users: []string{user}}})
}

func TestJobsSayNoMachineOneMayNotUse(t *testing.T) {
	p, _ := queueRig(t, "hv", "hv-alice")
	id := startedJob(t, p, "hv-alice", 8, false)
	second := submit(t, p, "hv-alice", 1, 8, nil)
	roundsUntil(t, p, "the second job placed", func() bool { return jobNow(t, second).Status.Reason == "capacity" })
	keepOff(t, p.n1, "hv-carol")
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	rankNode := func(user string) any {
		v := apiCall(t, srv, "GET", "/api/jobs/"+id, p.as(user), "", http.StatusOK)
		return v["ranks"].([]any)[0].(map[string]any)["node"]
	}
	if n := rankNode("hv-bob"); n != p.n1 {
		t.Fatalf("bob, who may use it, is told where: %v", n)
	}
	if n := rankNode("hv-carol"); n != nil {
		t.Fatalf("carol, kept off it, is told of it: %v", n)
	}
	raw, _ := json.Marshal(apiCall(t, srv, "GET", "/api/jobs", p.as("hv-carol"), "", http.StatusOK))
	if strings.Contains(string(raw), p.n1) {
		t.Fatalf("carol's list names it: %s", raw)
	}
	// a capacity wait's free cards are counted over its owner's machines: the owner's to read
	detail := func(user string) map[string]any {
		d, _ := apiCall(t, srv, "GET", "/api/jobs/"+second, p.as(user), "", http.StatusOK)["detail"].(map[string]any)
		return d
	}
	if d := detail("hv-alice"); d["free"] == nil {
		t.Fatalf("alice's own: %v", d)
	}
	for _, u := range []string{"hv-bob", "hv-carol"} {
		if d := detail(u); d["free"] != nil || d["freeCPU"] != nil || d["fit"] != nil || d["need"] == nil {
			t.Fatalf("%s reads another's free counts: %v", u, d)
		}
	}
	// the waiting picture: no machine carol may not use
	w := apiCall(t, srv, "GET", "/api/jobs/"+second+"/wait", p.as("hv-carol"), "", http.StatusOK)
	raw, _ = json.Marshal(w)
	if strings.Contains(string(raw), p.n1) {
		t.Fatalf("carol's waiting picture names it: %s", raw)
	}
}

func TestSharedDevPodSaysNoMachineOneMayNotUse(t *testing.T) {
	p := newPlaceRig(t, "sv")
	keepOff(t, p.n1, "sv-carol")
	body := fmt.Sprintf(`{"name":"open","image":"ubuntu:24.04","cpu":"2","memory":"4Gi","node":%q,"collaborators":["sv-bob","sv-carol"]}`, p.n1)
	if rec := doJSON(t, p.s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, p.as("sv-alice"), body); rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	waitDevPod(t, "sv-alice-open")
	list := func(user string) string {
		rec := doJSON(t, p.s.HandleListDevPodsForTest(), "GET", "/api/devpods?shared=1", nil, p.as(user), "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "sv-alice-open") {
			t.Fatalf("%s's list: %d %s", user, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	if !strings.Contains(list("sv-bob"), p.n1) {
		t.Fatal("bob, who may use it, is not told where alice's DevPod is pinned")
	}
	if got := list("sv-carol"); strings.Contains(got, p.n1) {
		t.Fatalf("carol, kept off it, is told of it: %s", got)
	}
	// the watch of 我的 DevPod says the same
	srv := httptest.NewServer(http.HandlerFunc(p.s.HandleWatchDevPodsForTest()))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"?shared=1", nil)
	req.AddCookie(p.as("sv-carol"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	next := func(want string) string {
		for sc.Scan() {
			if l := sc.Text(); strings.Contains(l, "sv-alice-open") && strings.Contains(l, want) {
				return l
			}
		}
		t.Fatalf("carol's watch never said alice's shared DevPod (%s)", want)
		return ""
	}
	if l := next(""); strings.Contains(l, p.n1) {
		t.Fatalf("carol's watch names it: %s", l)
	}
	// its Pod, come to run there: the watch says it again, with the Pod
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "sv-alice-open", Namespace: "devpods", Labels: map[string]string{render.LabelDevPod: "sv-alice-open"}},
		Spec: corev1.PodSpec{NodeName: p.n1, Containers: []corev1.Container{{Name: "dev", Image: "x"}}}}
	if err := k8sClient.Create(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), pod) })
	if l := next(`"pod"`); strings.Contains(l, p.n1) {
		t.Fatalf("carol's watch names it with the Pod: %s", l)
	}
}

func TestGuessedMachineAnsweredAsNone(t *testing.T) {
	p := newPlaceRig(t, "nv")
	keepOff(t, p.n1, "nv-carol")
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	type answer struct {
		Code, Message string
		status        int
	}
	alike := func(what string, a, b answer, refused, missing string) {
		t.Helper()
		if a.status != b.status || a.Code != b.Code || a.Message != strings.ReplaceAll(b.Message, missing, refused) {
			t.Fatalf("%s: a machine carol may not use %+v, none %+v", what, a, b)
		}
	}
	create := func(name, node string) answer {
		body := fmt.Sprintf(`{"name":%q,"image":"ubuntu:24.04","cpu":"2","memory":"4Gi","node":%q}`, name, node)
		rec := doJSON(t, p.s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, p.as("nv-carol"), body)
		var a answer
		_ = json.Unmarshal(rec.Body.Bytes(), &a)
		a.status = rec.Code
		return a
	}
	alike("a DevPod pinned", create("a", p.n1), create("b", "nv-nope"), p.n1, "nv-nope")
	// pinned by its YAML
	create("c", "")
	putYAML := func(node string) answer {
		v := apiCall(t, srv, "GET", "/api/devpods/nv-carol-c/yaml", p.as("nv-carol"), "", http.StatusOK)
		var dp devpodv1alpha1.DevPod
		if err := yaml.Unmarshal([]byte(v["yaml"].(string)), &dp); err != nil {
			t.Fatal(err)
		}
		dp.Spec.Pod.Spec.NodeSelector = map[string]string{"kubernetes.io/hostname": node}
		text, _ := yaml.Marshal(&dp)
		body, _ := json.Marshal(map[string]string{"yaml": string(text)})
		req := httptest.NewRequest(http.MethodPut, "/api/devpods/nv-carol-c/yaml", strings.NewReader(string(body)))
		req.AddCookie(p.as("nv-carol"))
		rec := httptest.NewRecorder()
		p.s.Routes().ServeHTTP(rec, req)
		var a answer
		_ = json.Unmarshal(rec.Body.Bytes(), &a)
		a.status = rec.Code
		return a
	}
	waitDevPod(t, "nv-carol-c")
	alike("a DevPod pinned by its YAML", putYAML(p.n1), putYAML("nv-nope"), p.n1, "nv-nope")
	slot := p.slot
	reserve := func(node string) answer {
		code, v := reserveAs(t, p.s, p.as("nv-carol"), node, slot, slot.Add(time.Hour))
		return answer{Code: v.Code, Message: v.Message, status: code}
	}
	alike("a reservation", reserve(p.n1), reserve("nv-nope"), p.n1, "nv-nope")
	setReservable := func(user, node string) int {
		req := httptest.NewRequest(http.MethodPut, "/api/admin/nodes/"+node+"/reservable", strings.NewReader(`{"reservable":false}`))
		req.AddCookie(p.as(user))
		rec := httptest.NewRecorder()
		p.s.Routes().ServeHTTP(rec, req)
		return rec.Code
	}
	if a, b := setReservable("nv-carol", p.n1), setReservable("nv-carol", "nv-nope"); a != http.StatusNotFound || b != http.StatusNotFound {
		t.Fatalf("switching it reservable: kept off %d, none %d", a, b)
	}
	if c := setReservable("nv-bob", p.n1); c != http.StatusForbidden {
		t.Fatalf("bob, who may use it without the grant: %d", c)
	}
}
