// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package schedsim

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

const hostname = "kubernetes.io/hostname"
const zone = "topology.kubernetes.io/zone"

// three machines, n1 n2 in z1 and n3 in z2, each 64 cores, 256Gi, 8 cards
func machines() []*corev1.Node {
	var out []*corev1.Node
	for _, nz := range [][2]string{{"n1", "z1"}, {"n2", "z1"}, {"n3", "z2"}} {
		rl := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("64"), corev1.ResourceMemory: resource.MustParse("256Gi"),
			corev1.ResourcePods: resource.MustParse("110"), "nvidia.com/gpu": resource.MustParse("8")}
		out = append(out, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: nz[0], Labels: map[string]string{hostname: nz[0], zone: nz[1]}},
			Status: corev1.NodeStatus{Allocatable: rl, Capacity: rl, Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}})
	}
	return out
}

var uids int

// pod: a running Pod (node "" = not placed) with labels and a small request.
func pod(name, node string, labels map[string]string, mod ...func(*corev1.Pod)) *corev1.Pod {
	uids++
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "devpods", UID: types.UID(name + "-uid"), Labels: labels},
		Spec: corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "main", Image: "x",
			Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("1Gi")}}}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	if node == "" {
		p.Status.Phase = corev1.PodPending
	}
	for _, m := range mod {
		m(p)
	}
	return p
}

func required(sel map[string]string, key string) corev1.PodAffinityTerm {
	return corev1.PodAffinityTerm{LabelSelector: &metav1.LabelSelector{MatchLabels: sel}, TopologyKey: key}
}

func affinity(terms ...corev1.PodAffinityTerm) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		if p.Spec.Affinity == nil {
			p.Spec.Affinity = &corev1.Affinity{}
		}
		p.Spec.Affinity.PodAffinity = &corev1.PodAffinity{RequiredDuringSchedulingIgnoredDuringExecution: terms}
	}
}

func antiAffinity(terms ...corev1.PodAffinityTerm) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		if p.Spec.Affinity == nil {
			p.Spec.Affinity = &corev1.Affinity{}
		}
		p.Spec.Affinity.PodAntiAffinity = &corev1.PodAntiAffinity{RequiredDuringSchedulingIgnoredDuringExecution: terms}
	}
}

func sim(t *testing.T, st State) *Sim {
	t.Helper()
	if st.Version == "" {
		st.Version = "v1.36.2"
	}
	if st.Nodes == nil {
		st.Nodes = machines()
	}
	s, err := New(st)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// fits: the nodes p fits on, of n1 n2 n3, and the reasons of those it does not.
func fits(s *Sim, p *corev1.Pod) (map[string]bool, map[string][]string) {
	ok, why := map[string]bool{}, map[string][]string{}
	for _, v := range s.Judge(p, []string{"n1", "n2", "n3"}) {
		ok[v.Node] = v.Fits
		why[v.Node] = v.Reasons
	}
	return ok, why
}
