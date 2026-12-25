// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode/credit"
)

// Simulate a crash both before a write and after Kubernetes has durably
// stored a change but the caller did not receive the response.
type interruptedArchive struct {
	client.Client
	stage string
}

var errInterrupted = errors.New("archive interrupted")

func (c *interruptedArchive) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	_, archive := obj.(*api.UserCreditHistory)
	if archive && c.stage == "create" {
		return errInterrupted
	}
	if err := c.Client.Create(ctx, obj, opts...); err != nil {
		return err
	}
	if archive && c.stage == "created" {
		return errInterrupted
	}
	return nil
}

func (c *interruptedArchive) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	a, account := obj.(*api.UserCredit)
	final := account && a.Spec.Pending == nil
	if final && c.stage == "publish" {
		return errInterrupted
	}
	if err := c.Client.Update(ctx, obj, opts...); err != nil {
		return err
	}
	if final && c.stage == "published" {
		return errInterrupted
	}
	return nil
}

func (c *interruptedArchive) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	if err := c.Client.Patch(ctx, obj, patch, opts...); err != nil {
		return err
	}
	if _, ok := obj.(*api.UserCreditHistory); ok && c.stage == "appended" {
		return errInterrupted
	}
	return nil
}

// noArchiveScan: the archive's scan of the accounts fails (nothing else).
type noArchiveScan struct{ client.Client }

func (c noArchiveScan) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if _, ok := list.(*api.UserCreditList); ok {
		return errInterrupted
	}
	return c.Client.List(ctx, list, opts...)
}

