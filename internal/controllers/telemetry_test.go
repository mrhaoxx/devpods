// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package controllers_test

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/controllers"
	"github.com/mrhaoxx/devpod/internal/jobkey"
	"github.com/mrhaoxx/devpod/internal/render"
	"github.com/mrhaoxx/devpod/internal/telemetry/config"
	"github.com/mrhaoxx/devpod/internal/telemetry/wire"
)

func telemetryDevPod(t *testing.T, env *testEnv, owner, name string) *devpodv1alpha1.DevPod {
	t.Helper()
	_ = env.Client.Create(env.Ctx, &devpodv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: owner}, Spec: devpodv1alpha1.UserSpec{Pubkeys: []string{"ssh-ed25519 AAAA " + owner}}})
	dp := &devpodv1alpha1.DevPod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "devpods"},
		Spec: devpodv1alpha1.DevPodSpec{Owner: owner, Running: true,
			Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Image: "x"}}}}},
	}
	if err := env.Client.Create(env.Ctx, dp); err != nil {
		t.Fatalf("create devpod: %v", err)
	}
	return dp
}

// waitSecret polls until cond holds for the DevPod's host-key Secret.
func waitSecret(t *testing.T, env *testEnv, name string, cond func(*corev1.Secret) bool) *corev1.Secret {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var sec corev1.Secret
		if err := env.Client.Get(env.Ctx, types.NamespacedName{Name: name + "-hostkey", Namespace: "devpods"}, &sec); err == nil && cond(&sec) {
			return &sec
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("secret %s-hostkey never satisfied the condition", name)
	return nil
}

func TestDevPodReconciler_TelemetryKeysReconciled(t *testing.T) {
	settings := &render.TelemetrySettings{IngestURL: "http://ingest/ingest/v1/batch", Key: []byte("test-key"), Defaults: config.DefaultConfig()}
	setupSuiteWith(t, func(r *controllers.DevPodReconciler) { r.Telemetry = settings })
	env := newTestEnv(t)
	dp := telemetryDevPod(t, env, "tel", "tel-dev")
	sec := waitSecret(t, env, "tel-dev", func(s *corev1.Secret) bool { return len(s.Data["ingest-token"]) > 0 })
	var live devpodv1alpha1.DevPod
	_ = env.Client.Get(env.Ctx, types.NamespacedName{Name: dp.Name, Namespace: "devpods"}, &live)
	if string(sec.Data["ingest-token"]) != wire.Token(settings.Key, string(live.UID)) || len(sec.Data["ssh_host_ed25519_key"]) == 0 {
		t.Fatal("token must be HMAC(key, uid) and the SSH key must stay")
	}
	var pod corev1.Pod
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) && env.Client.Get(env.Ctx, types.NamespacedName{Name: "tel-dev", Namespace: "devpods"}, &pod) != nil {
		time.Sleep(250 * time.Millisecond)
	}
	if pod.UID == "" {
		t.Fatal("pod never created")
	}
	// A stale telemetry.json (e.g. from an older controller) is corrected
	// on the next reconcile, without recreating the Pod.
	// (read again on a conflict: the controller writes this Secret too)
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur corev1.Secret
		if err := env.Client.Get(env.Ctx, client.ObjectKeyFromObject(sec), &cur); err != nil {
			return err
		}
		cur.Data["telemetry.json"] = []byte(`{"topN":1}`)
		return env.Client.Update(env.Ctx, &cur)
	}); err != nil {
		t.Fatal(err)
	}
	live.Annotations = map[string]string{"test/poke": "1"}
	_ = env.Client.Update(env.Ctx, &live)
	waitSecret(t, env, "tel-dev", func(s *corev1.Secret) bool {
		var c config.Config
		return json.Unmarshal(s.Data["telemetry.json"], &c) == nil && c.TopN == 20 && c.DevPodUID == string(live.UID)
	})
	var after corev1.Pod
	if err := env.Client.Get(env.Ctx, types.NamespacedName{Name: "tel-dev", Namespace: "devpods"}, &after); err != nil || after.UID != pod.UID {
		t.Fatalf("telemetry config must not recreate the Pod: %v %s→%s", err, pod.UID, after.UID)
	}
}

func TestDevPodReconciler_TelemetryOffLeavesSecret(t *testing.T) {
	setupSuite(t)
	env := newTestEnv(t)
	telemetryDevPod(t, env, "notel", "notel-dev")
	sec := waitSecret(t, env, "notel-dev", func(s *corev1.Secret) bool { return len(s.Data["ssh_host_ed25519_key"]) > 0 })
	if _, ok := sec.Data["ingest-token"]; ok {
		t.Fatal("telemetry off: no ingest-token key")
	}
	if _, ok := sec.Data["telemetry.json"]; ok {
		t.Fatal("telemetry off: no telemetry.json key")
	}
}

