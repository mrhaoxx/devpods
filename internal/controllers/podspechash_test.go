// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"reflect"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/render"
)

// podWith builds a rendered-shaped Pod: the controller-injected bootstrap
// initContainer at index 0, then whatever the template author wrote.
func podWith(bootstrapImage, userInitImage, appImage string) *corev1.Pod {
	return &corev1.Pod{
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{
				{Name: render.SupervisorBootstrapContainerName, Image: bootstrapImage},
				{Name: "plat101-hpc", Image: userInitImage},
			},
			Containers: []corev1.Container{{Name: "dev", Image: appImage}},
		},
	}
}

// A supervisor bump must NOT read as drift: that initContainer already ran, so
// recreating the Pod delivers nothing and only drops the user's SSH session.
func TestPodSpecHashIgnoresBootstrapImage(t *testing.T) {
	before := podSpecHash(podWith("supervisor:v1", "hpc:1", "devbox:4"))
	after := podSpecHash(podWith("supervisor:v2", "hpc:1", "devbox:4"))
	if before != after {
		t.Fatalf("bumping the bootstrap image must not count as drift (%s vs %s)", before, after)
	}
}

// Everything the user or template author wrote still counts — editing a DevPod
// must keep applying, with the restart the UI already warns about.
func TestPodSpecHashSeesUserChanges(t *testing.T) {
	base := podSpecHash(podWith("supervisor:v1", "hpc:1", "devbox:4"))
	if h := podSpecHash(podWith("supervisor:v1", "hpc:2", "devbox:4")); h == base {
		t.Error("a template author's own initContainer image must count as drift")
	}
	if h := podSpecHash(podWith("supervisor:v1", "hpc:1", "devbox:5")); h == base {
		t.Error("the app container image must count as drift")
	}
}

// Only the container the controller injects is skipped, and only when it is
// actually there — a Pod whose first initContainer is the user's keeps it
// fully hashed.
func TestPodSpecHashSkipsOnlyTheInjectedOne(t *testing.T) {
	userOnly := func(img string) *corev1.Pod {
		return &corev1.Pod{Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: "plat101-hpc", Image: img}},
			Containers:     []corev1.Container{{Name: "dev", Image: "devbox:4"}},
		}}
	}
	if podSpecHash(userOnly("hpc:1")) == podSpecHash(userOnly("hpc:2")) {
		t.Error("with no injected bootstrap, the first initContainer is the user's and must count")
	}
}

// The run directory the controller mounts for the supervisor is not drift
// either: a DevPod made before it runs on as it is — a controller upgrade
// must not remake every Pod of the fleet for a mount of ours — and gets it
// when its Pod is next made for another reason.
func TestPodSpecHashIgnoresRunDir(t *testing.T) {
	before := podWith("supervisor:v1", "hpc:1", "devbox:4")
	after := podWith("supervisor:v1", "hpc:1", "devbox:4")
	after.Spec.Volumes = append(after.Spec.Volumes, corev1.Volume{Name: render.VolumeSupervisorRun, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}})
	after.Spec.Containers[0].VolumeMounts = append(after.Spec.Containers[0].VolumeMounts, corev1.VolumeMount{Name: render.VolumeSupervisorRun, MountPath: render.RunDir})
	if podSpecHash(before) != podSpecHash(after) {
		t.Fatal("the run directory's mount counts as drift: every DevPod would be remade on upgrade")
	}
	// a volume of the user's own still does
	after.Spec.Volumes = append(after.Spec.Volumes, corev1.Volume{Name: "data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}})
	if podSpecHash(before) == podSpecHash(after) {
		t.Fatal("a volume the user added does not count as drift")
	}
}

// ruledDevPod: alice's running DevPod with rules about other Pods (pod
// affinity with matchLabelKeys, a topology spread).
func ruledDevPod() *devpodv1alpha1.DevPod {
	return &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: "alice-x", Namespace: "devpods"}, Spec: devpodv1alpha1.DevPodSpec{Owner: "alice", Running: true,
		Pod: &devpodv1alpha1.PodWorkloadSpec{Metadata: devpodv1alpha1.PodMetadata{Labels: map[string]string{"app": "web"}}, Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "dev", Image: "devbox:4"}},
			Affinity: &corev1.Affinity{PodAffinity: &corev1.PodAffinity{RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{
				LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"role": "db"}}, TopologyKey: "kubernetes.io/hostname", MatchLabelKeys: []string{"app"}}}}},
			TopologySpreadConstraints: []corev1.TopologySpreadConstraint{{MaxSkew: 1, TopologyKey: "topology.kubernetes.io/zone",
				WhenUnsatisfiable: corev1.ScheduleAnyway, LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}}},
		}}}}
}

