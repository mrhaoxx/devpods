// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	coordination "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// lockedReads refuses to list UserCredit unless credit's writer lease is
// held: only credit's writers read every account from the API server.
type lockedReads struct {
	client.Reader
	hits atomic.Int32
}

func (l *lockedReads) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if _, ok := list.(*api.UserCreditList); ok {
		var lease coordination.Lease
		if l.Reader.Get(ctx, client.ObjectKey{Namespace: "devpods", Name: "devpod-credit-write-lock"}, &lease) != nil || lease.Spec.HolderIdentity == nil {
			l.hits.Add(1)
			return errors.New("UserCredit listed outside credit's writer lease")
		}
	}
	return l.Reader.List(ctx, list, opts...)
}

// failingCache cannot give an informer of UserCredit.
type failingCache struct{ cache.Cache }

func (f failingCache) GetInformer(ctx context.Context, obj client.Object, opts ...cache.InformerGetOption) (cache.Informer, error) {
	if _, ok := obj.(*api.UserCredit); ok {
		return nil, errors.New("no UserCredit informer")
	}
	return f.Cache.GetInformer(ctx, obj, opts...)
}

// creditHeld: user books the whole of p's n1 in credit for the rig's
// slot, and the index has it.
func creditHeld(t *testing.T, p *placeRig, user string) {
	t.Helper()
	if code, r := creditBook(t, p.s, p.as(user), p.n1, p.slot, p.slot.Add(time.Hour), map[string]any{"purpose": "cache", "resourceType": "whole", "requestId": user}); code != http.StatusCreated {
		t.Fatalf("book: %d %+v", code, r)
	}
	t.Cleanup(func() {
		_ = k8sClient.Delete(context.Background(), &api.UserCredit{ObjectMeta: metav1.ObjectMeta{Name: user}})
	})
	waitFor(t, func() bool {
		code, out := creditCall(t, p.s, p.as(user), "GET", "/api/reservations?mode=credit", "")
		items, _ := out["items"].([]any)
		return code == http.StatusOK && len(items) == 1
	})
}

// TestCreditLiveFromCache: what places DevPods, lists machines and
// carries reservations out reads credit's bookings from the informer, not
// by listing every account; the end is carried out under the lease.
func TestCreditLiveFromCache(t *testing.T) {
	p, clock := clearRig(t, "cache")
	ctx := context.Background()
	creditOn(t, p.s)
	queueOn(p.s)
	p.s.Queue.Now = func() time.Time { return *clock }
	setRules(t, onNode(p.n1, needsReservation))
	const user = "cache-alice"
	creditHeld(t, p, user)
	reads := &lockedReads{Reader: p.s.Reader}
	p.s.Reader = reads
	if code, out := creditCall(t, p.s, p.as(user), "GET", "/api/nodes", ""); code != http.StatusOK {
		t.Fatalf("nodes: %d %v", code, out)
	}
	p.createGPU(user, "g1", 1, p.n1, http.StatusCreated) // the booking is its permit
	if code, out := creditCall(t, p.s, p.as(user), "GET", "/api/reservations?mode=credit", ""); code != http.StatusOK {
		t.Fatalf("calendar: %d %v", code, out)
	}
	p.s.QueueRound(ctx)
	p.s.EnforceReservations(ctx)
	if n := reads.hits.Load(); n != 0 {
		t.Fatalf("UserCredit listed %d times outside the lease", n)
	}
	*clock = p.slot.Add(time.Hour)
	p.s.EnforceReservations(ctx)
	devPodWhen(t, p, user+"-g1", "hibernated at the end", func(dp *api.DevPod) bool { return !dp.Spec.Running })
	if n := reads.hits.Load(); n != 0 {
		t.Fatalf("UserCredit listed %d times outside the lease", n)
	}
}

