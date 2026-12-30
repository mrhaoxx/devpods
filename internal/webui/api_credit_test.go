// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/gatewaycli"
	"github.com/mrhaoxx/devpod/internal/gpures"
	"github.com/mrhaoxx/devpod/internal/webui"
)

func creditTestNode(t *testing.T, k client.Client, name string, gpus int64) {
	t.Helper()
	ctx := context.Background()
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{api.ReservableNodeLabel: "true", "kubernetes.io/hostname": name}}}
	if err := k.Create(ctx, n); err != nil {
		t.Fatal(err)
	}
	n.Status.Allocatable = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("192"), corev1.ResourceMemory: resource.MustParse("1Ti"), corev1.ResourcePods: resource.MustParse("110")}
	if gpus > 0 {
		n.Status.Allocatable[gpures.NVIDIA] = *resource.NewQuantity(gpus, resource.DecimalSI)
	}
	n.Status.Capacity = n.Status.Allocatable
	n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
	if err := k.Status().Update(ctx, n); err != nil {
		t.Fatal(err)
	}
}

// Read the persisted counter directly, independently of the credits API.
func storedCreditUsage(t *testing.T, s *webui.Server, user string, want int64) api.UserCreditSpec {
	t.Helper()
	var account api.UserCredit
	if err := s.Reader.Get(context.Background(), types.NamespacedName{Name: user}, &account); err != nil {
		t.Fatal(err)
	}
	if got := account.Spec.TotalUsedUnits; got != want {
		t.Fatalf("%s stored totalUsedUnits = %d, want %d", user, got, want)
	}
	return account.Spec
}

