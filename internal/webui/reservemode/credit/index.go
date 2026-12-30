// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	initMu   sync.Mutex
	starting bool            // its registration is under way (startIndex)
	ready    <-chan struct{} // closed once the handler has replayed the accounts
	failed   error           // why the last registration failed

	mu     sync.RWMutex
	byNode map[creditTarget]map[string]*api.NodeReservation
	byID   map[string]*api.NodeReservation
}

// Reuse the manager's informer (including its relist on watch expiry),
// registered when the mode starts (startIndex) — only a console with
// credit enabled needs UserCredit. A read never waits for it: until the
// handler has replayed the accounts, a read fails (its callers fail
// closed, in credit's clusters alone).
func (s *Mode) bookingIndexForRead(context.Context) (*creditIndex, error) {
	idx := &s.creditIndex
	idx.initMu.Lock()
	ready, failed := idx.ready, idx.failed
	idx.initMu.Unlock()
	if ready != nil {
		select {
		case <-ready:
			return idx, nil
		default:
		}
	}
	if failed != nil {
		return nil, failed
	}
	return nil, errNotRead
}

var errNotRead = errors.New("credit bookings not read yet")

// startIndex registers the index in the background, once; while that
// fails it is tried again.
func (s *Mode) startIndex(ctx context.Context) {
	idx := &s.creditIndex
	idx.initMu.Lock()
	defer idx.initMu.Unlock()
	if idx.starting {
		return
	}
	idx.starting = true
	go func() {
		for {
			ready, err := idx.register(ctx, s) // the informer's sync is waited for here
			idx.initMu.Lock()
			idx.ready, idx.failed = ready, err
			idx.initMu.Unlock()
			if err == nil {
				return
			}
			slog.Warn("credit index", "err", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}()
}

// awaitIndex waits up to d for the index to be ready, or its registration
// to fail once.
func (s *Mode) awaitIndex(d time.Duration) {
	until := time.Now().Add(d)
	for time.Now().Before(until) {
		idx := &s.creditIndex
		idx.initMu.Lock()
		ready, failed := idx.ready, idx.failed
		idx.initMu.Unlock()
		if failed != nil {
			return
		}
		if ready != nil {
			select {
			case <-ready:
				return
			case <-time.After(time.Until(until)):
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (idx *creditIndex) register(ctx context.Context, s *Mode) (<-chan struct{}, error) {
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
	return reg.HasSyncedChecker().Done(), nil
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
	targets := req.Targets
	if partial(req.ResourceType) && req.ID == "" {
		targets = nil
		for key := range idx.byNode {
			if key.Cluster == req.Targets[0].Cluster {
				targets = append(targets, key)
			}
		}
	}
	for _, key := range targets {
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

// live: the bookings not yet ended (cancelled ones too, until
// their end is carried out).
func (idx *creditIndex) live() []api.NodeReservation {
	var rows []api.NodeReservation
	idx.mu.RLock()
	for _, bookings := range idx.byNode {
		for _, nr := range bookings {
			rows = append(rows, *nr.DeepCopy())
		}
	}
	idx.mu.RUnlock()
	slices.SortFunc(rows, func(a, b api.NodeReservation) int { return strings.Compare(a.Name, b.Name) })
	return rows
}
