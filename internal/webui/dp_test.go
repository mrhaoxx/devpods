// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/gatewaycli"
	"github.com/mrhaoxx/devpod/internal/telemetry/wire"
	"github.com/mrhaoxx/devpod/internal/webui"
	"github.com/mrhaoxx/devpod/internal/webui/clusters"
)

// dpRig: a console whose CLI answers /api/me as the user it is asked for,
// and two DevPods (alice's, bob's) with their UIDs.
func dpRig(t *testing.T) (*webui.Server, map[string]string) {
	t.Helper()
	setupSuite(t)
	s, _ := newServer(t)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"user": r.Header.Get("X-DevPod-User")})
	}))
	t.Cleanup(api.Close)
	s.CLI = &gatewaycli.Server{API: gatewaycli.NewAPI(api.URL, "k")}
	s.IngestKey = []byte("ingest-key")
	ctx := context.Background()
	uids := map[string]string{}
	for _, owner := range []string{"dpa", "dpb"} {
		dp := &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: owner + "-dev", Namespace: "devpods"}, Spec: devpodv1alpha1.DevPodSpec{Owner: owner,
			Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Image: "x"}}}}}}
		if err := k8sClient.Create(ctx, dp); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = k8sClient.Delete(ctx, dp) })
		uids[owner] = string(dp.UID)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, _, ok := s.DevPodByUID(ctx, uids["dpb"]); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the DevPods never reached the cache")
		}
		time.Sleep(50 * time.Millisecond)
	}
	return s, uids
}

// dpCall posts argv as the DevPod uid with token, over a link of cluster
// (""; none), and returns the status and the frames.
func dpCall(t *testing.T, s *webui.Server, uid, token, cluster string, argv ...string) (int, []map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"argv": argv, "cwd": "/home/x"})
	r := httptest.NewRequest(http.MethodPost, "/dp/v1/cli", strings.NewReader(string(body)))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-DevPod-UID", uid)
	if cluster != "" {
		r = r.WithContext(clusters.WithLinkCluster(r.Context(), cluster))
	}
	w := httptest.NewRecorder()
	s.HandleDP(w, r)
	var frames []map[string]any
	sc := bufio.NewScanner(strings.NewReader(w.Body.String()))
	for sc.Scan() {
		var f map[string]any
		if json.Unmarshal(sc.Bytes(), &f) == nil {
			frames = append(frames, f)
		}
	}
	return w.Code, frames
}

func said(frames []map[string]any, key string) string {
	var b strings.Builder
	for _, f := range frames {
		if v, ok := f[key].(string); ok {
			b.WriteString(v)
		}
	}
	return b.String()
}

func exitOf(frames []map[string]any) float64 {
	for _, f := range frames {
		if x, ok := f["x"].(float64); ok {
			return x
		}
	}
	return -1
}

// A DevPod's dp runs the CLI as the DevPod's owner.
func TestHandleDPRunsAsOwner(t *testing.T) {
	s, uids := dpRig(t)
	code, frames := dpCall(t, s, uids["dpa"], wire.DPToken(s.IngestKey, uids["dpa"]), "", "whoami")
	if code != http.StatusOK || !strings.Contains(said(frames, "o"), "dpa") || exitOf(frames) != 0 {
		t.Fatalf("whoami: %d %v", code, frames)
	}
}

// Nobody else's, no forged one, none of a DevPod gone or of another link.
func TestHandleDPRefuses(t *testing.T) {
	s, uids := dpRig(t)
	for name, c := range map[string]struct{ uid, token, cluster string }{
		"wrong token":       {uids["dpa"], "nope", ""},
		"another's token":   {uids["dpa"], wire.DPToken(s.IngestKey, uids["dpb"]), ""},
		"ingest token":      {uids["dpa"], wire.Token(s.IngestKey, uids["dpa"]), ""},
		"unknown DevPod":    {"no-such-uid", wire.DPToken(s.IngestKey, "no-such-uid"), ""},
		"another's cluster": {uids["dpa"], wire.DPToken(s.IngestKey, uids["dpa"]), "st2"},
	} {
		if code, frames := dpCall(t, s, c.uid, c.token, c.cluster, "whoami"); code != http.StatusUnauthorized {
			t.Errorf("%s: %d %v", name, code, frames)
		}
	}
}

