// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

// Package credit is the reservation mode "credit" (PR #3, made a mode by
// design 2026-12-23): users book whole hours of reservable machines — all
// their cards, all their cores, or the whole machine — paying from weekly
// grants of credits that every cluster in this mode shares. Bookings,
// grants and the ledger are kept per user in a UserCredit (settled ones
// archived into UserCreditHistory shards); full bookings grant access,
// partial bookings also cap the holder’s interactive resource usage.
package credit

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
)

// Name is the mode's name, the value of Cluster.spec.reservationMode.
const Name = "credit"

// Mode is the credit reservation mode.
type Mode struct {
	rules CreditRules
	h     reservemode.Host

	creditIndex      creditIndex
	creditEpochReady atomic.Bool
}

// New is the mode with these rules.
func New(r CreditRules) *Mode { return &Mode{rules: r.withDefaults()} }

var (
	_ reservemode.Mode   = (*Mode)(nil)
	_ reservemode.Cached = (*Mode)(nil)
)

func (s *Mode) Name() string            { return Name }
func (s *Mode) LimitsInteractive() bool { return false }

// Start registers the index of the bookings, and waits a little for it
// (a console then serves with credit's bookings known); it does not fail
// for it — until it is ready, credit's clusters fail closed.
func (s *Mode) Start(ctx context.Context, h reservemode.Host) error {
	s.h = h
	s.startIndex(ctx)
	s.awaitIndex(10 * time.Second)
	return nil
}

func (s *Mode) Routes(r reservemode.Router) {
	r.HandleFunc("GET /api/reservations/credit/account", s.handleCredits)
	r.HandleFunc("GET /api/reservations/credit/rules", s.handleRules)
	r.HandleFunc("GET /api/reservations/credit/available", s.handleAvailable)
	r.HandleFunc("POST /api/reservations/credit/quote", s.handleQuote)
	r.HandleFunc("POST /api/reservations/credit/book", s.handleBook)
	r.HandleFunc("PATCH /api/reservations/credit/bookings/{id}", s.handlePatch)
	r.HandleFunc("DELETE /api/reservations/credit/bookings/{id}", s.handleDelete)
	r.HandleFunc("GET /api/reservations/credit/history", s.handleHistory)
	r.HandleFunc("GET /api/admin/reservations/credit/accounts", s.handleAdminCredits)
	r.HandleFunc("GET /api/admin/reservations/credit/users/{name}/history", s.handleCreditAudit)
}

func (s *Mode) APIRoutes() []reservemode.APIRoute {
	return []reservemode.APIRoute{
		{Pattern: "GET /api/reservations/credit/account", Scope: "reservations:read", Summary: "Your credit balance, grants and transactions (512 units per credit, ?entries=live skips archived transactions)"},
		{Pattern: "GET /api/reservations/credit/rules", Scope: "", Summary: "Credit rules: grants, booking windows, the next days' hourly prices, refunds, the credit clusters you reach"},
		{Pattern: "GET /api/reservations/credit/available", Scope: "reservations:read", Summary: "Available partial Credit bookings by cluster and time (?resourceType=&quantity=&start=&end=&hours=)"},
		{Pattern: "POST /api/reservations/credit/quote", Scope: "reservations:write", Summary: "Quote a credit booking or edit without reserving"},
		{Pattern: "POST /api/reservations/credit/book", Scope: "reservations:write", Summary: "Book all targets atomically: {targets:[{cluster,node?}], start, end, resourceType, quantity?, purpose, requestId, quoteId?}"},
		{Pattern: "PATCH /api/reservations/credit/bookings/{id}", Scope: "reservations:write", Summary: "Change a credit booking: {start?, end?, resourceType?, quantity?, purpose?, quoteId?}"},
		{Pattern: "DELETE /api/reservations/credit/bookings/{id}", Scope: "reservations:write", Summary: "Cancel (not begun) or release (under way) a credit booking, refunding what the rules return"},
		{Pattern: "GET /api/reservations/credit/history", Scope: "reservations:read", Summary: "Your credit bookings with per-node transactions, newest first, paged (?limit=&cursor=)"},
		{Pattern: "GET /api/admin/reservations/credit/accounts", Scope: "admin:read", Summary: "Credit balances, cumulative usage and current grants by user"},
		{Pattern: "GET /api/admin/reservations/credit/users/{name}/history", Scope: "admin:read", Summary: "Credit reservation history and transactions for one user"},
	}
}

