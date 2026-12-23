// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package reservemode

import (
	"fmt"
	"time"
)

// Location is the zone reservation times align to and are shown in.
var Location = time.FixedZone("Asia/Shanghai", 8*3600)

// Rules are the console's reservation rules: its clock and notice, which
// every mode's rows are carried out by, and the steps and limits of the
// basic mode's reservations.
type Rules struct {
	Granularity time.Duration // starts and ends align to it
	MaxDuration time.Duration // per reservation; 0 = unlimited
	MaxAdvance  time.Duration // how far ahead a start may be; 0 = unlimited
	ClearNotice time.Duration // how long before its end a holder is warned
	Now         func() time.Time
	// Partial: reservations may be of part of a machine, in a cluster no
	// Cluster object of says (a console's own); a Cluster's
	// PartialReservations says for its own
	Partial bool
}

// Clock: the rules' now (the wall clock unless Now says).
func (ru *Rules) Clock() time.Time {
	if ru.Now != nil {
		return ru.Now()
	}
	return time.Now()
}

// Aligned: t falls on a granularity boundary of the local day.
func (ru *Rules) Aligned(t time.Time) bool {
	_, off := t.In(Location).Zone()
	return t.Nanosecond() == 0 && (t.Unix()+int64(off))%int64(ru.Granularity/time.Second) == 0
}

// SlotStart is the start of the slot holding t.
func (ru *Rules) SlotStart(t time.Time) time.Time {
	_, off := t.In(Location).Zone()
	g := int64(ru.Granularity / time.Second)
	u := t.Unix() + int64(off)
	return time.Unix(u-u%g-int64(off), 0).UTC()
}

// Validate checks a period that has not started against the rules.
func (ru *Rules) Validate(start, end time.Time) error {
	now := ru.Clock()
	switch {
	case !ru.Aligned(start) || !ru.Aligned(end):
		return fmt.Errorf("start and end must fall on %s boundaries", ru.Granularity)
	case !end.After(start):
		return fmt.Errorf("end must be after start")
	case ru.MaxDuration > 0 && end.Sub(start) > ru.MaxDuration:
		return fmt.Errorf("a reservation lasts at most %s", ru.MaxDuration)
	case start.Before(ru.SlotStart(now)):
		return fmt.Errorf("start is in the past (the earliest is the current slot)")
	case ru.MaxAdvance > 0 && start.After(now.Add(ru.MaxAdvance)):
		return fmt.Errorf("a reservation starts at most %s ahead", ru.MaxAdvance)
	}
	return nil
}

// ValidateEnd checks a new end for a reservation that has started.
func (ru *Rules) ValidateEnd(start, end time.Time) error {
	switch {
	case !ru.Aligned(end):
		return fmt.Errorf("the end must fall on a %s boundary", ru.Granularity)
	case !end.After(ru.Clock()):
		return fmt.Errorf("the end must be in the future (release it to end it now)")
	case ru.MaxDuration > 0 && end.Sub(start) > ru.MaxDuration:
		return fmt.Errorf("a reservation lasts at most %s", ru.MaxDuration)
	}
	return nil
}
