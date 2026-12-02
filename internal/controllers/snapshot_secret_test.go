// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package controllers_test

import (
	"context"
	"errors"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// pushWith: the rig's snapshot s1 (of alice's DevPod) pushing with the
// Secret sec, which is there; what came of it — its phase and whether a
// Job was made.
func pushWith(t *testing.T, sec *corev1.Secret, also ...client.Object) (devpodv1alpha1.DevPodSnapshotPhase, bool) {
	t.Helper()
	r, c, req := snapshotRig(t, "containerd://abc")
	ctx := context.Background()
	for _, o := range also {
		if err := c.Create(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	sec.Namespace = "devpods"
	if err := c.Create(ctx, sec); err != nil {
		t.Fatal(err)
	}
	var snap devpodv1alpha1.DevPodSnapshot
	if err := c.Get(ctx, req.NamespacedName, &snap); err != nil {
		t.Fatal(err)
	}
	snap.Spec.PushSecretRef = &devpodv1alpha1.LocalObjectRef{Name: sec.Name}
	if err := c.Update(ctx, &snap); err != nil {
		t.Fatal(err)
	}
	_, _ = r.Reconcile(ctx, req)
	_ = c.Get(ctx, req.NamespacedName, &snap)
	err := c.Get(ctx, types.NamespacedName{Name: "snapshot-s1", Namespace: "devpods"}, &batchv1.Job{})
	return snap.Status.Phase, err == nil
}

// A snapshot pushes with its DevPod's owner's credentials, the ones typed
// for it, or the platform's — never with another user's saved ones, nor
// with what was typed for another snapshot (whoever wrote the snapshot).
func TestSnapshot_PushSecretStaysItsOwners(t *testing.T) {
	regCreds := func(owner string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: devpodv1alpha1.RegistryCredentialsSecretName(owner),
			Labels: map[string]string{devpodv1alpha1.RegistryCredentialsLabel: "true", devpodv1alpha1.OwnerLabel: owner}}}
	}
	if phase, job := pushWith(t, regCreds("bob")); phase != devpodv1alpha1.SnapshotFailed || job {
		t.Fatalf("with bob's saved credentials: %s, job %v — want Failed, none", phase, job)
	}
	if phase, job := pushWith(t, regCreds("alice")); phase == devpodv1alpha1.SnapshotFailed || !job {
		t.Fatalf("with alice's own: %s, job %v", phase, job)
	}
	typed := func() *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "s0-auth", OwnerReferences: []metav1.OwnerReference{{
			APIVersion: devpodv1alpha1.GroupVersion.String(), Kind: "DevPodSnapshot", Name: "s0", UID: "uid-of-s0", Controller: ptr.To(true)}}}}
	}
	if phase, job := pushWith(t, typed()); phase != devpodv1alpha1.SnapshotFailed || job {
		t.Fatalf("with what was typed for another snapshot: %s, job %v — want Failed, none", phase, job)
	}
	// a save tried again (the console's retry) pushes with what was typed for the one that failed: the same DevPod's
	earlier := func(dp string) *devpodv1alpha1.DevPodSnapshot {
		return &devpodv1alpha1.DevPodSnapshot{ObjectMeta: metav1.ObjectMeta{Name: "s0", Namespace: "devpods", UID: "uid-of-s0"},
			Spec: devpodv1alpha1.DevPodSnapshotSpec{DevPodName: dp, Image: "reg.test/alice/img:v1"}}
	}
	if phase, job := pushWith(t, typed(), earlier("alice-dev")); phase == devpodv1alpha1.SnapshotFailed || !job {
		t.Fatalf("tried again, with what was typed for the same DevPod's save: %s, job %v", phase, job)
	}
	if phase, job := pushWith(t, typed(), earlier("bob-dev")); phase != devpodv1alpha1.SnapshotFailed || job {
		t.Fatalf("with what was typed for another DevPod's save: %s, job %v — want Failed, none", phase, job)
	}
	if phase, job := pushWith(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "devpod-snapshot-push"}}); phase == devpodv1alpha1.SnapshotFailed || !job {
		t.Fatalf("with the platform's: %s, job %v", phase, job)
	}
}

// Credentials typed for a snapshot go into a Secret of its own: one of
// that name that is there already, not its, is neither taken nor changed.
func TestSnapshot_TypedCredentialsNotIntoAnothersSecret(t *testing.T) {
	r, c, req := snapshotRig(t, "containerd://abc")
	ctx := context.Background()
	theirs := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "s1-auth", Namespace: "devpods"}, Data: map[string][]byte{"x": []byte("theirs")}}
	if err := c.Create(ctx, theirs); err != nil {
		t.Fatal(err)
	}
	var snap devpodv1alpha1.DevPodSnapshot
	_ = c.Get(ctx, req.NamespacedName, &snap)
	snap.Spec.PushSecretRef = nil
	snap.Spec.PushAuth = &devpodv1alpha1.PushAuthInline{Username: "u", Password: "p"}
	if err := c.Update(ctx, &snap); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		_, _ = r.Reconcile(ctx, req)
	}
	_ = c.Get(ctx, req.NamespacedName, &snap)
	if snap.Spec.PushSecretRef != nil && snap.Spec.PushSecretRef.Name == "s1-auth" && snap.Status.Phase != devpodv1alpha1.SnapshotFailed {
		t.Fatalf("took the Secret that was there: %+v %s", snap.Spec.PushSecretRef, snap.Status.Phase)
	}
	if snap.Status.Phase != devpodv1alpha1.SnapshotFailed {
		t.Fatalf("phase %s — want Failed", snap.Status.Phase)
	}
	var now corev1.Secret
	if err := c.Get(ctx, client.ObjectKeyFromObject(theirs), &now); err != nil || string(now.Data["x"]) != "theirs" || len(now.OwnerReferences) != 0 {
		t.Fatalf("the Secret that was there changed: %v %v", err, now)
	}
	if err := c.Get(ctx, types.NamespacedName{Name: "snapshot-s1", Namespace: "devpods"}, &batchv1.Job{}); !apierrors.IsNotFound(err) {
		t.Fatalf("a Job was made: %v", err)
	}
}

// The Job made but the snapshot's status not written (a conflict): the
// next round takes up the Job it made — not a Job made again and again, or
// a second push once the first is gone.
func TestSnapshot_JobMadeStatusLost(t *testing.T) {
	r, c, req := snapshotRig(t, "containerd://abc")
	ctx := context.Background()
	fail := true
	r.Client = interceptor.NewClient(c.(client.WithWatch), interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, cl client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			if fail {
				fail = false
				return apierrors.NewConflict(schema.GroupResource{Resource: "devpodsnapshots"}, obj.GetName(), errors.New("changed meanwhile"))
			}
			return cl.SubResource(sub).Update(ctx, obj, opts...)
		},
		SubResourcePatch: func(ctx context.Context, cl client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if fail {
				fail = false
				return apierrors.NewConflict(schema.GroupResource{Resource: "devpodsnapshots"}, obj.GetName(), errors.New("changed meanwhile"))
			}
			return cl.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
	if _, err := r.Reconcile(ctx, req); err == nil {
		t.Fatal("the lost status write: no error")
	}
	res, err := r.Reconcile(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	var snap devpodv1alpha1.DevPodSnapshot
	_ = c.Get(ctx, req.NamespacedName, &snap)
	if snap.Status.JobRef == nil || snap.Status.JobRef.Name != "snapshot-s1" || !res.IsZero() {
		t.Fatalf("after the lost write: job %+v, result %+v — want the Job taken up", snap.Status.JobRef, res)
	}
}
