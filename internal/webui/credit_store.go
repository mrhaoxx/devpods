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
	"k8s.io/utils/ptr"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
)

func (s *Server) bookingLockKey() types.NamespacedName {
	ns := s.Reservations.Credit.LockNamespace
	if ns == "" {
		ns = s.NS
	}
	return types.NamespacedName{Namespace: ns, Name: "devpod-reservation-write-lock"}
}

// A single writer across replicas and clusters. Acquiring and releasing
// use resourceVersion, so an old holder cannot release a successor's lease.
// Request deadlines are shorter than orphan recovery.
func (s *Server) lockBookings(ctx context.Context) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	key := s.bookingLockKey()
	for {
		var lease coordination.Lease
		err := s.Reader.Get(ctx, key, &lease)
		fresh := apierrors.IsNotFound(err)
		if err != nil && !fresh {
			return nil, err
		}
		now := time.Now()
		if lease.Spec.HolderIdentity == nil || lease.Spec.RenewTime == nil || now.Sub(lease.Spec.RenewTime.Time) > time.Minute {
			lease.Name, lease.Namespace = key.Name, key.Namespace
			lease.Spec = coordination.LeaseSpec{HolderIdentity: ptr.To(randSuffix(24)), LeaseDurationSeconds: ptr.To(int32(60)), RenewTime: &metav1.MicroTime{Time: now}}
			if fresh {
				err = s.Client.Create(ctx, &lease)
			} else {
				err = s.Client.Update(ctx, &lease)
			}
			if err == nil {
				return func() {
					release, done := context.WithTimeout(context.Background(), 3*time.Second)
					defer done()
					lease.Spec.HolderIdentity = nil
					if err := s.Client.Update(release, &lease); err != nil {
						slog.Warn("release reservation lock", "err", err)
					}
				}, nil
			}
			if !apierrors.IsConflict(err) && !apierrors.IsAlreadyExists(err) {
				return nil, err
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(45 * time.Millisecond):
		}
	}
}

// The first actual activation starts accrual. Legacy writes also acquire
// the writer lease, so its creation timestamp is not an activation date.
func (s *Server) creditEpochKey() types.NamespacedName {
	return types.NamespacedName{Namespace: s.bookingLockKey().Namespace, Name: "devpod-credit-epoch"}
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

func (s *Server) creditAccount(ctx context.Context, user string, now time.Time) (*api.UserCredit, error) {
	var a api.UserCredit
	err := s.Reader.Get(ctx, types.NamespacedName{Name: user}, &a)
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	a.Name = user
	since := now
	if len(a.Spec.Grants) == 0 {
		var lease coordination.Lease
		if err := s.Reader.Get(ctx, s.creditEpochKey(), &lease); err == nil {
			if !lease.CreationTimestamp.IsZero() && lease.CreationTimestamp.Time.Before(now) {
				since = lease.CreationTimestamp.Time
			}
		} else if !apierrors.IsNotFound(err) {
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

// Keep headroom for releases and status updates below Kubernetes' object
// size limit. Under pressure discard only settled history, oldest first.
// Keep current-week entries for older clients of the credits API.
const bookingBudget = 896 << 10

func trimCreditHistory(a *api.UserCredit, now time.Time) bool {
	a.Spec.Bookings = slices.DeleteFunc(a.Spec.Bookings, func(b api.CreditBooking) bool {
		return now.Unix() >= b.RequestUntil && now.Sub(overAt(&api.NodeReservation{Spec: b.Reservation})) > keptFor
	})
	a.Spec.Entries = slices.DeleteFunc(a.Spec.Entries, func(e api.CreditEntry) bool { return now.Sub(e.At.Time) > keptFor })
	data, err := json.Marshal(&a.Spec)
	if err != nil {
		return false
	}
	size := len(data)
	if size <= bookingBudget {
		return true
	}
	week := monday(now)
	a.Spec.Bookings = slices.DeleteFunc(a.Spec.Bookings, func(b api.CreditBooking) bool {
		if size <= bookingBudget || !b.Status.Ended || now.Unix() < b.RequestUntil || now.Before(b.Reservation.End.Time) {
			return false
		}
		raw, _ := json.Marshal(b)
		size -= len(raw)
		return true
	})
	a.Spec.Entries = slices.DeleteFunc(a.Spec.Entries, func(e api.CreditEntry) bool {
		if size <= bookingBudget || !e.At.Time.Before(week) {
			return false
		}
		raw, _ := json.Marshal(e)
		size -= len(raw)
		return true
	})
	return size <= bookingBudget
}

func (s *Server) saveCredit(ctx context.Context, a *api.UserCredit, now time.Time) error {
	// Cancellations and enforcement may consume the reserved headroom.
	trimCreditHistory(a, now)
	if a.ResourceVersion == "" {
		return s.Client.Create(ctx, a)
	}
	return s.Client.Update(ctx, a)
}

// Project ledger rows into the existing reservation read model. There is
// no second copy that could be observed half-written or need rollback.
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
	now := s.Reservations.now()
	for i := range list.Items {
		out = accountReservations(out, &list.Items[i], now)
	}
	return out, nil
}

func accountReservations(out []api.NodeReservation, a *api.UserCredit, now time.Time) []api.NodeReservation {
	for i := range a.Spec.Bookings {
		nr := creditReservation(&a.Spec.Bookings[i])
		if now.Sub(overAt(&nr)) <= keptFor {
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
		b.Payments = nil
	}
	ended := b.Status.Ended
	if err := s.saveCredit(ctx, a, now); err != nil {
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
	refund := s.Reservations.creditRules().refund(&a.Spec, b, nil, now)
	b.Reservation.Cancelled = &api.ReservationCancel{By: by, At: metav1.NewTime(now.UTC().Truncate(time.Second))}
	entry(a, b, now, refund, "refund")
	updated := creditReservation(b)
	if err := s.saveCredit(ctx, a, now); err != nil {
		return err
	}
	s.reservationHistory(ctx, &updated, "changed")
	return nil
}
