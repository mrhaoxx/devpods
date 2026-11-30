// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"encoding/json"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/access"
)

// The sight a watch keeps is asked from the goroutines of several
// informers at once: its answers are kept under a lock (run with -race).
func TestMemoLockedConcurrent(t *testing.T) {
	var calls atomic.Int32
	m := memoLocked(func(k int) int { calls.Add(1); return k * 2 })
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := range 50 {
				if m(k) != k*2 {
					t.Error("a wrong answer")
				}
			}
		}()
	}
	wg.Wait()
	if calls.Load() < 50 {
		t.Fatalf("asked %d times for 50 keys", calls.Load())
	}
}

func TestRedactNodes(t *testing.T) {
	hidden := func(w string) bool { return w == "g3" || w == "st-b300-n01" }
	for in, want := range map[string]string{
		"pin g1→g3":                   "pin g1→…",
		"st-b300-n01 被 bob 预约至 18:00": "… 被 bob 预约至 18:00",
		"g1,g3":                       "g1,…",
		"":                            "",
	} {
		if got := redactNodes(in, hidden); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// What another's wait says that is counted over its owner's machines, or
// may name one (a scheduler's why), is its owner's.
func TestOthersDetail(t *testing.T) {
	got := othersDetail(map[string]string{"need": "8", "needCPU": "64", "free": "3", "freeCPU": "9", "fit": "1", "why": "g3 is reserved", "head": "j1"})
	if !maps.Equal(got, map[string]string{"need": "8", "needCPU": "64", "head": "j1"}) {
		t.Fatalf("%v", got)
	}
}

// A DevPod shared with one says no machine they may not know of: not in
// its allow-list, pin, Pod node, annotations (the queue's avoid and pin, a
// reservation's name, a config's node variable), its queue state's free
// counts, nor its status message; the DevPod itself is left as it was.
func TestSharedViewScrubs(t *testing.T) {
	dp := &devpodv1alpha1.DevPod{
		ObjectMeta: metav1.ObjectMeta{Name: "x", Annotations: map[string]string{
			devpodv1alpha1.QueueAvoidAnnotation:   "g3 2026-11-30T10:00:00Z",
			devpodv1alpha1.HibernatedByAnnotation: "g3-bob-abc123",
			devpodv1alpha1.ClearForAnnotation:     "g3-bob-abc123",
			annConfigVars:                         `{"NODE":"g3"}`,
			devpodv1alpha1.AutoPinAnnotation:      "g3@2026-11-30T10:00:00Z@0",
		}},
		Spec: devpodv1alpha1.DevPodSpec{Owner: "alice", Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{
			NodeSelector: map[string]string{hostnameLabel: "g3"}, NodeName: "g3", Containers: []corev1.Container{{Name: "dev", Image: "x"}},
		}}},
		Status: devpodv1alpha1.DevPodStatus{Message: "g3 被 bob 预约至 18:00", Conditions: []metav1.Condition{{Type: "Scheduled", Message: "0/2 nodes: g3 reserved"}}},
	}
	access.SetAllowed(dp, []string{"g1", "g3"})
	setQueueState(dp, queueState{Position: 2, Reason: "capacity", Detail: map[string]string{"need": "8", "free": "3", "fit": "1"}})
	before := dp.DeepCopy()
	c := sharedView(dp, func(n string) bool { return n != "g3" }, func(w string) bool { return w == "g3" })
	raw, _ := json.Marshal(c)
	if strings.Contains(string(raw), "g3") {
		t.Fatalf("names g3: %s", raw)
	}
	if st := queueStateOf(c); st.Position != 2 || st.Reason != "capacity" || !maps.Equal(st.Detail, map[string]string{"need": "8"}) {
		t.Fatalf("queue state %+v", st)
	}
	if b, _ := json.Marshal(before); string(b) != func() string { a, _ := json.Marshal(dp); return string(a) }() {
		t.Fatal("the DevPod itself was changed")
	}
}
