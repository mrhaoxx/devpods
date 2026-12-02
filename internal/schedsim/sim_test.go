// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package schedsim

import (
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestAffinityBeside(t *testing.T) {
	s := sim(t, State{Pods: []*corev1.Pod{pod("prefill", "n2", map[string]string{"role": "prefill"})}})
	ok, why := fits(s, pod("store", "", nil, affinity(required(map[string]string{"role": "prefill"}, hostname))))
	if !reflect.DeepEqual(ok, map[string]bool{"n1": false, "n2": true, "n3": false}) {
		t.Fatalf("fits %v", ok)
	}
	if !strings.Contains(strings.Join(why["n1"], ";"), "didn't match pod affinity rules") {
		t.Errorf("n1's reasons %v", why["n1"])
	}
}

func TestAntiAffinityOnePerNode(t *testing.T) {
	s := sim(t, State{Pods: []*corev1.Pod{pod("store-a", "n1", map[string]string{"role": "store"})}})
	ok, _ := fits(s, pod("store-b", "", map[string]string{"role": "store"}, antiAffinity(required(map[string]string{"role": "store"}, hostname))))
	if !reflect.DeepEqual(ok, map[string]bool{"n1": false, "n2": true, "n3": true}) {
		t.Fatalf("fits %v", ok)
	}
}

func TestSpreadByZone(t *testing.T) {
	s := sim(t, State{Pods: []*corev1.Pod{pod("a", "n1", map[string]string{"app": "x"}), pod("b", "n2", map[string]string{"app": "x"})}})
	p := pod("c", "", map[string]string{"app": "x"}, func(p *corev1.Pod) {
		p.Spec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{{MaxSkew: 1, TopologyKey: zone,
			WhenUnsatisfiable: corev1.DoNotSchedule, LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "x"}}}}
	})
	ok, _ := fits(s, p)
	if !reflect.DeepEqual(ok, map[string]bool{"n1": false, "n2": false, "n3": true}) {
		t.Fatalf("fits %v", ok)
	}
}

func TestHostPorts(t *testing.T) {
	port := func(p *corev1.Pod) {
		p.Spec.Containers[0].Ports = []corev1.ContainerPort{{ContainerPort: 8099, HostPort: 8099, Protocol: corev1.ProtocolTCP}}
	}
	s := sim(t, State{Pods: []*corev1.Pod{pod("a", "n1", nil, port)}})
	ok, _ := fits(s, pod("b", "", nil, port))
	if ok["n1"] || !ok["n2"] {
		t.Fatalf("fits %v", ok)
	}
	// which plugin refused: a pinned start tells room from rules by it
	if v := s.Judge(pod("b", "", nil, port), []string{"n1"})[0]; v.Plugin != "NodePorts" {
		t.Fatalf("refused by %q", v.Plugin)
	}
}

func TestMemoryFit(t *testing.T) {
	big := func(p *corev1.Pod) {
		p.Spec.Containers[0].Resources.Requests[corev1.ResourceMemory] = resource.MustParse("250Gi")
	}
	s := sim(t, State{Pods: []*corev1.Pod{pod("a", "n1", nil, big)}})
	small := pod("b", "", nil, func(p *corev1.Pod) {
		p.Spec.Containers[0].Resources.Requests[corev1.ResourceMemory] = resource.MustParse("10Gi")
	})
	ok, why := fits(s, small)
	if ok["n1"] || !ok["n2"] || !strings.Contains(strings.Join(why["n1"], ";"), "Insufficient memory") {
		t.Fatalf("fits %v, n1's reasons %v", ok, why["n1"])
	}
	if v := s.Judge(small, []string{"n1"})[0]; v.Plugin != "NodeResourcesFit" {
		t.Fatalf("refused by %q", v.Plugin)
	}
}

func TestPreferredScore(t *testing.T) {
	s := sim(t, State{Pods: []*corev1.Pod{pod("prefill", "n3", map[string]string{"role": "prefill"})}})
	p := pod("x", "", nil, func(p *corev1.Pod) {
		p.Spec.Affinity = &corev1.Affinity{PodAffinity: &corev1.PodAffinity{PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{
			{Weight: 100, PodAffinityTerm: required(map[string]string{"role": "prefill"}, hostname)}}}}
	})
	score := map[string]int64{}
	for _, v := range s.Judge(p, []string{"n1", "n2", "n3"}) {
		if !v.Fits {
			t.Fatalf("%s does not fit: %v", v.Node, v.Reasons)
		}
		score[v.Node] = v.Score
	}
	if score["n3"] <= score["n1"] || score["n3"] <= score["n2"] {
		t.Fatalf("scores %v — want n3 highest", score)
	}
}

