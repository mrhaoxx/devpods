// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
)

const (
	creditScale       = 512
	creditResourceKey = "devpod.io/credit-resource"
	creditIDKey       = "devpod.io/booking-id"
	creditPaidKey     = "devpod.io/paid-units"
	creditChannelKey  = "devpod.io/booking-channel"
)

// CreditRules are common to every participating cluster. Prices and
// balances are integer units. Configuration ratios are converted once
// before multiplication, never applied to balances as floats.
type CreditRules struct {
	WeeklyGrant                                         int64
	ValidityDays                                        int
	PriorityAdvance, OpenAdvance, FullRefundAdvance     time.Duration
	WorkingStart, WorkingEnd, DailyOpen                 int
	WholeUnits, GPUUnits, CPUUnits                      int64
	OffPeakMultiplier, PartialRefundRatio, PartialRatio float64
}

// withDefaults: c, or the default rules where c says none (no grant).
func (c CreditRules) withDefaults() CreditRules {
	if c.WeeklyGrant == 0 {
		ratio := c.PartialRatio
		c = CreditRules{WeeklyGrant: 25, ValidityDays: 28, PriorityAdvance: 24 * time.Hour, OpenAdvance: 2 * time.Hour, FullRefundAdvance: 2 * time.Hour, WorkingStart: 10, WorkingEnd: 21, DailyOpen: 18, WholeUnits: 512, GPUUnits: 384, CPUUnits: 128, OffPeakMultiplier: 0.25, PartialRefundRatio: 0.75, PartialRatio: ratio}
	}
	if c.PartialRatio == 0 {
		c.PartialRatio = 0.8
	}
	return c
}

func monday(t time.Time) time.Time {
	t = t.In(reservationTZ)
	return time.Date(t.Year(), t.Month(), t.Day()-int(t.Weekday()+6)%7, 0, 0, 0, 0, reservationTZ)
}

func (c CreditRules) working(h time.Time) bool {
	h = h.In(reservationTZ)
	return h.Weekday() != time.Saturday && h.Weekday() != time.Sunday && h.Hour() >= c.WorkingStart && h.Hour() < c.WorkingEnd
}

// The weekly extensions are cumulative. A night belongs to the evening
// it started, including the hours after midnight on Monday.
func (c CreditRules) opens(h time.Time, priority bool) time.Time {
	h = h.In(reservationTZ)
	day := time.Date(h.Year(), h.Month(), h.Day(), 0, 0, 0, 0, reservationTZ)
	if !priority {
		if c.working(h) {
			return h.Add(-c.OpenAdvance)
		}
		if h.Hour() < c.WorkingStart || ((h.Weekday() == time.Saturday || h.Weekday() == time.Sunday) && h.Hour() < c.WorkingEnd) {
			day = day.AddDate(0, 0, -1)
		}
		return day.Add(time.Duration(c.DailyOpen) * time.Hour)
	}
	at := h.Add(-c.PriorityAdvance)
	week := monday(h)
	if h.Weekday() == time.Monday && h.Hour() < c.WorkingStart {
		week = week.AddDate(0, 0, -7)
	}
	for i, end := range []int{5*24 + c.WorkingEnd, 6*24 + c.WorkingEnd, 7*24 + c.WorkingStart} {
		trigger := week.Add(time.Duration((3+i)*24+c.DailyOpen) * time.Hour)
		if !h.Before(trigger) && h.Before(week.Add(time.Duration(end)*time.Hour)) && trigger.Before(at) {
			at = trigger
		}
	}
	return at
}

func (c CreditRules) price(h time.Time, kind string) int64 {
	units := c.CPUUnits
	if kind == "gpu" {
		units = c.GPUUnits
	}
	if !c.working(h) {
		units = scaled(units, c.OffPeakMultiplier)
	}
	return units
}

// remainingPrice rounds the remaining fraction to the nearest ledger unit,
// with ties up and a one-unit minimum per active node-hour. The open
// channel still caps the debit at the available balance. Even the maximum
// tariff (1000 Credits) times an hour in nanoseconds fits in int64.
func remainingPrice(units int64, hour, now time.Time) int64 {
	if !now.After(hour) {
		return units
	}
	remaining := hour.Add(time.Hour).Sub(now)
	if remaining <= 0 {
		return 0
	}
	return max(1, (units*int64(remaining)+int64(time.Hour)/2)/int64(time.Hour))
}

func scaled(n int64, ratio float64) int64 {
	const scale = 1000000
	return n * int64(math.Round(ratio*scale)) / scale
}

