// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// A machine as its tile says it: what is free, and what holds it — the jobs
// running there, its DevPods (whose, how much), its reservations — of the
// reservable machines the viewer sees.
func TestMachinesOf(t *testing.T) {
	job := qrun("j1", 0, false, 4, time.Hour, -time.Minute, "n1")
	job.Job.Spec.Owner = "alice"
	n1 := machine8("n1")
	n1.Reservable, n1.Models = true, []string{"A100"}
	n1.Interactive = amount{2, 16000}
	n1.DevPods = []qDevPod{{Name: "bob-dev", Owner: "bob", Ask: amount{2, 16000}}}
	n1.Rs = []*devpodv1alpha1.NodeReservation{{Spec: devpodv1alpha1.NodeReservationSpec{User: "dave", Start: metav1.NewTime(planNow.Add(time.Hour)), End: metav1.NewTime(planNow.Add(2 * time.Hour))}}}
	n2 := machine8("n2")
	n2.Reservable = true
	n3 := machine8("n3") // not reservable: no job runs there
	v := view([]qMachine{n1, n2, n3}, []qRun{job})
	ms := v.machinesOf("st", "alice", func(name string) bool { return name != "n2" })
	if len(ms) != 1 || ms[0].Name != "n1" || ms[0].Cluster != "st" || ms[0].Model != "A100" || ms[0].GPU != 2 || ms[0].GPUTotal != 8 || ms[0].CPU != 152 || ms[0].CPUTotal != 192 {
		t.Fatalf("machines %+v", ms)
	}
	h := ms[0].Holders
	if len(h) != 3 || h[0].What != "job" || h[0].ID != "j1" || h[0].Owner != "alice" || !h[0].Mine || h[0].GPUs != 4 || h[0].CPUs != 24 || h[0].Until == nil || !h[0].Until.Equal(planNow.Add(time.Hour)) {
		t.Fatalf("job %+v", h)
	}
	if h[1].What != "devpod" || h[1].Owner != "bob" || h[1].Mine || h[1].GPUs != 2 || h[1].CPUs != 16 {
		t.Fatalf("devpod %+v", h[1])
	}
	if h[2].What != "reservation" || h[2].Owner != "dave" || h[2].From == nil || !h[2].From.Equal(planNow.Add(time.Hour)) || h[2].Until == nil || !h[2].Until.Equal(planNow.Add(2*time.Hour)) || h[2].GPUs != 0 {
		t.Fatalf("reservation %+v", h[2])
	}
}

// The reservations a tile and its timeline say: not one cancelled, nor one
// over, nor one beginning past the horizon.
func TestMachinesOfReservations(t *testing.T) {
	at := func(d time.Duration) metav1.Time { return metav1.NewTime(planNow.Add(d)) }
	rs := func(user string, from, to time.Duration, cancelled bool) *devpodv1alpha1.NodeReservation {
		nr := &devpodv1alpha1.NodeReservation{Spec: devpodv1alpha1.NodeReservationSpec{User: user, Start: at(from), End: at(to)}}
		if cancelled {
			nr.Spec.Cancelled = &devpodv1alpha1.ReservationCancel{By: user, At: at(-time.Hour)}
		}
		return nr
	}
	n1 := machine8("n1")
	n1.Reservable = true
	n1.Rs = []*devpodv1alpha1.NodeReservation{rs("now", -time.Hour, time.Hour, false), rs("cancelled", time.Hour, 2*time.Hour, true), rs("over", -3*time.Hour, -time.Hour, false), rs("far", 15*24*time.Hour, 16*24*time.Hour, false)}
	v := view([]qMachine{n1}, nil)
	var said []string
	for _, h := range v.machinesOf("", "x", func(string) bool { return true })[0].Holders {
		said = append(said, h.Owner)
	}
	if len(said) != 1 || said[0] != "now" {
		t.Fatalf("reservations said: %v", said)
	}
}

// The waiting picture says each owner's DevPods on a machine once.
func TestHoldersOneDevPodHolderPerOwner(t *testing.T) {
	n1 := machine8("n1")
	n1.DevPods = []qDevPod{{Name: "a-1", Owner: "alice", Ask: amount{1, 1000}}, {Name: "a-2", Owner: "alice", Ask: amount{1, 1000}}, {Name: "b-1", Owner: "bob", Ask: amount{1, 1000}}}
	h := view([]qMachine{n1}, nil).holders()["n1"]
	if len(h) != 2 || h[0].Owner != "alice" || h[1].Owner != "bob" {
		t.Fatalf("holders %+v", h)
	}
}