func TestWithIsACopy(t *testing.T) {
	prefill2 := pod("prefill", "n2", map[string]string{"role": "prefill"})
	s := sim(t, State{Pods: []*corev1.Pod{prefill2}})
	beside := pod("store", "", nil, affinity(required(map[string]string{"role": "prefill"}, hostname)))
	more := s.With([]*corev1.Pod{pod("prefill-b", "n1", map[string]string{"role": "prefill"})}, nil)
	if ok, _ := fits(more, beside); !ok["n1"] {
		t.Errorf("with a prefill placed on n1: fits %v", ok)
	}
	if ok, _ := fits(s, beside); ok["n1"] {
		t.Errorf("the original changed: fits %v", ok)
	}
	less := s.With(nil, []types.UID{prefill2.UID})
	if ok, _ := fits(less, beside); ok["n1"] || ok["n2"] || ok["n3"] {
		t.Errorf("with the prefill gone: fits %v", ok)
	}
}

// A copy (of a copy) judges as a Sim made anew of the same Pods would:
// filters, reasons and scores, for rules of the Pods placed, of those
// already there and of the Pod judged.
func TestCopyAsIfMadeAnew(t *testing.T) {
	zoneSpread := func(p *corev1.Pod) {
		p.Spec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{{MaxSkew: 1, TopologyKey: zone,
			WhenUnsatisfiable: corev1.DoNotSchedule, LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "s"}}}}
	}
	keepOff := antiAffinity(required(map[string]string{"role": "store"}, hostname))
	pods := []*corev1.Pod{
		pod("a", "n1", map[string]string{"app": "s"}, zoneSpread),
		pod("b", "n2", map[string]string{"role": "prefill"}),
		pod("c", "n3", map[string]string{"role": "guard"}, keepOff),
		pod("d", "n3", map[string]string{"app": "s"}),
	}
	add1 := pod("e", "n1", map[string]string{"role": "prefill"})
	add2 := pod("f", "n2", map[string]string{"role": "guard"}, keepOff)
	cp := sim(t, State{Pods: pods}).With([]*corev1.Pod{add1}, []types.UID{pods[3].UID}).With([]*corev1.Pod{add2}, []types.UID{pods[1].UID})
	anew := sim(t, State{Pods: []*corev1.Pod{pods[0], pods[2], add1, add2}})
	for _, probe := range []*corev1.Pod{
		pod("p1", "", map[string]string{"role": "store"}, affinity(required(map[string]string{"role": "prefill"}, hostname))),
		pod("p2", "", map[string]string{"app": "s"}, zoneSpread),
		pod("p3", "", nil, func(p *corev1.Pod) {
			p.Spec.Affinity = &corev1.Affinity{PodAffinity: &corev1.PodAffinity{PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{
				{Weight: 100, PodAffinityTerm: required(map[string]string{"role": "guard"}, hostname)}}}}
		}),
	} {
		got, want := cp.Judge(probe, []string{"n1", "n2", "n3"}), anew.Judge(probe, []string{"n1", "n2", "n3"})
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the copy says %+v, made anew %+v", probe.Name, got, want)
		}
	}
}

// A Pod with a bound claim, every kind readable: judged (the volume
// plugins have what they read), and it fits.
func TestJudgeBoundClaim(t *testing.T) {
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv1"},
		Spec: corev1.PersistentVolumeSpec{Capacity: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
			AccessModes:            []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
			PersistentVolumeSource: corev1.PersistentVolumeSource{NFS: &corev1.NFSVolumeSource{Server: "x", Path: "/"}},
			ClaimRef:               &corev1.ObjectReference{Namespace: "devpods", Name: "d"}},
		Status: corev1.PersistentVolumeStatus{Phase: corev1.VolumeBound}}
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "d", Namespace: "devpods",
		Annotations: map[string]string{"pv.kubernetes.io/bind-completed": "yes"}},
		Spec:   corev1.PersistentVolumeClaimSpec{VolumeName: "pv1", AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}},
		Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound}}
	s := sim(t, State{PVs: []*corev1.PersistentVolume{pv}, PVCs: []*corev1.PersistentVolumeClaim{pvc}})
	p := pod("c", "", nil, func(p *corev1.Pod) {
		p.Spec.Volumes = []corev1.Volume{{Name: "d", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "d"}}}}
	})
	if b := s.Blind(p); len(b) != 0 {
		t.Fatalf("blind: %v", b)
	}
	if ok, why := fits(s, p); !ok["n1"] || !ok["n2"] || !ok["n3"] {
		t.Fatalf("fits %v: %v", ok, why)
	}
}