// Accrual is lazy. A read computes the same grants as a write without
// acquiring the writer lease. Missed Mondays are included once each.
func (c CreditRules) accrue(a *api.UserCreditSpec, since, now time.Time) {
	week := monday(now)
	first := monday(since)
	if n := len(a.Grants); n > 0 {
		first = a.Grants[n-1].IssuedAt.Time.In(reservationTZ).AddDate(0, 0, 7)
	}
	a.Grants = slices.DeleteFunc(a.Grants, func(g api.CreditGrant) bool { return !now.Before(g.ExpiresAt.Time) })
	for t := week.AddDate(0, 0, -7*(c.ValidityDays/7)); !t.After(week); t = t.AddDate(0, 0, 7) {
		expires := t.AddDate(0, 0, c.ValidityDays)
		if !t.Before(first) && now.Before(expires) {
			a.Grants = append(a.Grants, api.CreditGrant{IssuedAt: metav1.NewTime(t.UTC()), ExpiresAt: metav1.NewTime(expires.UTC()), IssuedUnits: c.WeeklyGrant * creditScale, RemainingUnits: c.WeeklyGrant * creditScale})
		}
	}
}
func balance(a *api.UserCreditSpec) int64 {
	var sum int64
	for _, g := range a.Grants {
		sum += g.RemainingUnits
	}
	return sum
}

// Largest remainder allocation, ties resolved by original order.
func distributeUnits(total int64, weights []int64) []int64 {
	out := make([]int64, len(weights))
	if total == 0 {
		return out
	}
	var sum int64
	for _, v := range weights {
		sum += v
	}
	order := make([]int, len(weights))
	left := total
	for i, v := range weights {
		order[i] = i
		out[i] = total * v / sum
		left -= out[i]
	}
	if left > 0 {
		sort.SliceStable(order, func(i, j int) bool { return total*weights[order[i]]%sum > total*weights[order[j]]%sum })
		for _, i := range order[:left] {
			out[i]++
		}
	}
	return out
}

type creditSlot struct {
	index int
	hour  time.Time
	kind  string
	cost  int64
}

func creditCovers(b *api.CreditBooking, h time.Time, kind string) bool {
	return b != nil && !h.Before(b.Reservation.Start.Time) && h.Before(b.Reservation.End.Time) && (b.ResourceType == "whole" || b.ResourceType == kind)
}

func partialPrice(kind string, quantity int64) int64 {
	if kind == partialGPU {
		return quantity * (creditScale / 8)
	}
	return quantity
}

// Additions alone are charged. A conversion from GPU to whole retains
// the original GPU payments, grant dates and any open-channel discount.
func (c CreditRules) additions(index int, b, old *api.CreditBooking) []creditSlot {
	var out []creditSlot
	for h := b.Reservation.Start.Time; h.Before(b.Reservation.End.Time); h = h.Add(time.Hour) {
		if kind := b.ResourceType; partial(kind) {
			delta := quantity(kind, &b.Reservation)
			if creditCovers(old, h, kind) {
				delta -= quantity(kind, &old.Reservation)
			}
			if delta > 0 {
				out = append(out, creditSlot{index, h, kind, partialPrice(kind, delta)})
			}
			continue
		}
		for _, kind := range []string{"gpu", "cpu"} {
			if creditCovers(b, h, kind) && !creditCovers(old, h, kind) {
				out = append(out, creditSlot{index, h, kind, c.price(h, kind)})
			}
		}
	}
	return out
}

type creditQuote struct {
	Channel      string `json:"channel"`
	BalanceUnits int64  `json:"balanceUnits"`
	CostUnits    int64  `json:"costUnits"`
	ChargeUnits  int64  `json:"chargeUnits"`
	RefundUnits  int64  `json:"refundUnits"`
	Prorated     bool   `json:"prorated,omitempty"`
	QuoteID      string `json:"quoteId"`
}

func (q *creditQuote) selectChannel(available int64) {
	q.Channel = "open"
	if available >= q.CostUnits {
		q.Channel = "priority"
	}
	q.ChargeUnits = min(available, q.CostUnits)
}

