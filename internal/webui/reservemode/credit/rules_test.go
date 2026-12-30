// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
)

func TestCreditWindowsAndPrices(t *testing.T) {
	c := CreditRules{}.withDefaults()
	at := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 0, 0, 0, reservationTZ) }
	for _, tc := range []struct {
		hour, priority, open time.Time
		whole                int64
	}{
		{at(21, 10), at(20, 10), at(21, 8), 512}, // Monday
		{at(21, 20), at(20, 20), at(21, 18), 512},
		{at(21, 21), at(20, 21), at(21, 18), 128},
		{at(22, 9), at(21, 9), at(21, 18), 128},
		{at(25, 21), at(24, 18), at(25, 18), 128},
		{at(26, 20), at(24, 18), at(25, 18), 128},
		{at(26, 21), at(25, 18), at(26, 18), 128},
		{at(27, 20), at(25, 18), at(26, 18), 128},
		{at(27, 21), at(26, 18), at(27, 18), 128},
		{at(28, 9), at(26, 18), at(27, 18), 128},
		{at(28, 10), at(27, 10), at(28, 8), 512},
	} {
		h := tc.hour.UTC()
		if got := c.opens(h, true); !got.Equal(tc.priority) {
			t.Errorf("%s priority %s, want %s", tc.hour, got, tc.priority)
		}
		if got := c.opens(h, false); !got.Equal(tc.open) {
			t.Errorf("%s open %s, want %s", tc.hour, got, tc.open)
		}
		if c.price(h, "gpu") != tc.whole*3/4 || c.price(h, "cpu") != tc.whole/4 {
			t.Errorf("price at %s", tc.hour)
		}
	}
}

func TestCreditRemainingPrice(t *testing.T) {
	h := time.Date(2026, 12, 21, 12, 0, 0, 0, reservationTZ)
	for _, tc := range []struct {
		elapsed time.Duration
		want    int64
	}{
		{-time.Minute, 512}, {0, 512}, {20 * time.Minute, 341}, {30 * time.Minute, 256},
		{time.Hour - 3*time.Hour/1024, 2}, // exactly 1.5 units
		{time.Hour - 3*time.Hour/1024 + time.Nanosecond, 1},
		{time.Hour - time.Nanosecond, 1},
		{time.Hour, 0},
	} {
		if got := remainingPrice(512, h, h.Add(tc.elapsed)); got != tc.want {
			t.Errorf("elapsed %v: got %d, want %d", tc.elapsed, got, tc.want)
		}
	}
}

func TestCreditProratedCharge(t *testing.T) {
	c := CreditRules{}.withDefaults()
	for _, tc := range []struct {
		kind, old            string
		hour, minutes, hours int
		balance, cost        int64
	}{
		{"whole", "", 12, 48, 1, 102, 102}, // GPU and CPU rounded separately would cost 103
		{"whole", "", 12, 20, 2, 900, 341 + 512},
		{"whole", "", 12, 20, 2, 600, 341 + 512},
		{"gpu", "", 12, 30, 1, 512, 192},
		{"cpu", "", 12, 30, 1, 512, 64},
		{"whole", "gpu", 12, 30, 1, 512, 64}, // only the new CPU
		{"whole", "", 21, 20, 1, 512, 85},
		{"cpu", "", 21, 59, 1, 512, 1},
	} {
		h := time.Date(2026, 12, 21, tc.hour, 0, 0, 0, reservationTZ)
		now := h.Add(time.Duration(tc.minutes) * time.Minute)
		r := api.NodeReservationSpec{Start: metav1.NewTime(h), End: metav1.NewTime(h.Add(time.Duration(tc.hours) * time.Hour))}
		a := api.UserCreditSpec{
			Grants:   []api.CreditGrant{{RemainingUnits: tc.balance}},
			Bookings: []api.CreditBooking{{ResourceType: tc.kind, Reservation: r}},
		}
		b := &a.Bookings[0]
		var old *api.CreditBooking
		if tc.old != "" {
			old = &api.CreditBooking{ResourceType: tc.old, Reservation: r}
		}
		var q creditQuote
		if err := c.charge(&a, c.additions(0, b, old), now, &q); err != nil {
			t.Fatal(err)
		}
		want := min(tc.balance, tc.cost)
		var paid int64
		for _, p := range b.Payments {
			paid += p.Units
		}
		if !q.Prorated || q.CostUnits != tc.cost || q.ChargeUnits != want || (q.Channel == "priority") != (tc.balance >= tc.cost) ||
			paid != want || b.PaidUnits != want || a.TotalUsedUnits != want || balance(&a) != tc.balance-want {
			t.Errorf("%+v: quote %+v, account %+v", tc, q, a)
		}
	}
}

