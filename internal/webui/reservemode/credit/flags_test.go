// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"flag"
	"testing"
	"time"
)

// TestCreditFlags: PR #3's flag test, the mode's flags now its own.
func TestCreditFlags(t *testing.T) {
	parse := func(args ...string) func() (*Mode, error) {
		t.Helper()
		fs := flag.NewFlagSet("webui", flag.ContinueOnError)
		build := AddFlags(fs)
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		return build
	}
	if m, err := parse("--credit-weekly-grant=3")(); err != nil || m != nil {
		t.Fatalf("credit settings alone enabled the mode: %+v %v", m, err)
	}
	m, err := parse("--credit-enabled")()
	if err != nil {
		t.Fatal(err)
	}
	c := m.Rules()
	if c.PartialRatio != 0.8 || c.WeeklyGrant != 25 || c.ValidityDays != 28 || c.PriorityAdvance != 24*time.Hour || c.OpenAdvance != 2*time.Hour ||
		c.WorkingStart != 10 || c.WorkingEnd != 21 || c.DailyOpen != 18 || c.WholeUnits != 512 || c.GPUUnits != 384 || c.CPUUnits != 128 || c.OffPeakMultiplier != 0.25 || c.PartialRefundRatio != 0.75 {
		t.Fatalf("defaults: %+v", c)
	}
	m, err = parse("--credit-enabled", "--credit-whole=2", "--credit-gpu=1.75", "--credit-daily-open=17:00")()
	if err != nil || m.Rules().GPUUnits != 896 || m.Rules().DailyOpen != 17 {
		t.Fatalf("custom rules: %+v %v", m, err)
	}
	for _, invalid := range []string{"--credit-partial-ratio=0", "--credit-partial-ratio=1.01", "--credit-weekly-grant=0", "--credit-validity-days=366", "--credit-whole=1.5",
		"--credit-gpu=NaN", "--credit-working-start=11:30", "--credit-daily-open=21:00", "--credit-working-end=08:00",
		"--credit-priority-advance=1h", "--credit-open-advance=0", "--credit-full-refund-advance=-1s",
		"--credit-off-peak-multiplier=0.1", "--credit-partial-refund-ratio=1.1", "--credit-partial-refund-ratio=0.00000001"} {
		if _, err := parse("--credit-enabled", invalid)(); err == nil {
			t.Errorf("accepted %s", invalid)
		}
	}
}