// A Pod on a machine the snapshot has no Node for (deleted before its
// Pods; a DevPod pinned to a machine gone) is no part of it, as in the
// scheduler: the base and a copy judge as if it were not there.
func TestPodOnMissingNode(t *testing.T) {
	s := sim(t, State{Pods: []*corev1.Pod{pod("ghost", "gone-node", map[string]string{"app": "x"})}})
	spread := pod("q", "", map[string]string{"app": "x"}, func(p *corev1.Pod) {
		p.Spec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{{MaxSkew: 1, TopologyKey: zone, WhenUnsatisfiable: corev1.DoNotSchedule,
			LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "x"}}}}
	})
	if ok, why := fits(s, spread); !ok["n1"] || !ok["n3"] {
		t.Errorf("base, a spread: fits %v %v", ok, why)
	}
	c := s.With([]*corev1.Pod{pod("a", "n1", nil), pod("b", "gone-too", nil)}, nil)
	if ok, why := fits(c, pod("p", "", nil)); !ok["n1"] || !ok["n2"] {
		t.Errorf("a copy: fits %v %v", ok, why)
	}
}

func TestStatic(t *testing.T) {
	nodes := machines()
	nodes[0].Spec.Taints = []corev1.Taint{{Key: "dedicated", Value: "x", Effect: corev1.TaintEffectNoSchedule}}
	s := sim(t, State{Nodes: nodes, Pods: []*corev1.Pod{pod("store-a", "n2", map[string]string{"role": "store"})}})
	p := pod("p", "", map[string]string{"role": "store"}, antiAffinity(required(map[string]string{"role": "store"}, hostname)))
	if s.Static(p, "n1") {
		t.Error("an untolerated taint: Static true")
	}
	if !s.Static(p, "n2") {
		t.Error("another Pod's anti-affinity changed Static")
	}
	sel := pod("q", "", nil, func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{"gpu": "a100"} })
	if s.Static(sel, "n3") {
		t.Error("a node without the required label: Static true")
	}
}

func TestBlind(t *testing.T) {
	s := sim(t, State{Missing: []Kind{KindPVCs}})
	claim := pod("c", "", nil, func(p *corev1.Pod) {
		p.Spec.Volumes = []corev1.Volume{{Name: "d", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "d"}}}}
	})
	if got := s.Blind(claim); !reflect.DeepEqual(got, []Kind{KindPVCs}) {
		t.Errorf("Blind of a Pod with a claim: %v", got)
	}
	if got := s.Blind(pod("plain", "", nil)); len(got) != 0 {
		t.Errorf("Blind of a plain Pod: %v", got)
	}
}

// A claim only one Pod may use (ReadWriteOncePod) is free in a copy that
// takes away the Pod using it — preempting it frees the claim — and used
// in one that places a Pod with it; the copy says what a Sim made anew
// would.
func TestCopyClaimInUse(t *testing.T) {
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv1"},
		Spec: corev1.PersistentVolumeSpec{Capacity: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
			AccessModes:            []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOncePod},
			PersistentVolumeSource: corev1.PersistentVolumeSource{NFS: &corev1.NFSVolumeSource{Server: "x", Path: "/"}},
			ClaimRef:               &corev1.ObjectReference{Namespace: "devpods", Name: "d"}},
		Status: corev1.PersistentVolumeStatus{Phase: corev1.VolumeBound}}
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "d", Namespace: "devpods",
		Annotations: map[string]string{"pv.kubernetes.io/bind-completed": "yes"}},
		Spec:   corev1.PersistentVolumeClaimSpec{VolumeName: "pv1", AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOncePod}},
		Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound}}
	claim := func(p *corev1.Pod) {
		p.Spec.Volumes = []corev1.Volume{{Name: "d", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "d"}}}}
	}
	holder := pod("holder", "n1", nil, claim)
	s := sim(t, State{Pods: []*corev1.Pod{holder}, PVs: []*corev1.PersistentVolume{pv}, PVCs: []*corev1.PersistentVolumeClaim{pvc}})
	wants := pod("wants", "", nil, claim)
	if ok, _ := fits(s, wants); ok["n1"] || ok["n2"] {
		t.Fatalf("the claim in use: fits %v", ok)
	}
	if ok, why := fits(s.With(nil, []types.UID{holder.UID}), wants); !ok["n1"] || !ok["n2"] {
		t.Fatalf("its holder taken away: fits %v (%v) — want the claim free", ok, why)
	}
	if ok, _ := fits(s.With(nil, []types.UID{holder.UID}).With([]*corev1.Pod{pod("again", "n2", nil, claim)}, nil), wants); ok["n1"] || ok["n2"] {
		t.Fatalf("placed again in the copy: fits %v — want it in use", ok)
	}
}
