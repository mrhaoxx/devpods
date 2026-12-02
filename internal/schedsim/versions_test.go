// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package schedsim

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestAsSeenBy125(t *testing.T) {
	honor, two := corev1.NodeInclusionPolicyHonor, int32(2)
	p := pod("p", "", map[string]string{"app": "x"}, func(p *corev1.Pod) {
		p.Spec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{{MaxSkew: 1, TopologyKey: zone, WhenUnsatisfiable: corev1.DoNotSchedule,
			LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "x"}}, NodeTaintsPolicy: &honor, MatchLabelKeys: []string{"x"}, MinDomains: &two}}
	})
	old := AsSeenBy(p, "v1.25.16")
	c := old.Spec.TopologySpreadConstraints[0]
	if c.NodeTaintsPolicy != nil || len(c.MatchLabelKeys) != 0 || c.MinDomains != nil {
		t.Errorf("as 1.25 keeps it: %+v — want nodeTaintsPolicy, matchLabelKeys, minDomains dropped", c)
	}
	if p.Spec.TopologySpreadConstraints[0].NodeTaintsPolicy == nil {
		t.Error("AsSeenBy changed its argument")
	}
	now := AsSeenBy(p, "v1.36.2").Spec.TopologySpreadConstraints[0]
	if now.NodeTaintsPolicy == nil || len(now.MatchLabelKeys) != 1 || now.MinDomains == nil {
		t.Errorf("as 1.36 keeps it: %+v — want all kept", now)
	}
	// a 1.25 cluster's scheduler counts tainted machines' domains (node
	// inclusion policies were off by default then): judged so
	nodes := machines()
	nodes[2].Spec.Taints = []corev1.Taint{{Key: "x", Effect: corev1.TaintEffectNoSchedule}}
	pods := []*corev1.Pod{pod("a", "n1", map[string]string{"app": "x"})}
	q := pod("q", "", map[string]string{"app": "x"}, func(p *corev1.Pod) {
		p.Spec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{{MaxSkew: 1, TopologyKey: zone, WhenUnsatisfiable: corev1.DoNotSchedule,
			LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "x"}}, NodeTaintsPolicy: &honor}}
	})
	// 1.36 honours the taint policy: z2 (only n3, tainted) is not a domain, n2 in z1 fits
	if ok, _ := fits(sim(t, State{Nodes: nodes, Pods: pods}), q); !ok["n2"] {
		t.Errorf("1.36: n2 should fit (z2 ignored for its taint): %v", ok)
	}
	// 1.25 ignores it: z2 counts with 0 Pods, so z1 (1 Pod) is at the skew's edge — n2 refused
	if ok, _ := fits(sim(t, State{Version: "v1.25.16", Nodes: nodes, Pods: pods}), AsSeenBy(q, "v1.25.16")); ok["n2"] {
		t.Errorf("1.25: n2 should not fit (z2 counted): %v", ok)
	}
}
