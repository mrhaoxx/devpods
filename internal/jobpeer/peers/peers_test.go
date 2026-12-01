// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package peers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/jobpeer"
)

func rank(name, uid, job string, n int32, phase devpodv1alpha1.DevPodPhase, endpoint string) *devpodv1alpha1.DevPod {
	dp := &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "devpods", UID: types.UID(uid)},
		Spec:   devpodv1alpha1.DevPodSpec{Owner: "alice", Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{}}},
		Status: devpodv1alpha1.DevPodStatus{Phase: phase, Endpoint: endpoint}}
	if job != "" {
		dp.Spec.Job = &devpodv1alpha1.DevPodJob{Name: job, Rank: n}
		dp.Labels = map[string]string{JobLabel: job}
	}
	return dp
}

// Where a peer of the caller's own job listens, asked inside the cluster:
// its DevPod and its sshd's address. Only of the caller's job, only a
// rank that runs, and only for a caller that is a rank.
func TestPeerEndpoint(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = devpodv1alpha1.AddToScheme(scheme)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		rank("alice-k3f9a-ci-0", "u-ci", "k3f9a", 0, devpodv1alpha1.DevPodRunning, "10.1.0.4:2222"),
		rank("alice-k3f9a-build-0", "u-build", "k3f9a", 1, devpodv1alpha1.DevPodRunning, "10.1.0.5:2222"),
		rank("alice-k3f9a-build-1", "u-b1", "k3f9a", 2, devpodv1alpha1.DevPodPending, ""),
		rank("alice-p7c2x-0", "u-other", "p7c2x", 1, devpodv1alpha1.DevPodRunning, "10.1.0.9:2222"),
		rank("alice-dev", "u-plain", "", 0, devpodv1alpha1.DevPodRunning, "10.1.0.7:2222"),
	).Build()
	h := Handler(c, "devpods")
	ask := func(uid, rank string) (int, jobpeer.Answer) {
		r := httptest.NewRequest(http.MethodGet, jobpeer.Path+"?rank="+rank, nil)
		if uid != "" {
			r.Header.Set("X-DevPod-UID", uid)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var a jobpeer.Answer
		_ = json.Unmarshal(w.Body.Bytes(), &a)
		return w.Code, a
	}
	if code, a := ask("u-ci", "1"); code != http.StatusOK || a.DevPod != "alice-k3f9a-build-0" || a.Addr != "10.1.0.5:2222" {
		t.Fatalf("a peer: %d %+v", code, a)
	}
	// the job's own rank 1, never another job's
	if code, a := ask("u-other", "1"); code != http.StatusOK || a.DevPod != "alice-p7c2x-0" {
		t.Fatalf("another job's caller: %d %+v", code, a)
	}
	for name, c := range map[string]struct {
		uid, rank string
		want      int
	}{
		"not running yet":          {"u-ci", "2", http.StatusConflict},
		"no such rank":             {"u-ci", "7", http.StatusNotFound},
		"a caller that is no rank": {"u-plain", "0", http.StatusForbidden},
		"an unknown caller":        {"nobody", "0", http.StatusForbidden},
		"no caller":                {"", "0", http.StatusForbidden},
		"not a number":             {"u-ci", "x", http.StatusBadRequest},
	} {
		if code, a := ask(c.uid, c.rank); code != c.want || a.Addr != "" {
			t.Errorf("%s: %d %+v, want %d and no address", name, code, a, c.want)
		}
	}
	// only asked, never told to do anything
	r := httptest.NewRequest(http.MethodPost, jobpeer.Path+"?rank=1", nil)
	r.Header.Set("X-DevPod-UID", "u-ci")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d", w.Code)
	}
}
