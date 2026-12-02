// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/utils/ptr"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/webui"
)

func mkDevPod(running bool, cpuLim, memLim, storage string) devpodv1alpha1.DevPod {
	dp := devpodv1alpha1.DevPod{
		Spec: devpodv1alpha1.DevPodSpec{
			Owner:   "gl-alice",
			Running: running,
			Pod: &devpodv1alpha1.PodWorkloadSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  "dev",
						Image: "ubuntu:24.04",
						Resources: corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse(cpuLim),
								corev1.ResourceMemory: resource.MustParse(memLim),
							},
						},
					}},
				},
			},
		},
	}
	if storage != "" {
		dp.Spec.Persistence = &devpodv1alpha1.PersistenceSpec{
			Size:      resource.MustParse(storage),
			MountPath: "/home/dev",
		}
	}
	return dp
}

func quota(maxPods int32, cpu, mem, storage string) devpodv1alpha1.UserQuota {
	q := devpodv1alpha1.UserQuota{MaxDevPods: ptr.To(maxPods), Compute: corev1.ResourceList{}}
	if cpu != "" {
		q.Compute[corev1.ResourceCPU] = resource.MustParse(cpu)
	}
	if mem != "" {
		q.Compute[corev1.ResourceMemory] = resource.MustParse(mem)
	}
	if storage != "" {
		s := resource.MustParse(storage)
		q.Storage = &s
	}
	return q
}

func TestCheckQuotaWithinLimits(t *testing.T) {
	existing := []devpodv1alpha1.DevPod{mkDevPod(true, "4", "8Gi", "20Gi")}
	proposed := mkDevPod(true, "4", "8Gi", "20Gi")
	if err := webui.CheckQuota(quota(3, "8", "16Gi", "50Gi"), existing, &proposed); err != nil {
		t.Fatalf("unexpected violation: %v", err)
	}
}

func TestCheckQuotaComputeExceeded(t *testing.T) {
	existing := []devpodv1alpha1.DevPod{mkDevPod(true, "6", "8Gi", "")}
	proposed := mkDevPod(true, "4", "4Gi", "")
	err := webui.CheckQuota(quota(10, "8", "16Gi", ""), existing, &proposed)
	if err == nil {
		t.Fatal("expected cpu violation")
	}
	if len(err.Violations) != 1 || err.Violations[0].Resource != "cpu" {
		t.Fatalf("violations = %+v", err.Violations)
	}
	v := err.Violations[0]
	if v.Requested != "4" || v.Used != "6" || v.Limit != "8" {
		t.Fatalf("triple = %+v", v)
	}
}

func TestCheckQuotaHibernatedComputeFree(t *testing.T) {
	// A hibernated 6-cpu pod does not count toward compute.
	existing := []devpodv1alpha1.DevPod{mkDevPod(false, "6", "8Gi", "")}
	proposed := mkDevPod(true, "4", "4Gi", "")
	if err := webui.CheckQuota(quota(10, "8", "16Gi", ""), existing, &proposed); err != nil {
		t.Fatalf("unexpected violation: %v", err)
	}
}

func TestCheckQuotaStorageCountsHibernated(t *testing.T) {
	// Storage counts even for hibernated DevPods.
	existing := []devpodv1alpha1.DevPod{mkDevPod(false, "1", "1Gi", "40Gi")}
	proposed := mkDevPod(true, "1", "1Gi", "20Gi")
	err := webui.CheckQuota(quota(10, "", "", "50Gi"), existing, &proposed)
	if err == nil || err.Violations[0].Resource != "storage" {
		t.Fatalf("expected storage violation, got %v", err)
	}
}

func TestCheckQuotaMaxDevPods(t *testing.T) {
	existing := []devpodv1alpha1.DevPod{mkDevPod(false, "1", "1Gi", ""), mkDevPod(false, "1", "1Gi", "")}
	proposed := mkDevPod(false, "1", "1Gi", "")
	err := webui.CheckQuota(quota(2, "", "", ""), existing, &proposed)
	if err == nil || err.Violations[0].Resource != "devpods" {
		t.Fatalf("expected devpods violation, got %v", err)
	}
}

func TestCheckQuotaInitContainersCount(t *testing.T) {
	proposed := mkDevPod(true, "4", "4Gi", "")
	proposed.Spec.Pod.Spec.InitContainers = []corev1.Container{{
		Name: "init", Image: "busybox",
		Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("5"),
		}},
	}}
	err := webui.CheckQuota(quota(10, "8", "", ""), nil, &proposed)
	if err == nil || err.Violations[0].Resource != "cpu" {
		t.Fatalf("expected cpu violation incl. initContainers, got %v", err)
	}
}