// Live: the credit bookings not yet ended, from the index (an error while
// it cannot be had: callers fail closed). Writers read the accounts
// themselves, under the lease (liveCredits).
func (s *Mode) Live(ctx context.Context) ([]api.NodeReservation, error) {
	idx, err := s.bookingIndexForRead(ctx)
	if err != nil {
		return nil, err
	}
	return idx.live(), nil
}

// Calendar: the bookings of clusters for the timeline, from the index.
func (s *Mode) Calendar(ctx context.Context, clusters []string, from, to time.Time, viewer string) ([]api.NodeReservation, error) {
	idx, err := s.bookingIndexForRead(ctx)
	if err != nil {
		return nil, err
	}
	in := map[string]bool{}
	for _, c := range clusters {
		in[c] = true
	}
	return idx.calendar(in, s.now(), from, to, viewer), nil
}

// Mine: user's bookings, from their account itself.
func (s *Mode) Mine(ctx context.Context, user string) ([]api.NodeReservation, error) {
	var a api.UserCredit
	if err := s.h.Reader().Get(ctx, client.ObjectKey{Name: user}, &a); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	return accountReservations(nil, &a), nil
}

// CPUOnlyNodes reports where a full CPU booking is the user's only
// active booking. A separate GPU booking on that node also grants GPU use.
func (s *Mode) CPUOnlyNodes(rows []api.NodeReservation, cluster, user string, now time.Time) map[string]bool {
	only := map[string]bool{}
	for i := range rows {
		r := &rows[i]
		if r.Spec.Cluster != cluster || r.Spec.User != user || now.Before(r.Spec.Start.Time) || !now.Before(overAt(r)) {
			continue
		}
		node := r.Spec.Node
		switch r.Annotations[creditResourceKey] {
		case "cpu":
			if _, seen := only[node]; !seen {
				only[node] = true
			}
		case "gpu", "whole":
			only[node] = false
		}
	}
	return only
}

// Decorate: what a credit booking adds to the console's view of it —
// its resource type; to its holder its order, channel and what was paid;
// and the channel and holder's display name for browser sessions and
// calendar requests with personal access tokens or the SSH CLI.
func (s *Mode) Decorate(ctx context.Context, row *api.NodeReservation, sess reservemode.Session) map[string]any {
	out := map[string]any{}
	if row.Spec.Cluster != "" {
		out["cluster"] = row.Spec.Cluster // where the console's view says none (the strip of one's own)
	}
	kind := row.Annotations[creditResourceKey]
	if kind != "" {
		out["resourceType"] = kind
		if partial(kind) {
			out["quantity"] = quantity(kind, &row.Spec)
			if s.now().Before(overAt(row)) {
				if mib := s.displayMemoryMiB(ctx, row); mib > 0 {
					out["memoryMiB"] = mib
				}
			}
		}
	}
	showDetails := sess.Via == "" || sess.CalendarDetails
	switch {
	case kind != "" && row.Spec.User == sess.User:
		out["bookingId"] = row.Annotations[creditIDKey]
		out["channel"] = row.Annotations[creditChannelKey]
		out["paidUnits"] = paidOf(row)
	case kind != "" && showDetails:
		out["channel"] = row.Annotations[creditChannelKey]
	}
	if showDetails {
		if name := s.displayName(ctx, row.Spec.User); name != "" {
			out["displayName"] = name
		}
	}
	return out
}

// displayNameKey: a holder's display name, read once per request
// (reservemode.Once) however many of their rows it shows.
type displayNameKey struct{ user string }

// displayName: user's display name ("" when none, or unread).
func (s *Mode) displayName(ctx context.Context, user string) string {
	name, _ := reservemode.Once(ctx, displayNameKey{user}, func() (string, error) {
		var u api.User
		if s.h.Client() == nil || s.h.Client().Get(ctx, client.ObjectKey{Name: user}, &u) != nil {
			return "", nil
		}
		return trimmed(u.Spec.DisplayName), nil
	})
	return name
}

