// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/webui"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode/credit"
)

// Both stores have the same time slots. Cluster A inherits the default,
// cluster B explicitly uses legacy reservations. Filter before paging.
func TestReservationModes(t *testing.T) {
	w := setupWorld(t)
	ctx := context.Background()
	now := time.Date(2028, 1, 4, 2, 10, 0, 0, time.UTC)
	w.s.Reservations = &webui.ReservationRules{
		Granularity: 10 * time.Minute, Now: func() time.Time { return now },
	}
	creditOn(t, w.s) // cluster a by default
	w.h = w.s.Routes()
	const user = "mode-alice"
	account := &api.UserCredit{ObjectMeta: metav1.ObjectMeta{Name: user}}
	for _, cluster := range []string{"a", "b"} {
		for i, h := range []int{0, 2} {
			start := now.Truncate(time.Hour).Add(time.Duration(h) * time.Hour)
			nr := &api.NodeReservation{
				ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("mode-%s-%d", cluster, i)},
				Spec: api.NodeReservationSpec{Cluster: cluster, User: user, Node: "mode-node",
					Start: metav1.NewTime(start), End: metav1.NewTime(start.Add(time.Hour))},
			}
			if err := w.a.Create(ctx, nr); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = w.a.Delete(ctx, nr) })
			account.Spec.Bookings = append(account.Spec.Bookings, api.CreditBooking{
				ID: "credit-" + nr.Name, ResourceType: "whole", Reservation: nr.Spec,
			})
		}
	}
	if err := w.a.Create(ctx, account); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.a.Delete(ctx, account) })
	if code, out, _ := w.call("root", "PATCH", "/api/admin/clusters/b", `{"reservationMode":"legacy","partialReservations":true}`); code != http.StatusOK {
		t.Fatalf("cluster override: %d %v", code, out)
	}
	get := func(suffix string) map[string]any {
		t.Helper()
		code, out, _ := w.call(user, "GET", "/api/reservations"+suffix, "")
		if code != http.StatusOK {
			t.Fatalf("%s: %d %v", suffix, code, out)
		}
		return out
	}
	check := func(v any, cluster string, n int) {
		t.Helper()
		list, ok := v.([]any)
		if !ok || len(list) != n {
			t.Fatalf("%s items: %v", cluster, v)
		}
		for _, row := range list {
			if (row.(map[string]any)["resourceType"] == "whole") != (cluster == "a") {
				t.Fatalf("wrong store for %s: %v", cluster, row)
			}
			if row.(map[string]any)["cluster"] != cluster {
				t.Fatalf("wanted only %s, got %v", cluster, v)
			}
		}
	}
	// the console's own timeline lists its own clusters only (PR #3 listed both stores)
	w.until("initial calendar of both stores", func() bool {
		return len(get("?node=mode-node&mode=credit")["items"].([]any)) == 2 && len(get("?node=mode-node")["items"].([]any)) == 2
	})
	for mode, cluster := range map[string]string{"credit": "a", "legacy": "b"} {
		out := get("?node=mode-node&mode=" + mode)
		check(out["items"], cluster, 2)
		// PR #3's "credit" map is gone: a list is of one mode, and carries
		// that mode's fields only (partial is the console's own)
		if got, ok := out["partial"].(map[string]any); mode == "legacy" && (!ok || len(got) != 1 || got[cluster] != true) {
			t.Fatalf("%s partial: %v", mode, got)
		} else if _, has := out["partial"]; mode == "credit" && has {
			t.Fatalf("credit partial: %v", out["partial"])
		}
		path := "?mine=1&limit=1&mode=" + mode
		first := get(path)
		check(first["items"], cluster, 1)
		cursor, ok := first["next"].(string)
		if !ok || cursor == "" {
			t.Fatalf("no cursor: %v", first)
		}
		second := get(path + "&cursor=" + url.QueryEscape(cursor))
		check(second["items"], cluster, 1)
		if second["next"] != nil {
			t.Fatalf("extra page: %v", second)
		}
		next := get("/next?mode=" + mode)
		for _, kind := range []string{"current", "next"} {
			// the console's own strip says no cluster (as on main); a mode's does
			if row, ok := next[kind].(map[string]any); !ok || (mode == "credit" && row["cluster"] != cluster) || (mode == "legacy" && row["id"] != fmt.Sprintf("mode-b-%d", map[string]int{"current": 0, "next": 1}[kind])) {
				t.Fatalf("%s %s: %v", mode, kind, next)
			}
		}
	}
	if out := get("/next?cluster=b&mode=credit"); len(out) != 0 {
		t.Fatalf("scope: %v", out)
	}
	setRules(t, api.AccessRule{Cluster: "a", Subject: &api.AccessSubject{Kind: "everyone"}, Effect: denied})
	if got := get("?mine=1&mode=credit")["items"].([]any); len(got) != 2 {
		t.Fatalf("holder lost their existing orders: %v", got)
	}
	if code, out, _ := w.call("other", "GET", "/api/reservations?mode=credit", ""); code != 200 || len(out["items"].([]any)) != 0 {
		t.Fatalf("hidden cluster exposed to someone else: %d %v", code, out)
	}
	for _, path := range []string{"/api/reservations?mode=other", "/api/reservations/next?mode=other"} {
		if code, _, _ := w.call(user, "GET", path, ""); code != http.StatusBadRequest {
			t.Fatalf("%s: %d", path, code)
		}
	}
}

