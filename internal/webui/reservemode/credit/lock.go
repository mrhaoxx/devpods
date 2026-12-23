// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"context"
	"log/slog"
	"time"

	coordination "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
)

func (s *Mode) leaseKey(name string) types.NamespacedName {
	return types.NamespacedName{Namespace: s.h.LeaseNamespace(), Name: name}
}

// writeLock: the Lease every credit write holds, across console replicas.
const writeLock = "devpod-credit-write-lock"

// Booking writes are serialized across clusters. Keep slow, best-effort
// history I/O outside that critical section: events of the section are
// kept in its context and written after the lease is given back.
type bookingEventsKey struct{}

type bookingEvent struct {
	row   api.NodeReservation
	event string
	names []string
}

type bookingEvents []bookingEvent

func (s *Mode) bookingWriter(ctx context.Context) (context.Context, func(), error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	unlock, err := s.lockWrites(ctx, writeLock)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	events := &bookingEvents{}
	return context.WithValue(ctx, bookingEventsKey{}, events), func() {
		unlock()
		cancel()
		bg, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer done()
		for _, e := range *events {
			s.h.History(bg, &e.row, e.event, e.names...)
		}
	}, nil
}

// history records event of nr in the console's reservation history — after
// the lease is given back, when written under it.
func (s *Mode) history(ctx context.Context, nr *api.NodeReservation, event string, names ...string) {
	if events, ok := ctx.Value(bookingEventsKey{}).(*bookingEvents); ok {
		*events = append(*events, bookingEvent{*nr.DeepCopy(), event, names})
		return
	}
	s.h.History(context.WithoutCancel(ctx), nr, event, names...)
}

// One writer per named Lease across all WebUI replicas. Acquiring and releasing
// use resourceVersion, so an old holder cannot release a successor's lease.
// Request deadlines are shorter than orphan recovery.
func (s *Mode) lockWrites(ctx context.Context, name string) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	key := s.leaseKey(name)
	for {
		var lease coordination.Lease
		err := s.h.Reader().Get(ctx, key, &lease)
		fresh := apierrors.IsNotFound(err)
		if err != nil && !fresh {
			return nil, err
		}
		now := time.Now()
		if lease.Spec.HolderIdentity == nil || lease.Spec.RenewTime == nil || now.Sub(lease.Spec.RenewTime.Time) > time.Minute {
			lease.Name, lease.Namespace = key.Name, key.Namespace
			lease.Spec = coordination.LeaseSpec{HolderIdentity: ptr.To(randSuffix(24)), LeaseDurationSeconds: ptr.To(int32(60)), RenewTime: &metav1.MicroTime{Time: now}}
			if fresh {
				err = s.h.Client().Create(ctx, &lease)
			} else {
				err = s.h.Client().Update(ctx, &lease)
			}
			if err == nil {
				return func() {
					release, done := context.WithTimeout(context.Background(), 3*time.Second)
					defer done()
					lease.Spec.HolderIdentity = nil
					if err := s.h.Client().Update(release, &lease); err != nil {
						slog.Warn("release write lock", "lease", name, "err", err)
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