// Limits are optional: a container without them is within any quota.
func TestCheckQuota_NoLimitsCountsAsNothing(t *testing.T) {
	none := mkDevPod(true, "1", "1Gi", "")
	none.Spec.Pod.Spec.Containers[0].Resources.Limits = nil
	if err := webui.CheckQuota(quota(10, "1", "1Gi", ""), nil, &none); err != nil {
		t.Fatalf("unexpected: %v", err)
	}
}

func TestEffectiveQuota(t *testing.T) {
	def := quota(3, "8", "16Gi", "50Gi")
	if got := webui.EffectiveQuota(&devpodv1alpha1.User{}, "", def); got.Compute.Cpu().String() != "8" {
		t.Fatalf("nil quota should fall back to defaults, got %+v", got)
	}
	u := &devpodv1alpha1.User{Spec: devpodv1alpha1.UserSpec{Quota: &devpodv1alpha1.UserQuota{MaxDevPods: ptr.To(int32(1))}}}
	got := webui.EffectiveQuota(u, "", def)
	if *got.MaxDevPods != 1 {
		t.Fatalf("explicit maxDevPods should win, got %d", *got.MaxDevPods)
	}
	if got.Compute.Cpu().String() != "8" {
		t.Fatalf("unset compute should fall back, got %s", got.Compute.Cpu())
	}
}

// What a container requests is reserved for it on the machine, limits or
// none: counted — the larger of the two; and resources said for the whole
// Pod count where they say more than its containers.
func TestCheckQuota_RequestsAndPodLevel(t *testing.T) {
	req := mkDevPod(true, "1", "1Gi", "")
	req.Spec.Pod.Spec.Containers[0].Resources = corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("8")}}
	if err := webui.CheckQuota(quota(10, "4", "", ""), nil, &req); err == nil {
		t.Fatal("8 CPUs requested, no limits, under a quota of 4: taken")
	}
	small := mkDevPod(true, "1", "1Gi", "")
	if err := webui.CheckQuota(quota(10, "4", "", ""), []devpodv1alpha1.DevPod{req}, &small); err == nil {
		t.Fatal("beside a DevPod requesting 8 CPUs: taken")
	}
	pl := mkDevPod(true, "1", "1Gi", "")
	pl.Spec.Pod.Spec.Containers[0].Resources = corev1.ResourceRequirements{}
	pl.Spec.Pod.Spec.Resources = &corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("8")}}
	if err := webui.CheckQuota(quota(10, "4", "", ""), nil, &pl); err == nil {
		t.Fatal("8 CPUs for the whole Pod under a quota of 4: taken")
	}
	if err := webui.CheckQuota(quota(10, "4", "", ""), nil, &small); err != nil {
		t.Fatalf("1 CPU under 4: %v", err)
	}
}

// A disk kept after its DevPod was deleted (the home survives it) is the
// owner's storage still.
func TestCheckQuota_DetachedDisks(t *testing.T) {
	p := mkDevPod(false, "1", "1Gi", "5Gi")
	if err := webui.CheckQuotaDetached(quota(10, "", "", "10Gi"), nil, &p, resource.MustParse("8Gi")); err == nil {
		t.Fatal("5Gi beside a kept disk of 8Gi under 10Gi: taken")
	}
	if err := webui.CheckQuotaDetached(quota(10, "", "", "10Gi"), nil, &p, resource.MustParse("4Gi")); err != nil {
		t.Fatalf("5Gi beside 4Gi under 10Gi: %v", err)
	}
}

// What a Pod takes of a machine for the reservations' arithmetic is what
// the scheduler counts: native sidecars (init containers that keep
// running) beside its containers, not instead of them; a plain init
// container only when it is more; the Pod's own resources where it says
// them; GPUs as written (limits).
func TestAskOfPodAsTheScheduler(t *testing.T) {
	always := corev1.ContainerRestartPolicyAlways
	cpu := func(n string) corev1.ResourceRequirements {
		return corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(n)}}
	}
	for name, c := range map[string]struct {
		spec       corev1.PodSpec
		gpus, mcpu int64
	}{
		"a sidecar beside": {spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Resources: cpu("2")}},
			InitContainers: []corev1.Container{{Name: "s", Resources: cpu("1"), RestartPolicy: &always}}}, mcpu: 3000},
		"a plain init container, more": {spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Resources: cpu("2")}},
			InitContainers: []corev1.Container{{Name: "i", Resources: cpu("4")}}}, mcpu: 4000},
		"the Pod's own resources": {spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Resources: cpu("2")}},
			Resources: &corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("6")}}}, mcpu: 6000},
		"GPUs by limits": {spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{
			Limits: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("2"), corev1.ResourceCPU: resource.MustParse("3")}}}}}, gpus: 2, mcpu: 3000},
	} {
		g, m := webui.AskOfPodForTest(&c.spec)
		if g != c.gpus || m != c.mcpu {
			t.Errorf("%s: %d GPUs, %dm CPU — want %d, %dm", name, g, m, c.gpus, c.mcpu)
		}
	}
}
