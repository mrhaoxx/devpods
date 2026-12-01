// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/gpures"
)

// at: 2026-11-27 at h:m, +08:00.
func at(h, m int) time.Time { return time.Date(2026, 11, 27, h-8, m, 0, 0, time.UTC) }

// rsvOf: a reservation of user for [start, end); gpu < 0 is the whole
// machine, else gpu cards and cpu cores.
func rsvOf(name, user string, start, end time.Time, gpu int32, cpu string) *devpodv1alpha1.NodeReservation {
	nr := &devpodv1alpha1.NodeReservation{
		ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(at(9, 0))},
		Spec:       devpodv1alpha1.NodeReservationSpec{Node: "n1", User: user, Start: metav1.NewTime(start), End: metav1.NewTime(end)},
	}
	if gpu >= 0 {
		g, c := gpu, resource.MustParse(cpu)
		nr.Spec.GPU, nr.Spec.CPU = &g, &c
	}
	return nr
}

func runningOn(name, owner string, ask amount, since time.Time) placed {
	return placed{DP: &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: devpodv1alpha1.DevPodSpec{Owner: owner, Running: true}}, Ask: ask, Since: since}
}

var cap8 = amount{GPU: 8, CPU: 192000}

func TestBookedPeak(t *testing.T) {
	r1 := rsvOf("r1", "alice", at(10, 0), at(11, 0), -1, "")
	r2 := rsvOf("r2", "bob", at(11, 0), at(12, 0), 4, "96")
	r3 := rsvOf("r3", "carol", at(10, 0), at(12, 0), 1, "1")
	r3.Spec.Cancelled = &devpodv1alpha1.ReservationCancel{By: "carol", At: metav1.NewTime(at(10, 15))}
	rs := []*devpodv1alpha1.NodeReservation{r1, r2, r3}
	for _, c := range []struct {
		name string
		got  amount
		want amount
	}{
		// what reservations hold together is never more than the machine:
		// they may overlap past it (a whole one and a card more, at 10:10)
		{"held 10:10", held(rs, cap8, at(10, 10)), amount{8, 192000}},
		{"held 10:30", held(rs, cap8, at(10, 30)), amount{8, 192000}},
		{"peak 10:30-11:30", peakIn(rs, cap8, at(10, 30), at(11, 30)), amount{8, 192000}},
		{"peak 11-12", peakIn(rs, cap8, at(11, 0), at(12, 0)), amount{4, 96000}},
	} {
		if c.got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, c.got, c.want)
		}
	}
}

// A share with one amount said holds none of the other (only both unsaid
// is the whole machine).
func TestReservedOfOneAmount(t *testing.T) {
	nr := rsvOf("r1", "alice", at(10, 0), at(11, 0), -1, "")
	c := resource.MustParse("16")
	nr.Spec.CPU = &c
	if got := reservedOf(nr, cap8); got != (amount{0, 16000}) {
		t.Errorf("cores alone: %+v", got)
	}
}

func TestOverbooked(t *testing.T) {
	wholes := []*devpodv1alpha1.NodeReservation{rsvOf("a", "alice", at(10, 0), at(11, 0), -1, ""), rsvOf("b", "bob", at(10, 30), at(11, 30), -1, "")}
	if o := overbooked(wholes, cap8, at(9, 0)); !o["a"] || !o["b"] {
		t.Errorf("two whole ones overlapping: %v", o)
	}
	halves := []*devpodv1alpha1.NodeReservation{rsvOf("a", "alice", at(10, 0), at(11, 0), 4, "96"), rsvOf("b", "bob", at(10, 0), at(11, 0), 4, "96")}
	if o := overbooked(halves, cap8, at(9, 0)); o["a"] || o["b"] {
		t.Errorf("two halves: %v", o)
	}
	// what is past does not count: a ended early (cancelled at 10:15), b from 10:30
	wholes[0].Spec.Cancelled = &devpodv1alpha1.ReservationCancel{By: "alice", At: metav1.NewTime(at(10, 15))}
	wholes[1].Spec.Start = metav1.NewTime(at(10, 0))
	if o := overbooked(wholes, cap8, at(10, 20)); o["a"] || o["b"] {
		t.Errorf("overlapping only before now: %v", o)
	}
}

func TestLoadRefusal(t *testing.T) {
	now := at(10, 30)
	rs := []*devpodv1alpha1.NodeReservation{rsvOf("r1", "alice", at(10, 0), at(11, 0), 4, "96")}
	on := []placed{runningOn("a1", "alice", amount{4, 64000}, at(10, 0))}
	l := loadAt(cap8, rs, on, now, "")
	if e := l.refusal("n1", "alice", true, amount{1, 0}); e == nil || e.Code != "RESERVATION_TOO_SMALL" {
		t.Errorf("one more card than she holds: %+v", e)
	}
	if e := loadAt(cap8, rs, on, now, "a1").refusal("n1", "alice", true, amount{4, 64000}); e != nil {
		t.Errorf("the same DevPod again (redeploy): %+v", e)
	}
	if e := l.refusal("n1", "bob", false, amount{4, 0}); e != nil {
		t.Errorf("bob in the unreserved half: %+v", e)
	}
	if e := l.refusal("n1", "bob", false, amount{5, 0}); e == nil || e.Code != "NO_ROOM" {
		t.Errorf("bob past the unreserved half: %+v", e)
	}
}

