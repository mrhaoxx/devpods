// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// rolesQJob: a job of roles prefill (8 cards, 127 cores), decode (the
// same) and router (8 cores), as the queue keeps it.
func rolesQJob(name string) *devpodv1alpha1.Job {
	j := qjob(name, 0, 0, 8, time.Hour, 0)
	j.Spec.Tasks, j.Spec.CPUsPerNode = 3, resource.MustParse("127")
	role := func(n string, gpus int32, cpus string) devpodv1alpha1.JobRole {
		return devpodv1alpha1.JobRole{Name: n, Replicas: 1, GPUs: gpus, CPUs: resource.MustParse(cpus)}
	}
	j.Spec.Roles = []devpodv1alpha1.JobRole{role("prefill", 8, "127"), role("decode", 8, "127"), role("router", 0, "8")}
	return j
}

func machineOf(ms []waitMachine, name string) *waitMachine {
	for i := range ms {
		if ms[i].Name == name {
			return &ms[i]
		}
	}
	return nil
}

func picksOf(ms []waitMachine) (n int32) {
	for _, m := range ms {
		n += m.Picks
	}
	return n
}

// A job of roles the planner is placing: each part's machines with what
// they have free; where the planner would put the parts that fit (and
// only those); for one that does not, when each of its machines has room —
// a machine its own job's earlier part takes is not one it waits for —
// and what holds each now.
func TestWaitPartsRoles(t *testing.T) {
	busy := qrun("busy", 0, false, 8, time.Hour, -time.Minute, "a")
	busy2 := qrun("busy2", 0, false, 8, 3*time.Hour, -time.Minute, "b")
	v := view([]qMachine{machine8("a"), machine8("b"), machine8("c")}, []qRun{busy, busy2}, rolesQJob("r"))
	parts := v.waitParts(v.Queued[0], true)
	if len(parts) != 3 || parts[0].Role != "prefill" || parts[1].Role != "decode" || parts[2].Role != "router" {
		t.Fatalf("parts %+v", parts)
	}
	pre, dec, rt := parts[0], parts[1], parts[2]
	if pre.Fits == nil || !*pre.Fits || machineOf(pre.Machines, "c").Picks != 1 || picksOf(pre.Machines) != 1 {
		t.Fatalf("prefill %+v", pre)
	}
	if dec.Fits == nil || *dec.Fits || picksOf(dec.Machines) != 0 {
		t.Fatalf("decode %+v", dec)
	}
	if a := machineOf(dec.Machines, "a"); a.RoomAt == nil || !a.RoomAt.Equal(planNow.Add(time.Hour)) || a.GPU != 0 || a.GPUTotal != 8 || a.CPU != 168 {
		t.Fatalf("decode on a %+v", a)
	}
	if b := machineOf(dec.Machines, "b"); b.RoomAt == nil || !b.RoomAt.Equal(planNow.Add(3*time.Hour)) {
		t.Fatalf("decode on b %+v", b)
	}
	// c: prefill's, placed before it, for the job's limit
	if c := machineOf(dec.Machines, "c"); c.RoomAt == nil || !c.RoomAt.Equal(planNow.Add(time.Hour)) {
		t.Fatalf("decode on c, prefill's until the job's end: %+v", c)
	}
	if h := machineOf(dec.Machines, "a").Holders; len(h) != 1 || h[0].What != "job" || h[0].ID != "busy" || h[0].Owner != "u" || h[0].Until == nil || !h[0].Until.Equal(planNow.Add(time.Hour)) {
		t.Fatalf("holders of a %+v", h)
	}
	if rt.Fits == nil || !*rt.Fits || picksOf(rt.Machines) != 1 || rt.GPUs != 0 || rt.CPUs != 8 {
		t.Fatalf("router %+v", rt)
	}

	// not the one being placed: what its machines have free, and no more
	for _, p := range v.waitParts(v.Queued[0], false) {
		if p.Fits != nil || len(p.Machines) != 3 {
			t.Fatalf("not placing %+v", p)
		}
		for _, m := range p.Machines {
			if m.Picks != 0 || m.RoomAt != nil {
				t.Fatalf("not placing %+v", m)
			}
		}
		if p.Role == "prefill" && (machineOf(p.Machines, "a").GPU != 0 || machineOf(p.Machines, "c").GPU != 8) {
			t.Fatalf("free %+v", p.Machines)
		}
	}
}

