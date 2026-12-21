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
	"github.com/mrhaoxx/devpod/internal/webui/ws"
)

type nextRes struct {
	ID     string    `json:"id"`
	Node   string    `json:"node"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	Mine   bool      `json:"mine"`
	AtEnd  []string  `json:"atEnd"`
	Clears []struct {
		DevPod string    `json:"devpod"`
		Owner  string    `json:"owner"`
		At     time.Time `json:"at"`
	} `json:"clears"`
}
type nextV struct {
	Current *nextRes `json:"current"`
	Next    *nextRes `json:"next"`
}

func getNext(t *testing.T, srv *httptest.Server, auth any) nextV {
	t.Helper()
	v := apiCall(t, srv, "GET", "/api/reservations/next", auth, "", http.StatusOK)
	b, _ := json.Marshal(v)
	var out nextV
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("next: %s", b)
	}
	return out
}

func TestReservationsNextNone(t *testing.T) {
	p, _ := clearRig(t, "nn")
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	if v := getNext(t, srv, p.as("nn-alice")); v.Current != nil || v.Next != nil {
		t.Fatalf("with none: %+v", v)
	}
}

// One's own, and only one's own: the reservation in force, and the next
// to begin.
func TestReservationsNextCurrentAndNext(t *testing.T) {
	p, _ := clearRig(t, "nc")
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	alice, bob := p.as("nc-alice"), p.as("nc-bob")
	_, cur := reserveWith(t, p.s, alice, p.n1, p.slot, p.slot.Add(time.Hour), map[string]any{"gpu": 2, "cpu": 4})
	later := p.slot.Add(3 * time.Hour)
	_, far := reserveWith(t, p.s, alice, p.n1, later.Add(2*time.Hour), later.Add(3*time.Hour), map[string]any{"gpu": 2, "cpu": 4})
	_, nxt := reserveWith(t, p.s, alice, p.n1, later, later.Add(time.Hour), map[string]any{"gpu": 2, "cpu": 4})
	_, bobs := reserveWith(t, p.s, bob, p.n1, p.slot.Add(90*time.Minute), p.slot.Add(2*time.Hour), map[string]any{"gpu": 2, "cpu": 4})
	if cur.ID == "" || nxt.ID == "" || far.ID == "" || bobs.ID == "" {
		t.Fatalf("reservations not made: %+v %+v %+v %+v", cur, nxt, far, bobs)
	}
	var v nextV
	waitFor(t, func() bool { v = getNext(t, srv, alice); return v.Current != nil && v.Next != nil })
	if v.Current.ID != cur.ID || !v.Current.Mine || v.Next.ID != nxt.ID {
		t.Fatalf("alice: current %+v next %+v (want %s then %s)", v.Current, v.Next, cur.ID, nxt.ID)
	}
	waitFor(t, func() bool { v = getNext(t, srv, bob); return v.Next != nil })
	if v.Current != nil || v.Next.ID != bobs.ID {
		t.Fatalf("bob: %+v", v)
	}
}

// What its start will clear, by the clearing's own rule — a DevPod in its
// way, and when; whose it is, as the machine's page says, but not its name
// to one it is not theirs.
func TestReservationsNextClears(t *testing.T) {
	p, _ := clearRig(t, "nx")
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	p.createGPU("nx-bob", "g2", 2, p.n1, http.StatusCreated)
	start := p.slot.Add(2 * time.Hour)
	code, r := reserveAs(t, p.s, p.as("nx-alice"), p.n1, start, start.Add(time.Hour)) // the whole machine
	if code != http.StatusCreated {
		t.Fatalf("reserve: %d %+v", code, r)
	}
	var v nextV
	waitFor(t, func() bool { v = getNext(t, srv, p.as("nx-alice")); return v.Next != nil && len(v.Next.Clears) == 1 })
	c := v.Next.Clears[0]
	if c.Owner != "nx-bob" || c.DevPod != "" || !c.At.Equal(start) {
		t.Fatalf("alice is told %+v (its start %s)", c, start)
	}
	// a holder the rules have since turned off the machine is not told whose either
	setRules(t, devpodv1alpha1.AccessRule{Machines: []string{p.n1}, Subject: &devpodv1alpha1.AccessSubject{Kind: "some", Users: []string{"nx-alice"}}})
	waitFor(t, func() bool {
		v = getNext(t, srv, p.as("nx-alice"))
		return v.Next != nil && len(v.Next.Clears) == 1 && v.Next.Clears[0].Owner == "" && v.Next.Clears[0].DevPod == ""
	})
	// an admin is told which
	waitFor(t, func() bool {
		v = getNext(t, srv, forge(p.sm, "nx-alice", true))
		return v.Next != nil && len(v.Next.Clears) == 1 && v.Next.Clears[0].DevPod == "nx-bob-g2"
	})
}

func TestWSReservationsMine(t *testing.T) {
	p, clock := clearRig(t, "nw")
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	alice := p.as("nw-alice")
	start := p.slot.Add(2 * time.Hour)
	if code, r := reserveAs(t, p.s, alice, p.n1, start, start.Add(time.Hour)); code != http.StatusCreated {
		t.Fatalf("reserve: %d %+v", code, r)
	}
	waitFor(t, func() bool { return getNext(t, srv, alice).Next != nil })
	s := wsDial(t, srv, alice)
	s.sub("m", "reservations.mine", map[string]any{})
	out := s.until("m", 5*time.Second, func(o ws.Out) bool { return o.Data != nil || o.Error != nil })
	if out.Error != nil {
		t.Fatalf("%+v", out.Error)
	}
	var v nextV
	if err := json.Unmarshal(out.Data, &v); err != nil || v.Next == nil || !v.Next.Start.Equal(start) {
		t.Fatalf("the topic's answer: %s", out.Data)
	}
	// and the timeline's window is a topic too
	s.sub("w", "reservations", map[string]any{"from": clock.Add(-time.Hour).Format(time.RFC3339), "to": clock.Add(6 * time.Hour).Format(time.RFC3339)})
	win := s.until("w", 5*time.Second, func(o ws.Out) bool { return o.Data != nil || o.Error != nil })
	var list struct{ Items []struct{ ID string } }
	if win.Error != nil || json.Unmarshal(win.Data, &list) != nil || len(list.Items) != 1 {
		t.Fatalf("the window: %s %+v", win.Data, win.Error)
	}
}

// The two subscription topics must not share a window across modes.
func TestWSReservationModes(t *testing.T) {
	p, clock := clearRig(t, "nwm")
	alice := p.as("nwm-alice")
	start := p.slot.Add(2 * time.Hour)
	if code, r := reserveAs(t, p.s, alice, p.n1, start, start.Add(time.Hour)); code != http.StatusCreated {
		t.Fatalf("reserve: %d %+v", code, r)
	}
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	s := wsDial(t, srv, alice)
	for _, mode := range []string{"legacy", "credit", "bad"} {
		for _, topic := range []string{"reservations", "reservations.mine"} {
			params := map[string]any{"mode": mode}
			if topic == "reservations" {
				params["from"] = clock.Add(-time.Hour).Format(time.RFC3339)
				params["to"] = clock.Add(6 * time.Hour).Format(time.RFC3339)
			}
			id := mode + "-" + topic
			s.sub(id, topic, params)
			out := s.until(id, 5*time.Second, func(o ws.Out) bool { return o.Data != nil || o.Error != nil })
			if mode == "bad" {
				if out.Error == nil || out.Error.Code != "BAD_PARAMS" {
					t.Fatalf("%s: %+v", id, out)
				}
				continue
			}
			var v struct {
				Items []nextRes
				Next  *nextRes
			}
			if out.Error != nil || json.Unmarshal(out.Data, &v) != nil || (v.Next != nil || len(v.Items) > 0) != (mode == "legacy") {
				t.Fatalf("%s: %s %+v", id, out.Data, out.Error)
			}
		}
	}
}
