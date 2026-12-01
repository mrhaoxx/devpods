// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// Allowed, read-only (design 2026-12-01): a machine one may see and not
// use. The rig: n1 (the reservable machine) is read-only to <p>-bob, whose
// source DevPod the rig makes; <p>-alice may use it.
func readOnlyRig(t *testing.T, prefix string) (*placeRig, *httptest.Server, string) {
	t.Helper()
	bob := prefix + "-bob"
	p, _ := queueRig(t, prefix, bob)
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	setRules(t, devpodv1alpha1.AccessRule{Match: "machine = " + p.n1 + " and user = " + bob, Effect: devpodv1alpha1.AccessEffect{Allow: true, ReadOnly: true}})
	return p, srv, bob
}

func TestReadOnlyShown(t *testing.T) {
	p, srv, bob := readOnlyRig(t, "rs")
	alice := prefix(bob) + "-alice"
	p.createGPU(alice, "g2", 2, p.n1, http.StatusCreated)
	if code, r := reserveWith(t, p.s, p.as(alice), p.n1, p.slot.Add(2*time.Hour), p.slot.Add(3*time.Hour), map[string]any{"gpu": 2, "cpu": 4}); code != http.StatusCreated {
		t.Fatalf("alice reserves: %d %+v", code, r)
	}
	// the node choices: there, to view, not to pick
	waitFor(t, func() bool {
		_, v := getRaw(t, srv, "/api/nodes", p.as(bob))
		for _, it := range v.(map[string]any)["items"].([]any) {
			if n := it.(map[string]any); n["name"] == p.n1 {
				return n["access"] == "view" && n["selectable"] == false
			}
		}
		return false
	})
	// 集群状态: there, marked read-only, with who holds it
	var raw string
	waitFor(t, func() bool {
		p.s.NotifyChangeForTest()
		_, v := getRaw(t, srv, "/api/cluster", p.as(bob))
		b, _ := json.Marshal(v)
		raw = string(b)
		return strings.Contains(raw, p.n1) && strings.Contains(raw, `"readOnly":true`) && strings.Contains(raw, alice)
	})
	// to alice it is not read-only
	_, v := getRaw(t, srv, "/api/cluster", p.as(alice))
	if b, _ := json.Marshal(v); strings.Contains(string(b), `"readOnly":true`) || !strings.Contains(string(b), p.n1) {
		t.Fatalf("alice's view: %s", b)
	}
	// its reservations are on bob's timeline
	from, to := p.slot.Add(-time.Hour).Format(time.RFC3339), p.slot.Add(6*time.Hour).Format(time.RFC3339)
	_, list := getRaw(t, srv, "/api/reservations?from="+from+"&to="+to, p.as(bob))
	if b, _ := json.Marshal(list); !strings.Contains(string(b), alice) {
		t.Fatalf("bob does not see the reservation of a machine he may view: %s", b)
	}
}

func prefix(user string) string { return user[:strings.LastIndex(user, "-")] }

func TestReadOnlyNoPin(t *testing.T) {
	p, _, bob := readOnlyRig(t, "rp")
	if code := p.createGPU(bob, "x", 1, p.n1, http.StatusForbidden); code != "READ_ONLY" {
		t.Fatalf("bob pins a DevPod to a machine read-only to him: %s", code)
	}
	// alice, whom the rule is not about, may
	p.createGPU(prefix(bob)+"-alice", "y", 1, p.n1, http.StatusCreated)
}

func TestReadOnlyNoReserve(t *testing.T) {
	p, _, bob := readOnlyRig(t, "rr")
	code, r := reserveAs(t, p.s, p.as(bob), p.n1, p.slot.Add(2*time.Hour), p.slot.Add(3*time.Hour))
	if code != http.StatusForbidden || r.Code != "READ_ONLY" {
		t.Fatalf("bob reserves a machine read-only to him: %d %+v", code, r)
	}
	if code, r := reserveAs(t, p.s, p.as(prefix(bob)+"-alice"), p.n1, p.slot.Add(2*time.Hour), p.slot.Add(3*time.Hour)); code != http.StatusCreated {
		t.Fatalf("alice: %d %+v", code, r)
	}
}

