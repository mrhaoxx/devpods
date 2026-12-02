// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package agent

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// The cluster takes queue jobs only where its controller says it runs
// them; where homes are shared is the controller's to say too. Its word
// is taken whatever version said it.
func TestControllerCaps(t *testing.T) {
	cm := func(version, features, homes string) *corev1.ConfigMap {
		d := map[string]string{"version": version, "features": features}
		if homes != "" {
			d["sharedHomes"] = homes
		}
		return &corev1.ConfigMap{Data: d}
	}
	chart := []string{"snapshots", "jobs", "telemetry"}
	// a CI-built controller says its commit, its image is tagged otherwise:
	// its word is still taken
	if caps, homes := ControllerCaps(chart, cm("7783e5fcc08adc89cfb2aa291b4b1eda380a5f57", "jobs", "/home")); !slices.Equal(caps, chart) || homes != "/home" {
		t.Errorf("a controller whose version is not its tag: %v %q", caps, homes)
	}
	for name, c := range map[string]*corev1.ConfigMap{
		"no word from the controller (an older one)": nil,
		"a controller that does not run jobs":        cm("v0.9.48", "", ""),
	} {
		caps, homes := ControllerCaps(chart, c)
		if slices.Contains(caps, "jobs") || !slices.Contains(caps, "snapshots") || homes != "" {
			t.Errorf("%s: %v %q", name, caps, homes)
		}
	}
	// a controller that narrows users' rules about other Pods says so;
	// the agent passes it on, asked of the chart or not
	if caps, _ := ControllerCaps([]string{"snapshots"}, cm("v0.9.80", "jobs,podrules", "")); !slices.Contains(caps, "podrules") || slices.Contains(caps, "jobs") {
		t.Errorf("podrules: %v", caps)
	}
	if caps, _ := ControllerCaps(chart, cm("v0.9.48", "jobs", "")); slices.Contains(caps, "podrules") {
		t.Errorf("a controller that does not narrow them: %v", caps)
	}
	// not asked of the chart: not given
	if caps, _ := ControllerCaps([]string{"snapshots"}, cm("v0.9.48", "jobs", "")); slices.Contains(caps, "jobs") {
		t.Errorf("not enabled: %v", caps)
	}
}
