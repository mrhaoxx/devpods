// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

// Package clusterenv fills a cluster's environment into what a DevPod
// mounts: $(NAME) in a volume's host path or NFS export, and in a mount's
// path, is the cluster's variable NAME — so one YAML mounts the models
// from wherever each cluster keeps them. The console says the cluster's
// variables on the DevPod when it places it (VarsAnnotation); the
// controller fills them in when it makes the Pod, and the console when it
// judges what the Pod may mount. The DevPod's own spec keeps the $(NAME).
package clusterenv

import (
	"encoding/json"
	"regexp"

	corev1 "k8s.io/api/core/v1"
)

// VarsAnnotation, on a DevPod: its cluster's environment as it was when
// the console last placed it — a JSON object name → value; absent where
// the DevPod declines it.
const VarsAnnotation = "devpod.io/cluster-vars"

// Vars reads the annotation (nil: none).
func Vars(annotations map[string]string) map[string]string {
	s := annotations[VarsAnnotation]
	if s == "" {
		return nil
	}
	var out map[string]string
	if json.Unmarshal([]byte(s), &out) != nil {
		return nil
	}
	return out
}

// Annotation writes vars as the annotation's value ("" for none).
func Annotation(vars []corev1.EnvVar) string {
	if len(vars) == 0 {
		return ""
	}
	m := make(map[string]string, len(vars))
	for _, v := range vars {
		m[v.Name] = v.Value
	}
	b, _ := json.Marshal(m)
	return string(b)
}

var ref = regexp.MustCompile(`\$\(([A-Za-z_][A-Za-z0-9_]*)\)`)

// Expand fills $(NAME) in s from vars; one vars does not have stays as
// written (and is then no path a machine has: what refuses it says so).
func Expand(s string, vars map[string]string) string {
	if len(vars) == 0 || s == "" {
		return s
	}
	return ref.ReplaceAllStringFunc(s, func(m string) string {
		if v, ok := vars[m[2:len(m)-1]]; ok {
			return v
		}
		return m
	})
}

// HasRef: s names a variable.
func HasRef(s string) bool { return ref.MatchString(s) }

// ExpandMounts fills the variables into spec's mounts, in place: each
// volume's host path and NFS server and export, each container's mount
// paths and sub-paths.
func ExpandMounts(spec *corev1.PodSpec, vars map[string]string) {
	if spec == nil || len(vars) == 0 {
		return
	}
	for i := range spec.Volumes {
		v := &spec.Volumes[i]
		if v.HostPath != nil {
			v.HostPath.Path = Expand(v.HostPath.Path, vars)
		}
		if v.NFS != nil {
			v.NFS.Server, v.NFS.Path = Expand(v.NFS.Server, vars), Expand(v.NFS.Path, vars)
		}
	}
	for _, cs := range [][]corev1.Container{spec.InitContainers, spec.Containers} {
		for i := range cs {
			for j := range cs[i].VolumeMounts {
				m := &cs[i].VolumeMounts[j]
				m.MountPath, m.SubPath = Expand(m.MountPath, vars), Expand(m.SubPath, vars)
			}
		}
	}
}
