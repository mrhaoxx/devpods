// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package schedsim

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Slim is a cache transform: a Pod as scheduling reads it — its name,
// namespace, UID, labels, owner references, the node and the phase, and
// of its spec the requests, ports, affinity, tolerations, spread, volumes,
// overhead, priority and readiness gates. Commands, environment,
// annotations, managed fields and container statuses are dropped (a
// cluster's every Pod is kept this way). Anything else passes as it is.
func Slim(obj any) (any, error) {
	p, ok := obj.(*corev1.Pod)
	if !ok {
		return obj, nil
	}
	out := &corev1.Pod{
		TypeMeta: p.TypeMeta,
		ObjectMeta: metav1.ObjectMeta{Name: p.Name, Namespace: p.Namespace, UID: p.UID, Labels: p.Labels, OwnerReferences: p.OwnerReferences,
			ResourceVersion: p.ResourceVersion, DeletionTimestamp: p.DeletionTimestamp, CreationTimestamp: p.CreationTimestamp},
		Spec: corev1.PodSpec{
			NodeName: p.Spec.NodeName, NodeSelector: p.Spec.NodeSelector, Affinity: p.Spec.Affinity, Tolerations: p.Spec.Tolerations,
			TopologySpreadConstraints: p.Spec.TopologySpreadConstraints, Volumes: p.Spec.Volumes, Overhead: p.Spec.Overhead,
			Priority: p.Spec.Priority, PriorityClassName: p.Spec.PriorityClassName, SchedulerName: p.Spec.SchedulerName,
			SchedulingGates: p.Spec.SchedulingGates, HostNetwork: p.Spec.HostNetwork, Resources: p.Spec.Resources, RuntimeClassName: p.Spec.RuntimeClassName,
			Containers: slimContainers(p.Spec.Containers), InitContainers: slimContainers(p.Spec.InitContainers),
		},
		Status: corev1.PodStatus{Phase: p.Status.Phase, NominatedNodeName: p.Status.NominatedNodeName, Conditions: p.Status.Conditions,
			Resize: p.Status.Resize},
	}
	return out, nil
}

func slimContainers(cs []corev1.Container) []corev1.Container {
	if cs == nil {
		return nil
	}
	out := make([]corev1.Container, len(cs))
	for i, c := range cs {
		out[i] = corev1.Container{Name: c.Name, Image: c.Image, Resources: c.Resources, Ports: c.Ports, RestartPolicy: c.RestartPolicy,
			VolumeMounts: c.VolumeMounts}
	}
	return out
}
