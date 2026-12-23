// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// Count authoritative reads separately from the shared informer. Even a
// permission check nested inside a quote must not fetch all accounts.
type creditReadProbe struct {
	client.Reader
	gets    []string
	lists   int
	legacy  int
	history int
}

func (p *creditReadProbe) Get(ctx context.Context, k client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*api.UserCreditHistory); ok {
		p.history++
	}
	if _, ok := obj.(*api.UserCredit); ok {
		p.gets = append(p.gets, k.Name)
	}
	return p.Reader.Get(ctx, k, obj, opts...)
}

func (p *creditReadProbe) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	switch list.(type) {
	case *api.UserCreditHistoryList:
		p.history++
	case *api.UserCreditList:
		p.lists++
	case *api.NodeReservationList:
		p.legacy++
	}
	return p.Reader.List(ctx, list, opts...)
}

func TestCreditIndexedReads(t *testing.T) {
	t.Skip("Task 5 of the reservation-modes plan: credit's Live from the informer index")
	writer, sm, _, node := rsvRig(t, "idx")
	creditOn(t, writer)
	reader, _ := newServerWith(sm)
	reader.Reservations = writer.Reservations
	creditOn(t, reader)
	probe := &creditReadProbe{Reader: reader.Reader}
	reader.Reader = probe
	read := world{t: t, s: reader, sm: sm, h: reader.Routes()}
	write := world{t: t, s: writer, sm: sm, h: writer.Routes()}
	const base, credit = "/api/reservations", "/api/reservations/credit"
	order := fmt.Sprintf(`{"targets":[{"node":%q}],"resourceType":"gpu","purpose":"testing","start":"2026-11-12T03:00:00Z","end":"2026-11-12T04:00:00Z","requestId":"test"}`, node)
	check := func(user, method, path, body string, want int, gets ...string) map[string]any {
		t.Helper()
		probe.gets = nil
		code, out, _ := read.call(user, method, path, body)
		if code != want || probe.lists != 0 || probe.legacy != 0 || !slices.Equal(probe.gets, gets) {
			t.Fatalf("%s %s: %d %v, credit GETs %v (want %v), credit LISTs %d legacy LISTs %d", method, path, code, out, probe.gets, gets, probe.lists, probe.legacy)
		}
		return out
	}
	calendar := func() []any {
		return check("bob", "GET", base+"?mode=credit&node="+node, "", 200)["items"].([]any)
	}
	if len(calendar()) != 0 {
		t.Fatal("unexpected initial booking")
	}
	check("bob", "GET", "/api/nodes", "", 200)
	check("bob", "GET", base+"?mine=1&mode=credit", "", 200, "bob")
	check("bob", "GET", credit+"/account", "", 200, "bob")
	quote := check("bob", "POST", credit+"/quote", order, 200, "bob")
	code, created, _ := write.call("alice", "POST", credit+"/book", order)
	if code != http.StatusCreated {
		t.Fatalf("book: %d %v", code, created)
	}
	id := created["items"].([]any)[0].(map[string]any)["id"].(string)
	mine := check("alice", "GET", base+"?mine=1&mode=credit", "", 200, "alice")
	if len(mine["items"].([]any)) != 1 {
		t.Fatalf("mine: %v", mine)
	}
	check("alice", "GET", base+"/next?mode=credit", "", 200, "alice")
	check("alice", "GET", credit+"/account", "", 200, "alice")
	check("alice", "POST", credit+"/quote", order, 409, "alice")
	waitFor(t, func() bool { return len(calendar()) == 1 })
	other := calendar()[0].(map[string]any)
	if other["channel"] != "priority" || other["purpose"] != "testing" || other["paidUnits"] != nil || other["bookingId"] != nil {
		t.Fatalf("another user's calendar entry: %v", other)
	}
	check("bob", "POST", credit+"/quote", order, 409, "bob")
	release := fmt.Sprintf(`{"targets":[{"node":%q}],"id":%q,"release":true}`, node, id)
	check("alice", "POST", credit+"/quote", release, 200, "alice")
	// A previously valid quote cannot override a conflicting write.
	stale := fmt.Sprintf(`%s,"quoteId":%q}`, order[:len(order)-1], quote["quoteId"])
	if code, out, _ := read.call("bob", "POST", credit+"/book", stale); code != 409 || out["code"] != "RESERVATION_CONFLICT" || probe.lists == 0 || probe.legacy != 0 {
		t.Fatalf("commit did not revalidate credit bookings: %d %v", code, out)
	}
	probe.lists = 0
	if code, out, _ := write.call("alice", "DELETE", credit+"/bookings/"+id, ""); code != 204 {
		t.Fatalf("release: %d %v", code, out)
	}
	check("alice", "POST", credit+"/quote", order, 200, "alice")
	waitFor(t, func() bool {
		rows := calendar()
		return len(rows) == 0
	})
	check("bob", "POST", credit+"/quote", order, 200, "bob")
	if err := k8sClient.Delete(context.Background(), &api.UserCredit{ObjectMeta: metav1.ObjectMeta{Name: "alice"}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(calendar()) == 0 })

	creditOff(reader)
	probe.gets = nil
	if code, _, _ := read.call("bob", "GET", base+"?mode=legacy", ""); code != 200 || probe.legacy != 1 || probe.lists != 0 || len(probe.gets) != 0 {
		t.Fatalf("legacy calendar read the wrong store: %d, %+v", code, probe)
	}
}

func TestCreditModeIsolatedPermits(t *testing.T) {
	p, clock := clearRig(t, "modes")
	ctx := context.Background()
	setRules(t, onNode(p.n1, needsReservation))
	end := p.slot.Add(time.Hour)
	if code, r := reserveAs(t, p.s, p.as("modes-alice"), p.n1, p.slot, end); code != 201 {
		t.Fatalf("legacy: %d %v", code, r)
	}
	creditOn(t, p.s)
	p.createGPU("modes-alice", "blocked", 1, p.n1, http.StatusConflict)
	if code, r := creditBook(t, p.s, p.as("modes-bob"), p.n1, p.slot, end, map[string]any{"purpose": "test", "resourceType": "whole", "requestId": "modes"}); code != 201 {
		t.Fatalf("credit: %d %v", code, r)
	}
	creditOff(p.s)
	p.createGPU("modes-bob", "blocked", 1, p.n1, http.StatusConflict)
	p.createGPU("modes-alice", "allowed", 1, p.n1, http.StatusCreated)
	creditOn(t, p.s)
	*clock = end
	p.s.EnforceReservations(ctx)
	if !p.get("modes-alice-allowed").Spec.Running {
		t.Fatal("inactive legacy order hibernated a DevPod")
	}
}