func TestCreditSharedAcrossClusters(t *testing.T) {
	w := setupWorld(t)
	now := time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC)
	w.s.Reservations = &webui.ReservationRules{Granularity: 10 * time.Minute, Now: func() time.Time { return now }}
	creditOn(t, w.s)
	creditOff(w.s) // the clusters say credit themselves
	w.s.CLIKey = []byte("test-credit-available")
	w.h = w.s.Routes()
	// Basic checks the cached cluster, which can lag a successful mode change.
	waitForMode := func(cluster, mode string) {
		w.until(cluster+" in "+mode+" mode in the console cache", func() bool {
			var c api.Cluster
			err := w.s.Client.Get(t.Context(), types.NamespacedName{Name: cluster}, &c)
			return err == nil && c.Spec.ReservationMode == mode
		})
	}
	for name, k := range map[string]client.Client{"a": w.a, "b": w.b} {
		creditTestNode(t, k, "gpu-01", 8)
		var c api.Cluster
		ctx := context.Background()
		if err := w.a.Get(ctx, types.NamespacedName{Name: name}, &c); err != nil {
			t.Fatal(err)
		}
		c.Spec.ReservationMode = "credit"
		if err := w.a.Update(ctx, &c); err != nil {
			t.Fatal(err)
		}
		waitForMode(name, "credit")
	}
	creditTestNode(t, w.a, "cpu-01", 0)
	w.until("credit nodes", func() bool {
		for _, name := range []string{"a", "b"} {
			cc, err := w.s.Clusters.Clients(name)
			if err != nil {
				return false
			}
			var n corev1.Node
			if cc.Client.Get(context.Background(), types.NamespacedName{Name: "gpu-01"}, &n) != nil || n.Status.Allocatable.Cpu().IsZero() {
				return false
			}
		}
		return true
	})
	const base = "/api/reservations/credit"
	call := func(user, m, path, body string, want int) map[string]any {
		t.Helper()
		code, out, _ := w.call(user, m, path, body)
		if code != want {
			t.Fatalf("%s %s: %d %+v", m, path, code, out)
		}
		return out
	}
	// Partial bookings share the global per-user restriction. Allocation
	// packs CPU orders on the first node and falls back to the next one.
	partial := func(cluster string) string {
		return fmt.Sprintf(`{"targets":[{"cluster":%q}],"resourceType":"partial-cpu","quantity":32,"start":"2026-12-22T03:00:00Z","end":"2026-12-22T04:00:00Z","purpose":"test","requestId":"pack"}`, cluster)
	}
	for i := 0; i < 5; i++ {
		user := fmt.Sprintf("pack-%d", i)
		out := call(user, "POST", base+"/book", partial("a"), 201)
		b := out["items"].([]any)[0].(map[string]any)
		want := "cpu-01"
		if i == 4 {
			want = "gpu-01"
		}
		if b["node"] != want {
			t.Fatal(b)
		}
		if i == 0 {
			call(user, "POST", base+"/quote", partial("b"), 409)
			call(user, "POST", base+"/book", strings.Replace(partial("b"), "pack", "different", 1), 409)
			call(user, "PATCH", base+"/bookings/"+b["id"].(string), `{"resourceType":"partial-gpu","quantity":1}`, 409)
		}
	}
	if err := w.a.Create(context.Background(), &api.User{ObjectMeta: metav1.ObjectMeta{Name: "alice"}}); err != nil {
		t.Fatal(err)
	}
	w.until("alice", func() bool {
		return k8sClient.Get(context.Background(), types.NamespacedName{Name: "alice"}, &api.User{}) == nil
	})
	const search = "/reservations/credit/available?resourceType=partial-gpu&quantity=2&start=2026-12-22T03:00:00Z&end=2026-12-22T04:00:00Z&hours=1"
	// Exercise CLI parsing, gateway authentication and the real availability
	// handler together, including the default search across both clusters.
	srv := httptest.NewServer(w.h)
	defer srv.Close()
	cli := gatewaycli.NewAPI(srv.URL, string(w.s.CLIKey))
	available := func(user string, args ...string) []any {
		t.Helper()
		var out, errs strings.Builder
		env := &gatewaycli.Env{Ctx: t.Context(), User: user, API: cli, Out: &out, Err: &errs}
		argv := []string{"credit", "available", "--json", "--start", "2026-12-22T11:00", "--end", "2026-12-22T12:00"}
		var result struct {
			Matches []any `json:"matches"`
		}
		if code := gatewaycli.Run(env, append(argv, args...)); code != 0 || json.Unmarshal([]byte(out.String()), &result) != nil || result.Matches == nil {
			t.Fatalf("credit available %v: %d %s %s", args, code, out.String(), errs.String())
		}
		return result.Matches
	}
	matches := available("alice", "--resource", "partial-gpu", "--quantity", "2")
	if len(matches) != 2 {
		t.Fatalf("all clusters: %+v", matches)
	}
	for i, cluster := range []string{"a", "b"} {
		m := matches[i].(map[string]any)
		if m["cluster"] != cluster || m["node"] != nil || m["chargeUnits"] != float64(128) || m["channel"] != "priority" {
			t.Fatalf("partial match: %+v", m)
		}
	}
	scoped := "/api/clusters/b" + search
	if got := available("alice", "--cluster", "b", "--resource", "partial-cpu", "--quantity", "4"); len(got) != 1 || got[0].(map[string]any)["cluster"] != "b" {
		t.Fatalf("single cluster: %+v", got)
	}
	if got := available("pack-0", "--cluster", "b", "--resource", "partial-gpu", "--quantity", "2"); len(got) != 0 {
		t.Fatalf("overlapping partial booking in cluster a: %+v", got)
	}
	call("alice", "GET", strings.Replace(scoped, "quantity=2", "quantity=5", 1), "", 400)
	call("alice", "GET", strings.Replace(scoped, "hours=1", "hours=2", 1), "", 400)
	check := func(units int) {
		t.Helper()
		account := call("alice", "GET", base+"/account", "", 200)
		if got := account["balanceUnits"]; got != float64(units) {
			t.Fatalf("balance %v vs %d", got, units)
		}
		if got := account["totalUsedUnits"]; got != float64(25*512-units) {
			t.Fatalf("net usage %v vs %d", got, 25*512-units)
		}
	}
	order := `{"targets":[{"cluster":"a","node":"gpu-01"},{"cluster":"b","node":"gpu-01"}],"start":"2026-12-22T05:00:00Z","end":"2026-12-22T09:00:00Z","resourceType":"gpu","purpose":"benchmark","requestId":"first"}`
	blank := strings.Replace(order, `"purpose":"benchmark",`, "", 1)
	call("alice", "POST", base+"/quote", blank, 200)
	call("alice", "POST", base+"/book", blank, 400)
	call("alice", "POST", base+"/book", strings.Replace(order, "benchmark", "   ", 1), 400)
	q := call("alice", "POST", base+"/quote", order, 200)
	check(25 * 512)
	if q["chargeUnits"] != float64(3072) || q["channel"] != "priority" {
		t.Fatal(q)
	}
	body := strings.TrimSuffix(order, "}") + fmt.Sprintf(`,"quoteId":%q}`, q["quoteId"])
	result := call("alice", "POST", base+"/book", body, 201)
	storedCreditUsage(t, w.s, "alice", 8*384)
	id := result["items"].([]any)[0].(map[string]any)["id"].(string)
	call("alice", "POST", base+"/book", body, 201)
	storedCreditUsage(t, w.s, "alice", 8*384) // idempotent retry
	check(19 * 512)
	call("bob", "POST", base+"/book", order, 409)
	call("alice", "POST", base+"/book", strings.Replace(order, `"gpu"`, `"whole"`, 1), 409)
	call("bob", "POST", base+"/book", strings.Replace(order, `"gpu"`, `"cpu"`, 1), 201)
	call("alice", "POST", "/api/clusters/a/reservations", `{"node":"gpu-01","start":"2026-12-22T05:00:00Z","end":"2026-12-22T09:00:00Z"}`, 409) // a credit cluster: RESERVATION_MODE
	cpuOnly := strings.Replace(order, "gpu-01", "cpu-01", 1)
	call("bob", "POST", base+"/quote", cpuOnly, 400)
	path := "/api/clusters/a/reservations/credit/bookings/" + id
	call("bob", "DELETE", path, "", 403)
	call("alice", "PATCH", path, `{"resourceType":"whole"}`, 409)
	call("alice", "PATCH", path, `{"purpose":" "}`, 400)
	if got := call("alice", "PATCH", path, `{"end":"2026-12-22T08:00:00Z"}`, 200)["purpose"]; got != "benchmark" {
		t.Fatalf("time-only edit lost purpose: %v", got)
	}
	storedCreditUsage(t, w.s, "alice", 7*384) // shortened by an hour
	check(19*512 + 384)
	release := fmt.Sprintf(`{"targets":[{"cluster":"a","node":"gpu-01"}],"id":%q,"release":true}`, id)
	call("bob", "POST", base+"/quote", release, 403)
	if refund := call("alice", "POST", base+"/quote", release, 200)["refundUnits"]; refund != float64(3*384) {
		t.Fatalf("release quote %v", refund)
	}
	check(19*512 + 384)
	expected := "?expectedStart=2026-12-22T05:00:00Z&expectedEnd=2026-12-22T08:00:00Z&expectedResourceType=gpu&expectedPhase=Upcoming"
	for _, stale := range []string{
		strings.Replace(expected, "08:00", "09:00", 1),
		strings.Replace(expected, "gpu", "whole", 1),
		strings.Replace(expected, "Upcoming", "Active", 1),
	} {
		call("alice", "DELETE", path+stale, "", 409)
	}
	check(19*512 + 384)
	call("alice", "DELETE", path+expected, "", 204)
	storedCreditUsage(t, w.s, "alice", 4*384) // only cluster B remains
	call("alice", "POST", base+"/quote", release, 409)
	check(22 * 512)
	call("alice", "DELETE", path, "", 409)
	storedCreditUsage(t, w.s, "alice", 4*384)
	check(22 * 512)
	// A token scoped to A cannot learn about the booking on B.
	token := call("alice", "POST", "/api/me/tokens", `{"name":"only-a","scopes":["reservations:read"],"clusters":["a"]}`, 201)["token"].(string)
	w.until("token and filtered upcoming reservations", func() bool {
		req := httptest.NewRequest("GET", "/api/reservations/next?mode=credit", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		w.h.ServeHTTP(rec, req)
		if rec.Code == 401 {
			return false
		}
		if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != "{}" {
			t.Fatalf("scoped next %d %s", rec.Code, rec.Body.String())
		}
		return true
	})
	if got := call("alice", "GET", "/api/reservations/next?cluster=b&mode=credit", "", 200)["next"].(map[string]any)["cluster"]; got != "b" {
		t.Fatalf("next cluster %v", got)
	}
	// Second machine still occupied. A failed batch leaves the first one free.
	call("bob", "POST", base+"/book", strings.Replace(order, "first", "clash", 1), 409)
	firstOnly := strings.Replace(order, `,{"cluster":"b","node":"gpu-01"}`, "", 1)
	call("alice", "POST", base+"/book", strings.Replace(firstOnly, "first", "again", 1), 201)
	storedCreditUsage(t, w.s, "alice", 8*384)
	check(19 * 512)
	// Switching stores leaves inactive orders untouched, without reserving the node.
	call("root", "PATCH", "/api/admin/clusters/a", `{"reservationMode":"basic"}`, 200)
	waitForMode("a", "basic")
	const basicRow = `{"node":"gpu-01","start":"2026-12-22T05:00:00Z","end":"2026-12-22T09:00:00Z"}`
	call("alice", "POST", "/api/clusters/a/reservations", basicRow, 201)
	old := call("alice", "POST", "/api/clusters/a/reservations", strings.Replace(basicRow, "gpu-01", "cpu-01", 1), 201)
	call("root", "PATCH", "/api/admin/clusters/a", `{"reservationMode":"credit"}`, 200)
	waitForMode("a", "credit")
	call("alice", "PATCH", "/api/clusters/a/reservations/"+old["id"].(string), `{"end":"2026-12-22T10:00:00Z"}`, 409)
	cpu := strings.ReplaceAll(strings.Replace(firstOnly, "gpu-01", "cpu-01", 1), `"gpu"`, `"cpu"`)
	cpu = strings.Replace(cpu, "first", "credit-after-switch", 1)
	call("alice", "POST", base+"/quote", cpu, 200)
	call("alice", "POST", base+"/book", cpu, 201)
	check(18 * 512)
}