// A job's rank trusts its job's key beside the gateways', holds the
// private half, and has the host key its job's key gives; a DevPod that
// is no rank has none of it. The job's key comes from a seed of this
// cluster's own (a Secret the controller makes once), not from a key
// other clusters hold — and it is there without telemetry. A Secret
// written before (without them) is brought up to date, its host key left
// alone.
func TestDevPodReconciler_RankTrustsItsJob(t *testing.T) {
	setupSuiteWith(t, func(r *controllers.DevPodReconciler) { r.Telemetry = nil })
	env := newTestEnv(t)
	plain := telemetryDevPod(t, env, "jk", "jk-dev")
	rank := &devpodv1alpha1.DevPod{
		ObjectMeta: metav1.ObjectMeta{Name: "jk-k3f9a-0", Namespace: "devpods"},
		Spec: devpodv1alpha1.DevPodSpec{Owner: "jk", Running: true, Job: &devpodv1alpha1.DevPodJob{Name: "k3f9a", Rank: 0},
			Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Image: "x"}}}}},
	}
	if err := env.Client.Create(env.Ctx, rank); err != nil {
		t.Fatal(err)
	}
	sec := waitSecret(t, env, rank.Name, func(s *corev1.Secret) bool { return len(s.Data[jobkey.SecretKey]) > 0 })
	var seed corev1.Secret
	if err := env.Client.Get(env.Ctx, types.NamespacedName{Name: jobkey.SeedSecret, Namespace: "devpods"}, &seed); err != nil || len(seed.Data["seed"]) != 32 {
		t.Fatalf("the cluster's seed for job keys: %v, %d bytes", err, len(seed.Data["seed"]))
	}
	wantPriv, wantLine, _ := jobkey.Key(seed.Data["seed"], "k3f9a", "jk", "")
	if !bytes.Equal(sec.Data[jobkey.SecretKey], wantPriv) {
		t.Fatal("the rank's job-key is not its job's, from this cluster's seed")
	}
	if !bytes.HasSuffix(sec.Data["authorized_keys"], wantLine) {
		t.Fatalf("authorized_keys %q does not end with the job's line", sec.Data["authorized_keys"])
	}
	hostPriv, hostPub, _ := jobkey.RankHostKey(wantPriv, rank.Name)
	if !bytes.Equal(sec.Data["ssh_host_ed25519_key"], hostPriv) || !bytes.Equal(sec.Data["ssh_host_ed25519_key.pub"], hostPub) {
		t.Fatal("the rank's host key is not the one its job's key gives")
	}

	other := waitSecret(t, env, plain.Name, func(s *corev1.Secret) bool { return len(s.Data["ssh_host_ed25519_key"]) > 0 })
	if len(other.Data[jobkey.SecretKey]) > 0 || bytes.Contains(other.Data["authorized_keys"], []byte("devpod-job:")) {
		t.Fatal("a DevPod that is no rank has a job's key")
	}

	// a Secret of before: brought up to date
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur corev1.Secret
		if err := env.Client.Get(env.Ctx, client.ObjectKeyFromObject(sec), &cur); err != nil {
			return err
		}
		delete(cur.Data, jobkey.SecretKey)
		cur.Data["authorized_keys"] = []byte("")
		return env.Client.Update(env.Ctx, &cur)
	}); err != nil {
		t.Fatal(err)
	}
	var live devpodv1alpha1.DevPod
	_ = env.Client.Get(env.Ctx, client.ObjectKeyFromObject(rank), &live)
	live.Annotations = map[string]string{"test/poke": "1"}
	_ = env.Client.Update(env.Ctx, &live)
	fixed := waitSecret(t, env, rank.Name, func(s *corev1.Secret) bool {
		return bytes.Equal(s.Data[jobkey.SecretKey], wantPriv) && bytes.HasSuffix(s.Data["authorized_keys"], wantLine)
	})
	if !bytes.Equal(fixed.Data["ssh_host_ed25519_key"], hostPriv) {
		t.Fatal("bringing the Secret up to date changed the host key")
	}
}

// A rank whose DevPod says its job's UID (the console writes it) holds the
// key of that job — its owner and UID — not of its id alone.
func TestDevPodReconciler_RankKeyOfItsJob(t *testing.T) {
	setupSuiteWith(t, func(r *controllers.DevPodReconciler) { r.Telemetry = nil })
	env := newTestEnv(t)
	rank := &devpodv1alpha1.DevPod{
		ObjectMeta: metav1.ObjectMeta{Name: "jv-q2w3e-0", Namespace: "devpods", Annotations: map[string]string{devpodv1alpha1.JobUIDAnnotation: "uid-77"}},
		Spec: devpodv1alpha1.DevPodSpec{Owner: "jv", Running: true, Job: &devpodv1alpha1.DevPodJob{Name: "q2w3e", Rank: 0},
			Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Image: "x"}}}}},
	}
	if err := env.Client.Create(env.Ctx, rank); err != nil {
		t.Fatal(err)
	}
	sec := waitSecret(t, env, rank.Name, func(s *corev1.Secret) bool { return len(s.Data[jobkey.SecretKey]) > 0 })
	var seed corev1.Secret
	if err := env.Client.Get(env.Ctx, types.NamespacedName{Name: jobkey.SeedSecret, Namespace: "devpods"}, &seed); err != nil {
		t.Fatal(err)
	}
	want, _, _ := jobkey.Key(seed.Data["seed"], "q2w3e", "jv", "uid-77")
	idOnly, _, _ := jobkey.Key(seed.Data["seed"], "q2w3e", "jv", "")
	if !bytes.Equal(sec.Data[jobkey.SecretKey], want) || bytes.Equal(want, idOnly) {
		t.Fatal("the rank's job-key is not its job's (owner and UID)")
	}
}