// From a DevPod only the queue's, the reservations' and the harmless.
func TestHandleDPOriginCommands(t *testing.T) {
	s, uids := dpRig(t)
	_, frames := dpCall(t, s, uids["dpa"], wire.DPToken(s.IngestKey, uids["dpa"]), "", "delete", "x", "--yes")
	if exitOf(frames) != 2 || !strings.Contains(said(frames, "e"), "not available from inside a DevPod") {
		t.Fatalf("delete: %v", frames)
	}
	// what -p can name, as Slurm's sinfo: read only, there too
	for _, cmd := range []string{"sinfo", "partitions"} {
		if _, frames := dpCall(t, s, uids["dpa"], wire.DPToken(s.IngestKey, uids["dpa"]), "", cmd); strings.Contains(said(frames, "e"), "not available from inside a DevPod") {
			t.Fatalf("%s: %v", cmd, frames)
		}
	}
}

// dp is bound to the DevPod's owner and never carries admin rights, the
// console's own sessions judging it: an admin's DevPod's dp is no admin,
// while the same admin's command line (no DevPod) is.
func TestHandleDPNeverAdmin(t *testing.T) {
	setupSuite(t)
	s, _ := newServer(t)
	s.Admins = map[string]bool{"dpadm": true}
	s.CLIKey = []byte("gateway-shared-key")
	s.IngestKey = []byte("ingest-key")
	api := httptest.NewServer(s.Routes())
	t.Cleanup(api.Close)
	s.CLI = &gatewaycli.Server{API: gatewaycli.NewAPI(api.URL, "gateway-shared-key")}
	ctx := context.Background()
	dp := &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: "dpadm-dev", Namespace: "devpods"}, Spec: devpodv1alpha1.DevPodSpec{Owner: "dpadm",
		Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Image: "x"}}}}}}
	if err := k8sClient.Create(ctx, dp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(ctx, dp) })
	waitFor(t, func() bool { _, _, ok := s.DevPodByUID(ctx, string(dp.UID)); return ok })
	code, frames := dpCall(t, s, string(dp.UID), wire.DPToken(s.IngestKey, string(dp.UID)), "", "whoami")
	if out := said(frames, "o"); code != http.StatusOK || !strings.Contains(out, "dpadm") || !strings.Contains(out, "admin:    false") {
		t.Fatalf("dp whoami from an admin's DevPod: %d %q", code, out)
	}
	var out, errw bytes.Buffer
	s.CLI.Exec(ctx, gatewaycli.Meta{User: "dpadm"}, []string{"whoami"}, nil, nil, &out, &errw)
	if !strings.Contains(out.String(), "admin:    true") {
		t.Fatalf("the admin's own command line: %q %q", out.String(), errw.String())
	}
}

// What dp sends of the shell's environment reaches the command as its
// origin's (a job takes it along).
func TestHandleDPPassesEnv(t *testing.T) {
	setupSuite(t)
	s, _ := newServer(t)
	var posted map[string]any
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_ = json.NewDecoder(r.Body).Decode(&posted)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "abc12"})
	}))
	t.Cleanup(api.Close)
	s.CLI = &gatewaycli.Server{API: gatewaycli.NewAPI(api.URL, "k")}
	s.IngestKey = []byte("ingest-key")
	ctx := context.Background()
	dp := &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: "dpe-dev", Namespace: "devpods"}, Spec: devpodv1alpha1.DevPodSpec{Owner: "dpe",
		Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Image: "x"}}}}}}
	if err := k8sClient.Create(ctx, dp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(ctx, dp) })
	waitFor(t, func() bool { _, _, ok := s.DevPodByUID(ctx, string(dp.UID)); return ok })
	body, _ := json.Marshal(map[string]any{"argv": []string{"job", "submit", "-d", "--", "true"}, "cwd": "/home/x", "env": map[string]string{"OMP_NUM_THREADS": "8"}})
	r := httptest.NewRequest(http.MethodPost, "/dp/v1/cli", strings.NewReader(string(body)))
	r.Header.Set("Authorization", "Bearer "+wire.DPToken(s.IngestKey, string(dp.UID)))
	r.Header.Set("X-DevPod-UID", string(dp.UID))
	w := httptest.NewRecorder()
	s.HandleDP(w, r)
	env, _ := posted["env"].(map[string]any)
	if w.Code != http.StatusOK || env["OMP_NUM_THREADS"] != "8" {
		t.Fatalf("%d %s posted %v", w.Code, w.Body, posted)
	}
}

