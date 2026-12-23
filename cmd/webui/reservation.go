// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"flag"
	"fmt"
	"time"

	"github.com/mrhaoxx/devpod/internal/webui"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode/basic"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode/credit"
)

// reservationFlags: node reservations (reservation spec §3.1), which the
// console keeps (NodeReservation, in its own cluster) and carries out.
type reservationFlags struct {
	enabled                                       bool
	granularity, maxDuration, maxAdvance, clearBy time.Duration
	partial                                       bool
	defaultMode                                   string
	// modes: the reservation modes' flags, each building its mode (nil:
	// not enabled) after parsing
	modes []func() (reservemode.Mode, error)
}

func addReservationFlags(fs *flag.FlagSet) *reservationFlags {
	f := &reservationFlags{}
	fs.BoolVar(&f.enabled, "reservations", false, "enable node reservations (needs the NodeReservation CRD in the console's cluster; the console carries them out)")
	fs.DurationVar(&f.granularity, "reservation-granularity", 10*time.Minute, "reservation starts and ends align to this")
	fs.DurationVar(&f.maxDuration, "reservation-max-duration", 0, "longest single reservation; 0 = unlimited")
	fs.DurationVar(&f.maxAdvance, "reservation-max-advance", 336*time.Hour, "how far ahead a reservation may start; 0 = unlimited")
	fs.DurationVar(&f.clearBy, "reservation-clear-notice", 30*time.Minute, "how long before a start (or an end) the DevPods on the node are warned")
	fs.StringVar(&f.defaultMode, "reservation-default-mode", "", `the reservation mode of a cluster whose spec.reservationMode names none: "" or "basic" (the console's own reservations), or an enabled mode`)
	creditMode := credit.AddFlags(fs)
	f.modes = append(f.modes, func() (reservemode.Mode, error) {
		if m, err := creditMode(); m != nil || err != nil {
			return m, err
		}
		return nil, nil
	})
	fs.BoolVar(&f.partial, "partial-reservations", false, "reservations may be of part of a machine (cards and cores) in a cluster no Cluster object says for (a Cluster's spec.partialReservations says for its own)")
	return f
}

// build returns nil when reservations are off.
func (f *reservationFlags) build() (*webui.ReservationRules, error) {
	if !f.enabled {
		return nil, nil
	}
	if f.granularity < time.Second || f.granularity%time.Second != 0 || f.maxDuration < 0 || f.maxAdvance < 0 {
		return nil, fmt.Errorf("invalid reservation rules: granularity %s, max duration %s, max advance %s", f.granularity, f.maxDuration, f.maxAdvance)
	}
	return &webui.ReservationRules{Granularity: f.granularity, MaxDuration: f.maxDuration, MaxAdvance: f.maxAdvance, ClearNotice: f.clearBy, Partial: f.partial}, nil
}

// checkDefaultMode: the default mode is "", basic or an enabled mode.
func checkDefaultMode(mode string, modes *reservemode.Registry) error {
	if mode == "" || mode == basic.Name {
		return nil
	}
	if _, ok := modes.Get(mode); !ok {
		return fmt.Errorf("--reservation-default-mode=%s: no such reservation mode is enabled (enabled: %v)", mode, modes.Names())
	}
	return nil
}

// enabledModes: the reservation modes the flags enable (besides basic,
// which every console has).
func (f *reservationFlags) enabledModes() (*reservemode.Registry, error) {
	var on []reservemode.Mode
	for _, build := range f.modes {
		m, err := build()
		if err != nil {
			return nil, err
		}
		if m != nil {
			on = append(on, m)
		}
	}
	return reservemode.NewRegistry(on...)
}
