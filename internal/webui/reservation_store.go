// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/audit/store"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
)

// The reservations are those of the console's modes (modes.go): the
// built-in one's NodeReservation objects in the console's own cluster, and
// each enabled mode's.

// resCluster: the cluster the request is about, as reservations name it.
func (s *Server) resCluster(ctx context.Context) string { return s.kc(ctx).Name }

// readReservationsOnce: ctx in which the reservations are read at most
// once (at the first asking). For what only reads: something that makes
// or changes a reservation reads them afresh each time.
func readReservationsOnce(ctx context.Context) context.Context { return reservemode.ReadOnce(ctx) }

// readReservationsAfresh: ctx in which they are read anew at each asking,
// whatever ctx had read.
func readReservationsAfresh(ctx context.Context) context.Context { return reservemode.Afresh(ctx) }

// nodeReservationsKey: what nodeReservations read, once per ctx.
type nodeReservationsKey struct{}

// nodeReservations: every reservation of the console's modes (of all its
// clusters), not being deleted — as ctx has read them already
// (readReservationsOnce), else afresh. The slice is the caller's own.
func (s *Server) nodeReservations(ctx context.Context) ([]devpodv1alpha1.NodeReservation, error) {
	all, err := reservemode.Once(ctx, nodeReservationsKey{}, func() ([]devpodv1alpha1.NodeReservation, error) { return s.withModes(ctx) })
	return slices.Clone(all), err
}

// keptFor: how long an ended or cancelled reservation is kept (the
// 预约管理 page lists them; then its mode lets it go); its history stays in
// the audit store, when there is one.
const keptFor = reservemode.KeptFor

// reservationHistory writes what happened to nr into the audit store,
// when there is one (best effort: the reservation itself is the record
// that counts).
func (s *Server) reservationHistory(ctx context.Context, nr *devpodv1alpha1.NodeReservation, event string, detail ...string) {
	if s.Audit == nil || s.Audit.Store == nil {
		return
	}
	row := store.ReservationEventRow{
		TS: time.Now().UTC(), Cluster: nr.Spec.Cluster, ID: nr.Name, Node: nr.Spec.Node, User: nr.Spec.User,
		Start: nr.Spec.Start.Time.UTC(), End: nr.Spec.End.Time.UTC(), Event: event, Detail: strings.Join(detail, " "),
		Purpose: nr.Spec.Purpose, GPU: -1, CPU: -1, // the whole machine
	}
	if !isWhole(nr) {
		a := reservedOf(nr, amount{})
		row.GPU, row.CPU = int32(a.GPU), float64(a.CPU)/1000
	}
	if nr.Spec.Cancelled != nil {
		row.CancelledBy = nr.Spec.Cancelled.By
	}
	if err := s.Audit.Store.InsertReservationEvent(context.WithoutCancel(ctx), row); err != nil {
		slog.Warn("reservation_history", "reservation", nr.Name, "event", event, "err", err)
	}
}