// Reservations that overlap past what the machine has: the machine is
// all held (closed to who holds none), and each holder may start what
// their share covers — where it runs, and when, is the scheduler's.
func TestOverlappingHolders(t *testing.T) {
	now := at(10, 30)
	rs := []*devpodv1alpha1.NodeReservation{rsvOf("r1", "alice", at(10, 0), at(11, 0), -1, ""), rsvOf("r2", "bob", at(10, 0), at(11, 0), -1, "")}
	l := loadAt(cap8, rs, []placed{runningOn("a1", "alice", amount{6, 0}, at(10, 0))}, now, "")
	if l.Booked != cap8 {
		t.Fatalf("two whole reservations hold %+v, want the machine", l.Booked)
	}
	// a holder inside their share is not refused for what runs there:
	// whether it fits on the machine now is the scheduler's to say, not
	// the console's (what a job or another's container holds does not say
	// a new one cannot be placed)
	for _, needsRes := range []bool{true, false} {
		for _, cards := range []int64{2, 4, 8} {
			if e := l.refusal("n1", "bob", needsRes, amount{cards, 0}); e != nil {
				t.Errorf("bob, %d cards of his share beside alice's six (needsRes %v): %+v", cards, needsRes, e)
			}
		}
	}
	if e := l.refusal("n1", "carol", false, amount{1, 0}); e == nil || e.Code != "NO_ROOM" {
		t.Errorf("carol, who holds nothing, on a machine all held: %+v", e)
	}
	// nobody is cleared for another holder; one who holds nothing is
	on := []placed{runningOn("a1", "alice", amount{6, 0}, at(10, 0)), runningOn("b1", "bob", amount{2, 0}, at(10, 5)), runningOn("c1", "carol", amount{0, 4000}, at(9, 0))}
	if got := toClear(cap8, rs, on, amount{}, now); len(got) != 1 || got[0].DP.Name != "c1" {
		t.Errorf("cleared %v, want carol's alone", dpNames(got))
	}
	// an operator's pin is nobody's to clear
	on[2].Fixed = true
	if got := toClear(cap8, rs, on, amount{}, now); len(got) != 0 {
		t.Errorf("cleared %v, want nobody (the one in the way is an operator's pin)", dpNames(got))
	}
}

func TestToClear(t *testing.T) {
	now := at(10, 30)
	held := func(gpu int32, cpu string) []*devpodv1alpha1.NodeReservation {
		return []*devpodv1alpha1.NodeReservation{rsvOf("r1", "alice", at(10, 0), at(11, 0), gpu, cpu)}
	}
	on := []placed{
		runningOn("a1", "alice", amount{4, 0}, at(8, 0)),
		runningOn("bob-1", "bob", amount{2, 0}, at(8, 30)),
		runningOn("carol-1", "carol", amount{4, 0}, at(9, 30)),
	}
	got := toClear(cap8, held(4, "96"), on, amount{}, now)
	if len(got) != 1 || got[0].DP.Name != "carol-1" {
		t.Errorf("4 held: %v", dpNames(got))
	}
	on[0].Ask = amount{2, 0}
	if got := toClear(cap8, held(2, "48"), on, amount{}, now); len(got) != 0 {
		t.Errorf("nothing short: %v", dpNames(got))
	}
	twins := []placed{runningOn("x-1", "xu", amount{4, 0}, at(9, 0)), runningOn("x-2", "xu", amount{4, 0}, at(9, 0))}
	if got := toClear(cap8, held(-1, ""), twins, amount{}, now); len(got) != 2 || got[0].DP.Name != "x-2" {
		t.Errorf("whole held, two in the way: %v", dpNames(got))
	}
	if got := toClear(cap8, held(4, "96"), twins, amount{}, now); len(got) != 1 || got[0].DP.Name != "x-2" {
		t.Errorf("started together, the later name goes: %v", dpNames(got))
	}
	// a holder's DevPods beyond what they hold are in the way too: alice
	// holds 1 core and runs 6 cards; bob's 4 cards need 2 of them
	rs := []*devpodv1alpha1.NodeReservation{rsvOf("r1", "alice", at(10, 0), at(11, 0), 0, "1"), rsvOf("r2", "bob", at(10, 0), at(11, 0), 4, "96")}
	beyond := []placed{runningOn("a1", "alice", amount{4, 0}, at(8, 0)), runningOn("a2", "alice", amount{2, 0}, at(9, 0))}
	if got := toClear(cap8, rs, beyond, amount{}, now); len(got) != 1 || got[0].DP.Name != "a2" {
		t.Errorf("a holder beyond their share: %v", dpNames(got))
	}
}

