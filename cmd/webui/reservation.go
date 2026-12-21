// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"flag"
	"fmt"
	"math"
	"time"

	"github.com/mrhaoxx/devpod/internal/webui"
)

// reservationFlags: node reservations (reservation spec §3.1), which the
// console keeps (NodeReservation, in its own cluster) and carries out.
type reservationFlags struct {
	enabled                                       bool
	granularity, maxDuration, maxAdvance, clearBy time.Duration
	partial                                       bool
	credit                                        webui.CreditRules
	whole, gpu, cpu                               float64
	workStart, workEnd, dailyOpen                 string
}

func addReservationFlags(fs *flag.FlagSet) *reservationFlags {
	f := &reservationFlags{}
	fs.BoolVar(&f.enabled, "reservations", false, "enable node reservations (needs the NodeReservation CRD in the console's cluster; the console carries them out)")
	fs.DurationVar(&f.granularity, "reservation-granularity", 10*time.Minute, "reservation starts and ends align to this")
	fs.DurationVar(&f.maxDuration, "reservation-max-duration", 0, "longest single reservation; 0 = unlimited")
	fs.DurationVar(&f.maxAdvance, "reservation-max-advance", 336*time.Hour, "how far ahead a reservation may start; 0 = unlimited")
	fs.DurationVar(&f.clearBy, "reservation-clear-notice", 30*time.Minute, "how long before a start (or an end) the DevPods on the node are warned")
	fs.BoolVar(&f.partial, "partial-reservations", false, "reservations may be of part of a machine (cards and cores) in a cluster no Cluster object says for (a Cluster's spec.partialReservations says for its own)")
	c := &f.credit
	fs.BoolVar(&c.DefaultEnabled, "credit-default-enabled", false, "use credit reservations unless a cluster overrides this")
	fs.Int64Var(&c.WeeklyGrant, "credit-weekly-grant", 25, "credits granted each Monday, shared across credit clusters")
	fs.IntVar(&c.ValidityDays, "credit-validity-days", 28, "number of days each grant stays valid")
	fs.DurationVar(&c.PriorityAdvance, "credit-priority-advance", 24*time.Hour, "normal booking lead time with sufficient credits")
	fs.DurationVar(&c.OpenAdvance, "credit-open-advance", 2*time.Hour, "working-hour booking lead time with insufficient credits")
	fs.DurationVar(&c.FullRefundAdvance, "credit-full-refund-advance", 2*time.Hour, "minimum lead time for a full refund per hour")
	fs.StringVar(&f.workStart, "credit-working-start", "10:00", "first working hour, Asia/Shanghai")
	fs.StringVar(&f.workEnd, "credit-working-end", "21:00", "first off-peak hour, Asia/Shanghai")
	fs.StringVar(&f.dailyOpen, "credit-daily-open", "18:00", "daily off-peak booking window opens, Asia/Shanghai")
	fs.Float64Var(&f.whole, "credit-whole", 1, "working-hour price for a whole machine")
	fs.Float64Var(&f.gpu, "credit-gpu", 0.75, "working-hour price for all GPUs")
	fs.Float64Var(&f.cpu, "credit-cpu", 0.25, "working-hour price for all CPUs")
	fs.Float64Var(&c.OffPeakMultiplier, "credit-off-peak-multiplier", 0.25, "price multiplier at night and on weekends")
	fs.Float64Var(&c.PartialRefundRatio, "credit-partial-refund-ratio", 0.75, "fraction refunded shortly before a reserved hour")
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
	if err := f.validateCredit(); err != nil {
		return nil, err
	}
	return &webui.ReservationRules{Credit: f.credit, Granularity: f.granularity, MaxDuration: f.maxDuration, MaxAdvance: f.maxAdvance, ClearNotice: f.clearBy, Partial: f.partial}, nil
}

// All prices, including off-peak prices, must be representable in the
// ledger's integer units. Reject an invalid schedule before serving.
func (f *reservationFlags) validateCredit() error {
	c := &f.credit
	if c.WeeklyGrant < 1 || c.WeeklyGrant > 1_000_000 || c.ValidityDays < 1 || c.ValidityDays > 365 {
		return fmt.Errorf("credit grants must be 1–1000000 points and valid for 1–365 days")
	}
	if c.OpenAdvance <= 0 || c.PriorityAdvance < c.OpenAdvance || c.PriorityAdvance > 365*24*time.Hour || c.FullRefundAdvance <= 0 {
		return fmt.Errorf("credit lead times must be positive and open <= priority <= 365 days")
	}
	for _, v := range []struct {
		clock string
		hour  *int
	}{{f.workStart, &c.WorkingStart}, {f.workEnd, &c.WorkingEnd}, {f.dailyOpen, &c.DailyOpen}} {
		t, err := time.Parse("15:04", v.clock)
		if err != nil || t.Minute() != 0 {
			return fmt.Errorf("credit time %q must be a whole hour in HH:00 format", v.clock)
		}
		*v.hour = t.Hour()
	}
	if c.WorkingStart >= c.WorkingEnd || c.DailyOpen >= c.WorkingEnd {
		return fmt.Errorf("working start and daily opening must precede working end")
	}
	if !(c.OffPeakMultiplier > 0 && c.OffPeakMultiplier <= 1 && c.PartialRefundRatio > 0 && c.PartialRefundRatio <= 1) {
		return fmt.Errorf("credit price multiplier and refund ratio must be greater than 0 and at most 1")
	}
	const scale = 1_000_000 // must match the precision of webui.scaled
	for _, ratio := range []float64{c.OffPeakMultiplier, c.PartialRefundRatio} {
		if math.Round(ratio*scale)/scale != ratio {
			return fmt.Errorf("credit ratios may have at most six decimal places")
		}
	}
	multiplier := int64(math.Round(c.OffPeakMultiplier * scale))
	for _, p := range []struct {
		price float64
		units *int64
	}{{f.whole, &c.WholeUnits}, {f.gpu, &c.GPUUnits}, {f.cpu, &c.CPUUnits}} {
		units := p.price * 512
		if !(p.price > 0 && p.price <= 1000 && math.Trunc(units) == units && int64(units)*multiplier%scale == 0) {
			return fmt.Errorf("credit price %g must be in (0,1000] and a multiple of 1/512 point including off-peak", p.price)
		}
		*p.units = int64(units)
	}
	if c.GPUUnits+c.CPUUnits != c.WholeUnits {
		return fmt.Errorf("whole machine price must equal GPU plus CPU price")
	}
	return nil
}
