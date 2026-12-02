// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/mrhaoxx/devpod/internal/schedsim"
)

func antiTo(sel map[string]string, namespaces ...string) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "judged", Namespace: "devpods"}, Spec: corev1.PodSpec{
		Containers: []corev1.Container{{Name: "m", Image: "x"}},
		Affinity: &corev1.Affinity{PodAntiAffinity: &corev1.PodAntiAffinity{RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{
			LabelSelector: &metav1.LabelSelector{MatchLabels: sel}, TopologyKey: "kubernetes.io/hostname", Namespaces: namespaces}}}}}}
}

func verdicts(s *schedsim.Sim, p *corev1.Pod, nodes ...string) map[string]bool {
	out := map[string]bool{}
	for _, v := range s.Judge(p, nodes) {
		out[v.Node] = v.Fits
	}
	return out
}

// The snapshot has every Pod of the cluster, whatever its namespace, and
// a DevPod pinned to a machine before its Pod is made.
func TestSnapshotHasEveryPod(t *testing.T) {
	p := newPlaceRig(t, "sv")
	t.Cleanup(func() { cleanupDevPods(t) })
	ctx := context.Background()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "sv-other"}}
	_ = k8sClient.Create(ctx, ns)
	other := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "sv-x", Namespace: "sv-other", Labels: map[string]string{"app": "sv-x"}},
		Spec: corev1.PodSpec{NodeName: p.n1, Containers: []corev1.Container{{Name: "m", Image: "x"}}}}
	if err := k8sClient.Create(ctx, other); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(ctx, other) })
	rec := doJSON(t, p.s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, p.as("sv-alice"),
		fmt.Sprintf(`{"name":"pin","image":"ubuntu:24.04","cpu":"1","memory":"1Gi","node":%q}`, p.n2))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create pinned: %d %s", rec.Code, rec.Body)
	}
	waitDevPod(t, "sv-alice-pin")
	var got1, got2 map[string]bool
	waitFor(t, func() bool {
		s, ok := p.s.SimOfForTest(ctx, "")
		if !ok {
			return false
		}
		got1 = verdicts(s, antiTo(map[string]string{"app": "sv-x"}, "sv-other"), p.n1, p.n2)
		got2 = verdicts(s, antiTo(map[string]string{"devpod.io/devpod": "sv-alice-pin"}), p.n1, p.n2)
		return !got1[p.n1] && got1[p.n2] && got2[p.n1] && !got2[p.n2]
	})
	if got1[p.n1] || !got2[p.n1] {
		t.Fatalf("away from the other namespace's Pod %v, away from the pinned DevPod %v", got1, got2)
	}
}

// A console whose rights do not reach the optional kinds still judges;
// what needs them is said blind.
func TestBlindKindsWait(t *testing.T) {
	p := newPlaceRig(t, "sb")
	ctx := context.Background()
	role := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "sb-limited"}, Rules: []rbacv1.PolicyRule{
		{APIGroups: []string{""}, Resources: []string{"pods", "nodes"}, Verbs: []string{"get", "list", "watch"}}}}
	bind := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "sb-limited"},
		RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "sb-limited"},
		Subjects: []rbacv1.Subject{{Kind: "User", Name: "sb-limited", APIGroup: "rbac.authorization.k8s.io"}}}
	if err := k8sClient.Create(ctx, role); err != nil {
		t.Fatal(err)
	}
	if err := k8sClient.Create(ctx, bind); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(ctx, bind); _ = k8sClient.Delete(ctx, role) })
	limited := rest.CopyConfig(k8sManager.GetConfig())
	limited.Impersonate = rest.ImpersonationConfig{UserName: "sb-limited"}
	p.s.LocalConfig = limited
	claim := antiTo(nil)
	claim.Spec.Affinity = nil
	claim.Spec.Volumes = []corev1.Volume{{Name: "d", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "d"}}}}
	var s *schedsim.Sim
	waitFor(t, func() bool {
		var ok bool
		s, ok = p.s.SimOfForTest(ctx, "")
		return ok
	})
	if got := s.Blind(claim); !reflect.DeepEqual(got, []schedsim.Kind{schedsim.KindPVCs, schedsim.KindPVs, schedsim.KindStorageClasses, schedsim.KindCSINodes, schedsim.KindCSIDrivers}) {
		t.Errorf("Blind of a Pod with a claim: %v", got)
	}
	if got := s.Blind(antiTo(map[string]string{"a": "b"})); len(got) != 0 {
		t.Errorf("Blind of a plain Pod: %v", got)
	}
}

// A console whose role does not yet read Pods and Nodes of every namespace
// (upgraded before its ClusterRole) places as before, at once: no
// simulation there, said in its log, asked again later.
func TestSchedUnreadablePlacesAsBefore(t *testing.T) {
	p := newPlaceRig(t, "su")
	t.Cleanup(func() { cleanupDevPods(t) })
	nobody := rest.CopyConfig(k8sManager.GetConfig())
	nobody.Impersonate = rest.ImpersonationConfig{UserName: "su-nobody"}
	p.s.LocalConfig = nobody
	for _, name := range []string{"a", "b"} {
		start := time.Now()
		if code, why := yamlCreate(t, p, "su-alice", name, "", ""); code != http.StatusCreated {
			t.Fatalf("%s: %d %s", name, code, why)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Fatalf("%s took %s", name, d)
		}
	}
}