func TestCreditArchiveRecovery(t *testing.T) {
	s, sm, now, node := rsvRig(t, "arch")
	cs := creditOn(t, s)
	s.Reservations.Now = func() time.Time { return now }
	ctx := context.Background()
	other, _ := newServerWith(sm)
	other.Reservations = s.Reservations
	co := creditOn(t, other)
	w := world{t: t, s: s, sm: sm, h: s.Routes()}
	const user = "archive-user"
	const base = "/api/reservations/credit"
	const mine = base + "/history"
	const audit = "/api/admin/reservations/credit/users/" + user + "/history"
	u := &api.User{ObjectMeta: metav1.ObjectMeta{Name: user}}
	u.Spec.DisplayName = "Archive Tester"
	if err := s.Client.Create(ctx, u); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Client.Delete(ctx, u) })
	second := "arch-more"
	creditTestNode(t, k8sClient, second, 8)
	order := fmt.Sprintf(`{"targets":[{"node":%q},{"node":%q}],"resourceType":"gpu","purpose":"training","start":"2026-11-12T05:00:00Z","end":"2026-11-12T07:00:00Z","requestId":"multi"}`, node, second)
	call := func(who, method, path, body string, want int) map[string]any {
		t.Helper()
		code, out, _ := w.call(who, method, path, body)
		if code != want {
			t.Fatalf("%s %s %d: %v", method, path, code, out)
		}
		return out
	}
	get := func() api.UserCredit {
		t.Helper()
		var a api.UserCredit
		if err := s.Reader.Get(ctx, client.ObjectKey{Name: user}, &a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	shard := func(name string) api.UserCreditHistory {
		t.Helper()
		var h api.UserCreditHistory
		if err := s.Reader.Get(ctx, client.ObjectKey{Name: name}, &h); err != nil {
			t.Fatal(err)
		}
		return h
	}
	fail := func(stage string) {
		t.Helper()
		s.Client = &interruptedArchive{Client: k8sClient, stage: stage}
		err := cs.ArchiveAccount(ctx, user)
		s.Client = k8sClient
		if !errors.Is(err, errInterrupted) {
			t.Fatalf("expected %s interruption, got %v", stage, err)
		}
	}
	concurrent := func() {
		t.Helper()
		done := make(chan error, 2)
		for _, m := range []*credit.Mode{cs, co} {
			go func() { done <- m.ArchiveAccount(ctx, user) }()
		}
		for range 2 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
	}
	book := func() []any { return call(user, "POST", base+"/book", order, 201)["items"].([]any) }
	const directory = "/api/admin/reservations/credit/accounts?q=archive%20TESTER"
	call(user, "GET", directory, "", 403)
	call("root", "GET", "/api/admin/reservations/credit/accounts?page=0", "", 400)
	account := func() map[string]any {
		t.Helper()
		out := call("root", "GET", directory, "", 200)
		if out["total"] != float64(1) {
			t.Fatal(out)
		}
		return out["items"].([]any)[0].(map[string]any)
	}
	before := account()
	if before["user"] != user || before["balanceUnits"] != float64(25*512) || before["grants"].([]any)[0].(map[string]any)["issuedUnits"] != float64(25*512) {
		t.Fatal(before)
	}
	if err := s.Reader.Get(ctx, client.ObjectKey{Name: user}, &api.UserCredit{}); !apierrors.IsNotFound(err) {
		t.Fatal("listing created an account", err)
	}
	initial := book()
	first := initial[0].(map[string]any)["id"].(string)
	last := initial[1].(map[string]any)["id"].(string)
	call(user, "PATCH", base+"/bookings/"+first, `{"purpose":"changed"}`, 200)
	call(user, "DELETE", base+"/bookings/"+first, "", 204)
	// rounds that end it (once the index has the cancellation) but archive
	// nothing (credit's Round archives right after the ends): the archive
	// below is the test's own
	endedBy := func(id string) {
		t.Helper()
		waitFor(t, func() bool {
			enforceKeepingAccounts(ctx, s)
			a := get()
			return slices.ContainsFunc(a.Spec.Bookings, func(b api.CreditBooking) bool { return b.ID == id && b.Status.Ended })
		})
	}
	checkDetails := func() {
		t.Helper()
		rows := call(user, "GET", mine, "", 200)["items"].([]any)
		if len(rows) != 2 {
			t.Fatal(rows)
		}
		for _, item := range rows {
			v := item.(map[string]any)
			entries := v["entries"].([]any)
			if len(entries) == 0 || entries[0].(map[string]any)["deltaUnits"] != float64(-768) {
				t.Fatal(v)
			}
			for _, raw := range entries {
				e := raw.(map[string]any)
				if e["bookingId"] != v["bookingId"] || e["node"] != v["node"] || e["cluster"] != v["cluster"] {
					t.Fatal("mixed transactions", v)
				}
			}
			if v["phase"] == "Cancelled" {
				if len(entries) != 2 || entries[1].(map[string]any)["deltaUnits"] != float64(768) {
					t.Fatal(v)
				}
			} else if len(entries) != 1 {
				t.Fatal(v)
			}
		}
	}
	endedBy(first)
	checkDetails()
	fail("create")
	a := get()
	if a.Spec.Pending == nil || len(a.Spec.Bookings) != 2 || len(a.Spec.Entries) != 3 {
		t.Fatalf("source not retained: %+v", a.Spec)
	}
	fail("created")
	fail("publish")
	a = get()
	if a.Spec.History != nil || len(a.Spec.Bookings) != 2 || a.Spec.Pending == nil {
		t.Fatal("uncommitted rows exposed")
	}
	h := shard(a.Spec.Pending.Target.Name)
	if len(h.Spec.Records) != 1 || len(h.Spec.Records[0].Entries) != 2 {
		t.Fatalf("duplicate or missing row: %+v", h.Spec)
	}
	row := h.Spec.Records[0].Booking
	if row.ID != first || row.UserUID != string(u.UID) || row.DisplayName != u.Spec.DisplayName || len(row.Events) != 4 || row.Events[0].ChargedUnits != 768 || len(row.Events[0].Payments) != 2 || row.Events[1].Reservation.Purpose != "changed" || row.Events[2].RefundedUnits != 768 || row.Events[2].ActorUID != string(u.UID) {
		t.Fatalf("incomplete audit: %+v", row)
	}
	checkDetails()
	if n := len(call(user, "GET", base+"/account", "", 200)["entries"].([]any)); n != 3 {
		t.Fatalf("unpublished transactions counted twice: %d", n)
	}
	concurrent()
	checkDetails()
	a = get()
	if a.Spec.History == nil || a.Spec.History.Count != 1 || a.Spec.Pending != nil || len(a.Spec.Bookings) != 1 || len(a.Spec.Entries) != 1 || a.Spec.TotalUsedUnits != 768 {
		t.Fatalf("publish: %+v", a.Spec)
	}
	if got := book(); len(got) != 2 || got[0].(map[string]any)["id"] != first || got[1].(map[string]any)["id"] != last {
		t.Fatalf("multi node replay: %v", got)
	}
	call(user, "POST", base+"/book", strings.Replace(order, "training", "changed again", 1), 409)
	call(user, "GET", audit, "", 403)
	after := account()
	if after["balanceUnits"] != float64(25*512-768) || after["totalUsedUnits"] != float64(768) || after["bookings"] != nil {
		t.Fatal(after)
	}
	call("root", "GET", audit+"?view=unknown", "", 400)
	// The cancelled order was paid and refunded before the reserved period.
	booked := call("root", "GET", audit+"?view=bookings&from=2026-11-12T05:00:00Z&limit=1", "", 200)
	cancelled := call("root", "GET", audit+"?view=bookings&from=2026-11-12T05:00:00Z&limit=1&cursor="+booked["next"].(string), "", 200)["items"].([]any)[0].(map[string]any)
	if cancelled["phase"] != "Cancelled" || cancelled["id"] != first || cancelled["purpose"] != "changed" || cancelled["booking"] != nil {
		t.Fatal(cancelled)
	}
	entries := call("root", "GET", audit+"?view=entries&to=2026-11-12T04:00:00Z", "", 200)["items"].([]any)
	if len(entries) != 2 || len(entries[1].(map[string]any)["entries"].([]any)) != 2 || entries[1].(map[string]any)["booking"] != nil {
		t.Fatal(entries)
	}
	if rows := call("root", "GET", audit+"?view=entries&from=2026-11-12T05:00:00Z", "", 200)["items"].([]any); len(rows) != 0 {
		t.Fatal(rows)
	}
	// A new append must be invisible until publication, including on the
	// second page of a read that began while the append was pending.
	call(user, "DELETE", base+"/bookings/"+last, "", 204)
	endedBy(last)
	fail("appended")
	page := call(user, "GET", mine+"?limit=1", "", 200)
	cursor := page["next"].(string)
	if page["items"].([]any)[0].(map[string]any)["id"] != last {
		t.Fatal(page)
	}
	fail("published")
	concurrent()
	page = call(user, "GET", mine+"?limit=1&cursor="+cursor, "", 200)
	if page["items"].([]any)[0].(map[string]any)["id"] != first || page["next"] != nil {
		t.Fatal(page)
	}
	call(user, "GET", mine+"?cursor="+cursor+"x", "", 400)
	a = get()
	if len(a.Spec.Bookings) != 0 || len(a.Spec.Entries) != 0 || a.Spec.History.Count != 2 || len(shard(h.Name).Spec.Records) != 2 || a.Spec.TotalUsedUnits != 0 {
		t.Fatalf("published: %+v", a.Spec)
	}
	if got := book(); len(got) != 2 || len(get().Spec.Bookings) != 0 {
		t.Fatal("recreated an archived order")
	}
	checkDetails()
	if entries := call(user, "GET", base+"/account?entries=live", "", 200)["entries"].([]any); len(entries) != 0 {
		t.Fatal(entries)
	}
	credits := call(user, "GET", base+"/account", "", 200)
	if credits["usedThisWeekUnits"] != float64(0) || len(credits["entries"].([]any)) != 4 || credits["balanceUnits"] != float64(25*512) {
		t.Fatal(credits)
	}
	// The old archive remains reachable through a new month's head.
	now = now.AddDate(0, 1, 0)
	order = strings.ReplaceAll(strings.Replace(order, "multi", "month", 1), "2026-11-12", "2026-12-12")
	month := book()[0].(map[string]any)["id"].(string)
	now = now.Add(6 * time.Hour)
	endedBy(month)
	fail("created")
	now = now.AddDate(0, 4, 0)
	concurrent()
	a = get()
	if a.Spec.History == nil || !strings.Contains(a.Spec.History.Name, "202612") || a.Spec.History.Count != 2 || len(a.Spec.Bookings) != 0 || a.Spec.TotalUsedUnits == 0 {
		t.Fatalf("cross-month retry: %+v", a.Spec)
	}
	newer := shard(a.Spec.History.Name)
	if newer.Spec.Previous == nil || newer.Spec.Previous.Name != h.Name || len(newer.Spec.Records[0].Booking.Payments) == 0 {
		t.Fatal("missing link or payment detail")
	}
	if rows := call("root", "GET", audit, "", 200)["items"].([]any); len(rows) != 4 {
		t.Fatalf("audit rows: %v", rows)
	}
	if rows := call(user, "GET", mine, "", 200)["items"].([]any); len(rows) != 4 {
		t.Fatalf("personal rows: %v", rows)
	}
}

// Upgrade a ledger containing old settled orders and a surviving transaction
// without its booking. Roll by size and verify exact coverage.
func TestCreditArchiveRollover(t *testing.T) {
	s, sm, now, node := rsvRig(t, "shards")
	cs := creditOn(t, s)
	ctx := context.Background()
	const user = "shard-user"
	a := api.UserCredit{ObjectMeta: metav1.ObjectMeta{Name: user}}
	end := now.AddDate(0, -5, 0)
	for i := range 1000 {
		id := fmt.Sprintf("old-%d", i)
		a.Spec.Bookings = append(a.Spec.Bookings, api.CreditBooking{ID: id, BookingID: id, Channel: "priority", ResourceType: "gpu", Status: api.NodeReservationStatus{Ended: true}, Reservation: api.NodeReservationSpec{
			Start: metav1.NewTime(end.Add(-time.Hour)), End: metav1.NewTime(end), User: user, Node: node, Purpose: strings.Repeat("旧", 140),
		}})
	}
	a.Spec.Entries = []api.CreditEntry{{At: metav1.NewTime(end), BookingID: "pruned", Node: node, Reason: "book", DeltaUnits: -64}}
	if err := s.Client.Create(ctx, &a); err != nil {
		t.Fatal(err)
	}
	get := func() api.UserCredit {
		var current api.UserCredit
		if err := s.Reader.Get(ctx, client.ObjectKey{Name: user}, &current); err != nil {
			t.Fatal(err)
		}
		return current
	}
	if err := cs.ArchiveAccount(ctx, user); err != nil {
		t.Fatal(err)
	}
	first := get()
	if len(first.Spec.Bookings) == 0 || first.Spec.History == nil {
		t.Fatal("expected size rotation")
	}
	if err := cs.ArchiveAccount(ctx, user); err != nil {
		t.Fatal(err)
	}
	current := get()
	if current.Spec.History.Name == first.Spec.History.Name || len(current.Spec.Bookings) != 0 || len(current.Spec.Entries) != 0 {
		t.Fatalf("rotation failed: %v -> %v remaining bookings %d entries %d", first.Spec.History, current.Spec.History, len(current.Spec.Bookings), len(current.Spec.Entries))
	}
	seen := map[string]bool{}
	orphans := 0
	for ref := current.Spec.History; ref != nil; {
		var h api.UserCreditHistory
		if err := s.Reader.Get(ctx, client.ObjectKey{Name: ref.Name}, &h); err != nil {
			t.Fatal(err)
		}
		if data, err := json.Marshal(h.Spec); err != nil || len(data) > 512<<10 {
			t.Fatalf("oversized archive %d %v", len(data), err)
		}
		if int(ref.Count) != len(h.Spec.Records) {
			t.Fatal("unpublished suffix")
		}
		for _, r := range h.Spec.Records {
			if r.Booking == nil {
				orphans += len(r.Entries)
				continue
			}
			if seen[r.Booking.ID] {
				t.Fatalf("duplicate %s", r.Booking.ID)
			}
			seen[r.Booking.ID] = true
		}
		ref = h.Spec.Previous
	}
	if len(seen) != 1000 || orphans != 1 {
		t.Fatalf("bookings %d orphan entries %d", len(seen), orphans)
	}
	w := world{t: t, s: s, sm: sm, h: s.Routes()}
	count := 0
	cursor := ""
	for page := range 101 {
		path := "/api/reservations/credit/history"
		if page > 0 {
			path += "?limit=50&cursor=" + cursor // Oversized requests are capped too.
		}
		code, out, _ := w.call(user, "GET", path, "")
		if code != 200 {
			t.Fatal(code, out)
		}
		n := len(out["items"].([]any))
		if n > 10 || (page == 0 && n != 10) {
			t.Fatalf("personal history page %d returned %d rows", page+1, n)
		}
		count += n
		cursor, _ = out["next"].(string)
		if cursor == "" {
			break
		}
	}
	if count != 1000 || cursor != "" {
		t.Fatalf("paged %d", count)
	}
}

// Divergent data at the pinned position must block publication. A failed
// verification cannot be "fixed" by appending the same record elsewhere.
type badHistoryRead struct{ client.Reader }

func (r badHistoryRead) Get(ctx context.Context, k client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := r.Reader.Get(ctx, k, obj, opts...); err != nil {
		return err
	}
	if h, ok := obj.(*api.UserCreditHistory); ok {
		h.Spec.Records[0].Booking.PaidUnits++
	}
	return nil
}

func TestCreditArchiveVerification(t *testing.T) {
	s, sm, now, node := rsvRig(t, "arch-check")
	cs := creditOn(t, s)
	ctx := context.Background()
	const user = "arch-check-user"
	s.Reservations.Now = func() time.Time { return now }
	start := now.Truncate(time.Hour)
	code, created := creditBook(t, s, forge(sm, user, false), node, start, start.Add(4*time.Hour), map[string]any{"resourceType": "gpu", "purpose": "check", "requestId": "original"})
	if code != 201 {
		t.Fatal(code, created)
	}
	w := world{t: t, s: s, sm: sm, h: s.Routes()}
	now = now.Add(10 * time.Minute)
	if code, out, _ := w.call(user, "DELETE", "/api/reservations/credit/bookings/"+created.ID, ""); code != 204 {
		t.Fatal(code, out)
	}
	// the round archives too (credit's Round, after the ends): with the same divergent read
	reader := s.Reader
	s.Reader = badHistoryRead{reader}
	s.EnforceReservations(ctx)
	for range 2 {
		if err := cs.ArchiveAccount(ctx, user); err == nil || !strings.Contains(err.Error(), "mismatch") {
			t.Fatalf("accepted divergent history: %v", err)
		}
	}
	s.Reader = reader
	var a api.UserCredit
	if err := s.Reader.Get(ctx, client.ObjectKey{Name: user}, &a); err != nil {
		t.Fatal(err)
	}
	if len(a.Spec.Bookings) != 1 || a.Spec.Pending == nil || a.Spec.History != nil || len(a.Spec.Entries) != 2 {
		t.Fatal("lost source after verification error")
	}
	if a.Spec.Bookings[0].Events[1].Action != "released" {
		t.Fatal(a.Spec.Bookings[0].Events)
	}
	if err := cs.ArchiveAccount(ctx, user); err != nil {
		t.Fatal(err)
	}
	probe := &creditReadProbe{Reader: reader}
	s.Reader = probe
	const base, credit = "/api/reservations", "/api/reservations/credit"
	for _, path := range []string{base + "?mode=credit", credit + "/history?active=1", credit + "/account?entries=live", base + "/next?mode=credit"} {
		if code, out, _ := w.call(user, "GET", path, ""); code != 200 {
			t.Fatal(code, out)
		} else if path == credit+"/account?entries=live" && out["usedThisWeekUnits"] != float64(a.Spec.TotalUsedUnits) {
			t.Fatal(out)
		}
	}
	req := fmt.Sprintf(`{"targets":[{"node":%q}],"start":"2026-11-12T03:00:00Z","end":"2026-11-12T04:00:00Z","resourceType":"gpu","purpose":"new","requestId":"other"}`, node)
	if code, out, _ := w.call(user, "POST", credit+"/quote", req); code != 200 {
		t.Fatal(code, out)
	}
	if code, out, _ := w.call(user, "POST", credit+"/book", req); code != 201 {
		t.Fatal(code, out)
	}
	if probe.history != 0 {
		t.Fatalf("hot path read history %d times", probe.history)
	}
	if code, out, _ := w.call(user, "GET", credit+"/history", ""); code != 200 || len(out["items"].([]any)) != 2 || probe.history != 1 {
		t.Fatal(code, out, probe.history)
	}
}

// A pre-upgrade record can have missed its end while the console was
// offline. With no subsequent user writes the leader still moves it.
func TestCreditArchiveLeader(t *testing.T) {
	s, _, now, node := rsvRig(t, "arch-leader")
	creditOn(t, s)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	user := "archive-idle"
	end := now.AddDate(0, -6, 0)
	a := &api.UserCredit{ObjectMeta: metav1.ObjectMeta{Name: user}}
	a.Spec.Bookings = []api.CreditBooking{{ID: "credit-idle", BookingID: "idle", Channel: "priority", ResourceType: "gpu", Reservation: api.NodeReservationSpec{Start: metav1.NewTime(end.Add(-time.Hour)), End: metav1.NewTime(end), Node: node, User: user}}}
	if err := s.Client.Create(ctx, a); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); s.RunReservations(ctx, func() bool { return true }) }()
	defer func() { cancel(); <-done }()
	for {
		var current api.UserCredit
		if err := s.Reader.Get(ctx, client.ObjectKey{Name: user}, &current); err != nil {
			t.Fatal(err)
		}
		if current.Spec.History != nil {
			if current.Spec.History.Count != 1 || len(current.Spec.Bookings) != 0 {
				t.Fatal("invalid published archive")
			}
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("leader did not archive idle account")
		case <-time.After(250 * time.Millisecond):
		}
	}
}
