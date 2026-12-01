// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/clusterenv"
)

// A cluster's environment (the user, 2026-12-01: clusters differ a little
// — where the models are, which network card): variables an admin keeps
// with the cluster, which the console puts into what runs there — a
// DevPod's containers when it is placed, a job's ranks when they are made
// — so that what is submitted need not know where it lands. Lowest of
// all: a variable the DevPod or the job sets itself stands. An option,
// taken unless declined (spec.clusterEnv: none).

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// maxClusterEnv: how many variables a cluster's environment may have.
const maxClusterEnv = 100

// checkClusterEnv: the variables as kept — each name once, a name an
// environment takes, none that the platform says itself.
func checkClusterEnv(in []devpodv1alpha1.ClusterEnvVar) ([]devpodv1alpha1.ClusterEnvVar, *serverErr) {
	if len(in) > maxClusterEnv {
		return nil, badRequest("a cluster's environment has at most %d variables", maxClusterEnv)
	}
	out := make([]devpodv1alpha1.ClusterEnvVar, 0, len(in))
	seen := map[string]bool{}
	for _, v := range in {
		switch {
		case !envName.MatchString(v.Name) || len(v.Name) > 128:
			return nil, badRequest("%q is not a variable's name (letters, digits and _; not beginning with a digit)", v.Name)
		case seen[v.Name]:
			return nil, badRequest("%s is set twice", v.Name)
		case len(v.Value) > 4096:
			return nil, badRequest("%s: a value has at most 4096 characters", v.Name)
		}
		seen[v.Name] = true
		out = append(out, v)
	}
	return out, nil
}

// clusterEnvOf: the environment of cluster — its Cluster object's, or in
// a console of one cluster the console's own setting.
func (s *Server) clusterEnvOf(ctx context.Context, cluster string) []corev1.EnvVar {
	if !s.managesClusters() || cluster == "" {
		return s.ClusterEnv
	}
	var c devpodv1alpha1.Cluster
	if err := s.Client.Get(ctx, types.NamespacedName{Name: cluster}, &c); err != nil {
		return nil
	}
	out := make([]corev1.EnvVar, 0, len(c.Spec.Env))
	for _, v := range c.Spec.Env {
		out = append(out, corev1.EnvVar{Name: v.Name, Value: v.Value})
	}
	return out
}

// jobClusterVars: the variables a job's ranks have of ctx's cluster — none
// where it declines them (declines: its spec.clusterEnv), or ctx is of no
// cluster (nil).
func (s *Server) jobClusterVars(ctx context.Context, declines string) []corev1.EnvVar {
	if ctx == nil || declines == devpodv1alpha1.ClusterEnvNone {
		return nil
	}
	return s.clusterEnvOf(ctx, s.resCluster(ctx))
}

// putOf: what the console put into dp's containers last (its annotation).
func putOf(dp *devpodv1alpha1.DevPod) map[string]string {
	put := map[string]string{}
	_ = json.Unmarshal([]byte(dp.Annotations[devpodv1alpha1.ClusterEnvAnnotation]), &put)
	return put
}

// dropClusterEnv takes out of containers what the console put in (put):
// a variable of that name and that value, as written then. One the user
// has since given another value is theirs, and stays.
func dropClusterEnv(spec *corev1.PodSpec, put map[string]string) {
	if len(put) == 0 {
		return
	}
	for i := range spec.Containers {
		c := &spec.Containers[i]
		c.Env = slices.DeleteFunc(c.Env, func(e corev1.EnvVar) bool {
			v, ok := put[e.Name]
			return ok && e.ValueFrom == nil && e.Value == v
		})
		if len(c.Env) == 0 {
			c.Env = nil
		}
	}
}

// setClusterEnv puts vars into dp's containers — in front (what stands
// later of the same name wins, and a variable may be built on them), each
// where the container does not set it itself — after taking out what was
// put in before; none where dp declines them. It notes what it put.
func setClusterEnv(dp *devpodv1alpha1.DevPod, vars []corev1.EnvVar) {
	if dp.Spec.Pod == nil {
		return
	}
	spec := &dp.Spec.Pod.Spec
	dropClusterEnv(spec, putOf(dp))
	delete(dp.Annotations, devpodv1alpha1.ClusterEnvAnnotation)
	delete(dp.Annotations, clusterenv.VarsAnnotation)
	if dp.Spec.ClusterEnv == devpodv1alpha1.ClusterEnvNone || len(vars) == 0 {
		return
	}
	// all of them, said on the DevPod: its controller fills $(NAME) in
	// what it mounts from these
	if dp.Annotations == nil {
		dp.Annotations = map[string]string{}
	}
	dp.Annotations[clusterenv.VarsAnnotation] = clusterenv.Annotation(vars)
	put := map[string]string{}
	for i := range spec.Containers {
		c := &spec.Containers[i]
		var add []corev1.EnvVar
		for _, v := range vars {
			if !slices.ContainsFunc(c.Env, func(e corev1.EnvVar) bool { return e.Name == v.Name }) {
				add = append(add, v)
				put[v.Name] = v.Value
			}
		}
		c.Env = append(add, c.Env...)
	}
	if len(put) == 0 {
		return
	}
	b, _ := json.Marshal(put)
	if dp.Annotations == nil {
		dp.Annotations = map[string]string{}
	}
	dp.Annotations[devpodv1alpha1.ClusterEnvAnnotation] = string(b)
}

// notOfCluster: env without what is only the cluster's environment said
// again — a variable with the name and the value vars gives it. A job
// submitted from a DevPod takes its shell's environment along; what the
// shell has of its own cluster is not the job's to carry to another.
func notOfCluster(env map[string]string, vars []corev1.EnvVar) map[string]string {
	if len(vars) == 0 {
		return env
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		if !slices.ContainsFunc(vars, func(e corev1.EnvVar) bool { return e.Name == k && e.Value == v }) {
			out[k] = v
		}
	}
	return out
}

// ParseClusterEnv reads NAME=VALUE settings (the console's --cluster-env).
func ParseClusterEnv(in []string) ([]corev1.EnvVar, error) {
	var out []corev1.EnvVar
	for _, kv := range in {
		name, value, ok := strings.Cut(kv, "=")
		switch {
		case !ok:
			return nil, fmt.Errorf("--cluster-env %q: want NAME=VALUE", kv)
		case !envName.MatchString(name):
			return nil, fmt.Errorf("--cluster-env %q: %q is not a variable's name", kv, name)
		}
		out = append(out, corev1.EnvVar{Name: name, Value: value})
	}
	return out, nil
}