func TestCreditMinimumCharge(t *testing.T) {
	c := CreditRules{}.withDefaults()
	h := time.Date(2026, 12, 21, 21, 0, 0, 0, reservationTZ)
	now := h.Add(time.Hour - time.Second)
	prices := c.hours(now)[h.Hour()].Remaining
	if prices == nil || prices.WholeUnits != 1 || prices.GPUUnits != 1 || prices.CPUUnits != 1 {
		t.Fatalf("last-second prices: %+v", prices)
	}
	for _, tc := range []struct {
		available int64
		channel   string
	}{
		{0, "open"}, {1, "priority"},
	} {
		a := api.UserCreditSpec{
			Grants: []api.CreditGrant{{RemainingUnits: tc.available}},
			Bookings: []api.CreditBooking{{ResourceType: "whole", Reservation: api.NodeReservationSpec{
				Start: metav1.NewTime(h), End: metav1.NewTime(h.Add(time.Hour)),
			}}},
		}
		b := &a.Bookings[0]
		var q creditQuote
		if err := c.charge(&a, c.additions(0, b, nil), now, &q); err != nil {
			t.Fatal(err)
		}
		if q.Channel != tc.channel || q.CostUnits != 1 || q.ChargeUnits != tc.available ||
			b.PaidUnits != tc.available || a.TotalUsedUnits != tc.available || balance(&a) != 0 {
			t.Errorf("available %d: quote %+v, account %+v", tc.available, q, a)
		}
	}
}

func TestCreditProratedPerNode(t *testing.T) {
	c := CreditRules{}.withDefaults()
	h := time.Date(2026, 12, 21, 12, 0, 0, 0, reservationTZ)
	for _, tc := range []struct {
		elapsed time.Duration
		perNode int64
	}{
		{20 * time.Minute, 341}, // rounding the two nodes together would cost 683
		{time.Hour - time.Second, 1},
	} {
		a := api.UserCreditSpec{Grants: []api.CreditGrant{{RemainingUnits: 1024}}}
		var slots []creditSlot
		for i := range 2 {
			b := api.CreditBooking{ResourceType: "whole", Reservation: api.NodeReservationSpec{
				Start: metav1.NewTime(h), End: metav1.NewTime(h.Add(time.Hour)),
			}}
			a.Bookings = append(a.Bookings, b)
			slots = append(slots, c.additions(i, &b, nil)...)
		}
		var q creditQuote
		if err := c.charge(&a, slots, h.Add(tc.elapsed), &q); err != nil {
			t.Fatal(err)
		}
		if q.ChargeUnits != 2*tc.perNode || a.Bookings[0].PaidUnits != tc.perNode || a.Bookings[1].PaidUnits != tc.perNode {
			t.Errorf("elapsed %v: quote %+v, bookings %+v", tc.elapsed, q, a.Bookings)
		}
	}
}

func TestCreditGrantsAndRefunds(t *testing.T) {
	c := CreditRules{}.withDefaults()
	now := time.Date(2026, 12, 21, 0, 0, 0, 0, reservationTZ)
	a := api.UserCreditSpec{}
	first := now.AddDate(0, 0, -50)
	c.accrue(&a, first, now.Add(-time.Second))
	c.accrue(&a, first, now)
	c.accrue(&a, first, now)
	if len(a.Grants) != 4 || balance(&a) != 4*25*512 || !a.Grants[0].IssuedAt.Equal(&metav1.Time{Time: now.AddDate(0, 0, -21)}) {
		t.Fatalf("grants %+v", a.Grants)
	}
	// Exhaust an older grant partway through one hour. The remainder
	// stays refundable only in the grant that paid for it.
	a.Grants[0].RemainingUnits = 48
	a.Bookings = []api.CreditBooking{{ResourceType: "whole", Reservation: api.NodeReservationSpec{Start: metav1.NewTime(now.Add(3 * time.Hour)), End: metav1.NewTime(now.Add(4 * time.Hour))}}}
	b := &a.Bookings[0]
	q := creditQuote{}
	if err := c.charge(&a, c.additions(0, b, nil), now, &q); err != nil {
		t.Fatal(err)
	}
	if a.Grants[0].RemainingUnits != 0 || a.Grants[1].RemainingUnits != 25*512-80 || b.PaidUnits != 128 {
		t.Fatal(a)
	}
	a.Grants[0].ExpiresAt = metav1.NewTime(now)
	if got := c.refund(&a, b, nil, now); got != 80 || a.Grants[1].RemainingUnits != 25*512 {
		t.Fatalf("refund %d %+v", got, a)
	}
	if got := c.refund(&a, b, nil, now); got != 0 {
		t.Fatalf("duplicate refund %d", got)
	}
}

