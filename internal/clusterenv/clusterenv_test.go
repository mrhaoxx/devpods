// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package clusterenv

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestExpand(t *testing.T) {
	vars := map[string]string{"MODEL_DIR": "/mnt/models", "X": ""}
	for in, want := range map[string]string{
		"$(MODEL_DIR)":            "/mnt/models",
		"$(MODEL_DIR)/llama":      "/mnt/models/llama",
		"/a/$(X)/b":               "/a//b",
		"$(NOPE)/x":               "$(NOPE)/x",               // not the cluster's: as written
		"$MODEL_DIR ${MODEL_DIR}": "$MODEL_DIR ${MODEL_DIR}", // the shell's spellings are not ours
		"":                        "",
	} {
		if got := Expand(in, vars); got != want {
			t.Errorf("Expand(%q) = %q, want %q", in, got, want)
		}
	}
	if Expand("$(MODEL_DIR)", nil) != "$(MODEL_DIR)" || !HasRef("a$(B)c") || HasRef("$B") {
		t.Error("no vars: as written; HasRef")
	}
}

func TestExpandMounts(t *testing.T) {
	spec := &corev1.PodSpec{
		Volumes: []corev1.Volume{
			{Name: "m", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "$(MODEL_DIR)"}}},
			{Name: "n", VolumeSource: corev1.VolumeSource{NFS: &corev1.NFSVolumeSource{Server: "$(NFS)", Path: "/export/$(WHO)"}}},
		},
		Containers: []corev1.Container{{VolumeMounts: []corev1.VolumeMount{{Name: "m", MountPath: "$(MODEL_DIR)", SubPath: "$(WHO)"}}}},
	}
	ExpandMounts(spec, Vars(map[string]string{VarsAnnotation: Annotation([]corev1.EnvVar{{Name: "MODEL_DIR", Value: "/mnt/models"}, {Name: "NFS", Value: "10.0.0.9"}, {Name: "WHO", Value: "east"}})}))
	if p := spec.Volumes[0].HostPath.Path; p != "/mnt/models" {
		t.Errorf("host path %q", p)
	}
	if n := spec.Volumes[1].NFS; n.Server != "10.0.0.9" || n.Path != "/export/east" {
		t.Errorf("nfs %+v", n)
	}
	if m := spec.Containers[0].VolumeMounts[0]; m.MountPath != "/mnt/models" || m.SubPath != "east" {
		t.Errorf("mount %+v", m)
	}
}
