// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"context"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
)

func (s *Mode) creditIdentity(ctx context.Context, name string) (api.User, error) {
	var u api.User
	if err := s.h.Reader().Get(ctx, types.NamespacedName{Name: name}, &u); err != nil && !apierrors.IsNotFound(err) {
		return u, err
	}
	return u, nil
}

func creditEvent(b *api.CreditBooking, at time.Time, action, actor, uid string, charged, refunded int64) {
	e := api.CreditBookingEvent{At: metav1.NewTime(at.UTC()), Action: action, Actor: actor, ActorUID: uid,
		ResourceType: b.ResourceType, Channel: b.Channel, Reservation: *b.Reservation.DeepCopy(),
		PaidUnits: b.PaidUnits, ChargedUnits: charged, RefundedUnits: refunded, Payments: slices.Clone(b.Payments)}
	b.Events = append(b.Events, e)
}

func snapshotLegacy(b *api.CreditBooking, now time.Time) {
	if len(b.Events) == 0 {
		creditEvent(b, now, "imported", "system", "", 0, 0)
	}
}

// Save the change journal with the debit. Record both legs of a resource
// change even if its net charge is zero.
func (s *Mode) recordCreditChanges(ctx context.Context, a *api.UserCredit, rows []api.CreditBooking, actor string, edit bool, refund int64, now time.Time) error {
	who, err := s.creditIdentity(ctx, actor)
	if err != nil {
		return err
	}
	holder := who
	if a.Name != actor && !edit {
		holder, err = s.creditIdentity(ctx, a.Name)
		if err != nil {
			return err
		}
	}
	first := bookingIndex(a, rows[0].ID)
	for j := range rows {
		b := &a.Spec.Bookings[first+j]
		action := "created"
		charged := b.PaidUnits
		if edit {
			action = "changed"
			charged += refund - b.Events[len(b.Events)-1].PaidUnits
		} else {
			b.UserUID = string(holder.UID)
			b.DisplayName = holder.Spec.DisplayName
		}
		creditEvent(b, now, action, actor, string(who.UID), charged, refund)
	}
	return nil
}
