// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"context"
	"flag"
	"fmt"
	"math"
	"time"
)

// AddFlags adds the credit mode's flags to fs; the function it returns
// builds the mode after parsing — nil when --credit-enabled is not set.
func AddFlags(fs *flag.FlagSet) func() (*Mode, error) {
	f := &flags{}
	c := &f.rules
	fs.BoolVar(&f.enabled, "credit-enabled", false, "enable the credit reservation mode (clusters choose it by spec.reservationMode=credit, or --reservation-default-mode=credit)")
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
	fs.Float64Var(&c.PartialRatio, "credit-partial-ratio", 0.8, "fraction of allocatable CPU and memory for partial bookings")
	fs.Float64Var(&c.PartialRefundRatio, "credit-partial-refund-ratio", 0.75, "fraction refunded shortly before a reserved hour")
	return func() (*Mode, error) {
		if !f.enabled {
			return nil, nil
		}
		if err := f.validate(); err != nil {
			return nil, err
		}
		return New(f.rules), nil
	}
}

type flags struct {
	enabled                       bool
	rules                         CreditRules
	whole, gpu, cpu               float64
	workStart, workEnd, dailyOpen string
}

// validate: all prices, including off-peak prices, must be representable
// in the ledger's integer units; an invalid schedule is refused before
// serving.
func (f *flags) validate() error {
	c := &f.rules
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
	if !(c.PartialRatio > 0 && c.PartialRatio <= 1 && c.OffPeakMultiplier > 0 && c.OffPeakMultiplier <= 1 && c.PartialRefundRatio > 0 && c.PartialRefundRatio <= 1) {
		return fmt.Errorf("credit price multiplier and refund ratio must be greater than 0 and at most 1")
	}
	const scale = 1_000_000 // must match the precision of scaled
	for _, ratio := range []float64{c.PartialRatio, c.OffPeakMultiplier, c.PartialRefundRatio} {
		if math.Round(ratio*scale)/scale != ratio {
			return fmt.Errorf("credit ratios may have at most six decimal places")
		}
	}
	multiplier := int64(math.Round(c.OffPeakMultiplier * scale))
	for _, p := range []struct {
		price float64
		units *int64
	}{{f.whole, &c.WholeUnits}, {f.gpu, &c.GPUUnits}, {f.cpu, &c.CPUUnits}} {
		units := p.price * creditScale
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

// ArchiveAccount archives user's settled bookings now, as the archive
// loop would (tests; an operator's nudge).
func (s *Mode) ArchiveAccount(ctx context.Context, user string) error {
	return s.archiveAccount(ctx, user)
}

// Rules are the mode's rules.
func (s *Mode) Rules() CreditRules { return s.rules }
