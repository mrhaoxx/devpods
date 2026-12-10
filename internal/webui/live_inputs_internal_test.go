// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import "testing"

// TestKeepNodeLabel: a node's label is shown when the built-in list keeps
// it or an entry of --expose-node-labels names it — a key, or a prefix
// ending in * (* alone: every label).
func TestKeepNodeLabel(t *testing.T) {
	for _, c := range []struct {
		key    string
		expose []string
		want   bool
	}{
		{"nvidia.com/gpu.product", nil, true}, // built-in, no option
		{"team", nil, false},
		{"team", []string{"team"}, true}, // exact key
		{"team2", []string{"team"}, false},
		{"example.com/rack", []string{"example.com/*"}, true}, // prefix
		{"example.org/rack", []string{"example.com/*"}, false},
		{"example.com/rack", []string{"example.*/rack"}, false}, // * not at the end: exact
		{"example.*/rack", []string{"example.*/rack"}, true},
		{"team", []string{"*"}, true},                      // * alone: all
		{"nvidia.com/gpu.product", []string{"team"}, true}, // built-in kept with the option set
	} {
		if got := keepNodeLabel(c.key, c.expose); got != c.want {
			t.Errorf("keepNodeLabel(%q, %q) = %v, want %v", c.key, c.expose, got, c.want)
		}
	}
}
