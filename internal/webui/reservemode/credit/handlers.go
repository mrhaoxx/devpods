// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"time"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// The handlers PR #3 had in the console's reservation routes, as credit's
// own: its rules, changing, cancelling and listing one's bookings.

// creditHour: one hour of the calendar with its opening times and prices
// (whole-machine bookings pay both resource prices).
type creditHour struct {
	Start      time.Time `json:"start"`
	Working    bool      `json:"working"`
	PriorityAt time.Time `json:"priorityAt"`
	OpenAt     time.Time `json:"openAt"`
	creditPrices
	Remaining *creditPrices `json:"remaining,omitempty"`
}

type creditPrices struct {
	GPUUnits   int64 `json:"gpuUnits"`
	CPUUnits   int64 `json:"cpuUnits"`
	WholeUnits int64 `json:"wholeUnits"`
}

// hours: the calendar's hours from today's midnight — the weekly
// extensions, and the whole last day of a longer priority window.
func (c CreditRules) hours(now time.Time) []creditHour {
	y, m, d := now.In(reservationTZ).Date()
	midnight := time.Date(y, m, d, 0, 0, 0, 0, reservationTZ)
	days := max(4, 1+int((now.Sub(midnight)+c.PriorityAdvance)/(24*time.Hour)))
	hours := make([]creditHour, days*24)
	for i := range hours {
		h := midnight.Add(time.Duration(i) * time.Hour)
		gpu, cpu := c.price(h, "gpu"), c.price(h, "cpu")
		hours[i] = creditHour{Start: h, Working: c.working(h), PriorityAt: c.opens(h, true), OpenAt: c.opens(h, false),
			creditPrices: creditPrices{GPUUnits: gpu, CPUUnits: cpu, WholeUnits: gpu + cpu}}
		if now.After(h) && now.Before(h.Add(time.Hour)) {
			hours[i].Remaining = &creditPrices{
				GPUUnits:   remainingPrice(gpu, h, now),
				CPUUnits:   remainingPrice(cpu, h, now),
				WholeUnits: remainingPrice(gpu+cpu, h, now),
			}
		}
	}
	return hours
}

// handleRules serves GET /api/reservations/credit/rules.
func (s *Mode) handleRules(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.session(w, r)
	if !ok {
		return
	}
	in, err := s.h.ClustersInMode(r.Context(), Name)
	if err != nil {
		s.writeServerErr(w, creditUnavailable(err))
		return
	}
	// those they are shown, or hold bookings in; never one their token
	// does not reach
	mine, err := s.Mine(r.Context(), sess.User)
	if err != nil {
		s.writeServerErr(w, creditUnavailable(err))
		return
	}
	clusters := []string{}
	for _, c := range in {
		held := slices.ContainsFunc(mine, func(nr api.NodeReservation) bool { return nr.Spec.Cluster == c })
		if s.h.Reaches(r.Context(), sess, c) && (held || s.h.Shown(r.Context(), sess, c)) {
			clusters = append(clusters, c)
		}
	}
	slices.Sort(clusters)
	now, credit := s.now(), s.rules
	s.writeJSON(w, http.StatusOK, map[string]any{
		"creditPolicy": map[string]any{
			"partialRatio":           credit.PartialRatio,
			"weeklyUnits":            credit.WeeklyGrant * creditScale,
			"validityDays":           credit.ValidityDays,
			"priorityAdvanceSeconds": int64(credit.PriorityAdvance / time.Second),
			"openAdvanceSeconds":     int64(credit.OpenAdvance / time.Second),
			"workingStart":           credit.WorkingStart,
			"workingEnd":             credit.WorkingEnd,
			"dailyOpen":              credit.DailyOpen,
		},
		"creditHours":              credit.hours(now),
		"creditFullRefundSeconds":  int64(credit.FullRefundAdvance / time.Second),
		"creditPartialRefundRatio": credit.PartialRefundRatio,
		"creditGranularitySeconds": 3600,
		"timezone":                 reservationTZ.String(),
		"now":                      now.UTC(),
		"clusters":                 clusters,
	})
}

// ownBooking: the booking {id} of the request, in a cluster now in credit,
// the caller's or one they may manage, and not over.
func (s *Mode) ownBooking(w http.ResponseWriter, r *http.Request, sess Session, now time.Time) (*api.NodeReservation, bool) {
	ctx := r.Context()
	nr, err := s.creditByID(ctx, r.PathValue("id"))
	if err != nil {
		s.writeServerErr(w, creditUnavailable(err))
		return nil, false
	}
	if nr != nil && !slices.Contains(s.h.Clusters(ctx, sess), nr.Spec.Cluster) {
		nr = nil // of a cluster the request (its path, its token) does not cover
	}
	if nr != nil {
		in, err := s.inCredit(ctx, nr.Spec.Cluster)
		if err != nil {
			s.writeServerErr(w, creditUnavailable(err))
			return nil, false
		}
		if !in {
			nr = nil // its cluster has left credit: its bookings are not there
		}
	}
	if nr == nil {
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "no such reservation", nil)
		return nil, false
	}
	if nr.Spec.User != sess.User && !s.h.MayManage(ctx, sess, nr.Spec.Cluster, nr.Spec.Node) {
		s.writeErr(w, http.StatusForbidden, "FORBIDDEN", "this is someone else's reservation", nil)
		return nil, false
	}
	if !now.Before(overAt(nr)) {
		s.writeErr(w, http.StatusConflict, "RESERVATION_OVER", "this reservation is already over", nil)
		return nil, false
	}
	return nr, true
}