// A role no machine may take: its part has no machines and does not fit.
func TestWaitPartsNoMachine(t *testing.T) {
	j := qjob("n", 0, 0, 8, time.Hour, 0)
	j.Spec.Tasks = 1
	j.Spec.Roles = []devpodv1alpha1.JobRole{{Name: "x", Replicas: 1, GPUs: 8, CPUs: resource.MustParse("8"),
		Template: devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{NodeSelector: map[string]string{"model": "none"}}}}}
	v := view([]qMachine{machine8("a")}, nil, j)
	labels := map[string]map[string]string{"a": {"model": "b300"}}
	v.Allowed = func(e qEntry, m string) bool {
		return e.Role == nil || placementAdmits(&e.Role.Template.Spec, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: m, Labels: labels[m]}})
	}
	parts := v.waitParts(v.Queued[0], true)
	if len(parts) != 1 || len(parts[0].Machines) != 0 || parts[0].Fits == nil || *parts[0].Fits {
		t.Fatalf("%+v", parts)
	}
	// such a job's reason is never, so it is not the one being placed:
	// its part still says it does not fit
	if parts := v.waitParts(v.Queued[0], false); parts[0].Fits == nil || *parts[0].Fits {
		t.Fatalf("not placing: %+v", parts)
	}
}

// A job without roles is one part: its ranks' ask, and — fixed — its
// machines and ranks on each; its room is its share on a machine.
func TestWaitPartsPlainJob(t *testing.T) {
	busy := qrun("busy", 0, false, 8, 2*time.Hour, -time.Minute, "b")
	v := view([]qMachine{machine8("a"), machine8("b")}, []qRun{busy}, qjob("x", 0, 2, 8, time.Hour, 0))
	parts := v.waitParts(v.Queued[0], true)
	if len(parts) != 1 {
		t.Fatalf("%+v", parts)
	}
	p := parts[0]
	if p.Role != "" || p.Nodes != 2 || p.PerNode != 1 || p.GPUs != 8 || p.Fits == nil || *p.Fits || picksOf(p.Machines) != 0 {
		t.Fatalf("%+v", p)
	}
	if a := machineOf(p.Machines, "a"); a.RoomAt == nil || !a.RoomAt.Equal(planNow) {
		t.Fatalf("a %+v", a)
	}
	if b := machineOf(p.Machines, "b"); b.RoomAt == nil || !b.RoomAt.Equal(planNow.Add(2*time.Hour)) {
		t.Fatalf("b %+v", b)
	}
}

// When a machine has room: a running job's end, a reservation's — never
// for what holds it with no end, nor for more than it has.
func TestRoomAt(t *testing.T) {
	horizon := 14 * 24 * time.Hour
	eight := amount{8, 1000}
	run := []qRun{qrun("r", 0, false, 8, time.Hour, -time.Minute, "a")}
	if at := roomAt(machine8("a"), run, planNow, time.Minute, horizon, eight); at == nil || !at.Equal(planNow.Add(time.Hour)) {
		t.Fatalf("after the run: %v", at)
	}
	held := machine8("a")
	held.Interactive = amount{8, 0}
	if at := roomAt(held, nil, planNow, time.Minute, horizon, eight); at != nil {
		t.Fatalf("held with no end: %v", at)
	}
	reserved := machine8("a")
	reserved.Rs = []*devpodv1alpha1.NodeReservation{{Spec: devpodv1alpha1.NodeReservationSpec{Node: "a", User: "bob",
		Start: metav1.NewTime(planNow.Add(30 * time.Minute)), End: metav1.NewTime(planNow.Add(2 * time.Hour))}}}
	if at := roomAt(reserved, run, planNow, time.Minute, horizon, eight); at == nil || !at.Equal(planNow.Add(2*time.Hour)) {
		t.Fatalf("after the reservation: %v", at)
	}
	if at := roomAt(machine8("a"), nil, planNow, time.Minute, horizon, amount{16, 1000}); at != nil {
		t.Fatalf("more than it has: %v", at)
	}
}

