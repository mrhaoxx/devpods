// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	coordination "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// The permission check and end-of-reservation handling still apply. The
// resource selected at checkout does not cap the holder's interactive use.
func TestCreditReservationPermit(t *testing.T) {
	for _, tc := range []struct {
		prefix string
		queue  bool
	}{{"crp", false}, {"crq", true}} {
		t.Run(tc.prefix, func(t *testing.T) {
			ctx := context.Background()
			p, clock := clearRig(t, tc.prefix)
			if tc.queue {
				queueOn(p.s)
				p.s.Queue.Now = func() time.Time { return *clock }
			}
			p.s.Reservations.Credit.DefaultEnabled = true
			setRules(t, onNode(p.n1, needsReservation))
			user := tc.prefix + "-alice"
			if code := p.createGPU(user, "g8", 8, p.n1, http.StatusConflict); code != "RESERVATION_REQUIRED" {
				t.Fatalf("start without a reservation: %q", code)
			}
			code, r := reserveWith(t, p.s, p.as(user), p.n1, p.slot, p.slot.Add(time.Hour), map[string]any{"purpose": "runtime test", "resourceType": "cpu", "requestId": tc.prefix})
			if code != http.StatusCreated {
				t.Fatalf("CPU only: %d %+v", code, r)
			}
			t.Cleanup(func() {
				_ = k8sClient.Delete(ctx, &api.UserCredit{ObjectMeta: metav1.ObjectMeta{Name: user}})
			})
			p.createGPU(user, "g8", 8, p.n1, http.StatusCreated)
			name := user + "-g8"
			p.s.EnforceReservations(ctx)
			if dp := p.get(name); !unmarked(&dp) || queuedNow(dp) {
				t.Fatalf("holder: running %v annotations %v", dp.Spec.Running, dp.Annotations)
			}
			*clock = p.slot.Add(time.Hour)
			p.s.EnforceReservations(ctx)
			devPodWhen(t, p, name, "hibernated at end", func(dp *api.DevPod) bool {
				return !dp.Spec.Running && dp.Annotations[api.HibernatedByAnnotation] == "reservation-end/"+r.ID
			})
			var a api.UserCredit
			if err := p.s.Reader.Get(ctx, client_key_cluster(user), &a); err != nil || len(a.Spec.Bookings) != 1 || !a.Spec.Bookings[0].Status.Ended {
				t.Fatalf("ended status: %+v, %v", a.Spec.Bookings, err)
			}
		})
	}
}

// Switching to credits rescinds any notice to clear a DevPod for a
// reservation, including one issued for an existing legacy reservation.
func TestCreditClearingRuntime(t *testing.T) {
	p, clock := clearRig(t, "crs")
	ctx := context.Background()
	p.createGPU("crs-bob", "g2", 2, p.n1, http.StatusCreated)
	code, r := reserveAs(t, p.s, p.as("crs-alice"), p.n1, p.slot, p.slot.Add(time.Hour))
	if code != http.StatusCreated {
		t.Fatalf("reserve: %d %+v", code, r)
	}
	p.s.EnforceReservations(ctx)
	devPodWhen(t, p, "crs-bob-g2", "marked", marked(clock.Add(30*time.Minute), r.ID))
	scan := &staleBookingScan{Reader: p.s.Reader}
	p.s.Reader = scan
	p.s.Reservations.Credit.DefaultEnabled = true
	*clock = clock.Add(31 * time.Minute)
	p.s.EnforceReservations(ctx)
	devPodWhen(t, p, "crs-bob-g2", "unmarked after switch", unmarked)
	if !scan.locked {
		t.Fatal("clearing did not re-check under the writer lease")
	}
}

// A credit order still fences off queued jobs. Interactive DevPods on
// open-access nodes can start and are never marked for clearing, even
// after the cluster is switched back to legacy reservations.
func TestCreditQueueRuntime(t *testing.T) {
	p, _ := queueRig(t, "crj", "crj-alice")
	ctx := context.Background()
	p.s.Reservations.Credit.DefaultEnabled = true
	id := startedJob(t, p, "crj-alice", 4, true)
	if code, r := reserveWith(t, p.s, p.as("crj-bob"), p.n1, p.slot, p.slot.Add(time.Hour), map[string]any{"purpose": "runtime test", "resourceType": "gpu", "requestId": "crj"}); code != http.StatusCreated {
		t.Fatalf("GPU only: %d %+v", code, r)
	}
	t.Cleanup(func() {
		_ = k8sClient.Delete(ctx, &api.UserCredit{ObjectMeta: metav1.ObjectMeta{Name: "crj-bob"}})
	})
	waitFor(t, func() bool {
		p.s.EnforceReservations(ctx)
		j := jobNow(t, id)
		return j.Status.Phase == api.JobQueued && j.Status.Reason == "preempted"
	})
	ranksBecome(t, id, 0)
	p.createGPU("crj-carol", "g1", 1, p.n1, http.StatusCreated)
	waitFor(t, func() bool {
		p.s.QueueRound(ctx)
		return p.get("crj-carol-g1").Spec.Running
	})
	p.s.Reservations.Credit.DefaultEnabled = false
	p.s.EnforceReservations(ctx)
	if dp := p.get("crj-carol-g1"); !unmarked(&dp) {
		t.Fatalf("unexpected clearing after switch: running %v annotations %v", dp.Spec.Running, dp.Annotations)
	}
	if j := jobNow(t, id); j.Status.Phase != api.JobQueued {
		t.Fatalf("job phase %s, want queued", j.Status.Phase)
	}
}

