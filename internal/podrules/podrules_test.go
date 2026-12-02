// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package podrules

import (
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func term(sel map[string]string, keys ...string) corev1.PodAffinityTerm {
	return corev1.PodAffinityTerm{LabelSelector: &metav1.LabelSelector{MatchLabels: sel}, TopologyKey: "kubernetes.io/hostname", MatchLabelKeys: keys}
}

func withAffinity(ts ...corev1.PodAffinityTerm) *corev1.PodSpec {
	return &corev1.PodSpec{Affinity: &corev1.Affinity{PodAffinity: &corev1.PodAffinity{RequiredDuringSchedulingIgnoredDuringExecution: ts}}}
}

func reqs(t corev1.PodAffinityTerm) []metav1.LabelSelectorRequirement {
	return t.LabelSelector.MatchExpressions
}

func TestNarrowAddsOwner(t *testing.T) {
	spec := withAffinity(term(map[string]string{"role": "prefill"}))
	Narrow(spec, nil, "alice", false)
	want := []metav1.LabelSelectorRequirement{{Key: OwnerLabel, Operator: metav1.LabelSelectorOpIn, Values: []string{"alice"}}}
	got := spec.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution[0]
	if !reflect.DeepEqual(reqs(got), want) || got.LabelSelector.MatchLabels["role"] != "prefill" {
		t.Fatalf("narrowed: %+v", got.LabelSelector)
	}
	same := withAffinity(term(map[string]string{"role": "prefill"}))
	Narrow(same, nil, "alice", true)
	if len(reqs(same.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution[0])) != 0 {
		t.Fatalf("as written, still narrowed: %+v", same.Affinity.PodAffinity)
	}
	// the anti-affinity and the preferred terms too
	anti := &corev1.PodSpec{Affinity: &corev1.Affinity{PodAntiAffinity: &corev1.PodAntiAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution:  []corev1.PodAffinityTerm{term(map[string]string{"role": "store"})},
		PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{{Weight: 1, PodAffinityTerm: term(nil)}}}}}
	Narrow(anti, nil, "bob", false)
	if len(reqs(anti.Affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution[0])) != 1 ||
		len(reqs(anti.Affinity.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution[0].PodAffinityTerm)) != 1 {
		t.Fatalf("anti-affinity not narrowed: %+v", anti.Affinity.PodAntiAffinity)
	}
}

func TestNarrowResolvesMatchLabelKeys(t *testing.T) {
	labels := map[string]string{"devpod.io/job": "abc12", "devpod.io/rank": "3"}
	spec := withAffinity(term(map[string]string{"role": "prefill"}, "devpod.io/job", "absent"))
	spec.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution[0].MismatchLabelKeys = []string{"devpod.io/rank"}
	Narrow(spec, labels, "alice", true)
	got := spec.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution[0]
	want := []metav1.LabelSelectorRequirement{
		{Key: "devpod.io/job", Operator: metav1.LabelSelectorOpIn, Values: []string{"abc12"}},
		{Key: "devpod.io/rank", Operator: metav1.LabelSelectorOpNotIn, Values: []string{"3"}},
	}
	if !reflect.DeepEqual(reqs(got), want) || len(got.MatchLabelKeys)+len(got.MismatchLabelKeys) != 0 {
		t.Fatalf("resolved: %+v keys %v %v", reqs(got), got.MatchLabelKeys, got.MismatchLabelKeys)
	}
}

func TestNarrowSpread(t *testing.T) {
	spec := &corev1.PodSpec{TopologySpreadConstraints: []corev1.TopologySpreadConstraint{{MaxSkew: 1, TopologyKey: "zone",
		LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "x"}}, MatchLabelKeys: []string{"devpod.io/job"}}}}
	Narrow(spec, map[string]string{"devpod.io/job": "j1"}, "alice", false)
	c := spec.TopologySpreadConstraints[0]
	want := []metav1.LabelSelectorRequirement{
		{Key: "devpod.io/job", Operator: metav1.LabelSelectorOpIn, Values: []string{"j1"}},
		{Key: OwnerLabel, Operator: metav1.LabelSelectorOpIn, Values: []string{"alice"}},
	}
	if !reflect.DeepEqual(c.LabelSelector.MatchExpressions, want) || len(c.MatchLabelKeys) != 0 {
		t.Fatalf("spread: %+v keys %v", c.LabelSelector.MatchExpressions, c.MatchLabelKeys)
	}
	// a constraint with no selector selects nothing: left so
	none := &corev1.PodSpec{TopologySpreadConstraints: []corev1.TopologySpreadConstraint{{MaxSkew: 1, TopologyKey: "zone"}}}
	Narrow(none, nil, "alice", false)
	if none.TopologySpreadConstraints[0].LabelSelector != nil {
		t.Fatal("a constraint without a selector got one")
	}
}

func TestOtherNamespaces(t *testing.T) {
	t1 := term(nil)
	t1.Namespaces = []string{"kube-system"}
	if OtherNamespaces(withAffinity(t1), "devpods") == "" {
		t.Error("a term naming kube-system: none found")
	}
	t2 := term(nil)
	t2.Namespaces = []string{"devpods"}
	if p := OtherNamespaces(withAffinity(t2), "devpods"); p != "" {
		t.Errorf("a term naming its own namespace: %q", p)
	}
	t3 := term(nil)
	t3.NamespaceSelector = &metav1.LabelSelector{}
	if OtherNamespaces(withAffinity(t3), "devpods") == "" {
		t.Error("a namespaceSelector: none found")
	}
	if HasInterPodRules(&corev1.PodSpec{}) || !HasInterPodRules(withAffinity(term(nil))) {
		t.Error("HasInterPodRules")
	}
}
