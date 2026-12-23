// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

// Package basic is the console's own reservations, as a reservation mode:
// NodeReservation objects in the console's cluster, made, moved and
// released by their holders within the console's rules — first come,
// first served, overlapping allowed. Every console has it (it registers
// itself as reservemode's built-in mode); a cluster naming no mode uses it.
package basic

import (
	"context"
	"time"

	v1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
)

// Name is the mode's name.
const Name = "basic"

func init() { reservemode.RegisterBuiltin(func() reservemode.Mode { return New() }) }

// Mode is the basic reservation mode.
type Mode struct{ h reservemode.Host }

// New returns the mode, to be started by the console.
func New() *Mode { return &Mode{} }

var _ reservemode.Mode = (*Mode)(nil)

func (m *Mode) Name() string            { return Name }
func (m *Mode) LimitsInteractive() bool { return true }

func (m *Mode) Start(_ context.Context, h reservemode.Host) error {
	m.h = h
	return nil
}

func (m *Mode) Routes(r reservemode.Router) {
	r.HandleFunc("GET /api/reservations/rules", m.handleRules)
	r.HandleFunc("POST /api/reservations", m.handleCreate)
	r.HandleFunc("PATCH /api/reservations/{id}", m.handlePatch)
	r.HandleFunc("DELETE /api/reservations/{id}", m.handleDelete)
}

func (m *Mode) APIRoutes() []reservemode.APIRoute {
	return []reservemode.APIRoute{
		{Pattern: "GET /api/reservations/rules", Scope: reservemode.ScopeAny, Summary: "Reservation rules: granularity, limits, timezone"},
		{Pattern: "POST /api/reservations", Scope: "reservations:write", Summary: "Reserve a reservable node you may use: {node, start, end, user? (admins)}"},
		{Pattern: "PATCH /api/reservations/{id}", Scope: "reservations:write", Summary: "Move a reservation that has not started, or move the end of one that has: {start?, end?}"},
		{Pattern: "DELETE /api/reservations/{id}", Scope: "reservations:write", Summary: "Delete one that has not started, or end one now"},
	}
}

// Live: every NodeReservation the console keeps (of all its clusters, ended
// ones too, not being deleted), read from the API server: one just made
// counts at once.
func (m *Mode) Live(ctx context.Context) ([]v1alpha1.NodeReservation, error) { return m.list(ctx) }

// Calendar: the rows of clusters, as Live has them (the console picks the
// period and what the viewer is shown).
func (m *Mode) Calendar(ctx context.Context, clusters []string, _, _ time.Time, _ string) ([]v1alpha1.NodeReservation, error) {
	rows, err := m.list(ctx)
	if err != nil {
		return nil, err
	}
	in := map[string]bool{}
	for _, c := range clusters {
		in[c] = true
	}
	out := rows[:0]
	for i := range rows {
		if in[rows[i].Spec.Cluster] {
			out = append(out, rows[i])
		}
	}
	return out, nil
}

// Mine: user's rows, as Live has them.
func (m *Mode) Mine(ctx context.Context, user string) ([]v1alpha1.NodeReservation, error) {
	rows, err := m.list(ctx)
	if err != nil {
		return nil, err
	}
	out := rows[:0]
	for i := range rows {
		if rows[i].Spec.User == user {
			out = append(out, rows[i])
		}
	}
	return out, nil
}

// Decorate: a basic row adds nothing to the console's view of it.
func (m *Mode) Decorate(context.Context, *v1alpha1.NodeReservation, reservemode.Session) map[string]any {
	return nil
}

// EndRound: the ends are carried out on the rows the round read (they are
// the API server's, read this round).
func (m *Mode) EndRound(ctx context.Context, _ string, rows []v1alpha1.NodeReservation, round func(context.Context, []v1alpha1.NodeReservation)) error {
	round(ctx, rows)
	return nil
}

// End records what row's end hibernated, and whether it is done.
func (m *Mode) End(ctx context.Context, row *v1alpha1.NodeReservation, hibernated []string, done bool) error {
	m.setStatus(ctx, row.Name, hibernated, done, "hibernated", func(st *v1alpha1.NodeReservationStatus) {
		st.Ended = done
		st.HibernatedAtEnd = append(st.HibernatedAtEnd, hibernated...)
	})
	return nil
}

// Cleared records what row's start cleared.
func (m *Mode) Cleared(ctx context.Context, row *v1alpha1.NodeReservation, names []string) error {
	m.setStatus(ctx, row.Name, names, false, "cleared", func(st *v1alpha1.NodeReservationStatus) {
		st.Cleared = append(st.Cleared, names...)
	})
	return nil
}

// Release: one not begun is deleted; one under way is cancelled now (its
// end is then carried out as any end is).
func (m *Mode) Release(ctx context.Context, row *v1alpha1.NodeReservation, by string) error {
	return m.release(ctx, row, by, m.h.Now())
}

// Round: rows over for KeptFor go.
func (m *Mode) Round(ctx context.Context, expired []v1alpha1.NodeReservation) {
	for i := range expired {
		m.prune(ctx, expired[i].Name)
	}
}

// ListFields: by cluster, whether reservations may be of part of a machine.
func (m *Mode) ListFields(ctx context.Context, clusters []reservemode.ListCluster) map[string]any {
	partial := map[string]bool{}
	for _, c := range clusters {
		partial[c.Label] = m.h.Partial(ctx, c.Name)
	}
	return map[string]any{"partial": partial}
}

// Switch: nothing of basic's is judged by the mode a cluster is in but at
// the time of asking.
func (m *Mode) Switch(ctx context.Context, _ string, apply func(context.Context) error) error {
	return apply(ctx)
}