// The initial scan completed before renewal or cancellation. Every subsequent read sees
// the actual cluster state. Record whether the re-check held the lease.
type staleBookingScan struct {
	client.Reader
	before       *api.UserCreditList
	beforeLegacy *api.NodeReservationList
	locked       bool
}

func (s *staleBookingScan) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if rows, ok := list.(*api.NodeReservationList); ok && s.beforeLegacy != nil {
		*rows, s.beforeLegacy = *s.beforeLegacy, nil
		return nil
	}
	if rows, ok := list.(*api.UserCreditList); ok && s.before != nil {
		*rows, s.before = *s.before, nil
		return nil
	}
	switch list.(type) {
	case *api.NodeReservationList, *api.UserCreditList:
		var lease coordination.Lease
		key := client.ObjectKey{Namespace: "devpods", Name: "devpod-reservation-write-lock"}
		if s.Get(ctx, key, &lease) == nil && lease.Spec.HolderIdentity != nil {
			s.locked = true
		}
	}
	return s.Reader.List(ctx, list, opts...)
}

func TestCreditRenewalRuntime(t *testing.T) {
	for _, tc := range []struct {
		prefix string
		extend bool
	}{{"cre", true}, {"crn", false}} {
		t.Run(tc.prefix, func(t *testing.T) {
			p, clock := clearRig(t, tc.prefix)
			ctx := context.Background()
			p.s.Reservations.Credit.DefaultEnabled = true
			setRules(t, onNode(p.n1, needsReservation))
			user := tc.prefix + "-alice"
			book := func(at time.Time) string {
				t.Helper()
				code, r := reserveWith(t, p.s, p.as(user), p.n1, at, at.Add(time.Hour), map[string]any{"purpose": "runtime test", "resourceType": "whole", "requestId": at.Format(time.RFC3339)})
				if code != http.StatusCreated {
					t.Fatalf("reserve: %d %+v", code, r)
				}
				return r.ID
			}
			id := book(p.slot)
			t.Cleanup(func() {
				_ = k8sClient.Delete(ctx, &api.UserCredit{ObjectMeta: metav1.ObjectMeta{Name: user}})
			})
			p.createGPU(user, "g1", 1, p.n1, http.StatusCreated)
			scan := &staleBookingScan{Reader: p.s.Reader, before: &api.UserCreditList{}}
			if err := p.s.Reader.List(ctx, scan.before); err != nil {
				t.Fatal(err)
			}
			if tc.extend {
				body := fmt.Sprintf(`{"end":%q}`, p.slot.Add(2*time.Hour).Format(time.RFC3339))
				r := doJSON(t, p.s.HandlePatchReservationForTest(), "PATCH", "/api/reservations/"+id, map[string]string{"id": id}, p.as(user), body)
				if r.Code != http.StatusOK {
					t.Fatalf("extend: %d %s", r.Code, r.Body)
				}
			} else {
				book(p.slot.Add(time.Hour))
			}
			*clock = p.slot.Add(time.Hour)
			p.s.Reader = scan
			p.s.EnforceReservations(ctx)
			if !scan.locked || !p.get(user+"-g1").Spec.Running {
				t.Fatalf("renewal lost, re-read with lease: %v", scan.locked)
			}
			var a api.UserCredit
			if err := p.s.Reader.Get(ctx, client_key_cluster(user), &a); err != nil {
				t.Fatal(err)
			}
			if a.Spec.Bookings[0].Status.Ended == tc.extend {
				t.Fatalf("incorrect original booking status: %+v", a.Spec.Bookings)
			}
			*clock = p.slot.Add(2 * time.Hour)
			p.s.EnforceReservations(ctx)
			devPodWhen(t, p, user+"-g1", "hibernated at renewed end", func(dp *api.DevPod) bool { return !dp.Spec.Running })
		})
	}
}

func TestClearingRechecksCancelledReservation(t *testing.T) {
	p, clock := clearRig(t, "crc")
	ctx := context.Background()
	p.createGPU("crc-bob", "g2", 2, p.n1, http.StatusCreated)
	alice := p.as("crc-alice")
	code, r := reserveAs(t, p.s, alice, p.n1, p.slot, p.slot.Add(time.Hour))
	if code != http.StatusCreated {
		t.Fatalf("reserve: %d %+v", code, r)
	}
	p.s.EnforceReservations(ctx)
	devPodWhen(t, p, "crc-bob-g2", "marked", marked(clock.Add(30*time.Minute), r.ID))
	scan := &staleBookingScan{Reader: p.s.Reader, beforeLegacy: &api.NodeReservationList{}}
	if err := p.s.Reader.List(ctx, scan.beforeLegacy); err != nil {
		t.Fatal(err)
	}
	del := doJSON(t, p.s.HandleDeleteReservationForTest(), "DELETE", "/api/reservations/"+r.ID, map[string]string{"id": r.ID}, alice, "")
	if del.Code != http.StatusNoContent {
		t.Fatalf("cancel: %d %s", del.Code, del.Body)
	}
	p.s.Reader = scan
	*clock = clock.Add(31 * time.Minute)
	p.s.EnforceReservations(ctx)
	devPodWhen(t, p, "crc-bob-g2", "unmarked after cancellation", unmarked)
	if !scan.locked {
		t.Fatal("cancellation not re-checked under the writer lease")
	}
}
