// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package schedsim

import (
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestSlimKeepsWhatSchedulingReads(t *testing.T) {
	in := pod("p", "n1", map[string]string{"role": "x"}, affinity(required(map[string]string{"a": "b"}, hostname)), func(p *corev1.Pod) {
		p.Annotations = map[string]string{"big": "x"}
		p.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: "m"}}
		p.Spec.Tolerations = []corev1.Toleration{{Key: "k", Operator: corev1.TolerationOpExists}}
		p.Spec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{{MaxSkew: 1, TopologyKey: zone}}
		p.Spec.Volumes = []corev1.Volume{{Name: "v", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/x"}}}}
		c := &p.Spec.Containers[0]
		c.Command, c.Args = []string{"bash"}, []string{"-c", "x"}
		c.Env = []corev1.EnvVar{{Name: "A", Value: "b"}}
		c.Ports = []corev1.ContainerPort{{ContainerPort: 1, HostPort: 1}}
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "main"}}
	})
	out, err := Slim(in.DeepCopy())
	if err != nil {
		t.Fatal(err)
	}
	s := out.(*corev1.Pod)
	if !reflect.DeepEqual(s.Spec.Affinity, in.Spec.Affinity) || !reflect.DeepEqual(s.Spec.Tolerations, in.Spec.Tolerations) ||
		!reflect.DeepEqual(s.Spec.TopologySpreadConstraints, in.Spec.TopologySpreadConstraints) || !reflect.DeepEqual(s.Spec.Volumes, in.Spec.Volumes) ||
		!reflect.DeepEqual(s.Spec.Containers[0].Resources, in.Spec.Containers[0].Resources) || !reflect.DeepEqual(s.Spec.Containers[0].Ports, in.Spec.Containers[0].Ports) ||
		s.Spec.NodeName != "n1" || !reflect.DeepEqual(s.Labels, in.Labels) || s.Status.Phase != corev1.PodRunning {
		t.Errorf("lost what scheduling reads: %+v", s)
	}
	c := s.Spec.Containers[0]
	if len(c.Command)+len(c.Args)+len(c.Env) != 0 || len(s.Annotations) != 0 || len(s.ManagedFields) != 0 || len(s.Status.ContainerStatuses) != 0 {
		t.Errorf("kept what it does not: %+v", s)
	}
}