// One group from a view, or the error reading it.
func TestWaitGroupError(t *testing.T) {
	v := view([]qMachine{machine8("a")}, nil, qjob("x", 0, 1, 8, time.Hour, 0))
	if g := waitGroupOf([]string{"b"}, queueView{}, errors.New("cluster b away"), v.Queued[0], true); g.Error != "cluster b away" || len(g.Parts) != 0 || g.Clusters[0] != "b" {
		t.Fatalf("%+v", g)
	}
	if g := waitGroupOf([]string{"a"}, v, nil, v.Queued[0], true); g.Error != "" || len(g.Parts) != 1 {
		t.Fatalf("%+v", g)
	}
}

// A machine says its cards' model (a job's rows name it).
func TestWaitMachineModel(t *testing.T) {
	m := machine8("a")
	m.Models = []string{"NVIDIA-B300-SXM6-AC"}
	v := view([]qMachine{m}, nil, qjob("x", 0, 1, 8, time.Hour, 0))
	if got := v.waitParts(v.Queued[0], false)[0].Machines[0].Model; got != "NVIDIA-B300-SXM6-AC" {
		t.Fatalf("model %q", got)
	}
}

// Parts of a job may share a machine: one that does not fit waits for the
// machine another part of its job would also take (placed after it).
func TestWaitPartsSharedMachine(t *testing.T) {
	hold := qRun{Key: "hold", Job: qjob("hold", 0, 1, 0, time.Hour, -time.Minute), Machines: []string{"a"}, Ask: amount{0, 186000},
		Until: planNow.Add(time.Hour), Started: planNow.Add(-time.Minute)}
	j := qjob("s", 0, 0, 0, time.Hour, 0)
	j.Spec.Tasks = 2
	j.Spec.Roles = []devpodv1alpha1.JobRole{
		{Name: "big", Replicas: 1, CPUs: resource.MustParse("10")},
		{Name: "small", Replicas: 1, CPUs: resource.MustParse("1")},
	}
	v := view([]qMachine{machine8("a")}, []qRun{hold}, j)
	parts := v.waitParts(v.Queued[0], true)
	big, small := parts[0], parts[1]
	if small.Fits == nil || !*small.Fits || small.Machines[0].Picks != 1 {
		t.Fatalf("small %+v", small)
	}
	if big.Fits == nil || *big.Fits || big.Machines[0].RoomAt == nil || !big.Machines[0].RoomAt.Equal(planNow.Add(time.Hour)) {
		t.Fatalf("big %+v (room at the hold's end)", big.Machines[0])
	}
}

// A job's time is counted from its attempt's start (when its start was
// made), not from when all its ranks ran.
func TestJobSince(t *testing.T) {
	j := qjob("x", 0, 1, 8, time.Hour, 0)
	attempt, started := metav1.NewTime(planNow.Add(-time.Hour)), metav1.NewTime(planNow.Add(-30*time.Minute))
	j.Status.AttemptAt, j.Status.StartedAt = &attempt, &started
	if got := jobSince(j, planNow); !got.Equal(attempt.Time) {
		t.Fatalf("attempt and started: %s", got)
	}
	j.Status.AttemptAt = nil
	if got := jobSince(j, planNow); !got.Equal(started.Time) {
		t.Fatalf("started only: %s", got)
	}
	j.Status.StartedAt = nil
	if got := jobSince(j, planNow); !got.Equal(planNow) {
		t.Fatalf("neither: %s", got)
	}
}