// The queue places nothing of theirs there: a job whose only machine it
// is, is refused — the rules give them none of the queue's to use.
func TestReadOnlyNotPlaced(t *testing.T) {
	p, _, bob := readOnlyRig(t, "rn")
	body := map[string]any{"from": map[string]any{"devpod": bob + "-dev1"}, "nodes": 1, "gpus": 1, "cpus": 4, "command": "python t.py"}
	var code int
	var v jobV
	waitFor(t, func() bool { code, v = submitJob(t, p.s, p.as(bob), body); return code == http.StatusForbidden })
	// refused as one the rules give no machine of the queue's to use
	if v.Code != "ACL_DENIED" {
		t.Fatalf("bob's job, n1 its only machine: %d %+v", code, v)
	}
}

// Its cards are not free to one who cannot use them.
func TestReadOnlyNotFree(t *testing.T) {
	p, srv, bob := readOnlyRig(t, "rf")
	alice := prefix(bob) + "-alice"
	waitFor(t, func() bool { n, _ := freeOf(t, srv, p.as(bob)); return n == 0 })
	if n, _ := freeOf(t, srv, p.as(alice)); n == 0 {
		t.Fatal("nothing free to alice either")
	}
}

// A reservation made while the machine was theirs to use is not made
// longer, moved or larger once it is read-only to them; ending it sooner
// they still may.
func TestReadOnlyNoGrowReservation(t *testing.T) {
	p, srv, bob := readOnlyRig(t, "rg")
	rule := devpodv1alpha1.AccessRule{Match: "machine = " + p.n1 + " and user = " + bob, Effect: devpodv1alpha1.AccessEffect{Allow: true, ReadOnly: true}}
	setRules(t) // before the rule: his to use
	var r rsvView
	waitFor(t, func() bool {
		var code int
		code, r = reserveAs(t, p.s, p.as(bob), p.n1, p.slot.Add(2*time.Hour), p.slot.Add(4*time.Hour))
		return code == http.StatusCreated
	})
	setRules(t, rule)
	patch := func(body string) (int, string) {
		req, _ := http.NewRequest("PATCH", srv.URL+"/api/reservations/"+r.ID, strings.NewReader(body))
		req.Header = wsHeader(p.as(bob), "")
		req.Header.Set("Content-Type", "application/json")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var e struct{ Code string }
		_ = json.NewDecoder(resp.Body).Decode(&e)
		return resp.StatusCode, e.Code
	}
	longer := `{"end":"` + p.slot.Add(5*time.Hour).Format(time.RFC3339) + `"}`
	waitFor(t, func() bool { code, why := patch(longer); return code == http.StatusForbidden && why == "READ_ONLY" })
	moved := `{"start":"` + p.slot.Add(3*time.Hour).Format(time.RFC3339) + `","end":"` + p.slot.Add(5*time.Hour).Format(time.RFC3339) + `"}`
	if code, why := patch(moved); code != http.StatusForbidden || why != "READ_ONLY" {
		t.Fatalf("moved: %d %s", code, why)
	}
	shorter := `{"end":"` + p.slot.Add(3*time.Hour).Format(time.RFC3339) + `"}`
	if code, why := patch(shorter); code != http.StatusOK {
		t.Fatalf("ending it sooner: %d %s", code, why)
	}
	if code, why := patch(`{"purpose":"notes"}`); code != http.StatusOK {
		t.Fatalf("its purpose: %d %s", code, why)
	}
}

// A DevPod waiting in line for its pin is not started by its owner's
// reservation beginning, once the machine is read-only to them.
func TestReadOnlyNotStartedInOwnReservation(t *testing.T) {
	p, _, bob := readOnlyRig(t, "ro")
	rule := devpodv1alpha1.AccessRule{Match: "machine = " + p.n1 + " and user = " + bob, Effect: devpodv1alpha1.AccessEffect{Allow: true, ReadOnly: true}}
	setRules(t)
	waitFor(t, func() bool { return p.createGPUCode(bob, "w", 1, p.n1) == http.StatusCreated })
	if dp := p.get(bob + "-w"); dp.Spec.Running {
		t.Fatalf("pinned and started through the line, it is in line first: %+v", dp.Annotations)
	}
	if code, r := reserveAs(t, p.s, p.as(bob), p.n1, p.slot, p.slot.Add(time.Hour)); code != http.StatusCreated { // in force now
		t.Fatalf("reserve: %d %+v", code, r)
	}
	setRules(t, rule)
	time.Sleep(500 * time.Millisecond) // the console reads the rule
	for range 5 {
		p.s.QueueRound(context.Background())
		time.Sleep(100 * time.Millisecond)
	}
	if dp := p.get(bob + "-w"); dp.Spec.Running {
		t.Fatal("started on a machine read-only to its owner")
	}
}