// TestCreditLiveNotSynced: while credit's bookings cannot be known, no
// start is let in on them and no end is carried out.
func TestCreditLiveNotSynced(t *testing.T) {
	p, clock := clearRig(t, "nosync")
	ctx := context.Background()
	creditOn(t, p.s)
	setRules(t, onNode(p.n1, needsReservation))
	const user = "nosync-alice"
	creditHeld(t, p, user)
	p.createGPU(user, "g1", 1, p.n1, http.StatusCreated)
	other, _ := newServerWith(p.sm)
	other.Reservations = p.s.Reservations
	other.Cache = failingCache{other.Cache} // before credit starts: its index is registered then
	creditOn(t, other)
	body := fmt.Sprintf(`{"name":"g2","image":"ubuntu:24.04","cpu":"2","memory":"4Gi","gpu":"1","node":%q}`, p.n1)
	// refused as for a machine not to be shown: what the rules say of it
	// cannot be known without its bookings
	unseen := fmt.Sprintf(`node \"%s\" not found`, p.n1) // as the JSON body has it
	if rec := doJSON(t, other.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, p.as(user), body); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), unseen) {
		t.Fatalf("a start judged while the bookings are not known: %d %s", rec.Code, rec.Body)
	}
	// a replica set up the same way that knows them gets past that (to
	// what a bare replica lacks for scheduling): the refusal was theirs
	known, _ := newServerWith(p.sm)
	known.Reservations = p.s.Reservations
	creditOn(t, known)
	if rec := doJSON(t, known.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, p.as(user), body); strings.Contains(rec.Body.String(), unseen) {
		t.Fatalf("control: %d %s", rec.Code, rec.Body)
	}
	*clock = p.slot.Add(time.Hour)
	other.EnforceReservations(ctx)
	if !p.get(user + "-g1").Spec.Running {
		t.Fatal("an end carried out while the bookings are not known")
	}
	var a api.UserCredit
	if err := k8sClient.Get(ctx, client.ObjectKey{Name: user}, &a); err != nil || len(a.Spec.Bookings) != 1 || a.Spec.Bookings[0].Status.Ended {
		t.Fatalf("booking: %v %+v", err, a.Spec.Bookings)
	}
	p.s.EnforceReservations(ctx) // the console that knows them carries it out
	devPodWhen(t, p, user+"-g1", "hibernated at the end", func(dp *api.DevPod) bool { return !dp.Spec.Running })
}

// TestCreditPermitReadsOnStartOnly: credit's own rows are read from the
// accounts (Mine) only where a DevPod is let start on a request; the
// queue's rounds and the admins' access check judge by the index — a
// DevPod waiting for its owner's booking starts when it begins, reading no
// account.
func TestCreditPermitReadsOnStartOnly(t *testing.T) {
	p, clock := clearRig(t, "permreads")
	ctx := context.Background()
	creditOn(t, p.s)
	queueOn(p.s)
	p.s.Queue.Now = func() time.Time { return *clock }
	const user = "permreads-alice"
	later := p.slot.Add(time.Hour)
	if code, r := creditBook(t, p.s, p.as(user), p.n1, later, later.Add(time.Hour), map[string]any{"purpose": "reads", "resourceType": "whole", "requestId": user}); code != http.StatusCreated {
		t.Fatalf("book: %d %+v", code, r)
	}
	t.Cleanup(func() {
		_ = k8sClient.Delete(context.Background(), &api.UserCredit{ObjectMeta: metav1.ObjectMeta{Name: user}})
	})
	p.createGPU(user, "g1", 1, p.n1, http.StatusCreated)
	if dp := p.get(user + "-g1"); dp.Spec.Running || !queuedNow(dp) {
		t.Fatalf("before the booking: running %v, annotations %v", dp.Spec.Running, dp.Annotations)
	}
	*clock = later.Add(10 * time.Minute)
	waitFor(t, func() bool {
		rows, err := p.s.Modes.Modes()[0].Live(ctx)
		return err == nil && len(rows) == 1
	})
	probe := &creditReadProbe{Reader: p.s.Reader}
	p.s.Reader = probe
	p.s.QueueRound(ctx)
	devPodWhen(t, p, user+"-g1", "started inside its owner's booking", func(dp *api.DevPod) bool { return dp.Spec.Running })
	if len(probe.gets) != 0 {
		t.Fatalf("the queue's round read accounts %v", probe.gets)
	}
	if code, out := creditCall(t, p.s, forge(p.sm, "permreads-admin", true), "POST", "/api/admin/access/check", ""); code != http.StatusOK {
		t.Fatalf("access check: %d %v", code, out)
	}
	if len(probe.gets) != 0 {
		t.Fatalf("the access check read accounts %v", probe.gets)
	}
}
