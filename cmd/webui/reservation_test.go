// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"flag"
	"testing"
	"time"
)

func TestCreditFlags(t *testing.T) {
	parse := func(args ...string) *reservationFlags {
		t.Helper()
		fs := flag.NewFlagSet("webui", flag.ContinueOnError)
		f := addReservationFlags(fs)
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		return f
	}
	if rules, err := parse("--credit-default-enabled").build(); err != nil || rules != nil {
		t.Fatalf("credit setting alone enabled reservations: %+v %v", rules, err)
	}
	rules, err := parse("--reservations").build()
	if err != nil {
		t.Fatal(err)
	}
	c := rules.Credit
	if c.DefaultEnabled || c.WeeklyGrant != 25 || c.ValidityDays != 28 || c.PriorityAdvance != 24*time.Hour || c.OpenAdvance != 2*time.Hour ||
		c.WorkingStart != 10 || c.WorkingEnd != 21 || c.DailyOpen != 18 || c.WholeUnits != 512 || c.GPUUnits != 384 || c.CPUUnits != 128 || c.OffPeakMultiplier != 0.25 || c.PartialRefundRatio != 0.75 {
		t.Fatalf("defaults: %+v", c)
	}
	rules, err = parse("--reservations", "--credit-default-enabled", "--credit-whole=2", "--credit-gpu=1.75", "--credit-daily-open=17:00").build()
	if err != nil || !rules.Credit.DefaultEnabled || rules.Credit.GPUUnits != 896 || rules.Credit.DailyOpen != 17 {
		t.Fatalf("custom rules: %+v %v", rules, err)
	}
	for _, invalid := range []string{"--credit-weekly-grant=0", "--credit-validity-days=366", "--credit-whole=1.5",
		"--credit-gpu=NaN", "--credit-working-start=11:30", "--credit-daily-open=21:00", "--credit-working-end=08:00",
		"--credit-priority-advance=1h", "--credit-open-advance=0", "--credit-full-refund-advance=-1s",
		"--credit-off-peak-multiplier=0.1", "--credit-partial-refund-ratio=1.1", "--credit-partial-refund-ratio=0.00000001"} {
		if _, err := parse("--reservations", invalid).build(); err == nil {
			t.Errorf("accepted %s", invalid)
		}
	}
}
