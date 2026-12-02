// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package schedsim

import (
	"regexp"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/defaultbinder"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/defaultpreemption"
	plfeature "k8s.io/kubernetes/pkg/scheduler/framework/plugins/feature"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/imagelocality"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/interpodaffinity"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/nodeaffinity"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/nodename"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/nodeports"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/noderesources"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/nodeunschedulable"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/nodevolumelimits"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/podtopologyspread"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/queuesort"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/schedulinggates"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/tainttoleration"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/volumebinding"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/volumerestrictions"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/volumezone"
	frameworkruntime "k8s.io/kubernetes/pkg/scheduler/framework/runtime"
)

// A cluster's scheduler is judged at its version: the plugins' feature
// switches as that version's defaults had them, and a Pod as its API server
// keeps it (fields of features off by default there are dropped). The
// versions below are those the gates went on by default (Kubernetes 1.36's
// feature list; MinDomainsInPodTopologySpread, gone from it, was beta and
// off in 1.25 and 1.26, on from 1.27).

// minor: the minor version of v ("v1.25.16", "1.36.5+orb1"); 0 for "" or
// one not read — the embedded version's behaviour.
func minor(v string) int {
	m := regexp.MustCompile(`^v?1\.(\d+)`).FindStringSubmatch(v)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// before: v is a known version older than 1.<n>.
func before(v string, n int) bool {
	m := minor(v)
	return m != 0 && m < n
}

// featuresFor: the plugins' switches at version v.
func featuresFor(v string) plfeature.Features {
	f := plfeature.NewSchedulerFeaturesFromGates(utilfeature.DefaultFeatureGate)
	f.EnableDynamicResourceAllocation = false
	f.EnableGangScheduling, f.EnableGenericWorkload, f.EnableTopologyAwareWorkloadScheduling, f.EnableWorkloadAwarePreemption = false, false, false, false
	if before(v, 26) {
		f.EnableNodeInclusionPolicyInPodTopologySpread = false
	}
	if before(v, 27) {
		f.EnableMatchLabelKeysInPodTopologySpread = false
	}
	if before(v, 29) {
		f.EnableSidecarContainers = false
	}
	if before(v, 33) {
		f.EnableInPlacePodVerticalScaling = false
	}
	if before(v, 34) {
		f.EnablePodLevelResources = false
	}
	return f
}

// registryFor: the in-tree plugins (as kube-scheduler registers them) with
// the switches of version v.
func registryFor(v string) frameworkruntime.Registry {
	fts := featuresFor(v)
	return frameworkruntime.Registry{
		imagelocality.Name:                   imagelocality.New,
		tainttoleration.Name:                 frameworkruntime.FactoryAdapter(fts, tainttoleration.New),
		nodename.Name:                        frameworkruntime.FactoryAdapter(fts, nodename.New),
		nodeports.Name:                       frameworkruntime.FactoryAdapter(fts, nodeports.New),
		nodeaffinity.Name:                    frameworkruntime.FactoryAdapter(fts, nodeaffinity.New),
		podtopologyspread.Name:               frameworkruntime.FactoryAdapter(fts, podtopologyspread.New),
		nodeunschedulable.Name:               frameworkruntime.FactoryAdapter(fts, nodeunschedulable.New),
		noderesources.Name:                   frameworkruntime.FactoryAdapter(fts, noderesources.NewFit),
		noderesources.BalancedAllocationName: frameworkruntime.FactoryAdapter(fts, noderesources.NewBalancedAllocation),
		volumebinding.Name:                   frameworkruntime.FactoryAdapter(fts, volumebinding.New),
		volumerestrictions.Name:              frameworkruntime.FactoryAdapter(fts, volumerestrictions.New),
		volumezone.Name:                      frameworkruntime.FactoryAdapter(fts, volumezone.New),
		nodevolumelimits.CSIName:             frameworkruntime.FactoryAdapter(fts, nodevolumelimits.NewCSI),
		interpodaffinity.Name:                frameworkruntime.FactoryAdapter(fts, interpodaffinity.New),
		queuesort.Name:                       queuesort.New,
		defaultbinder.Name:                   defaultbinder.New,
		defaultpreemption.Name:               frameworkruntime.FactoryAdapter(fts, defaultpreemption.New),
		schedulinggates.Name:                 frameworkruntime.FactoryAdapter(fts, schedulinggates.New),
	}
}

// AsSeenBy is pod as a cluster of version v keeps it: what its API server
// drops (a feature off by default there) dropped. pod is not changed.
func AsSeenBy(pod *corev1.Pod, v string) *corev1.Pod {
	if minor(v) == 0 {
		return pod
	}
	p := pod.DeepCopy()
	spec := &p.Spec
	for i := range spec.TopologySpreadConstraints {
		c := &spec.TopologySpreadConstraints[i]
		if before(v, 26) {
			c.NodeAffinityPolicy, c.NodeTaintsPolicy = nil, nil
		}
		if before(v, 27) {
			c.MatchLabelKeys, c.MinDomains = nil, nil
		}
	}
	if before(v, 31) && spec.Affinity != nil {
		clear := func(ts []corev1.PodAffinityTerm) {
			for i := range ts {
				ts[i].MatchLabelKeys, ts[i].MismatchLabelKeys = nil, nil
			}
		}
		clearW := func(ws []corev1.WeightedPodAffinityTerm) {
			for i := range ws {
				ws[i].PodAffinityTerm.MatchLabelKeys, ws[i].PodAffinityTerm.MismatchLabelKeys = nil, nil
			}
		}
		if a := spec.Affinity.PodAffinity; a != nil {
			clear(a.RequiredDuringSchedulingIgnoredDuringExecution)
			clearW(a.PreferredDuringSchedulingIgnoredDuringExecution)
		}
		if a := spec.Affinity.PodAntiAffinity; a != nil {
			clear(a.RequiredDuringSchedulingIgnoredDuringExecution)
			clearW(a.PreferredDuringSchedulingIgnoredDuringExecution)
		}
	}
	if before(v, 27) {
		spec.SchedulingGates = nil
	}
	if before(v, 29) {
		for i := range spec.InitContainers {
			spec.InitContainers[i].RestartPolicy = nil
		}
	}
	if before(v, 34) {
		spec.Resources = nil
	}
	return p
}
