// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

func envOf(c corev1.Container) [][2]string {
	var out [][2]string
	for _, e := range c.Env {
		out = append(out, [2]string{e.Name, e.Value})
	}
	return out
}

// The cluster's environment goes into every container in front, where
// the container does not set the variable itself; put in anew, what was
// put before is taken out first — and what its owner has since changed
// is theirs, and stays.
func TestSetClusterEnv(t *testing.T) {
	dp := &devpodv1alpha1.DevPod{Spec: devpodv1alpha1.DevPodSpec{Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{
		{Name: "a", Env: []corev1.EnvVar{{Name: "MINE", Value: "1"}, {Name: "NIC", Value: "my-own"}}},
		{Name: "b"},
	}}}}}
	vars := []corev1.EnvVar{{Name: "MODELS", Value: "/m"}, {Name: "NIC", Value: "mlx5_0"}}
	setClusterEnv(dp, vars)
	cs := dp.Spec.Pod.Spec.Containers
	if got := envOf(cs[0]); !reflect.DeepEqual(got, [][2]string{{"MODELS", "/m"}, {"MINE", "1"}, {"NIC", "my-own"}}) {
		t.Errorf("a: %v — want MODELS in front, its own NIC kept", got)
	}
	if got := envOf(cs[1]); !reflect.DeepEqual(got, [][2]string{{"MODELS", "/m"}, {"NIC", "mlx5_0"}}) {
		t.Errorf("b: %v", got)
	}
	// the cluster's environment changed, and the owner changed one they were given
	cs[1].Env[1].Value = "mine-now"
	setClusterEnv(dp, []corev1.EnvVar{{Name: "MODELS", Value: "/m2"}, {Name: "CACHE", Value: "/c"}})
	if got := envOf(cs[0]); !reflect.DeepEqual(got, [][2]string{{"MODELS", "/m2"}, {"CACHE", "/c"}, {"MINE", "1"}, {"NIC", "my-own"}}) {
		t.Errorf("a, again: %v", got)
	}
	if got := envOf(cs[1]); !reflect.DeepEqual(got, [][2]string{{"MODELS", "/m2"}, {"CACHE", "/c"}, {"NIC", "mine-now"}}) {
		t.Errorf("b, again: %v — want the changed NIC kept as theirs", got)
	}
	// declined: all of it out, nothing noted
	dp.Spec.ClusterEnv = devpodv1alpha1.ClusterEnvNone
	setClusterEnv(dp, vars)
	if got := envOf(cs[0]); !reflect.DeepEqual(got, [][2]string{{"MINE", "1"}, {"NIC", "my-own"}}) {
		t.Errorf("a, declined: %v", got)
	}
	if got := envOf(cs[1]); !reflect.DeepEqual(got, [][2]string{{"NIC", "mine-now"}}) {
		t.Errorf("b, declined: %v", got)
	}
	if _, has := dp.Annotations[devpodv1alpha1.ClusterEnvAnnotation]; has {
		t.Errorf("declined, still noted: %v", dp.Annotations)
	}
}

// A shell's environment taken along with a job leaves behind what it has
// only of its own cluster.
func TestNotOfCluster(t *testing.T) {
	got := notOfCluster(map[string]string{"MODELS": "/m", "NIC": "other", "X": "1"}, []corev1.EnvVar{{Name: "MODELS", Value: "/m"}, {Name: "NIC", Value: "mlx5_0"}})
	if !reflect.DeepEqual(got, map[string]string{"NIC": "other", "X": "1"}) {
		t.Errorf("%v — want MODELS left behind, the NIC they set themselves kept", got)
	}
}

func TestCheckClusterEnv(t *testing.T) {
	for _, bad := range [][]devpodv1alpha1.ClusterEnvVar{{{Name: "1A"}}, {{Name: "A B"}}, {{Name: "A"}, {Name: "A"}}, {{Name: ""}}} {
		if _, e := checkClusterEnv(bad); e == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if out, e := checkClusterEnv([]devpodv1alpha1.ClusterEnvVar{{Name: "MODELS", Value: "/m"}, {Name: "_x"}}); e != nil || len(out) != 2 {
		t.Errorf("good ones: %v %v", out, e)
	}
	if _, err := ParseClusterEnv([]string{"A=b=c", "B="}); err != nil {
		t.Error(err)
	}
	if _, err := ParseClusterEnv([]string{"novalue"}); err == nil {
		t.Error("no = accepted")
	}
}
