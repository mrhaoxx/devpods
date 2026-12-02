// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package schedsim

import (
	"fmt"
	"slices"

	configv1 "k8s.io/kube-scheduler/config/v1"
	"k8s.io/kubernetes/pkg/scheduler/apis/config"
	"k8s.io/kubernetes/pkg/scheduler/apis/config/scheme"
)

// The plugins whose scores are used: those of rules a Pod writes. The
// scheduler's resource scoring is not (the queue packs by its own rule).
var scorePlugins = []string{"InterPodAffinity", "PodTopologySpread", "NodeAffinity", "TaintToleration"}

// Never run: dynamic resources (not simulated) and the workload-aware
// plugins (gangs are the queue's).
var offPlugins = []string{"DynamicResources", "GangScheduling", "TopologyAware", "PodGroupPodsCount", "NodeDeclaredFeatures"}

// staticFilters: the filters that read no other Pod.
var staticFilters = []string{"NodeName", "NodeUnschedulable", "TaintToleration", "NodeAffinity", "NodeResourcesFit"}

// profiles: the default scheduler's profile as kube-scheduler defaults it,
// with the scores and plugins above — and its static part.
func profiles() (full, static *config.KubeSchedulerProfile, err error) {
	var v configv1.KubeSchedulerConfiguration
	scheme.Scheme.Default(&v)
	var cfg config.KubeSchedulerConfiguration
	if err := scheme.Scheme.Convert(&v, &cfg, nil); err != nil {
		return nil, nil, fmt.Errorf("the scheduler's default configuration: %w", err)
	}
	if len(cfg.Profiles) == 0 {
		return nil, nil, fmt.Errorf("the scheduler's default configuration has no profile")
	}
	full = cfg.Profiles[0].DeepCopy()
	weight := map[string]int32{}
	for _, p := range full.Plugins.MultiPoint.Enabled {
		weight[p.Name] = p.Weight
	}
	for _, set := range extensionPoints(full.Plugins) {
		set.Enabled = slices.DeleteFunc(set.Enabled, func(p config.Plugin) bool { return slices.Contains(offPlugins, p.Name) })
	}
	full.Plugins.Score.Disabled = []config.Plugin{{Name: "*"}}
	full.Plugins.Score.Enabled = nil
	for _, name := range scorePlugins {
		full.Plugins.Score.Enabled = append(full.Plugins.Score.Enabled, config.Plugin{Name: name, Weight: weight[name]})
	}
	// spread: only the constraints a Pod writes (the system's defaults read
	// Services and ReplicaSets, and only ever score)
	for i := range full.PluginConfig {
		if a, ok := full.PluginConfig[i].Args.(*config.PodTopologySpreadArgs); ok {
			a.DefaultingType = config.ListDefaulting
			a.DefaultConstraints = nil
		}
	}

	static = full.DeepCopy()
	for _, set := range extensionPoints(static.Plugins) {
		set.Enabled = slices.DeleteFunc(set.Enabled, func(p config.Plugin) bool { return !slices.Contains(staticFilters, p.Name) })
	}
	static.Plugins.MultiPoint.Enabled = nil
	for _, name := range staticFilters {
		static.Plugins.MultiPoint.Enabled = append(static.Plugins.MultiPoint.Enabled, config.Plugin{Name: name})
	}
	static.Plugins.MultiPoint.Enabled = append(static.Plugins.MultiPoint.Enabled,
		config.Plugin{Name: "PrioritySort"}, config.Plugin{Name: "DefaultBinder"})
	static.Plugins.Score = config.PluginSet{Disabled: []config.Plugin{{Name: "*"}}}
	return full, static, nil
}

// extensionPoints: every plugin set of ps.
func extensionPoints(ps *config.Plugins) []*config.PluginSet {
	return []*config.PluginSet{&ps.PreEnqueue, &ps.QueueSort, &ps.PreFilter, &ps.Filter, &ps.PostFilter, &ps.PreScore, &ps.Score,
		&ps.Reserve, &ps.Permit, &ps.PreBind, &ps.Bind, &ps.PostBind, &ps.MultiPoint}
}
