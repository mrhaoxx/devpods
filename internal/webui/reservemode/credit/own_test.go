// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
)

// ownHost: a console whose request covers clusters (a token's), every
// cluster in credit, the caller managing nothing.
type ownHost struct {
	reservemode.Host
	c        client.Client
	clusters []string
	now      time.Time
}

func (h *ownHost) Reader() client.Reader { return h.c }
func (h *ownHost) Client() client.Client { return h.c }
func (h *ownHost) Now() time.Time        { return h.now }
func (h *ownHost) Clusters(context.Context, reservemode.Session) []string {
	return h.clusters
}
func (h *ownHost) ModeOf(context.Context, string, bool) (string, bool, error) {
	return Name, false, nil
}
func (h *ownHost) MayManage(context.Context, reservemode.Session, string, string) bool {
	return false
}
func (h *ownHost) WriteError(w http.ResponseWriter, status int, _, _ string, _ any) {
	w.WriteHeader(status)
}

// TestOwnBookingOfCoveredClusters: a booking is found only in the clusters
// the request covers — a token naming two clusters does not reach one of a
// third.
func TestOwnBookingOfCoveredClusters(t *testing.T) {
	now := time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	a := &api.UserCredit{ObjectMeta: metav1.ObjectMeta{Name: "alice"}}
	a.Spec.Bookings = []api.CreditBooking{{ID: "credit-1", BookingID: "o1", Channel: "priority", ResourceType: "gpu",
		Reservation: api.NodeReservationSpec{Cluster: "a", Node: "n1", User: "alice", Start: metav1.NewTime(now.Add(time.Hour)), End: metav1.NewTime(now.Add(2 * time.Hour))}}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(a).Build()
	for _, tc := range []struct {
		clusters []string
		found    bool
	}{
		{[]string{"a"}, true},
		{[]string{"a", "b", "c"}, true},
		{[]string{"b"}, false},
		{[]string{"b", "c"}, false}, // the token names two clusters, neither the booking's
	} {
		m := New(CreditRules{})
		m.h = &ownHost{c: c, clusters: tc.clusters, now: now}
		w := httptest.NewRecorder()
		r := httptest.NewRequest("DELETE", "/api/reservations/credit/bookings/credit-1", nil)
		r.SetPathValue("id", "credit-1")
		nr, ok := m.ownBooking(w, r, reservemode.Session{User: "alice"}, now)
		if ok != tc.found || (ok && nr.Name != "credit-1") || (!ok && w.Code != http.StatusNotFound) {
			t.Errorf("clusters %v: found %v (%d), want %v", tc.clusters, ok, w.Code, tc.found)
		}
	}
}

// Old clients expect at most 50 archived entries, newest appends winning
// ties. Ignore the unpublished tail even if it has a newer timestamp.
func TestCreditLegacyEntries(t *testing.T) {
	now := time.Date(2026, 12, 25, 2, 0, 0, 0, time.UTC)
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	a := &api.UserCredit{ObjectMeta: metav1.ObjectMeta{Name: "alice", UID: "uid"}}
	a.Spec.History = &api.CreditHistoryRef{Name: "head", Count: 1}
	shard := func(name string) *api.UserCreditHistory {
		h := &api.UserCreditHistory{ObjectMeta: metav1.ObjectMeta{Name: name}}
		h.Spec.User, h.Spec.AccountUID = a.Name, string(a.UID)
		h.Spec.Records = make([]api.CreditHistoryRecord, 1)
		return h
	}
	older, head := shard("older"), shard("head")
	head.Spec.Previous = &api.CreditHistoryRef{Name: "older", Count: 1}
	for i := int64(1); i <= 50; i++ {
		row := &older.Spec.Records[0]
		row.Entries = append(row.Entries, api.CreditEntry{At: metav1.NewTime(now), DeltaUnits: i})
	}
	head.Spec.Records[0].Entries = []api.CreditEntry{{At: metav1.NewTime(now), DeltaUnits: 51}}
	head.Spec.Records = append(head.Spec.Records, api.CreditHistoryRecord{
		Entries: []api.CreditEntry{{At: metav1.NewTime(now.Add(time.Second)), DeltaUnits: 52}},
	})
	m := New(CreditRules{})
	m.h = &ownHost{c: fake.NewClientBuilder().WithScheme(scheme).WithObjects(older, head).Build()}
	got, err := m.recentArchived(context.Background(), a, now.Add(keptFor))
	if err != nil || len(got) != 50 || got[0].DeltaUnits != 2 || got[49].DeltaUnits != 51 {
		t.Fatalf("unexpected legacy ledger: %v, %v", got, err)
	}
	got, err = m.recentArchived(context.Background(), a, now.Add(keptFor+time.Second))
	if err != nil || len(got) != 0 {
		t.Fatalf("expired or unpublished ledger: %v, %v", got, err)
	}
}