func TestReservationCreditHours(t *testing.T) {
	p, _ := clearRig(t, "rch")
	p.s.Reservations.Now = func() time.Time { return time.Date(2026, 12, 23, 16, 40, 0, 0, time.UTC) } // Thursday 00:40 in Shanghai
	creditOn(t, p.s)
	w := world{t: t, s: p.s, sm: p.sm, h: p.s.Routes()}
	code, out, _ := w.call("rch-user", "GET", "/api/reservations/credit/rules", "")
	hours, ok := out["creditHours"].([]any)
	if code != http.StatusOK || !ok || len(hours) != 96 || out["creditFullRefundSeconds"] != float64(7200) || out["creditPartialRefundRatio"] != 0.75 {
		t.Fatalf("rules: %d hours %d refund %v %v", code, len(hours), out["creditFullRefundSeconds"], out["creditPartialRefundRatio"])
	}
	checkPolicy := func(out map[string]any, want map[string]float64) {
		t.Helper()
		policy, ok := out["creditPolicy"].(map[string]any)
		if !ok {
			t.Fatal("missing creditPolicy")
		}
		for name, value := range want {
			if policy[name] != value {
				t.Errorf("creditPolicy.%s = %v, want %v", name, policy[name], value)
			}
		}
	}
	checkPolicy(out, map[string]float64{
		"weeklyUnits": 25 * 512, "validityDays": 28, "priorityAdvanceSeconds": 24 * 3600, "openAdvanceSeconds": 2 * 3600,
		"workingStart": 10, "workingEnd": 21, "dailyOpen": 18,
	})
	start := time.Date(2026, 12, 24, 0, 0, 0, 0, time.FixedZone("Shanghai", 8*3600))
	for i, v := range hours {
		h := v.(map[string]any)
		working := i < 2*24 && i%24 >= 10 && i%24 < 21 // Thursday and Friday only
		if h["start"] != start.Add(time.Duration(i)*time.Hour).Format(time.RFC3339) || h["working"] != working {
			t.Fatalf("hour %d: %v", i, h)
		}
	}
	for _, tc := range []struct {
		i              int
		priority, open string
		gpu, cpu       float64
	}{
		{10, "2026-12-23T10:00:00+08:00", "2026-12-24T08:00:00+08:00", 384, 128},
		{21, "2026-12-23T21:00:00+08:00", "2026-12-24T18:00:00+08:00", 96, 32},
		{2*24 + 20, "2026-12-24T18:00:00+08:00", "2026-12-25T18:00:00+08:00", 96, 32},
	} {
		h := hours[tc.i].(map[string]any)
		if h["priorityAt"] != tc.priority || h["openAt"] != tc.open || h["gpuUnits"] != tc.gpu || h["cpuUnits"] != tc.cpu || h["wholeUnits"] != tc.gpu+tc.cpu {
			t.Errorf("hour %d: %v", tc.i, h)
		}
	}

	// Working hours still differ when the operator sets a flat price.
	creditOnWith(t, p.s, credit.CreditRules{
		WeeklyGrant: 17, ValidityDays: 14, PriorityAdvance: 36 * time.Hour, OpenAdvance: 90 * time.Minute,
		WorkingStart: 9, WorkingEnd: 19, DailyOpen: 0, WholeUnits: 512, GPUUnits: 384, CPUUnits: 128,
		OffPeakMultiplier: 1, FullRefundAdvance: 2 * time.Hour, PartialRefundRatio: 0.75,
	})
	w.h = p.s.Routes()
	code, out, _ = w.call("rch-user", "GET", "/api/reservations/credit/rules", "")
	if code != http.StatusOK {
		t.Fatalf("custom rules: %d", code)
	}
	checkPolicy(out, map[string]float64{
		"weeklyUnits": 17 * 512, "validityDays": 14, "priorityAdvanceSeconds": 36 * 3600, "openAdvanceSeconds": 90 * 60,
		"workingStart": 9, "workingEnd": 19, "dailyOpen": 0,
	})
	hours = out["creditHours"].([]any)
	for i, want := range map[int]bool{8: false, 9: true, 18: true, 19: false, 2*24 + 9: false} {
		if got := hours[i].(map[string]any)["working"]; got != want {
			t.Errorf("hour %d working = %v, want %v", i, got, want)
		}
	}
}