func (c CreditRules) charge(a *api.UserCreditSpec, slots []creditSlot, now time.Time, q *creditQuote) error {
	if len(slots) == 0 {
		return nil
	}
	sort.SliceStable(slots, func(i, j int) bool { return slots[i].hour.Before(slots[j].hour) })
	// Price the new resources of each node-hour together. Round once for
	// a whole machine, then split its payment using the full GPU/CPU rates.
	prices := make([]int64, len(slots))
	var hourPrices []int64
	var starts []int
	for i, s := range slots {
		prices[i] = s.cost
		if i == 0 || slots[i-1].index != s.index || !slots[i-1].hour.Equal(s.hour) {
			starts = append(starts, i)
			hourPrices = append(hourPrices, 0)
		}
		hourPrices[len(hourPrices)-1] += s.cost
	}
	for i, first := range starts {
		hour := slots[first].hour
		if now.After(hour) {
			q.Prorated = true
			hourPrices[i] = remainingPrice(hourPrices[i], hour, now)
		}
		q.CostUnits += hourPrices[i]
	}
	starts = append(starts, len(slots))
	q.selectChannel(balance(a))
	priority := q.Channel == "priority"
	var at time.Time
	for _, s := range slots {
		if t := c.opens(s.hour, priority); t.After(at) {
			at = t
		}
	}
	if at.After(now) {
		channel := "开放预约"
		if priority {
			channel = "优先预约"
		}
		if at.After(slots[0].hour) {
			return fmt.Errorf("所选时段无法在开始前全部开放，请缩短时段或分开%s", channel)
		}
		return fmt.Errorf("这段时间的%s将于北京时间 %s 开放", channel, at.Format("01-02 15:04"))
	}
	// The open channel may charge less than the full order price.
	a.TotalUsedUnits += q.ChargeUnits
	grant := 0
	for k, payment := range distributeUnits(q.ChargeUnits, hourPrices) {
		first, last := starts[k], starts[k+1]
		for j, due := range distributeUnits(payment, prices[first:last]) {
			s := slots[first+j]
			b := &a.Bookings[s.index]
			b.Channel = q.Channel
			b.PaidUnits += due
			for due > 0 {
				g := &a.Grants[grant]
				n := min(due, g.RemainingUnits)
				if n > 0 {
					b.Payments = append(b.Payments, api.CreditPayment{Slot: s.hour.Unix(), Grant: g.IssuedAt.Unix(), Resource: s.kind, Units: n})
					due -= n
					g.RemainingUnits -= n
				}
				if g.RemainingUnits == 0 {
					grant++
				}
			}
		}
	}
	return nil
}

// Only payments for removed resource-hours can be returned. Apportion
// before discarding expired grant shares. Never transfer credit to a
// newer grant. A nil replacement releases the entire node.
func (c CreditRules) refund(a *api.UserCreditSpec, b, next *api.CreditBooking, now time.Time) int64 {
	removed := map[int64][]api.CreditPayment{}
	var kept []api.CreditPayment
	// On a size reduction split each hour's actual payment before applying
	// the refund percentage. Preserve grant provenance across partial edits.
	var before, after int64
	if next != nil && partial(b.ResourceType) && next.ResourceType == b.ResourceType {
		before = quantity(b.ResourceType, &b.Reservation)
		after = quantity(next.ResourceType, &next.Reservation)
	}
	paid := map[int64]int64{}
	for _, p := range b.Payments {
		if creditCovers(next, time.Unix(p.Slot, 0), p.Resource) {
			if after < before {
				sum := paid[p.Slot]
				cut := (sum+p.Units)*(before-after)/before - sum*(before-after)/before
				paid[p.Slot] += p.Units
				if cut > 0 {
					part := p
					part.Units = cut
					removed[p.Slot] = append(removed[p.Slot], part)
					p.Units -= cut
				}
			}
			if p.Units > 0 {
				kept = append(kept, p)
			}
		} else {
			removed[p.Slot] = append(removed[p.Slot], p)
		}
	}
	b.Payments = kept
	var credited int64
	for slot, parts := range removed {
		delta := time.Unix(slot, 0).Sub(now)
		if delta <= 0 {
			continue
		}
		var total int64
		weights := make([]int64, len(parts))
		for i, p := range parts {
			weights[i] = p.Units
			total += p.Units
		}
		if delta < c.FullRefundAdvance {
			total = scaled(total, c.PartialRefundRatio)
		}
		for i, n := range distributeUnits(total, weights) {
			for j, g := range a.Grants {
				if g.IssuedAt.Unix() == parts[i].Grant && now.Before(g.ExpiresAt.Time) {
					a.Grants[j].RemainingUnits += n
					credited += n
				}
			}
		}
	}
	b.PaidUnits -= credited
	a.TotalUsedUnits = max(0, a.TotalUsedUnits-credited)
	return credited
}
