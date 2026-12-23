// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/webui"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
)

// modeWorld: a console of clusters a and b with reservations on, a
// reservable machine in each (<prefix>-a1, <prefix>-b1), and the modes
// given enabled. now is the console's clock.
func modeWorld(t *testing.T, prefix string, modes ...reservemode.Mode) (*world, time.Time) {
	t.Helper()
	w := setupWorld(t)
	now := time.Now().UTC().Truncate(time.Hour)
	w.s.Reservations = &webui.ReservationRules{Granularity: 10 * time.Minute, MaxDuration: 72 * time.Hour, MaxAdvance: 14 * 24 * time.Hour,
		ClearNotice: 30 * time.Minute, Now: func() time.Time { return now }}
	if len(modes) > 0 {
		reg, err := reservemode.NewRegistry(modes...)
		if err != nil {
			t.Fatal(err)
		}
		w.s.Modes = reg
		if err := w.s.StartModes(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
	}
	w.h = w.s.Routes()
	modeNode(t, w.a, prefix+"-a1")
	modeNode(t, w.b, prefix+"-b1")
	w.until("machines in both clusters", func() bool {
		code, out, _ := w.call("root", "GET", "/api/nodes", "")
		return code == 200 && len(nodeChoices(out, prefix)) == 2
	})
	t.Cleanup(func() {
		var list devpodv1alpha1.NodeReservationList
		_ = w.a.List(context.Background(), &list)
		for i := range list.Items {
			_ = w.a.Delete(context.Background(), &list.Items[i])
		}
	})
	return w, now
}

// nodeChoices: GET /api/nodes's items of machines named prefix-…, by
// "cluster/name".
func nodeChoices(out map[string]any, prefix string) map[string]map[string]any {
	got := map[string]map[string]any{}
	items, _ := out["items"].([]any)
	for _, it := range items {
		m := it.(map[string]any)
		if name, _ := m["name"].(string); len(name) > len(prefix) && name[:len(prefix)] == prefix {
			cluster, _ := m["cluster"].(string)
			got[cluster+"/"+name] = m
		}
	}
	return got
}

// basicRow makes one of the console's own reservations (basic).
func basicRow(t *testing.T, w *world, name, cluster, node, user string, start, end time.Time) {
	t.Helper()
	nr := &devpodv1alpha1.NodeReservation{ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: devpodv1alpha1.NodeReservationSpec{Cluster: cluster, Node: node, User: user, Start: metav1.NewTime(start), End: metav1.NewTime(end)}}
	if err := w.a.Create(context.Background(), nr); err != nil {
		t.Fatal(err)
	}
}

// setMode writes cluster's spec.reservationMode as kubectl would.
func setMode(t *testing.T, w *world, cluster, mode string) {
	t.Helper()
	ctx := context.Background()
	var c devpodv1alpha1.Cluster
	if err := w.a.Get(ctx, types.NamespacedName{Name: cluster}, &c); err != nil {
		t.Fatal(err)
	}
	c.Spec.ReservationMode = mode
	if err := w.a.Update(ctx, &c); err != nil {
		t.Fatal(err)
	}
}

// mineOn: whether alice's GET /api/nodes says she holds machine key now,
// and how many reservations not over it shows there.
func mineOn(w *world, prefix, key string) (bool, float64) {
	code, out, _ := w.call("alice", "GET", "/api/nodes", "")
	if code != 200 {
		return false, -1
	}
	m := nodeChoices(out, prefix)[key]
	if m == nil {
		return false, -1
	}
	pending, _ := m["pending"].(float64)
	return m["mine"] != nil, pending
}

// listed: the ids GET path lists (items), by cluster/id.
func listed(w *world, user, path string) (int, []string, map[string]map[string]any) {
	code, out, _ := w.call(user, "GET", path, "")
	var ids []string
	rows := map[string]map[string]any{}
	items, _ := out["items"].([]any)
	for _, it := range items {
		m := it.(map[string]any)
		key := fmt.Sprintf("%v/%v", m["cluster"], m["id"])
		ids = append(ids, key)
		rows[key] = m
	}
	slices.Sort(ids)
	return code, ids, rows
}

// TestBasicOnlyMakesNoCalls: a console with no mode enabled besides the
// built-in one reads and writes reservations as main does — no Lease, no
// UserCredit, no Cluster from the API server.
func TestBasicOnlyMakesNoCalls(t *testing.T) {
	w, now := modeWorld(t, "nocalls")
	basicRow(t, w, "nocalls-a", "a", "nocalls-a1", "alice", now.Add(-time.Hour), now.Add(time.Hour))
	basicRow(t, w, "nocalls-b", "b", "nocalls-b1", "alice", now.Add(-2*time.Hour), now.Add(-time.Hour))
	reader := &recordingReader{Reader: w.s.Reader}
	cached := &recordingReader{}
	w.s.Reader = reader
	w.s.Client = &recordingClient{Client: w.s.Client, rec: cached}
	w.h = w.s.Routes()
	for _, path := range []string{"/api/reservations", "/api/reservations/next", "/api/nodes"} {
		if code, out, _ := w.call("alice", "GET", path, ""); code != 200 {
			t.Fatalf("%s: %d %v", path, code, out)
		}
	}
	body := fmt.Sprintf(`{"node":"nocalls-a1","start":%q,"end":%q}`, now.Add(2*time.Hour).Format(time.RFC3339), now.Add(3*time.Hour).Format(time.RFC3339))
	if code, out, _ := w.call("alice", "POST", "/api/clusters/a/reservations", body); code != 201 {
		t.Fatalf("reserve: %d %v", code, out)
	}
	w.s.EnforceReservations(context.Background())
	for _, k := range append(reader.seen(), cached.seen()...) {
		if k == "Lease" || k == "UserCredit" || k == "UserCreditHistory" {
			t.Errorf("read %s", k)
		}
	}
	if slices.Contains(reader.seen(), "Cluster") {
		t.Errorf("read Cluster from the API server: %v", reader.seen())
	}
}

// TestFakeModeRows: a cluster in a mode has that mode's rows (permits,
// counted as not over) and not its old basic ones; the basic timeline
// lists basic clusters only; ?mode= lists the mode's, decorated.
func TestFakeModeRows(t *testing.T) {
	fake := newFakeMode("fake")
	w, now := modeWorld(t, "rows", fake)
	basicRow(t, w, "rows-basic-a", "a", "rows-a1", "alice", now.Add(-time.Hour), now.Add(time.Hour))
	basicRow(t, w, "rows-basic-b", "b", "rows-b1", "alice", now.Add(-time.Hour), now.Add(time.Hour))
	fake.add(fakeRow("fake", "fake-rows-1", "b", "rows-b1", "alice", now.Add(-time.Hour), now.Add(2*time.Hour)))
	setMode(t, w, "b", "fake")
	w.until("b's rows from the fake mode", func() bool {
		mine, pending := mineOn(w, "rows", "b/rows-b1")
		return mine && pending == 1
	})
	if mine, pending := mineOn(w, "rows", "a/rows-a1"); !mine || pending != 1 {
		t.Errorf("a: mine %v pending %v", mine, pending)
	}
	code, ids, rows := listed(w, "alice", "/api/reservations")
	if code != 200 || !slices.Equal(ids, []string{"a/rows-basic-a"}) {
		t.Errorf("basic timeline: %d %v", code, ids)
	}
	if _, has := rows["a/rows-basic-a"]["fake"]; has {
		t.Error("a basic row decorated")
	}
	code, ids, rows = listed(w, "alice", "/api/reservations?mode=fake")
	if code != 200 || !slices.Equal(ids, []string{"b/fake-rows-1"}) || rows["b/fake-rows-1"]["fake"] != true {
		t.Errorf("fake timeline: %d %v %v", code, ids, rows)
	}
	if code, _, _ := w.call("alice", "GET", "/api/reservations?mode=nope", ""); code != 400 {
		t.Errorf("?mode=nope: %d", code)
	}
	if code, _, _ := w.call("alice", "GET", "/api/reservations?mode=basic", ""); code != 200 {
		t.Errorf("?mode=basic: %d", code)
	}
	body := fmt.Sprintf(`{"node":"rows-b1","start":%q,"end":%q}`, now.Add(4*time.Hour).Format(time.RFC3339), now.Add(5*time.Hour).Format(time.RFC3339))
	if code, out, _ := w.call("alice", "POST", "/api/clusters/b/reservations", body); code != 409 || out["code"] != "RESERVATION_MODE" {
		t.Errorf("basic reservation in a fake cluster: %d %v", code, out)
	}
}

// TestFakeModeEndRound: a mode's ended rows are carried out inside its
// EndRound on the rows it hands over, and recorded through End; a row
// those fresh rows show extended is left alone.
func TestFakeModeEndRound(t *testing.T) {
	fake := newFakeMode("fake")
	w, now := modeWorld(t, "endround", fake)
	fake.add(
		fakeRow("fake", "fake-end-1", "b", "endround-b1", "alice", now.Add(-3*time.Hour), now.Add(-time.Hour)),
		fakeRow("fake", "fake-end-2", "b", "endround-b1", "bob", now.Add(-3*time.Hour), now.Add(-time.Hour)),
	)
	fake.fresh = func(rows []devpodv1alpha1.NodeReservation) []devpodv1alpha1.NodeReservation {
		for i := range rows {
			if rows[i].Name == "fake-end-2" {
				rows[i].Spec.End = metav1.NewTime(now.Add(time.Hour)) // extended after the scan
			}
		}
		return rows
	}
	setMode(t, w, "b", "fake")
	w.until("an end round in b", func() bool {
		w.s.EnforceReservations(context.Background())
		rounds, _, ends := fake.seen()
		return slices.Contains(rounds, "b") && ends["fake-end-1"]
	})
	if _, _, ends := fake.seen(); len(ends) != 1 {
		t.Errorf("ends %v: the extended row was ended", ends)
	}
}

// TestPausedCluster: a cluster naming a mode not enabled counts no
// reservation of any store, takes none, carries no end out, and says so;
// named back to the default, its basic rows count again.
func TestPausedCluster(t *testing.T) {
	w, now := modeWorld(t, "paused", newFakeMode("fake"))
	basicRow(t, w, "paused-now", "b", "paused-b1", "alice", now.Add(-time.Hour), now.Add(time.Hour))
	basicRow(t, w, "paused-over", "b", "paused-b1", "alice", now.Add(-3*time.Hour), now.Add(-2*time.Hour))
	setMode(t, w, "b", "gone")
	w.until("b paused", func() bool {
		mine, pending := mineOn(w, "paused", "b/paused-b1")
		return !mine && pending == 0
	})
	body := fmt.Sprintf(`{"node":"paused-b1","start":%q,"end":%q}`, now.Add(4*time.Hour).Format(time.RFC3339), now.Add(5*time.Hour).Format(time.RFC3339))
	if code, out, _ := w.call("alice", "POST", "/api/clusters/b/reservations", body); code != 409 || out["code"] != "RESERVATION_PAUSED" {
		t.Errorf("reserve in a paused cluster: %d %v", code, out)
	}
	code, out, _ := w.call("root", "GET", "/api/clusters", "")
	var b map[string]any
	for _, it := range out["items"].([]any) {
		if m := it.(map[string]any); m["name"] == "b" {
			b = m
		}
	}
	if code != 200 || b == nil || b["reservationMode"] != "gone" || b["reservationModePaused"] != true {
		t.Errorf("clusters: %d %v", code, b)
	}
	w.s.EnforceReservations(context.Background())
	var over devpodv1alpha1.NodeReservation
	if err := w.a.Get(context.Background(), types.NamespacedName{Name: "paused-over"}, &over); err != nil || over.Status.Ended {
		t.Errorf("an end carried out in a paused cluster: %v %+v", err, over.Status)
	}
	setMode(t, w, "b", "")
	w.until("b's basic rows back", func() bool {
		mine, _ := mineOn(w, "paused", "b/paused-b1")
		return mine
	})
}

// TestModeSwitchUsesSwitch: an admin's switch into or out of a mode runs
// inside the mode's Switch; a mode not enabled is refused; a basic row
// stops counting in the mode and counts again after.
func TestModeSwitchUsesSwitch(t *testing.T) {
	fake := newFakeMode("fake")
	w, now := modeWorld(t, "switch", fake)
	basicRow(t, w, "switch-now", "b", "switch-b1", "alice", now.Add(-time.Hour), now.Add(time.Hour))
	w.until("b's basic row", func() bool { mine, _ := mineOn(w, "switch", "b/switch-b1"); return mine })
	if code, out, _ := w.call("root", "PATCH", "/api/admin/clusters/b", `{"reservationMode":"nope"}`); code != 400 {
		t.Errorf("nope: %d %v", code, out)
	}
	if code, out, _ := w.call("root", "PATCH", "/api/admin/clusters/b", `{"reservationMode":"fake"}`); code != 200 {
		t.Fatalf("to fake: %d %v", code, out)
	}
	w.until("b in fake", func() bool { mine, _ := mineOn(w, "switch", "b/switch-b1"); return !mine })
	if code, out, _ := w.call("root", "PATCH", "/api/admin/clusters/b", `{"reservationMode":""}`); code != 200 {
		t.Fatalf("back: %d %v", code, out)
	}
	w.until("b's basic row again", func() bool { mine, _ := mineOn(w, "switch", "b/switch-b1"); return mine })
	if _, switches, _ := fake.seen(); !slices.Equal(switches, []string{"b", "b"}) {
		t.Errorf("switches %v", switches)
	}
	if code, out, _ := w.call("root", "PATCH", "/api/admin/clusters/b", `{"reservationMode":"basic"}`); code != 200 {
		t.Errorf("basic: %d %v", code, out)
	}
}

// TestPermitFromOwnRows: one's booking is a permit to start there as soon
// as the mode has it in one's own rows, though its cache (Live) does not
// have it yet.
func TestPermitFromOwnRows(t *testing.T) {
	fake := newFakeMode("fake")
	fake.hideLive = true
	w, now := modeWorld(t, "ownrows", fake)
	setRules(t, onNode("ownrows-b1", needsReservation))
	fake.add(fakeRow("fake", "fake-own-1", "b", "ownrows-b1", "alice", now.Add(-time.Hour), now.Add(time.Hour)))
	setMode(t, w, "b", "fake")
	start := func(user string) (int, map[string]any) {
		code, out, _ := w.call(user, "POST", "/api/clusters/b/devpods", `{"name":"own","image":"ubuntu:24.04","cpu":"2","memory":"4Gi","node":"ownrows-b1"}`)
		return code, out
	}
	w.until("b in fake", func() bool { code, out := start("bob"); return code == 409 && out["code"] == "RESERVATION_REQUIRED" })
	if code, out := start("alice"); code != 201 {
		t.Fatalf("alice, holding it: %d %v", code, out)
	}
}

// TestModeRoundAndFields: a mode's upkeep runs once per enforcement round,
// and what it adds to the timeline's answer is gathered by cluster.
func TestModeRoundAndFields(t *testing.T) {
	fake := newFakeMode("fake")
	w, now := modeWorld(t, "fields", fake)
	fake.add(fakeRow("fake", "fake-fields-1", "b", "fields-b1", "alice", now.Add(time.Hour), now.Add(2*time.Hour)),
		fakeRow("fake", "fake-fields-old", "b", "fields-b1", "alice", now.Add(-100*24*time.Hour), now.Add(-99*24*time.Hour)))
	setMode(t, w, "b", "fake")
	w.until("the old row handed to Round", func() bool {
		w.s.EnforceReservations(context.Background())
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return slices.Contains(fake.expired, "fake-fields-old")
	})
	fake.mu.Lock()
	before := fake.upkeep
	fake.mu.Unlock()
	w.s.EnforceReservations(context.Background())
	w.s.EnforceReservations(context.Background())
	fake.mu.Lock()
	upkeep := fake.upkeep - before
	fake.mu.Unlock()
	if upkeep != 2 {
		t.Errorf("Round called %d times in 2 rounds", upkeep)
	}
	if _, _, ends := fake.seen(); len(ends) != 0 {
		t.Errorf("ends %v: a row over for keptFor was ended late", ends)
	}
	w.until("b in the fake mode's timeline", func() bool {
		_, ids, _ := listed(w, "alice", "/api/reservations?mode=fake")
		return slices.Equal(ids, []string{"b/fake-fields-1"})
	})
	_, out, _ := w.call("alice", "GET", "/api/reservations?mode=fake", "")
	if f, _ := out["fakeField"].(map[string]any); f["b"] != "of b" || len(f) != 1 {
		t.Errorf("fakeField = %v", out["fakeField"])
	}
	if _, has := out["partial"]; has {
		t.Error("a mode's timeline carries the console's partial")
	}
	_, out, _ = w.call("alice", "GET", "/api/reservations", "")
	if _, has := out["fakeField"]; has {
		t.Error("the console's timeline carries a mode's field")
	}
}

// TestBasicPrunesExpired: a basic row over for 90 days goes in the round
// (its end is not carried out late); one over for less stays.
func TestBasicPrunesExpired(t *testing.T) {
	w, now := modeWorld(t, "prune")
	basicRow(t, w, "prune-old", "a", "prune-a1", "alice", now.Add(-92*24*time.Hour), now.Add(-91*24*time.Hour))
	basicRow(t, w, "prune-recent", "a", "prune-a1", "alice", now.Add(-89*24*time.Hour), now.Add(-88*24*time.Hour))
	w.until("the old row gone", func() bool {
		w.s.EnforceReservations(context.Background())
		var nr devpodv1alpha1.NodeReservation
		return apierrors.IsNotFound(w.a.Get(context.Background(), client.ObjectKey{Name: "prune-old"}, &nr))
	})
	var nr devpodv1alpha1.NodeReservation
	if err := w.a.Get(context.Background(), client.ObjectKey{Name: "prune-recent"}, &nr); err != nil {
		t.Fatalf("a row over for 89 days: %v", err)
	}
	if nr.Status.Ended != true {
		t.Errorf("the recent row's end not carried out: %+v", nr.Status)
	}
}

// TestNodesSayTheirMode: a machine of a cluster in another mode than the
// built-in one (or paused) says it, so that basic's page does not offer
// it; one of a basic cluster says nothing, as before modes.
func TestNodesSayTheirMode(t *testing.T) {
	w, _ := modeWorld(t, "nodemode", newFakeMode("fake"))
	setMode(t, w, "b", "fake")
	modeOf := func() map[string]any {
		_, out, _ := w.call("root", "GET", "/api/nodes", "")
		got := map[string]any{}
		for key, n := range nodeChoices(out, "nodemode") {
			got[key] = n["reservationMode"]
		}
		return got
	}
	w.until("b's machine says fake", func() bool { return modeOf()["b/nodemode-b1"] == "fake" })
	if got := modeOf(); got["a/nodemode-a1"] != nil {
		t.Errorf("a basic cluster's machine says %v", got["a/nodemode-a1"])
	}
	setMode(t, w, "b", "gone")
	w.until("b's machine says the paused mode", func() bool { return modeOf()["b/nodemode-b1"] == "gone" })
}

// TestModeFailureStaysInItsClusters: a mode whose rows cannot be had fails
// closed in its clusters only — basic's cluster keeps its timeline, /next,
// permits and ends; the mode's cluster gives no permit and ends nothing.
func TestModeFailureStaysInItsClusters(t *testing.T) {
	fake := newFakeMode("fake")
	w, now := modeWorld(t, "fails", fake)
	setRules(t, onNode("fails-a1", needsReservation), onNode("fails-b1", needsReservation))
	basicRow(t, w, "fails-a-now", "a", "fails-a1", "alice", now.Add(-time.Hour), now.Add(time.Hour))
	basicRow(t, w, "fails-a-over", "a", "fails-a1", "alice", now.Add(-3*time.Hour), now.Add(-2*time.Hour))
	fake.add(fakeRow("fake", "fake-fails-now", "b", "fails-b1", "alice", now.Add(-time.Hour), now.Add(time.Hour)),
		fakeRow("fake", "fake-fails-over", "b", "fails-b1", "alice", now.Add(-3*time.Hour), now.Add(-2*time.Hour)))
	setMode(t, w, "b", "fake")
	start := func(cluster string) (int, map[string]any) {
		code, out, _ := w.call("alice", "POST", "/api/clusters/"+cluster+"/devpods", fmt.Sprintf(`{"name":"f%s","image":"ubuntu:24.04","cpu":"2","memory":"4Gi","node":"fails-%s1"}`, cluster, cluster))
		return code, out
	}
	w.until("b in fake", func() bool { _, ids, _ := listed(w, "alice", "/api/reservations?mode=fake"); return len(ids) == 2 })
	fake.mu.Lock()
	fake.liveErr = fmt.Errorf("not synced")
	fake.mu.Unlock()
	if code, out := start("a"); code != 201 {
		t.Fatalf("a start in basic's cluster while the fake mode fails: %d %v", code, out)
	}
	if code, out := start("b"); code == 201 {
		t.Fatalf("a start in the failing mode's cluster: %d %v", code, out)
	}
	if code, ids, _ := listed(w, "alice", "/api/reservations"); code != 200 || len(ids) != 2 {
		t.Fatalf("basic's timeline: %d %v", code, ids)
	}
	if code, out, _ := w.call("alice", "GET", "/api/reservations/next", ""); code != 200 || out["current"] == nil {
		t.Fatalf("basic's next: %d %v", code, out)
	}
	w.s.EnforceReservations(context.Background())
	var nr devpodv1alpha1.NodeReservation
	if err := w.a.Get(context.Background(), client.ObjectKey{Name: "fails-a-over"}, &nr); err != nil || !nr.Status.Ended {
		t.Errorf("basic's end not carried out: %v %+v", err, nr.Status)
	}
	if rounds, _, ends := fake.seen(); slices.Contains(rounds, "b") || len(ends) != 0 {
		t.Errorf("the failing mode's ends carried out: rounds %v ends %v", rounds, ends)
	}
}

// TestBasicNextAsMain: basic's /next says its rows as main did — no
// cluster (a mode's add theirs through Decorate).
func TestBasicNextAsMain(t *testing.T) {
	w, now := modeWorld(t, "nextmain")
	basicRow(t, w, "nextmain-now", "a", "nextmain-a1", "alice", now.Add(-time.Hour), now.Add(time.Hour))
	w.until("alice's current", func() bool {
		_, out, _ := w.call("alice", "GET", "/api/reservations/next", "")
		return out["current"] != nil
	})
	_, out, _ := w.call("alice", "GET", "/api/reservations/next", "")
	if cur := out["current"].(map[string]any); cur["cluster"] != nil {
		t.Errorf("basic's next says a cluster: %v", cur)
	}
	// as main: one's own of every cluster, whichever the path names
	if _, out, _ := w.call("alice", "GET", "/api/clusters/b/reservations/next", ""); out["current"] == nil {
		t.Errorf("basic's next of cluster b: %v", out)
	}
}

// TestStuckRoundDoesNotHoldEnds: a mode's upkeep that does not return (a
// cache that never syncs) holds no end of another mode's rows, and is
// bounded.
func TestStuckRoundDoesNotHoldEnds(t *testing.T) {
	fake := newFakeMode("fake")
	fake.blockRound = make(chan struct{})
	w, now := modeWorld(t, "stuck", fake)
	basicRow(t, w, "stuck-over", "a", "stuck-a1", "alice", now.Add(-3*time.Hour), now.Add(-2*time.Hour))
	done := make(chan struct{})
	go func() { defer close(done); w.s.EnforceReservations(context.Background()) }()
	defer func() { close(fake.blockRound); <-done }()
	w.until("basic's end carried out while the fake mode's Round is stuck", func() bool {
		var nr devpodv1alpha1.NodeReservation
		return w.a.Get(context.Background(), client.ObjectKey{Name: "stuck-over"}, &nr) == nil && nr.Status.Ended
	})
	w.until("the stuck Round reached", func() bool {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return fake.upkeep > 0
	})
	fake.mu.Lock()
	bounded, deadline := fake.roundBounded, fake.roundDeadline
	fake.mu.Unlock()
	if !bounded || time.Until(deadline) > 20*time.Second {
		t.Errorf("Round's ctx: bounded %v, deadline in %s", bounded, time.Until(deadline))
	}
}

// TestMineReadsEachClusterOnce: a caller's own list (?mine=1) asks each
// cluster's mode once, not once per row.
func TestMineReadsEachClusterOnce(t *testing.T) {
	w, now := modeWorld(t, "minereads")
	rec := &recordingReader{}
	w.s.Client = &recordingClient{Client: w.s.Client, rec: rec}
	w.h = w.s.Routes()
	clusterReads := func(rows int) int {
		t.Helper()
		w.until("alice's rows", func() bool {
			_, ids, _ := listed(w, "alice", "/api/reservations?mine=1")
			return len(ids) == rows
		})
		before := len(rec.seen())
		if code, _, _ := listed(w, "alice", "/api/reservations?mine=1"); code != 200 {
			t.Fatalf("mine: %d", code)
		}
		n := 0
		for _, k := range rec.seen()[before:] {
			if k == "Cluster" {
				n++
			}
		}
		return n
	}
	basicRow(t, w, "minereads-1", "a", "minereads-a1", "alice", now.Add(time.Hour), now.Add(2*time.Hour))
	one := clusterReads(1)
	basicRow(t, w, "minereads-2", "a", "minereads-a1", "alice", now.Add(3*time.Hour), now.Add(4*time.Hour))
	basicRow(t, w, "minereads-3", "a", "minereads-a1", "alice", now.Add(5*time.Hour), now.Add(6*time.Hour))
	if three := clusterReads(3); three != one {
		t.Fatalf("Cluster reads: %d with one row, %d with three in the same cluster", one, three)
	}
}
