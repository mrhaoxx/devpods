// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"testing"

	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
)

type namedMode struct {
	reservemode.Mode
	name string
}

func (m namedMode) Name() string { return m.name }

// TestDefaultModeFlag: the console's default mode is "", basic or an
// enabled mode — else it does not start.
func TestDefaultModeFlag(t *testing.T) {
	none, _ := reservemode.NewRegistry()
	credit, _ := reservemode.NewRegistry(namedMode{name: "credit"})
	for _, c := range []struct {
		mode  string
		modes *reservemode.Registry
		ok    bool
	}{
		{"", nil, true}, {"basic", nil, true}, {"", none, true}, {"basic", none, true}, {"legacy", nil, false},
		{"credit", none, false}, {"credit", nil, false}, {"credit", credit, true}, {"Credit", credit, false},
	} {
		if err := checkDefaultMode(c.mode, c.modes); (err == nil) != c.ok {
			t.Errorf("checkDefaultMode(%q, %v) = %v", c.mode, c.modes.Names(), err)
		}
	}
}
