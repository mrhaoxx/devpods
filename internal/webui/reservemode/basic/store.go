// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package basic

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"

	v1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
)

// The rows are NodeReservation objects in the console's own cluster (where
// users and configs are too), each naming the cluster of its node. Read
// afresh (not from a cache): a reservation just made counts at once.

// listKey: basic's rows, read once per request that only reads
// (reservemode.Once).
type listKey struct{}

// list: every row, not being deleted (the caller's own copy).
func (m *Mode) list(ctx context.Context) ([]v1alpha1.NodeReservation, error) {
	rows, err := reservemode.Once(ctx, listKey{}, func() ([]v1alpha1.NodeReservation, error) { return m.listAfresh(ctx) })
	return slices.Clone(rows), err
}

func (m *Mode) listAfresh(ctx context.Context) ([]v1alpha1.NodeReservation, error) {
	var list v1alpha1.NodeReservationList
	if err := m.h.Reader().List(ctx, &list); err != nil {
		return nil, err
	}
	out := list.Items[:0]
	for i := range list.Items {
		if list.Items[i].DeletionTimestamp == nil {
			if restoreShare(&list.Items[i]) {
				slog.Warn("reservation_share_restored", "reservation", list.Items[i].Name, "share", list.Items[i].Annotations[v1alpha1.ShareAnnotation])
			}
			out = append(out, list.Items[i])
		}
	}
	return out, nil
}

func (m *Mode) create(ctx context.Context, nr *v1alpha1.NodeReservation) error {
	return m.h.Client().Create(ctx, nr)
}

func (m *Mode) delete(ctx context.Context, name string) error {
	err := m.h.Client().Delete(ctx, &v1alpha1.NodeReservation{ObjectMeta: metav1.ObjectMeta{Name: name}})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// prune deletes a row over for KeptFor (its history stays in the audit
// store, when there is one).
func (m *Mode) prune(ctx context.Context, name string) {
	if err := m.delete(ctx, name); err != nil {
		slog.Warn("reservation_prune", "reservation", name, "err", err)
	}
}

// change applies fn to reservation name of the request's cluster (read
// afresh on each conflict) and records it in its history.
func (m *Mode) change(ctx context.Context, name string, fn func(*v1alpha1.NodeReservationSpec) bool) (*v1alpha1.NodeReservation, error) {
	cluster := m.h.RequestCluster(ctx)
	var nr v1alpha1.NodeReservation
	changed := false
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := m.h.Reader().Get(ctx, types.NamespacedName{Name: name}, &nr); err != nil {
			return err
		}
		if nr.Spec.Cluster != cluster {
			return fmt.Errorf("reservation %s is of cluster %q", name, nr.Spec.Cluster)
		}
		restoreShare(&nr) // written back with the change
		if changed = fn(&nr.Spec); !changed {
			return nil
		}
		syncShare(&nr)
		return m.h.Client().Update(ctx, &nr)
	})
	if err != nil {
		return nil, err
	}
	if changed {
		m.h.History(ctx, &nr, "changed")
	}
	return &nr, nil
}

// release: one not begun is deleted; one under way is cancelled at now.
func (m *Mode) release(ctx context.Context, nr *v1alpha1.NodeReservation, by string, now time.Time) error {
	if now.Before(nr.Spec.Start.Time) {
		err := m.delete(ctx, nr.Name)
		if err == nil {
			m.h.History(ctx, nr, "deleted")
		}
		return err
	}
	_, err := m.change(ctx, nr.Name, func(spec *v1alpha1.NodeReservationSpec) bool {
		spec.Cancelled = &v1alpha1.ReservationCancel{By: by, At: metav1.NewTime(now.UTC().Truncate(time.Second))}
		return true
	})
	return err
}

// setStatus changes a reservation's status and records its end (and the
// DevPods hibernated or cleared, as event) in its history.
func (m *Mode) setStatus(ctx context.Context, name string, names []string, ended bool, event string, fn func(*v1alpha1.NodeReservationStatus)) {
	if !ended && len(names) == 0 {
		return // nothing to record yet
	}
	var done *v1alpha1.NodeReservation
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var nr v1alpha1.NodeReservation
		if err := m.h.Reader().Get(ctx, types.NamespacedName{Name: name}, &nr); err != nil {
			return err
		}
		fn(&nr.Status)
		if err := m.h.Client().Status().Update(ctx, &nr); err != nil {
			return err
		}
		done = &nr
		return nil
	})
	if err != nil {
		slog.Warn("reservation_status", "reservation", name, "err", err)
		return
	}
	if ended {
		m.h.History(ctx, done, "ended")
	}
	if len(names) > 0 {
		m.h.History(ctx, done, event, names...)
	}
}