// handlePatch serves PATCH /api/reservations/credit/bookings/{id}
// {start?, end?, resourceType?, quantity?, purpose?, quoteId?}.
func (s *Mode) handlePatch(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.session(w, r)
	if !ok {
		return
	}
	var req struct {
		Start        *time.Time `json:"start"`
		End          *time.Time `json:"end"`
		Purpose      *string    `json:"purpose"`
		GPU          *int       `json:"gpu"`
		CPU          *float64   `json:"cpu"`
		Whole        *bool      `json:"whole"`
		ResourceType string     `json:"resourceType"`
		Quantity     *int64     `json:"quantity,omitempty"`
		QuoteID      string     `json:"quoteId"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || (req.Quantity == nil && req.Start == nil && req.End == nil && req.Purpose == nil && req.GPU == nil && req.CPU == nil && req.Whole == nil && req.ResourceType == "") {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "send start, end, purpose, quantity and / or the resource type", nil)
		return
	}
	if req.GPU != nil || req.CPU != nil || req.Whole != nil {
		s.writeServerErr(w, badRequest("请仅选择资源类型"))
		return
	}
	if req.Purpose != nil {
		if _, err := validPurpose(*req.Purpose); err != nil {
			s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", err.Error(), nil)
			return
		}
	}
	r, done := s.bookingWrite(w, r)
	if done == nil {
		return
	}
	defer done()
	nr, ok := s.ownBooking(w, r, sess, s.now())
	if !ok {
		return
	}
	order := creditOrder{Targets: []creditTarget{{nr.Spec.Cluster, nr.Spec.Node}}, ID: nr.Name, User: nr.Spec.User, ResourceType: req.ResourceType, Quantity: req.Quantity, Purpose: req.Purpose, QuoteID: req.QuoteID}
	if req.Start != nil {
		order.Start = *req.Start
	}
	if req.End != nil {
		order.End = *req.End
	}
	s.processCredit(w, r, sess, order, false, true)
}

// handleDelete serves DELETE /api/reservations/credit/bookings/{id}: one
// not begun is cancelled, one under way released, refunding what the rules
// return. ?expectedStart=&expectedEnd=&expectedPhase=&expectedResourceType=
// refuses it when the booking is no longer what the caller was shown.
func (s *Mode) handleDelete(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.session(w, r)
	if !ok {
		return
	}
	r, done := s.bookingWrite(w, r)
	if done == nil {
		return
	}
	defer done()
	now := s.now()
	nr, ok := s.ownBooking(w, r, sess, now)
	if !ok {
		return
	}
	// a cancellation dialog can outlive an edit or the start of a booking:
	// what was shown is compared under the lease
	if q := r.URL.Query(); q.Has("expectedPhase") {
		start, startErr := time.Parse(time.RFC3339, q.Get("expectedStart"))
		end, endErr := time.Parse(time.RFC3339, q.Get("expectedEnd"))
		phase, _ := s.h.View(nr, sess.User)["phase"].(string)
		qtyChanged := q.Has("expectedQuantity") && q.Get("expectedQuantity") != strconv.FormatInt(quantity(nr.Annotations[creditResourceKey], &nr.Spec), 10)
		if qtyChanged || startErr != nil || endErr != nil || !nr.Spec.Start.Time.Equal(start) || !overAt(nr).Equal(end) ||
			phase != q.Get("expectedPhase") || nr.Annotations[creditResourceKey] != q.Get("expectedResourceType") {
			s.writeErr(w, http.StatusConflict, "RESERVATION_CHANGED", "预约时段、资源或状态已变化，请重新确认", nil)
			return
		}
	}
	if err := s.releaseCreditLocked(r.Context(), nr, sess.User); err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleHistory serves GET /api/reservations/credit/history: the caller's
// bookings of the clusters now in credit, newest first, ten a page.
func (s *Mode) handleHistory(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.session(w, r)
	if !ok {
		return
	}
	in, err := s.h.ClustersInMode(r.Context(), Name)
	if err != nil {
		s.writeServerErr(w, creditUnavailable(err))
		return
	}
	modes := map[string]bool{}
	for _, c := range in {
		modes[c] = true
	}
	s.creditHistoryPage(w, r, sess, sess.User, modes)
}
