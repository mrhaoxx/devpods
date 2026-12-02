// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package render_test

import (
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/clusterenv"
	"github.com/mrhaoxx/devpod/internal/podrules"
	"github.com/mrhaoxx/devpod/internal/render"
)

// A DevPod that declines the home (spec.home: none) gets neither the
// cluster's shared home nor a HOME of the platform's; one that says
// nothing gets both, as before. A volume it asked for itself is its own.
func TestNoHostHomeWhenDeclined(t *testing.T) {
	c := cfg()
	c.Spec.HomeDir = &devpodv1alpha1.HomeDirSpec{HostPathPrefix: "/afs/home", MountPrefix: "/home"}
	has := func(dp *devpodv1alpha1.DevPod) (vol, mount, env bool) {
		t.Helper()
		pod, err := render.Pod(dp, c)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range pod.Spec.Volumes {
			vol = vol || v.Name == render.VolumeHostHome
		}
		for _, m := range pod.Spec.Containers[0].VolumeMounts {
			mount = mount || m.Name == render.VolumeHostHome
		}
		for _, e := range pod.Spec.Containers[0].Env {
			env = env || e.Name == "HOME"
		}
		return
	}
	if v, m, e := has(minimalDevPod()); !v || !m || !e {
		t.Fatalf("a DevPod that says nothing: volume %v mount %v HOME %v, want all", v, m, e)
	}
	dp := minimalDevPod()
	dp.Spec.Home = devpodv1alpha1.HomeNone
	if v, m, e := has(dp); v || m || e {
		t.Fatalf("home none: volume %v mount %v HOME %v, want none", v, m, e)
	}
	// its own volume stands
	dp.Spec.Persistence = &devpodv1alpha1.PersistenceSpec{Size: resource.MustParse("1Gi"), MountPath: "/data"}
	pod, err := render.Pod(dp, c)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range pod.Spec.Containers[0].VolumeMounts {
		found = found || m.MountPath == "/data"
	}
	if !found {
		t.Fatal("home none took the DevPod's own persistence volume away")
	}
}

// What the supervisor writes while a DevPod runs — its log, the session
// audit's hook files — goes to a directory mounted for it, /run/devpod,
// not into the container's own filesystem: a snapshot then holds none of
// it (the sshd log names who connected from where).
func TestRunDirIsMounted(t *testing.T) {
	pod, err := render.Pod(minimalDevPod(), cfg())
	if err != nil {
		t.Fatal(err)
	}
	var vol *corev1.Volume
	for i := range pod.Spec.Volumes {
		if pod.Spec.Volumes[i].Name == render.VolumeSupervisorRun {
			vol = &pod.Spec.Volumes[i]
		}
	}
	if vol == nil || vol.EmptyDir == nil || vol.EmptyDir.Medium != corev1.StorageMediumMemory || vol.EmptyDir.SizeLimit == nil {
		t.Fatalf("the run volume: %+v — want an emptyDir in memory, with a limit", vol)
	}
	found := false
	for _, m := range pod.Spec.Containers[0].VolumeMounts {
		if m.Name == render.VolumeSupervisorRun {
			found = m.MountPath == render.RunDir && !m.ReadOnly
		}
	}
	if !found || render.RunDir != "/run/devpod" {
		t.Fatalf("mounts %+v — want %s writable at %s", pod.Spec.Containers[0].VolumeMounts, render.VolumeSupervisorRun, render.RunDir)
	}
}