func TestCreditConcurrentWriters(t *testing.T) {
	s, sm, _, node := rsvRig(t, "lock")
	creditOn(t, s)
	other, _ := newServerWith(sm)
	other.Reservations = s.Reservations
	creditOn(t, other)
	start := make(chan struct{})
	results := make(chan int, 2)
	for i, h := range []http.Handler{s.Routes(), other.Routes()} {
		req := httptest.NewRequest("POST", "/api/reservations/credit/book", strings.NewReader(fmt.Sprintf(`{"targets":[{"node":%q}],"resourceType":"gpu","start":"2026-11-12T03:00:00Z","end":"2026-11-12T05:00:00Z","purpose":"test","requestId":"r"}`, node)))
		req.AddCookie(forge(sm, fmt.Sprintf("lock-%d", i), false))
		go func() { <-start; rec := httptest.NewRecorder(); h.ServeHTTP(rec, req); results <- rec.Code }()
	}
	close(start)
	x, y := <-results, <-results
	if min(x, y) != 201 || max(x, y) != 409 {
		t.Fatalf("concurrent results %d %d", x, y)
	}
}

func TestCreditInsufficientAndRefund(t *testing.T) {
	s, sm, _, node := rsvRig(t, "refund")
	creditOn(t, s)
	now := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC) // Thu 18:00
	s.Reservations.Now = func() time.Time { return now }
	for i := 0; i < 8; i++ {
		creditTestNode(t, k8sClient, fmt.Sprintf("night-%d", i), 8)
	}
	targets := []map[string]string{}
	for i := 0; i < 8; i++ {
		targets = append(targets, map[string]string{"node": fmt.Sprintf("night-%d", i)})
	}
	raw, _ := json.Marshal(map[string]any{"targets": targets, "start": "2026-11-12T13:00:00Z", "end": "2026-11-13T02:00:00Z", "resourceType": "whole", "purpose": "training", "requestId": "night"})
	w := &world{t: t, s: s, sm: sm, h: s.Routes()}
	now = now.Add(-time.Second)
	if code, out, _ := w.call("alice", "POST", "/api/reservations/credit/quote", string(raw)); code != 409 || out["code"] != "WINDOW_CLOSED" {
		t.Fatalf("%d %+v", code, out)
	}
	now = now.Add(time.Second)
	code, out, _ := w.call("alice", "POST", "/api/reservations/credit/book", string(raw))
	if code != 201 {
		t.Fatalf("%d %+v", code, out)
	}
	account := storedCreditUsage(t, s, "alice", 25*512)
	if len(account.Bookings) != 8 || account.Grants[0].RemainingUnits != 0 || account.Bookings[0].Channel != "open" {
		t.Fatal("open order did not use remaining credits")
	}
	if code, v := creditBook(t, s, forge(sm, "alice", false), node, now.Add(3*time.Hour), now.Add(4*time.Hour), map[string]any{"resourceType": "gpu", "purpose": "benchmark", "requestId": "extra"}); code != 201 {
		t.Fatalf("%d %+v", code, v)
	}
	storedCreditUsage(t, s, "alice", 25*512) // the extra booking cost no credits
	for _, b := range account.Bookings {
		if code, out, _ := w.call("alice", "DELETE", "/api/reservations/credit/bookings/"+b.ID, ""); code != 204 {
			t.Fatalf("%d %+v", code, out)
		}
	}
	storedCreditUsage(t, s, "alice", 0)
	if code, out, _ := w.call("alice", "GET", "/api/reservations/credit/account", ""); code != 200 || out["balanceUnits"] != float64(25*512) {
		t.Fatalf("%d %+v", code, out)
	}
}