// dp that says it can attach (and on a terminal) is told to attach once
// the job's ranks run, a frame of its own; one that does not say so gets
// no --pty.
func TestHandleDPAttachFrame(t *testing.T) {
	setupSuite(t)
	s, _ := newServer(t)
	n := 0
	var posted map[string]any
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_ = json.NewDecoder(r.Body).Decode(&posted)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "abc12", "phase": "Queued", "nodes": 1})
			return
		}
		n++
		phase := "Running"
		if n > 1 {
			phase = "Succeeded"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "abc12", "phase": phase, "nodes": 1, "attempts": 1})
	}))
	t.Cleanup(api.Close)
	s.CLI = &gatewaycli.Server{API: gatewaycli.NewAPI(api.URL, "k")}
	s.IngestKey = []byte("ingest-key")
	ctx := context.Background()
	dp := &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: "dpt-dev", Namespace: "devpods"}, Spec: devpodv1alpha1.DevPodSpec{Owner: "dpt",
		Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Image: "x"}}}}}}
	if err := k8sClient.Create(ctx, dp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(ctx, dp) })
	waitFor(t, func() bool { _, _, ok := s.DevPodByUID(ctx, string(dp.UID)); return ok })
	call := func(attach bool) []map[string]any {
		body, _ := json.Marshal(map[string]any{"argv": []string{"job", "submit", "--pty", "--", "bash"}, "cwd": "/home/x"})
		r := httptest.NewRequest(http.MethodPost, "/dp/v1/cli", strings.NewReader(string(body)))
		r.Header.Set("Authorization", "Bearer "+wire.DPToken(s.IngestKey, string(dp.UID)))
		r.Header.Set("X-DevPod-UID", string(dp.UID))
		if attach {
			r.Header.Set("X-DP-Attach", "1")
			r.Header.Set("X-DP-TTY", "1")
			r.Header.Set("X-DP-Term", "xterm-256color")
		}
		w := httptest.NewRecorder()
		s.HandleDP(w, r)
		var frames []map[string]any
		sc := bufio.NewScanner(strings.NewReader(w.Body.String()))
		for sc.Scan() {
			var f map[string]any
			if json.Unmarshal(sc.Bytes(), &f) == nil {
				frames = append(frames, f)
			}
		}
		return frames
	}
	frames := call(true)
	var told map[string]any
	for _, f := range frames {
		if a, ok := f["a"].(map[string]any); ok {
			told = a
		}
	}
	if told == nil || told["job"] != "abc12" || told["tty"] != true || frames[len(frames)-1]["x"] != float64(0) {
		t.Fatalf("frames %v", frames)
	}
	if env, _ := posted["env"].(map[string]any); env["TERM"] != "xterm-256color" {
		t.Fatalf("the terminal's kind did not go along: %v", posted["env"])
	}
	if frames := call(false); frames[len(frames)-1]["x"] != float64(gatewaycli.ExitUsage) {
		t.Fatalf("--pty with no attach: %v", frames)
	}
}