// $(NAME) in what a DevPod mounts is filled in from its cluster's
// variables, as the console said them on it; the DevPod's own spec keeps
// what it wrote.
func TestMountsTakeTheClustersVariables(t *testing.T) {
	dp := minimalDevPod()
	dp.Annotations = map[string]string{clusterenv.VarsAnnotation: `{"MODEL_DIR":"/mnt/east/models"}`}
	spec := &dp.Spec.Pod.Spec
	spec.Volumes = append(spec.Volumes, corev1.Volume{Name: "models", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "$(MODEL_DIR)"}}})
	spec.Containers[0].VolumeMounts = append(spec.Containers[0].VolumeMounts, corev1.VolumeMount{Name: "models", MountPath: "$(MODEL_DIR)", ReadOnly: true})
	pod, err := render.Pod(dp, cfg())
	if err != nil {
		t.Fatal(err)
	}
	var path, at string
	for _, v := range pod.Spec.Volumes {
		if v.Name == "models" {
			path = v.HostPath.Path
		}
	}
	for _, m := range pod.Spec.Containers[0].VolumeMounts {
		if m.Name == "models" {
			at = m.MountPath
		}
	}
	if path != "/mnt/east/models" || at != "/mnt/east/models" {
		t.Errorf("host path %q mounted at %q — want the cluster's /mnt/east/models for both", path, at)
	}
	if spec.Volumes[len(spec.Volumes)-1].HostPath.Path != "$(MODEL_DIR)" {
		t.Error("the DevPod's own spec was changed")
	}
}

// A rank's rules about other Pods name only its owner's Pods, and its
// matchLabelKeys are resolved from the Pod's own labels; an admin's (the
// console's mark) are left as written.
func TestRankPodRulesNarrowed(t *testing.T) {
	dp := minimalDevPod()
	dp.Spec.Owner = "bob"
	dp.Spec.Job = &devpodv1alpha1.DevPodJob{Name: "abc12", Rank: 1}
	dp.Spec.Pod.Spec.Containers[0].Command = []string{"sleep", "1"}
	term := corev1.PodAffinityTerm{LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"devpod.io/job-role": "prefill"}},
		TopologyKey: "kubernetes.io/hostname", MatchLabelKeys: []string{"devpod.io/job"}}
	dp.Spec.Pod.Spec.Affinity = &corev1.Affinity{PodAffinity: &corev1.PodAffinity{RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{term}}}
	sel := func(d *devpodv1alpha1.DevPod) []metav1.LabelSelectorRequirement {
		t.Helper()
		pod, err := render.Pod(d, cfg())
		if err != nil {
			t.Fatal(err)
		}
		return pod.Spec.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution[0].LabelSelector.MatchExpressions
	}
	got := sel(dp)
	want := []metav1.LabelSelectorRequirement{
		{Key: "devpod.io/job", Operator: metav1.LabelSelectorOpIn, Values: []string{"abc12"}},
		{Key: "devpod.io/owner", Operator: metav1.LabelSelectorOpIn, Values: []string{"bob"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("rank's term %+v, want %+v", got, want)
	}
	if dp.Spec.Pod.Spec.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution[0].LabelSelector.MatchExpressions != nil {
		t.Error("the DevPod's own spec was changed")
	}
	admin := dp.DeepCopy()
	admin.Annotations = map[string]string{podrules.AsWrittenAnnotation: "true"}
	if got := sel(admin); len(got) != 1 || got[0].Key != "devpod.io/job" {
		t.Errorf("an admin's term %+v — want only the job's key resolved", got)
	}
}

// The owner names a directory on the machine (its home): what is not a
// user's name — a path, from a DevPod written before the API checked it —
// makes no Pod at all.
func TestPodOwnerNotAName(t *testing.T) {
	c := cfg()
	c.Spec.HomeDir = &devpodv1alpha1.HomeDirSpec{HostPathPrefix: "/afs/home", MountPrefix: "/home"}
	for _, owner := range []string{"../../etc", "a/b", "..", "", "Alice"} {
		dp := minimalDevPod()
		dp.Spec.Owner = owner
		if pod, err := render.Pod(dp, c); err == nil {
			t.Errorf("owner %q: rendered, home %v", owner, pod.Spec.Volumes)
		}
	}
	if _, err := render.Pod(minimalDevPod(), c); err != nil {
		t.Fatalf("owner alice: %v", err)
	}
}
