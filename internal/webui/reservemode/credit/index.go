// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	toolscache "k8s.io/client-go/tools/cache"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// creditIndex belongs to one WebUI replica. Only displays and quotes may
// use it. A writer always reads the authoritative bookings under the lease.
type creditIndex struct {
	initMu sync.Mutex
	ready  <-chan struct{}

	mu     sync.RWMutex
	byNode map[creditTarget]map[string]*api.NodeReservation
	byID   map[string]*api.NodeReservation
}

// Reuse the manager's informer (including its relist on watch expiry).
// Register lazily so legacy-only installations don't require UserCredit.
// Wait for this handler's initial replay, not just the informer's sync.
func (s *Mode) bookingIndexForRead(ctx context.Context) (*creditIndex, error) {
	idx := &s.creditIndex
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ready, err := idx.start(ctx, s)
	if err != nil {
		return nil, err
	}
	select {
	case <-ready:
		return idx, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (idx *creditIndex) start(ctx context.Context, s *Mode) (<-chan struct{}, error) {
	idx.initMu.Lock()
	defer idx.initMu.Unlock()
	if idx.ready != nil {
		return idx.ready, nil
	}
	if s.h.Cache() == nil {
		return nil, fmt.Errorf("credit reservation cache unavailable")
	}
	inf, err := s.h.Cache().GetInformer(ctx, &api.UserCredit{})
	if err != nil {
		return nil, err
	}
	idx.byNode = make(map[creditTarget]map[string]*api.NodeReservation)
	idx.byID = make(map[string]*api.NodeReservation)
	changed := func(old, cur *api.UserCredit) {
		idx.replace(old, cur)
		s.h.Notify()
	}
	reg, err := inf.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
		AddFunc: func(obj any) { changed(nil, obj.(*api.UserCredit)) },
		UpdateFunc: func(old, cur any) {
			if !sameVersion(old, cur) {
				changed(old.(*api.UserCredit), cur.(*api.UserCredit))
			}
		},
		DeleteFunc: func(obj any) {
			if tombstone, ok := obj.(toolscache.DeletedFinalStateUnknown); ok {
				obj = tombstone.Obj
			}
			if a, ok := obj.(*api.UserCredit); ok {
				changed(a, nil)
			}
		},
	})
	if err != nil {
		return nil, err
	}
	idx.ready = reg.HasSyncedChecker().Done()
	return idx.ready, nil
}

// Swap all nodes of an order together. Keep only the projection needed
// for the calendar, never the account's grants, payments or ledger.
func (idx *creditIndex) replace(old, cur *api.UserCredit) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if old != nil {
		for i := range old.Spec.Bookings {
			b := &old.Spec.Bookings[i]
			key := creditTarget{b.Reservation.Cluster, b.Reservation.Node}
			delete(idx.byID, b.ID)
			delete(idx.byNode[key], b.ID)
			if len(idx.byNode[key]) == 0 {
				delete(idx.byNode, key)
			}
		}
	}
	if cur != nil {
		for i := range cur.Spec.Bookings {
			// a booking cancelled under way stays until its end is carried
			// out: its holder's DevPods there may have to go (Live)
			if cur.Spec.Bookings[i].Status.Ended {
				continue
			}
			nr := creditReservation(&cur.Spec.Bookings[i])
			key := creditTarget{nr.Spec.Cluster, nr.Spec.Node}
			if idx.byNode[key] == nil {
				idx.byNode[key] = make(map[string]*api.NodeReservation)
			}
			idx.byNode[key][nr.Name] = &nr
			idx.byID[nr.Name] = &nr
		}
	}
}

func (idx *creditIndex) owner(id string) string {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	if nr := idx.byID[id]; nr != nil {
		return nr.Spec.User
	}
	return ""
}

func (idx *creditIndex) calendar(modes map[string]bool, now, from, to time.Time, viewer string) []api.NodeReservation {
	var rows []api.NodeReservation
	idx.mu.RLock()
	for target, bookings := range idx.byNode {
		if !modes[target.Cluster] {
			continue
		}
		for _, nr := range bookings {
			// Own orders also tell the page about a cluster the user
			// can no longer access, even outside its visible window.
			if nr.Spec.User != viewer && (!from.Before(nr.Spec.End.Time) || (!to.IsZero() && !nr.Spec.Start.Time.Before(to))) {
				continue
			}
			if now.Before(overAt(nr)) {
				rows = append(rows, *nr)
			}
		}
	}
	idx.mu.RUnlock()
	// Stable snapshots keep map iteration order from triggering WS updates.
	slices.SortFunc(rows, func(a, b api.NodeReservation) int { return strings.Compare(a.Name, b.Name) })
	return rows
}

func (idx *creditIndex) conflicts(req creditOrder, account *api.UserCredit) []api.NodeReservation {
	var rows []api.NodeReservation
	idx.mu.RLock()
	for _, key := range req.Targets {
		for _, nr := range idx.byNode[key] {
			if nr.Spec.User != account.Name && overlaps(nr, req.Start, req.End) {
				rows = append(rows, *nr)
			}
		}
	}
	idx.mu.RUnlock()
	// Read our own writes immediately, even on a different replica.
	for i := range account.Spec.Bookings {
		b := &account.Spec.Bookings[i]
		if !b.Status.Ended && b.Reservation.Cancelled == nil && b.Reservation.Start.Time.Before(req.End) && req.Start.Before(b.Reservation.End.Time) {
			rows = append(rows, creditReservation(b))
		}
	}
	return rows
}

// sameVersion: the same object version (a resync): nothing changed.
func sameVersion(old, cur any) bool {
	o, ok1 := old.(*api.UserCredit)
	c, ok2 := cur.(*api.UserCredit)
	return ok1 && ok2 && o.ResourceVersion == c.ResourceVersion
}

// live: the bookings of cluster not yet ended (cancelled ones too, until
// their end is carried out).
func (idx *creditIndex) live(cluster string) []api.NodeReservation {
	var rows []api.NodeReservation
	idx.mu.RLock()
	for target, bookings := range idx.byNode {
		if target.Cluster != cluster {
			continue
		}
		for _, nr := range bookings {
			rows = append(rows, *nr.DeepCopy())
		}
	}
	idx.mu.RUnlock()
	slices.SortFunc(rows, func(a, b api.NodeReservation) int { return strings.Compare(a.Name, b.Name) })
	return rows
}