func TestCreditTotalUsageAcrossWeeks(t *testing.T) {
	s, sm, now, node := rsvRig(t, "lifetime")
	creditOn(t, s)
	s.Reservations.Now = func() time.Time { return now }
	w := &world{t: t, s: s, sm: sm, h: s.Routes()}
	const user = "lifetime-user"
	book := func(id string) {
		t.Helper()
		start := now.Truncate(time.Hour).Add(3 * time.Hour)
		if code, v := creditBook(t, s, forge(sm, user, false), node, start, start.Add(time.Hour),
			map[string]any{"resourceType": "gpu", "purpose": "benchmark", "requestId": id}); code != http.StatusCreated {
			t.Fatalf("book %d %+v", code, v)
		}
	}
	check := func(week, total int) {
		t.Helper()
		code, out, _ := w.call(user, "GET", "/api/reservations/credit/account", "")
		if code != 200 || out["usedThisWeekUnits"] != float64(week) || out["totalUsedUnits"] != float64(total) {
			t.Fatalf("want weekly %d and cumulative %d, got %d %+v", week, total, code, out)
		}
	}
	check(0, 0)
	book("first")
	storedCreditUsage(t, s, user, 384)
	check(384, 384)
	now = now.AddDate(0, 0, 7)
	check(0, 384)
	storedCreditUsage(t, s, user, 384)
	// Neither time nor a subsequent write may erase unarchived records.
	now = now.AddDate(0, 0, 91)
	book("second")
	account := storedCreditUsage(t, s, user, 768)
	if len(account.Bookings) != 2 || len(account.Entries) != 2 || account.Bookings[0].PaidUnits != 384 {
		t.Fatalf("unexpected account after cleanup %+v", account)
	}
	check(384, 768)
}

