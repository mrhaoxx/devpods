// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
)

// limMode is a mode that only says its name and whether it caps
// interactive DevPods.
type limMode struct {
	reservemode.Mode
	name string
	lim  bool
}

func (m limMode) Name() string                                { return m.name }
func (m limMode) LimitsInteractive() bool                     { return m.lim }
func (limMode) APIRoutes() []reservemode.APIRoute             { return nil }
func (limMode) Start(context.Context, reservemode.Host) error { return nil }

// TestReservationViewJSON: a view without a mode's fields is the same
// JSON as before modes; a mode's fields join the object.
func TestReservationViewJSON(t *testing.T) {
	gpu := int32(2)
	v := reservationView{Cluster: "a", ID: "r1", Node: "n1", User: "alice", Start: time.Unix(0, 0).UTC(), End: time.Unix(3600, 0).UTC(),
		Phase: "Upcoming", Mine: true, Purpose: "x", CanManage: true, GPU: &gpu, Overbooked: true}
	type plain reservationView
	want, _ := json.Marshal(plain(v))
	got, err := json.Marshal(v)
	if err != nil || string(got) != string(want) {
		t.Fatalf("no extra:\n got %s %v\nwant %s", got, err, want)
	}
	v.Extra = map[string]any{"channel": "open", "paidUnits": 384}
	got, err = json.Marshal(v)
	var m map[string]any
	if err != nil || json.Unmarshal(got, &m) != nil || m["channel"] != "open" || m["paidUnits"] != float64(384) || m["id"] != "r1" || m["gpu"] != float64(2) {
		t.Fatalf("extra: %s %v", got, err)
	}
	if _, has := m["Extra"]; has {
		t.Fatalf("Extra itself in %s", got)
	}

	// the strip's view keeps its own fields (a promoted MarshalJSON lost them)
	v.Extra = nil
	n := nextReservation{reservationView: v, AtEnd: []string{"dp1"}, Clears: []nextCleared{{Owner: "bob", At: time.Unix(60, 0).UTC()}}}
	type plainNext struct {
		plain
		AtEnd  []string      `json:"atEnd,omitempty"`
		Clears []nextCleared `json:"clears,omitempty"`
	}
	want, _ = json.Marshal(plainNext{plain(v), n.AtEnd, n.Clears})
	if got, err = json.Marshal(n); err != nil || string(got) != string(want) {
		t.Fatalf("next:\n got %s %v\nwant %s", got, err, want)
	}
	n.Extra = map[string]any{"channel": "open"}
	got, _ = json.Marshal(n)
	m = nil
	if json.Unmarshal(got, &m) != nil || m["channel"] != "open" || m["atEnd"] == nil || m["clears"] == nil {
		t.Fatalf("next with extra: %s", got)
	}
}

// TestLimitingRows: the rows that cap interactive DevPods — every row of
// a console with the built-in mode alone (the same slice), else basic's
// rows and those of a mode that says so.
func TestLimitingRows(t *testing.T) {
	row := func(name, mode string) *devpodv1alpha1.NodeReservation {
		nr := &devpodv1alpha1.NodeReservation{ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: map[string]string{}}}
		if mode != "" {
			nr.Annotations[reservemode.Annotation] = mode
		}
		return nr
	}
	rs := []*devpodv1alpha1.NodeReservation{row("b", "basic"), row("p", "permit"), row("c", "caps")}
	s := &Server{}
	if got := s.limiting(rs); len(got) != 3 || &got[0] != &rs[0] {
		t.Fatalf("basic alone: %v", got)
	}
	reg, err := reservemode.NewRegistry(limMode{name: "permit"}, limMode{name: "caps", lim: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Modes = reg
	got := s.limiting(rs)
	if len(got) != 2 || got[0].Name != "b" || got[1].Name != "c" {
		t.Fatalf("modes: %v", got)
	}
	if len(rs) != 3 {
		t.Fatal("rs changed")
	}
}

// TestSweepOwedOnce: rounds that do not know every cluster's rows sweep no
// more than they would; the full sweep they missed is done once, by the
// first round that knows them all.
func TestSweepOwedOnce(t *testing.T) {
	s := &Server{}
	s.clearSwept.Store(true) // the sweep after start is done
	for range 3 {
		s.settleSweep(true)
		if !s.clearSwept.Load() {
			t.Fatal("a round with a mode's rows unknown set every round to sweep everything")
		}
	}
	s.settleSweep(false)
	if s.clearSwept.Load() {
		t.Fatal("the round that knows every cluster again owes the sweep")
	}
	s.clearSwept.Store(true) // that sweep done
	s.settleSweep(false)
	if !s.clearSwept.Load() {
		t.Fatal("swept again with nothing owed")
	}
}