func renderCfg() *devpodv1alpha1.GatewayConfig {
	return &devpodv1alpha1.GatewayConfig{Spec: devpodv1alpha1.GatewayConfigSpec{DevPodNamespace: "devpods", SupervisorImage: "sv:v1", BackendPort: 2222}}
}

// A controller that narrows rules about other Pods is no reason to make a
// running Pod again: the hash is of its rules as written — what a
// controller before podrules hashed.
func TestPodSpecHashIgnoresNarrowing(t *testing.T) {
	dp := ruledDevPod()
	pod, err := render.Pod(dp, renderCfg())
	if err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(pod.Spec.Affinity.PodAffinity, dp.Spec.Pod.Spec.Affinity.PodAffinity) {
		t.Fatal("render did not narrow: the test would show nothing")
	}
	before := pod.DeepCopy()                       // as a controller before podrules made it
	before.Spec.AutomountServiceAccountToken = nil // (nor did it say no token)
	before.Spec.Affinity.PodAffinity = dp.Spec.Pod.Spec.Affinity.PodAffinity.DeepCopy()
	before.Spec.TopologySpreadConstraints = slices.Clone(dp.Spec.Pod.Spec.TopologySpreadConstraints)
	if driftHash(dp, pod) != podSpecHash(before) {
		t.Fatal("the narrowed Pod hashes otherwise than the one made before: running Pods would be made again")
	}
	edited := ruledDevPod()
	edited.Spec.Pod.Spec.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution[0].TopologyKey = "topology.kubernetes.io/zone"
	again, _ := render.Pod(edited, renderCfg())
	if driftHash(edited, again) == driftHash(dp, pod) {
		t.Fatal("an edit of its rules must still count as drift")
	}
}

// On an unchanged hash the Pod is applied with the spec the live one
// has — a running Pod's spec cannot change. A Pod an older controller made
// (no run directory, an older supervisor, its rules as written, other
// pull secrets) is left as it is: no apply refused for it, no remake.
func TestKeepLiveSpec(t *testing.T) {
	dp := ruledDevPod()
	pod, _ := render.Pod(dp, renderCfg())
	live := pod.DeepCopy() // as an older controller made it
	live.Spec.Volumes = slices.DeleteFunc(live.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == render.VolumeSupervisorRun })
	for i := range live.Spec.Containers {
		c := &live.Spec.Containers[i]
		c.VolumeMounts = slices.DeleteFunc(c.VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == render.VolumeSupervisorRun })
	}
	live.Spec.InitContainers[0].Image = "sv:v0"
	live.Spec.Affinity.PodAffinity = dp.Spec.Pod.Spec.Affinity.PodAffinity.DeepCopy()
	live.Spec.TopologySpreadConstraints = nil
	live.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "old"}}
	live.Spec.NodeName = "n1" // and what was set on it since
	keepLiveSpec(pod, live)
	if !reflect.DeepEqual(pod.Spec, live.Spec) {
		t.Fatalf("applied spec differs from the live one:\n%+v\n%+v", pod.Spec, live.Spec)
	}
}

// A DevPod is given no token of the namespace's service account (nothing
// in it talks to the API as that account; with a token, its code could),
// and that is no reason to make a running Pod again: the hash is of the
// setting as written — what a controller before hashed.
func TestNoServiceAccountTokenNotDrift(t *testing.T) {
	dp := ruledDevPod()
	pod, err := render.Pod(dp, renderCfg())
	if err != nil {
		t.Fatal(err)
	}
	if t0 := pod.Spec.AutomountServiceAccountToken; t0 == nil || *t0 {
		t.Fatalf("the Pod mounts the service account's token: %v", t0)
	}
	before := pod.DeepCopy() // as a controller before made it
	before.Spec.AutomountServiceAccountToken = nil
	before.Spec.Affinity.PodAffinity = dp.Spec.Pod.Spec.Affinity.PodAffinity.DeepCopy()
	before.Spec.TopologySpreadConstraints = slices.Clone(dp.Spec.Pod.Spec.TopologySpreadConstraints)
	if driftHash(dp, pod) != podSpecHash(before) {
		t.Fatal("no token counts as drift: every running DevPod would be made again on upgrade")
	}
}