// EndRound: the ends of cluster's bookings are carried out under the
// writer lease, on the bookings read afresh (not the round's rows: a
// booking may have changed since the index saw it).
func (s *Mode) EndRound(ctx context.Context, cluster string, _ []api.NodeReservation, round func(context.Context, []api.NodeReservation)) error {
	ctx, unlock, err := s.bookingWriter(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	rows, err := s.liveCredits(ctx)
	if err != nil {
		return err
	}
	round(ctx, inCluster(rows, cluster))
	return nil
}

// End records a booking's end (inside EndRound: the lease is held).
func (s *Mode) End(ctx context.Context, row *api.NodeReservation, hibernated []string, done bool) error {
	s.setCreditStatus(ctx, row, hibernated, func(st *api.NodeReservationStatus) {
		st.Ended = done
		st.HibernatedAtEnd = append(st.HibernatedAtEnd, hibernated...)
	})
	return nil
}

// Cleared: credit keeps no record of what a booking's start cleared.
func (s *Mode) Cleared(context.Context, *api.NodeReservation, []string) error { return nil }

// Round: bookings over for keptFor whose end was never carried out (the
// console offline then) are recorded as ended, with nothing hibernated, on
// the bookings read afresh under the writer lease; the grants start with
// the first cluster in credit; settled bookings are archived.
func (s *Mode) Round(ctx context.Context, expired []api.NodeReservation) {
	if slices.ContainsFunc(expired, func(nr api.NodeReservation) bool { return !nr.Status.Ended }) {
		if err := s.endExpired(ctx); err != nil {
			slog.Warn("credit expired ends", "err", err)
		}
	}
	s.ensureCreditEpoch(ctx)
	if s.creditEpochReady.Load() {
		s.archiveCredits(ctx)
	}
}

func (s *Mode) endExpired(ctx context.Context) error {
	ctx, unlock, err := s.bookingWriter(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	rows, err := s.liveCredits(ctx)
	if err != nil {
		return err
	}
	now := s.now()
	for i := range rows {
		if nr := &rows[i]; !nr.Status.Ended && now.Sub(overAt(nr)) > keptFor {
			if err := s.End(ctx, nr, nil, true); err != nil {
				return err
			}
		}
	}
	return nil
}

// ListFields: credit adds nothing to the timeline's answer.
func (s *Mode) ListFields(context.Context, []reservemode.ListCluster) map[string]any { return nil }

// LiveCached: Live is the index, an informer's.
func (s *Mode) LiveCached() bool { return true }

// Release cancels a booking now, under the writer lease.
func (s *Mode) Release(ctx context.Context, row *api.NodeReservation, by string) error {
	ctx, unlock, err := s.bookingWriter(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	return s.releaseCreditLocked(ctx, row, by)
}

// Switch: a cluster moves into or out of credit under the writer lease,
// so that no booking is judged by the mode it is leaving.
func (s *Mode) Switch(ctx context.Context, _ string, apply func(context.Context) error) error {
	ctx, unlock, err := s.bookingWriter(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	return apply(ctx)
}

func inCluster(rows []api.NodeReservation, cluster string) []api.NodeReservation {
	out := rows[:0]
	for i := range rows {
		if rows[i].Spec.Cluster == cluster {
			out = append(out, rows[i])
		}
	}
	return out
}

// the console's things, as the code from the console calls them

func (s *Mode) now() time.Time { return s.h.Now() }

// reservationRules: reservations are on wherever a mode is.
func (s *Mode) reservationRules(http.ResponseWriter) (*Mode, bool) { return s, true }
func (s *Mode) creditRules() CreditRules                           { return s.rules }

func (s *Mode) session(w http.ResponseWriter, r *http.Request) (reservemode.Session, bool) {
	return s.h.Session(w, r)
}
func (s *Mode) requireAdmin(w http.ResponseWriter, r *http.Request) (reservemode.Session, bool) {
	return s.h.RequireAdmin(w, r)
}
func (s *Mode) writeJSON(w http.ResponseWriter, status int, v any) { s.h.WriteJSON(w, status, v) }
func (s *Mode) writeErr(w http.ResponseWriter, status int, code, message string, detail any) {
	s.h.WriteError(w, status, code, message, detail)
}
func (s *Mode) writeServerErr(w http.ResponseWriter, e *serverErr) {
	s.h.WriteError(w, e.status, e.code, e.message, e.detail)
}

// inCredit: whether cluster uses this mode now, read afresh — a failed
// read never lets an uncharged booking through.
func (s *Mode) inCredit(ctx context.Context, cluster string) (bool, error) {
	mode, paused, err := s.h.ModeOf(ctx, cluster, true)
	if err != nil {
		return false, err
	}
	return !paused && mode == Name, nil
}

// view: the console's view of a booking row for sess, with credit's fields.
func (s *Mode) view(ctx context.Context, nr *api.NodeReservation, sess Session) map[string]any {
	v := s.h.View(nr, sess.User)
	for k, x := range s.Decorate(ctx, nr, sess) {
		v[k] = x
	}
	return v
}
