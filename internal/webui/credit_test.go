// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
)

func TestCreditWindowsAndPrices(t *testing.T) {
	c := (&ReservationRules{}).creditRules()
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

func TestCreditGrantsAndRefunds(t *testing.T) {
	c := (&ReservationRules{}).creditRules()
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
	c := (&ReservationRules{}).creditRules()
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
	if !trimCreditHistory(a, now) || a.Spec.Bookings[0].ID != "active" || a.Spec.Bookings[1].ID != "cancelled" || len(a.Spec.Bookings) >= 5002 {
		t.Fatalf("retained %d rows", len(a.Spec.Bookings))
	}
	if a.Spec.TotalUsedUnits != 5000 {
		t.Fatalf("usage after size-based trim: %d", a.Spec.TotalUsedUnits)
	}
	trimCreditHistory(a, now.Add(keptFor+24*time.Hour))
	if a.Spec.TotalUsedUnits != 5000 {
		t.Fatalf("usage after time-based trim: %d", a.Spec.TotalUsedUnits)
	}
}

func TestCreditLongCalendar(t *testing.T) {
	rules := (&ReservationRules{}).creditRules()
	rules.PriorityAdvance = 7 * 24 * time.Hour
	start := time.Date(2026, 12, 24, 0, 0, 0, 0, reservationTZ)
	hours := rules.hours(start.Add(23*time.Hour + 30*time.Minute))
	if len(hours) != 8*24 || !hours[7*24].PriorityAt.Equal(start) {
		t.Fatalf("missing final day of rolling window: %d hours", len(hours))
	}
}
