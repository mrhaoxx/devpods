// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	coordination "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// The first actual activation starts accrual. Legacy writes also acquire
// the writer lease, so its creation timestamp is not an activation date.
func (s *Server) creditEpochKey() types.NamespacedName {
	return s.leaseKey("devpod-credit-epoch")
}

func (s *Server) ensureCreditEpoch(ctx context.Context) {
	if s.Reservations == nil || s.creditEpochReady.Load() {
		return
	}
	enabled := s.Clusters == nil && s.Reservations.Credit.DefaultEnabled
	if s.Clusters != nil {
		var cs api.ClusterList
		if err := s.Reader.List(ctx, &cs); err != nil {
			return
		}
		for _, c := range cs.Items {
			if s.creditMode(c.Spec.CreditReservations) {
				enabled = true
				break
			}
		}
	}
	if !enabled {
		return
	}
	key := s.creditEpochKey()
	lease := &coordination.Lease{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}}
	if err := s.Client.Create(ctx, lease); err == nil || apierrors.IsAlreadyExists(err) {
		s.creditEpochReady.Store(true)
	}
}

func (s *Server) creditEpoch(ctx context.Context, now time.Time) (time.Time, error) {
	var lease coordination.Lease
	if err := s.Reader.Get(ctx, s.creditEpochKey(), &lease); err != nil && !apierrors.IsNotFound(err) {
		return time.Time{}, err
	}
	if !lease.CreationTimestamp.IsZero() && lease.CreationTimestamp.Time.Before(now) {
		return lease.CreationTimestamp.Time, nil
	}
	return now, nil
}

func (s *Server) creditAccount(ctx context.Context, user string, now time.Time) (*api.UserCredit, error) {
	var a api.UserCredit
	err := s.Reader.Get(ctx, types.NamespacedName{Name: user}, &a)
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	a.Name = user
	a.Spec.Replays = slices.DeleteFunc(a.Spec.Replays, func(r api.CreditReplay) bool { return r.Until <= now.Unix() })
	since := now
	if len(a.Spec.Grants) == 0 {
		since, err = s.creditEpoch(ctx, now)
		if err != nil {
			return nil, err
		}
		var u api.User
		if err := s.Reader.Get(ctx, types.NamespacedName{Name: user}, &u); err == nil {
			if u.CreationTimestamp.Time.Before(now) {
				since = later(since, u.CreationTimestamp.Time)
			}
		} else if !apierrors.IsNotFound(err) {
			return nil, err
		}
	}
	s.Reservations.creditRules().accrue(&a.Spec, since, now)
	return &a, nil
}

// Reserve space for cancellation, enforcement and the durable archive plan.
// Under pressure reject new work rather than evicting unarchived records.
const bookingBudget = 896 << 10

func creditFits(a *api.UserCredit) bool {
	raw, err := json.Marshal(a.Spec)
	return err == nil && len(raw) <= bookingBudget
}

func (s *Server) saveCredit(ctx context.Context, a *api.UserCredit) error {
	if a.ResourceVersion == "" {
		return s.Client.Create(ctx, a)
	}
	return s.Client.Update(ctx, a)
}

// Project ledger rows into the reservation read model without creating
// separate NodeReservation objects.
func creditReservation(b *api.CreditBooking) api.NodeReservation {
	return api.NodeReservation{ObjectMeta: metav1.ObjectMeta{Name: b.ID, Annotations: map[string]string{
		creditResourceKey: b.ResourceType, creditIDKey: b.BookingID, creditPaidKey: strconv.FormatInt(b.PaidUnits, 10), creditChannelKey: b.Channel, api.ClearsAnnotation: "true",
	}}, Spec: b.Reservation, Status: b.Status}
}

func (s *Server) liveCredits(ctx context.Context) ([]api.NodeReservation, error) {
	var list api.UserCreditList
	if err := s.Reader.List(ctx, &list); err != nil {
		return nil, err
	}
	var out []api.NodeReservation
	for i := range list.Items {
		out = accountReservations(out, &list.Items[i])
	}
	return out, nil
}

