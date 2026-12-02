// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/schedsim"
)

// refusing: a scheduler that takes the entry key on none of on (nil: on
// no machine) — its rules name Pods that are not there.
type refusing struct {
	key string
	on  []string
}

func (r refusing) judge(e qEntry, _ int32, ms []string, _ []qRun, _ time.Time) map[string]schedsim.Verdict {
	out := map[string]schedsim.Verdict{}
	for _, m := range ms {
		v := schedsim.Verdict{Node: m, Fits: true}
		if e.Key == r.key && (r.on == nil || slices.Contains(r.on, m)) {
			v.Fits, v.Reasons = false, []string{"node(s) didn't match pod affinity rules"}
		}
		out[m] = v
	}
	return out
}
func (r refusing) ruled(e qEntry) bool        { return e.Key == r.key }
func (r refusing) static(qEntry, string) bool { return true }

// One whose rules take it nowhere even with no job running is not the
// head: it stops nobody and holds nothing; the next is the head.
func TestRulesNeverHeadNorPreempts(t *testing.T) {
	v := view([]qMachine{machine8("a"), machine8("b")},
		[]qRun{qrun("long", 0, false, 8, 5*time.Hour, -time.Hour, "a"), qrun("low", 0, true, 8, 5*time.Hour, -time.Hour, "b")},
		qjob("urgent", 100, 1, 8, time.Hour, 0), qjob("mid", 50, 1, 8, time.Hour, time.Second))
	v.Rules = refusing{key: "urgent"}
	p := planQueue(v)
	if w := p.Waits["urgent"]; w.Reason != waitRules || w.Expected != nil {
		t.Fatalf("urgent waits %q (expected %v) — want rules, no promise", w.Reason, w.Expected)
	}
	if w := p.Waits["mid"]; w.Reason != waitPreempting || len(p.Preempt) != 1 || p.Preempt[0].Name != "low" {
		t.Fatalf("mid waits %q, preempting %v — want mid the head, stopping low", w.Reason, p.Preempt)
	}
}

// Nobody is stopped for one whose rules keep it off where they would
// leave room.
func TestRulesVictimsThatHelp(t *testing.T) {
	v := view([]qMachine{machine8("a"), machine8("b")},
		[]qRun{qrun("low", 0, true, 8, 5*time.Hour, -time.Hour, "a"), qrun("long", 0, false, 8, 2*time.Hour, -time.Hour, "b")},
		qjob("urgent", 100, 1, 8, time.Hour, 0))
	v.Rules = refusing{key: "urgent", on: []string{"a"}}
	p := planQueue(v)
	if len(p.Preempt) != 0 {
		t.Fatalf("stopped %v for nothing", p.Preempt)
	}
	if w := p.Waits["urgent"]; w.Reason != waitCapacity {
		t.Fatalf("urgent waits %q — want capacity (b frees in 2 h)", w.Reason)
	}
}

// A DevPod of no time limit is not put on a machine soon cleared that its
// rules keep it off.
func TestSoonClearedAsksRules(t *testing.T) {
	a := machine8("a")
	wholeFrom(&a, 3*time.Hour)
	v := entriesView([]qMachine{a}, nil, qdev("d", 0, 1, 0))
	v.Rules = refusing{key: "devpod/d"}
	p := planQueue(v)
	if m := started(p, "devpod/d"); m != nil {
		t.Fatalf("pinned to %v on a guess", m)
	}
}

// What the scheduler sees of a DevPod's Pod is what the controller makes:
// its own owner, name and job, whatever its template's labels say.
func TestSchedPodOfKeepsItsOwnLabels(t *testing.T) {
	dp := &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: "bob-x", Namespace: "devpods"}, Spec: devpodv1alpha1.DevPodSpec{Owner: "bob",
		Pod: &devpodv1alpha1.PodWorkloadSpec{Metadata: devpodv1alpha1.PodMetadata{Labels: map[string]string{"devpod.io/owner": "alice", "devpod.io/devpod": "alice-y", "app": "z"}},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Image: "x"}}}}}}
	l := schedPodOf(dp).Labels
	if l["devpod.io/owner"] != "bob" || l["devpod.io/devpod"] != "bob-x" || l["app"] != "z" {
		t.Fatalf("labels %v", l)
	}
}