func TestCreditCurrentHour(t *testing.T) {
	s, sm, now, node := rsvRig(t, "prorated")
	creditOn(t, s)
	now = now.Truncate(time.Hour).Add(20 * time.Minute)
	s.Reservations.Now = func() time.Time { return now }
	w := &world{t: t, s: s, sm: sm, h: s.Routes()}
	const base = "/api/reservations/credit"
	const user = "prorated-user"
	order := fmt.Sprintf(`{"targets":[{"node":%q}],"purpose":"test","resourceType":"whole","start":"2026-11-12T02:00:00Z","end":"2026-11-12T03:00:00Z"}`, node)
	// A partial charge does not allow partial-hour reservation boundaries.
	for _, invalid := range []string{
		strings.Replace(order, "02:00:00", "02:20:00", 1),
		strings.Replace(order, "03:00:00", "03:20:00", 1),
		strings.Replace(order, "02:00:00", "01:00:00", 1),
	} {
		if code, out, _ := w.call(user, "POST", base+"/quote", invalid); code != 400 || out["code"] != "BAD_REQUEST" {
			t.Fatalf("invalid period %s: %d %v", invalid, code, out)
		}
	}
	code, rules, _ := w.call(user, "GET", base+"/rules", "")
	if code != 200 {
		t.Fatalf("rules: %d %v", code, rules)
	}
	hours := rules["creditHours"].([]any)
	current := hours[10].(map[string]any)
	if current["wholeUnits"] != float64(512) || current["remaining"].(map[string]any)["wholeUnits"] != float64(341) || hours[11].(map[string]any)["remaining"] != nil {
		t.Fatalf("current hour: %+v", current)
	}
	code, q, _ := w.call(user, "POST", base+"/quote", order)
	if code != 200 || q["costUnits"] != float64(341) || q["chargeUnits"] != float64(341) || q["prorated"] != true {
		t.Fatalf("quote: %d %v", code, q)
	}
	body := fmt.Sprintf(`%s,"quoteId":%q,"requestId":"partial"}`, strings.TrimSuffix(order, "}"), q["quoteId"])
	now = now.Add(10 * time.Minute)
	if code, out, _ := w.call(user, "POST", base+"/book", strings.Replace(body, "341.", "342.", 1)); code != 409 || out["code"] != "QUOTE_CHANGED" {
		t.Fatalf("tampered ceiling: %d %v", code, out)
	}
	for range 2 {
		if code, out, _ := w.call(user, "POST", base+"/book", body); code != 201 {
			t.Fatalf("book: %d %v", code, out)
		}
		now = now.Add(time.Minute) // retry after the live price changes
	}
	a := storedCreditUsage(t, s, user, 256)
	if len(a.Bookings) != 1 {
		t.Fatalf("expected one booking, got %d", len(a.Bookings))
	}
	b := a.Bookings[0]
	if b.PaidUnits != 256 || !b.Reservation.Start.Time.Equal(now.Truncate(time.Hour)) || !b.Reservation.End.Time.Equal(now.Truncate(time.Hour).Add(time.Hour)) {
		t.Fatalf("booking: %+v", b)
	}
	if code, out, _ := w.call(user, "DELETE", base+"/bookings/"+b.ID, ""); code != 204 {
		t.Fatalf("release: %d %v", code, out)
	}
	storedCreditUsage(t, s, user, 256) // current hour stays non-refundable
}