func accountReservations(out []api.NodeReservation, a *api.UserCredit) []api.NodeReservation {
	for i := range a.Spec.Bookings {
		nr := creditReservation(&a.Spec.Bookings[i])
		if !nr.Status.Ended {
			out = append(out, nr)
		}
	}
	return out
}

func bookingIndex(a *api.UserCredit, id string) int {
	return slices.IndexFunc(a.Spec.Bookings, func(b api.CreditBooking) bool { return b.ID == id })
}

func (s *Server) creditByID(ctx context.Context, id string) (*api.NodeReservation, error) {
	rows, err := s.liveCredits(ctx)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if rows[i].Name == id {
			return &rows[i], nil
		}
	}
	return nil, nil
}

// setCreditStatus runs under endIn's booking lock. Read the account
// again because this round can finish several of the same user's orders.
func (s *Server) setCreditStatus(ctx context.Context, nr *api.NodeReservation, names []string, fn func(*api.NodeReservationStatus)) {
	now := s.Reservations.now()
	a, err := s.creditAccount(ctx, nr.Spec.User, now)
	if err != nil {
		slog.Warn("credit status lookup", "reservation", nr.Name, "err", err)
		return
	}
	i := bookingIndex(a, nr.Name)
	if i < 0 {
		return
	}
	b := &a.Spec.Bookings[i]
	if b.Status.Ended {
		return
	}
	fn(&b.Status)
	if b.Status.Ended {
		creditEvent(b, now, "ended", "system", "", 0, 0)
	}
	ended := b.Status.Ended
	if err := s.saveCredit(ctx, a); err != nil {
		slog.Warn("credit status", "reservation", nr.Name, "err", err)
		return
	}
	if ended {
		s.reservationHistory(ctx, nr, "ended")
	}
	if len(names) > 0 {
		s.reservationHistory(ctx, nr, "hibernated", names...)
	}
}

func entry(a *api.UserCredit, b *api.CreditBooking, at time.Time, delta int64, reason string) {
	a.Spec.Entries = append(a.Spec.Entries, api.CreditEntry{At: metav1.NewTime(at.UTC()), BookingID: b.BookingID, Cluster: b.Reservation.Cluster, Node: b.Reservation.Node, DeltaUnits: delta, Reason: reason})
}

// releaseCreditLocked re-reads the account, including when the caller is
// the node-close sweep. It runs under the global reservation writer lease.
func (s *Server) releaseCreditLocked(ctx context.Context, nr *api.NodeReservation, by string) error {
	now := s.Reservations.now()
	a, err := s.creditAccount(ctx, nr.Spec.User, now)
	if err != nil {
		return err
	}
	i := bookingIndex(a, nr.Name)
	if i < 0 {
		return fmt.Errorf("missing reservation %s", nr.Name)
	}
	b := &a.Spec.Bookings[i]
	if b.Reservation.Cancelled != nil || !now.Before(b.Reservation.End.Time) {
		return nil
	}
	actor, err := s.creditIdentity(ctx, by)
	if err != nil {
		return err
	}
	snapshotLegacy(b, now)
	refund := s.Reservations.creditRules().refund(&a.Spec, b, nil, now)
	b.Reservation.Cancelled = &api.ReservationCancel{By: by, At: metav1.NewTime(now.UTC().Truncate(time.Second))}
	action := "cancelled"
	if !now.Before(b.Reservation.Start.Time) {
		action = "released"
	}
	creditEvent(b, now, action, by, string(actor.UID), 0, refund)
	entry(a, b, now, refund, "refund")
	updated := creditReservation(b)
	if err := s.saveCredit(ctx, a); err != nil {
		return err
	}
	s.reservationHistory(ctx, &updated, "changed")
	return nil
}