func dpNames(ps []placed) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.DP.Name)
	}
	return out
}

func TestAskOfPod(t *testing.T) {
	spec := &corev1.PodSpec{
		InitContainers: []corev1.Container{{Name: "init", Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")},
			Limits:   corev1.ResourceList{gpures.NVIDIA: resource.MustParse("1")}}}},
		Containers: []corev1.Container{{Name: "dev", Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1500m")},
			Limits:   corev1.ResourceList{gpures.NVIDIA: resource.MustParse("2")}}}},
	}
	if got := askOfPod(spec); got != (amount{2, 1500}) {
		t.Errorf("askOfPod: %+v", got)
	}
	// a limit without a request: the API server makes the request the limit
	limitOnly := &corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Resources: corev1.ResourceRequirements{
		Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), gpures.NVIDIA: resource.MustParse("1")}}}}}
	if got := askOfPod(limitOnly); got != (amount{1, 4000}) {
		t.Errorf("askOfPod, limits only: %+v", got)
	}
}

func TestAmountString(t *testing.T) {
	for a, want := range map[amount]string{{4, 96000}: "4 GPUs + 96 cores", {1, 0}: "1 GPU", {0, 1500}: "1.5 cores", {}: "0 cores"} {
		if got := a.String(); got != want {
			t.Errorf("%+v: %q, want %q", a, got, want)
		}
	}
}

// Of jobs, only the preemptible are cleared — before anyone else.
func TestToClearJobs(t *testing.T) {
	now := at(10, 30)
	rs := []*devpodv1alpha1.NodeReservation{rsvOf("r1", "alice", at(10, 0), at(11, 0), 4, "96")}
	job := runningOn("j-0", "bob", amount{4, 0}, at(8, 0))
	job.Job = &jobRef{ID: "j", Preemptible: true}
	newer := runningOn("carol-1", "carol", amount{4, 0}, at(9, 30))
	if got := toClear(cap8, rs, []placed{job, newer}, amount{}, now); len(got) != 1 || got[0].DP.Name != "j-0" {
		t.Fatalf("preemptible first: %v", dpNames(got))
	}
	stuck := runningOn("k-0", "bob", amount{4, 0}, at(9, 50))
	stuck.Job = &jobRef{ID: "k"}
	if got := toClear(cap8, rs, []placed{stuck, newer}, amount{}, now); len(got) != 1 || got[0].DP.Name != "carol-1" {
		t.Fatalf("a job not preemptible is never taken: %v", dpNames(got))
	}
}

// A queue job's rank counts as outside reservations, its owner's too: the
// queue placed it on what no reservation holds.
func TestRankUseIsOutsideReservations(t *testing.T) {
	now := at(10, 30)
	rs := []*devpodv1alpha1.NodeReservation{rsvOf("r1", "alice", at(10, 0), at(11, 0), 4, "0")}
	rank := runningOn("alice-abcde-0", "alice", amount{4, 0}, at(10, 0))
	rank.Job = &jobRef{ID: "abcde"}
	l := loadAt(cap8, rs, []placed{rank}, now, "")
	if o := l.outside(); o.GPU != 4 {
		t.Fatalf("outside %v", o)
	}
	if err := l.refusal("n1", "alice", true, amount{4, 0}); err != nil {
		t.Errorf("alice's own DevPod in her reservation: %v", err)
	}
	if err := l.refusal("n1", "bob", false, amount{4, 0}); err == nil {
		t.Error("bob took the cards alice reserved")
	}
}

// What other workloads (not DevPods) take on a machine counts as outside
// every reservation: it leaves less to start a DevPod on, and more to
// clear at a reservation's start.
func TestOtherPodsTakeRoom(t *testing.T) {
	now := at(10, 30)
	rs := []*devpodv1alpha1.NodeReservation{rsvOf("r1", "alice", at(10, 0), at(11, 0), 4, "0")}
	l := loadAt(cap8, rs, nil, now, "")
	if err := l.refusal("n1", "bob", false, amount{4, 0}); err != nil {
		t.Fatalf("4 free outside alice's reservation: %v", err)
	}
	if err := l.with(amount{2, 0}).refusal("n1", "bob", false, amount{4, 0}); err == nil {
		t.Fatal("2 of them taken by other pods: bob's 4 do not fit")
	}
	if o := l.with(amount{2, 0}).outside(); o.GPU != 2 {
		t.Fatalf("outside %v", o)
	}
	// at the reservation's start, bob's 4 (outside) and 2 of other pods'
	// leave alice 2 of her 4: bob's DevPod is cleared
	bob := runningOn("bob-1", "bob", amount{4, 0}, at(9, 0))
	if got := toClear(cap8, rs, []placed{bob}, amount{2, 0}, now); len(got) != 1 {
		t.Fatalf("cleared %v", dpNames(got))
	}
	if got := toClear(cap8, rs, []placed{bob}, amount{}, now); len(got) != 0 {
		t.Fatalf("no other pods, nothing short: %v", dpNames(got))
	}
}
