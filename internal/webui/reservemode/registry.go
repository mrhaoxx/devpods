// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package reservemode

import (
	"fmt"
	"regexp"
	"slices"
)

var validName = regexp.MustCompile(`^[a-z]([a-z0-9-]*[a-z0-9])?$`)

// ValidName: whether name may be a mode's (a DNS label).
func ValidName(name string) bool {
	return len(name) <= 63 && validName.MatchString(name)
}

var builtin func() Mode

// RegisterBuiltin registers the built-in mode — the console's own
// reservations, which every console has — from its package's init.
func RegisterBuiltin(newMode func() Mode) {
	if builtin != nil {
		panic("reservemode: a second built-in mode")
	}
	builtin = newMode
}

// Builtin is a new instance of the built-in mode (nil: none registered,
// its package not linked in).
func Builtin() Mode {
	if builtin == nil {
		return nil
	}
	return builtin()
}

// Registry is a console's modes, by name. A nil Registry is an empty one.
type Registry struct {
	byName map[string]Mode
	names  []string
}

// NewRegistry takes modes of distinct, valid names.
func NewRegistry(modes ...Mode) (*Registry, error) {
	r := &Registry{byName: map[string]Mode{}}
	for _, m := range modes {
		name := m.Name()
		if !ValidName(name) {
			return nil, fmt.Errorf("reservation mode %q: a mode's name is a DNS label of at most 63 characters", name)
		}
		if _, dup := r.byName[name]; dup {
			return nil, fmt.Errorf("reservation mode %q registered twice", name)
		}
		r.byName[name] = m
		r.names = append(r.names, name)
	}
	slices.Sort(r.names)
	return r, nil
}

// Get is the mode of that name.
func (r *Registry) Get(name string) (Mode, bool) {
	if r == nil {
		return nil, false
	}
	m, ok := r.byName[name]
	return m, ok
}

// Names are the modes' names, sorted.
func (r *Registry) Names() []string {
	if r == nil {
		return nil
	}
	return slices.Clone(r.names)
}

// Modes are the modes in the order of their names.
func (r *Registry) Modes() []Mode {
	out := make([]Mode, 0, len(r.Names()))
	for _, n := range r.Names() {
		out = append(out, r.byName[n])
	}
	return out
}

// Empty: the registry has no mode.
func (r *Registry) Empty() bool { return r == nil || len(r.byName) == 0 }