// A job's rank's dp is held to its job: it does not see the queue or
// submit, as a DevPod that is no rank does; its own job's it asks.
func TestHandleDPFromARank(t *testing.T) {
	s, uids := dpRig(t)
	ctx := context.Background()
	rank := &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: "dpa-k3f9a-0", Namespace: "devpods"},
		Spec: devpodv1alpha1.DevPodSpec{Owner: "dpa", Job: &devpodv1alpha1.DevPodJob{Name: "k3f9a", Rank: 0},
			Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Image: "x"}}}}}}
	if err := k8sClient.Create(ctx, rank); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(ctx, rank) })
	uid := string(rank.UID)
	waitFor(t, func() bool { _, _, ok := s.DevPodByUID(ctx, uid); return ok })
	tok := wire.DPToken(s.IngestKey, uid)
	const refusal = "dp in a job's rank does only its own job's business"
	for _, argv := range [][]string{{"job", "list"}, {"job", "submit", "--", "x"}, {"squeue"}, {"srun", "x"}, {"reservations"}, {"job", "show", "other"}, {"list"}} {
		_, frames := dpCall(t, s, uid, tok, "", argv...)
		if exitOf(frames) == 0 || !strings.Contains(said(frames, "e"), refusal) || said(frames, "o") != "" {
			t.Errorf("%v from a rank: %v — want refused", argv, frames)
		}
	}
	for _, argv := range [][]string{{"whoami"}, {"job", "show", "k3f9a"}, {"job", "peers"}} {
		if _, frames := dpCall(t, s, uid, tok, "", argv...); strings.Contains(said(frames, "e"), refusal) {
			t.Errorf("%v is the job's own business, refused: %v", argv, frames)
		}
	}
	// nor does it attach to a job that is not its own
	r := httptest.NewRequest(http.MethodGet, "/dp/v1/attach?job=other&rank=0", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	r.Header.Set("X-DevPod-UID", uid)
	w := httptest.NewRecorder()
	s.HandleDPAttach(w, r)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "its own job") {
		t.Errorf("a rank attaching to another job: %d %q", w.Code, w.Body.String())
	}
	// a DevPod that is no rank: the queue's commands, as before
	if _, frames := dpCall(t, s, uids["dpa"], wire.DPToken(s.IngestKey, uids["dpa"]), "", "job", "list"); strings.Contains(said(frames, "e"), refusal) {
		t.Fatalf("a plain DevPod is held as a rank: %v", frames)
	}
}

// In the console's own cluster (it has no agent) the console's listener
// for its DevPods says where a rank's peer is; a call that came over
// another cluster's link is not answered here — that cluster's agent is
// the one to ask.
func TestHandleDPPeer(t *testing.T) {
	s, _ := dpRig(t)
	ctx := context.Background()
	mk := func(name string, rank int32) *devpodv1alpha1.DevPod {
		dp := &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "devpods", Labels: map[string]string{"devpod.io/job": "p3er1"}},
			Spec: devpodv1alpha1.DevPodSpec{Owner: "dpa", Job: &devpodv1alpha1.DevPodJob{Name: "p3er1", Rank: rank},
				Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Image: "x"}}}}}}
		if err := k8sClient.Create(ctx, dp); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = k8sClient.Delete(ctx, dp) })
		dp.Status.Phase, dp.Status.Endpoint = devpodv1alpha1.DevPodRunning, "10.9.0."+strconv.Itoa(int(rank)+1)+":2222"
		if err := k8sClient.Status().Update(ctx, dp); err != nil {
			t.Fatal(err)
		}
		return dp
	}
	ci, build := mk("dpa-p3er1-ci-0", 0), mk("dpa-p3er1-build-0", 1)
	var askAs func(link, token string) (int, string)
	ask := func(link string) (int, string) { return askAs(link, wire.DPToken(s.IngestKey, string(ci.UID))) }
	askAs = func(link, token string) (int, string) {
		r := httptest.NewRequest(http.MethodGet, "/dp/v1/peer?rank=1", nil)
		r.Header.Set("X-DevPod-UID", string(ci.UID))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		if link != "" {
			r = r.WithContext(clusters.WithLinkCluster(r.Context(), link))
		}
		w := httptest.NewRecorder()
		s.HandleDPPeer(w, r)
		return w.Code, w.Body.String()
	}
	waitFor(t, func() bool {
		code, body := ask("")
		return code == http.StatusOK && strings.Contains(body, "10.9.0.2:2222")
	})
	if code, body := ask(""); !strings.Contains(body, build.Name) {
		t.Fatalf("the peer: %d %s", code, body)
	}
	if code, _ := ask("st2"); code != http.StatusNotFound {
		t.Fatalf("over another cluster's link: %d, want 404", code)
	}
	// a rank says who it is with its dp credential: a UID alone is no one's
	if code, _ := askAs("", ""); code != http.StatusUnauthorized {
		t.Fatalf("a UID without its credential: %d, want 401", code)
	}
	if code, _ := askAs("", "forged"); code != http.StatusUnauthorized {
		t.Fatalf("a UID with a forged credential: %d, want 401", code)
	}
}
