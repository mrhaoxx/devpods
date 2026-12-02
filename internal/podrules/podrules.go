// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

// Package podrules is what a DevPod's rules about other Pods become when
// its Pod is made: matchLabelKeys and mismatchLabelKeys resolved into the
// selectors from the Pod's own labels (as the API server of Kubernetes
// ≥ 1.31 does, so they work on older clusters too), and — unless they are
// an admin's — each term narrowed to the owner's own Pods: all DevPods
// share one namespace, and a rule naming anyone's Pods would let one user
// keep everyone else off machines. The controller applies it when it
// renders the Pod; the console when it judges where the Pod may go.
package podrules

import (
	"slices"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// OwnerLabel is the label every DevPod's Pod carries with its owner.
const OwnerLabel = "devpod.io/owner"

// AsWrittenAnnotation, set by the console on an admin's DevPods and ranks:
// their rules are not narrowed.
const AsWrittenAnnotation = "devpod.io/rules-as-written"

// Narrow resolves the match and mismatch label keys of spec's pod
// affinity, pod anti-affinity (required and preferred) and topology spread
// terms from labels, and — unless asWritten — adds owner's label to each
// such term's selector. In place.
func Narrow(spec *corev1.PodSpec, labels map[string]string, owner string, asWritten bool) {
	narrow := func(sel **metav1.LabelSelector, match, mismatch *[]string) {
		if *sel == nil {
			return // selects nothing: stays so
		}
		s := (*sel).DeepCopy()
		for _, k := range *match {
			if v, ok := labels[k]; ok {
				s.MatchExpressions = append(s.MatchExpressions, metav1.LabelSelectorRequirement{Key: k, Operator: metav1.LabelSelectorOpIn, Values: []string{v}})
			}
		}
		for _, k := range *mismatch {
			if v, ok := labels[k]; ok {
				s.MatchExpressions = append(s.MatchExpressions, metav1.LabelSelectorRequirement{Key: k, Operator: metav1.LabelSelectorOpNotIn, Values: []string{v}})
			}
		}
		*match, *mismatch = nil, nil
		if !asWritten {
			s.MatchExpressions = append(s.MatchExpressions, metav1.LabelSelectorRequirement{Key: OwnerLabel, Operator: metav1.LabelSelectorOpIn, Values: []string{owner}})
		}
		*sel = s
	}
	eachTerm(spec, func(t *corev1.PodAffinityTerm) { narrow(&t.LabelSelector, &t.MatchLabelKeys, &t.MismatchLabelKeys) })
	for i := range spec.TopologySpreadConstraints {
		c := &spec.TopologySpreadConstraints[i]
		var none []string
		narrow(&c.LabelSelector, &c.MatchLabelKeys, &none)
	}
}

// eachTerm calls fn with each pod affinity and anti-affinity term of spec.
func eachTerm(spec *corev1.PodSpec, fn func(*corev1.PodAffinityTerm)) {
	a := spec.Affinity
	if a == nil {
		return
	}
	terms := func(req []corev1.PodAffinityTerm, pref []corev1.WeightedPodAffinityTerm) {
		for i := range req {
			fn(&req[i])
		}
		for i := range pref {
			fn(&pref[i].PodAffinityTerm)
		}
	}
	if a.PodAffinity != nil {
		terms(a.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution, a.PodAffinity.PreferredDuringSchedulingIgnoredDuringExecution)
	}
	if a.PodAntiAffinity != nil {
		terms(a.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution, a.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution)
	}
}

// OtherNamespaces: where the first term of spec that names a namespace
// other than ns is ("" none) — its namespaces naming another, or a
// namespaceSelector (which selects by labels, any namespace).
func OtherNamespaces(spec *corev1.PodSpec, ns string) string {
	path := ""
	eachTerm(spec, func(t *corev1.PodAffinityTerm) {
		switch {
		case path != "":
		case t.NamespaceSelector != nil:
			path = "a pod affinity term's namespaceSelector"
		case slices.ContainsFunc(t.Namespaces, func(n string) bool { return n != ns }):
			path = "a pod affinity term's namespaces"
		}
	})
	return path
}

// HasInterPodRules: spec has a pod affinity, pod anti-affinity or
// topology spread term.
func HasInterPodRules(spec *corev1.PodSpec) bool {
	n := len(spec.TopologySpreadConstraints)
	eachTerm(spec, func(*corev1.PodAffinityTerm) { n++ })
	return n > 0
}