func TestCreditSmallBalanceRefundByHour(t *testing.T) {
	c := CreditRules{}.withDefaults()
	now := time.Date(2026, 12, 21, 18, 0, 0, 0, reservationTZ)
	for _, tc := range []struct {
		remaining, refund int64
		channel           string
	}{
		{0, 0, "open"}, {1, 0, "open"}, {120, 70, "open"}, {384, 224, "priority"},
	} {
		a := api.UserCreditSpec{Grants: []api.CreditGrant{{IssuedAt: metav1.NewTime(monday(now)), ExpiresAt: metav1.NewTime(now.AddDate(0, 0, 25)), RemainingUnits: tc.remaining}}, Bookings: []api.CreditBooking{{ResourceType: "whole", Reservation: api.NodeReservationSpec{Start: metav1.NewTime(now.Add(3 * time.Hour)), End: metav1.NewTime(now.Add(6 * time.Hour))}}}}
		b := &a.Bookings[0]
		q := creditQuote{}
		if err := c.charge(&a, c.additions(0, b, nil), now, &q); err != nil {
			t.Fatal(err)
		}
		if q.Channel != tc.channel || balance(&a) != 0 || q.ChargeUnits != tc.remaining || q.CostUnits != 384 {
			t.Fatal(q)
		}
		// Three hours, respectively started, one hour and two hours out.
		if got := c.refund(&a, b, nil, now.Add(3*time.Hour)); got != tc.refund || balance(&a) != tc.refund {
			t.Errorf("paid %d, refund %d, want %d", tc.remaining, got, tc.refund)
		}
		if got := a.TotalUsedUnits; got != tc.remaining-tc.refund {
			t.Errorf("net usage %d, want %d", got, tc.remaining-tc.refund)
		}
	}
}

func TestCreditHistoryProtectsActiveOrders(t *testing.T) {
	now := time.Date(2026, 12, 21, 18, 0, 0, 0, reservationTZ)
	a := &api.UserCredit{Spec: api.UserCreditSpec{TotalUsedUnits: 5000}}
	active := api.CreditBooking{ID: "active", Reservation: api.NodeReservationSpec{End: metav1.NewTime(now.Add(time.Hour))}}
	cancelled := api.CreditBooking{ID: "cancelled", RequestUntil: now.Add(2 * time.Hour).Unix(), Reservation: api.NodeReservationSpec{End: metav1.NewTime(now.Add(-time.Hour)), Cancelled: &api.ReservationCancel{At: metav1.NewTime(now.Add(-2 * time.Hour))}}, Status: api.NodeReservationStatus{Ended: true}}
	a.Spec.Bookings = append(a.Spec.Bookings, active, cancelled)
	for i := 0; i < 5000; i++ {
		a.Spec.Bookings = append(a.Spec.Bookings, api.CreditBooking{ID: "settled", PaidUnits: 1, Reservation: api.NodeReservationSpec{End: metav1.NewTime(now.Add(-time.Hour))}, Status: api.NodeReservationStatus{Ended: true}})
	}
	if creditFits(a) || len(a.Spec.Bookings) != 5002 || a.Spec.TotalUsedUnits != 5000 {
		t.Fatal("size check discarded records")
	}
}

func TestCreditLongCalendar(t *testing.T) {
	rules := CreditRules{}.withDefaults()
	rules.PriorityAdvance = 7 * 24 * time.Hour
	start := time.Date(2026, 12, 24, 0, 0, 0, 0, reservationTZ)
	hours := rules.hours(start.Add(23*time.Hour + 30*time.Minute))
	if len(hours) != 8*24 || !hours[7*24].PriorityAt.Equal(start) {
		t.Fatalf("missing final day of rolling window: %d hours", len(hours))
	}
}
