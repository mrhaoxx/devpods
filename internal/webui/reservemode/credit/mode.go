// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

// Package credit is the reservation mode "credit" (PR #3, made a mode by
// design 2026-12-23): users book whole hours of reservable machines — all
// their cards, all their cores, or the whole machine — paying from weekly
// grants of credits that every cluster in this mode shares. Bookings,
// grants and the ledger are kept per user in a UserCredit (settled ones
// archived into UserCreditHistory shards); a booking is a permit to use
// the machine, not a cap on interactive DevPods.
package credit

import (
	"context"
	"net/http"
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

var _ reservemode.Mode = (*Mode)(nil)

func (s *Mode) Name() string            { return Name }
func (s *Mode) LimitsInteractive() bool { return false }

func (s *Mode) Start(ctx context.Context, h reservemode.Host) error {
	s.h = h
	go s.runCreditArchive(ctx, h.Leads)
	return nil
}

func (s *Mode) Routes(r reservemode.Router) {
	r.HandleFunc("GET /api/reservations/credit/account", s.handleCredits)
	r.HandleFunc("GET /api/reservations/credit/rules", s.handleRules)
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
		{Pattern: "GET /api/reservations/credit/account", Scope: "reservations:read", Summary: "Your shared credit balance and recent debits and refunds (512 units per credit)"},
		{Pattern: "GET /api/reservations/credit/rules", Scope: "", Summary: "Credit rules: grants, booking windows, the next days' hourly prices, refunds, the credit clusters you reach"},
		{Pattern: "POST /api/reservations/credit/quote", Scope: "reservations:write", Summary: "Quote a credit booking or edit without reserving"},
		{Pattern: "POST /api/reservations/credit/book", Scope: "reservations:write", Summary: "Book all targets atomically: {targets:[{cluster,node}], start, end, resourceType, purpose, requestId, quoteId?}"},
		{Pattern: "PATCH /api/reservations/credit/bookings/{id}", Scope: "reservations:write", Summary: "Change a credit booking: {start?, end?, resourceType?, purpose?, quoteId?}"},
		{Pattern: "DELETE /api/reservations/credit/bookings/{id}", Scope: "reservations:write", Summary: "Cancel (not begun) or release (under way) a credit booking, refunding what the rules return"},
		{Pattern: "GET /api/reservations/credit/history", Scope: "reservations:read", Summary: "Your credit bookings, newest first, paged (?limit=&cursor=)"},
		{Pattern: "GET /api/admin/reservations/credit/accounts", Scope: "admin:read", Summary: "Credit balances, cumulative usage and current grants by user"},
		{Pattern: "GET /api/admin/reservations/credit/users/{name}/history", Scope: "admin:read", Summary: "Credit reservation history and transactions for one user"},
	}
}

// Live: the credit bookings of cluster not yet ended, from the index (an
// error while it cannot be had: callers fail closed). Writers read the
// accounts themselves, under the lease (liveCredits).
func (s *Mode) Live(ctx context.Context, cluster string) ([]api.NodeReservation, error) {
	idx, err := s.bookingIndexForRead(ctx)
	if err != nil {
		return nil, err
	}
	return idx.live(cluster), nil
}

// Calendar: the bookings of cluster for the timeline, from the index.
func (s *Mode) Calendar(ctx context.Context, cluster string, from, to time.Time, viewer string) ([]api.NodeReservation, error) {
	idx, err := s.bookingIndexForRead(ctx)
	if err != nil {
		return nil, err
	}
	return idx.calendar(map[string]bool{cluster: true}, s.now(), from, to, viewer), nil
}

// Mine: user's bookings, from their account itself.
func (s *Mode) Mine(ctx context.Context, user string) ([]api.NodeReservation, error) {
	var a api.UserCredit
	if err := s.h.Reader().Get(ctx, client.ObjectKey{Name: user}, &a); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	return accountReservations(nil, &a), nil
}

// Decorate: what a credit booking adds to the console's view of it —
// its resource type; to its holder its order, channel and what was paid;
// to others in the console (not a token) its channel; and the holder's
// display name.
func (s *Mode) Decorate(row *api.NodeReservation, sess reservemode.Session) map[string]any {
	out := map[string]any{}
	kind := row.Annotations[creditResourceKey]
	if kind != "" {
		out["resourceType"] = kind
	}
	switch {
	case kind != "" && row.Spec.User == sess.User:
		out["bookingId"] = row.Annotations[creditIDKey]
		out["channel"] = row.Annotations[creditChannelKey]
		out["paidUnits"] = paidOf(row)
	case kind != "" && sess.Via == "":
		out["channel"] = row.Annotations[creditChannelKey]
	}
	if sess.Via == "" {
		var u api.User
		if s.h.Client() != nil && s.h.Client().Get(context.Background(), client.ObjectKey{Name: row.Spec.User}, &u) == nil {
			if name := trimmed(u.Spec.DisplayName); name != "" {
				out["displayName"] = name
			}
		}
	}
	return out
}

// EndRound: the ends of cluster's bookings are carried out under the
// writer lease, on the bookings read afresh.
func (s *Mode) EndRound(ctx context.Context, cluster string, round func(context.Context, []api.NodeReservation)) error {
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
func (s *Mode) view(nr *api.NodeReservation, sess Session) map[string]any {
	v := s.h.View(nr, sess.User)
	for k, x := range s.Decorate(nr, sess) {
		v[k] = x
	}
	return v
}