func TestCreditSingleQuote(t *testing.T) {
	s, sm, _, node := rsvRig(t, "quotes")
	creditOn(t, s)
	w := &world{t: t, s: s, sm: sm, h: s.Routes()}
	const opts = `"purpose":"benchmark","resourceType":"gpu","start":"2026-11-12T03:00:00Z","end":"2026-11-12T04:00:00Z"`
	quote := fmt.Sprintf(`{"targets":[{"node":%q}],%s}`, node, opts)
	code, out, _ := w.call("alice", "POST", "/api/reservations/credit/quote", quote)
	if code != 200 {
		t.Fatalf("quote %d %+v", code, out)
	}
	single := fmt.Sprintf(`{"targets":[{"node":%q}],"quoteId":%q,"requestId":"single",%s}`, node, out["quoteId"], opts)
	for _, invalid := range []string{
		strings.Replace(single, `"purpose":"benchmark",`, "", 1),
		strings.Replace(single, "benchmark", "　 ", 1),
	} {
		if code, out, _ := w.call("alice", "POST", "/api/reservations/credit/book", invalid); code != 400 || out["code"] != "BAD_REQUEST" {
			t.Fatalf("empty credit purpose %d %+v", code, out)
		}
	}
	single = strings.Replace(single, "benchmark", " benchmark ", 1)
	if code, out, _ := w.call("alice", "POST", "/api/reservations/credit/book", single); code != 201 || out["items"].([]any)[0].(map[string]any)["purpose"] != "benchmark" {
		t.Fatalf("single %d %+v", code, out)
	}
}

// TestCreditRulesShownClusters: the credit clusters the rules list are those
// the caller is shown — a cluster the access rules keep them off is not
// named (an admin sees both).
func TestCreditRulesShownClusters(t *testing.T) {
	w := setupWorld(t)
	now := time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC)
	w.s.Reservations = &webui.ReservationRules{Granularity: 10 * time.Minute, Now: func() time.Time { return now }}
	creditOn(t, w.s)
	creditOff(w.s)
	w.h = w.s.Routes()
	ctx := context.Background()
	for _, name := range []string{"a", "b"} {
		var c api.Cluster
		if err := w.a.Get(ctx, types.NamespacedName{Name: name}, &c); err != nil {
			t.Fatal(err)
		}
		c.Spec.ReservationMode = "credit"
		if err := w.a.Update(ctx, &c); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_ = k8sClient.Delete(context.Background(), &api.AccessPolicy{ObjectMeta: metav1.ObjectMeta{Name: api.AccessPolicyName}})
	})
	setRules(t, api.AccessRule{Cluster: "b", Subject: &api.AccessSubject{Kind: "everyone"}, Effect: denied})
	clustersOf := func(user string) []any {
		_, out, _ := w.call(user, "GET", "/api/reservations/credit/rules", "")
		got, _ := out["clusters"].([]any)
		return got
	}
	w.until("root's credit clusters", func() bool { return fmt.Sprint(clustersOf("root")) == "[a b]" })
	if got := clustersOf("crs-carol"); fmt.Sprint(got) != "[a]" {
		t.Fatalf("carol's credit clusters %v: b is kept from her", got)
	}
}
