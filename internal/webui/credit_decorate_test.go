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
	"reflect"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/gatewaycli"
)

func TestCreditCalendarTokenShowsDisplayNameAndChannel(t *testing.T) {
	s, sm, now, node := rsvRig(t, "credit-token-calendar")
	creditOn(t, s)
	const holder, viewer = "calendar-holder", "calendar-viewer"
	const holderName, viewerName = "预约用户", "查看用户"
	for name, displayName := range map[string]string{holder: holderName, viewer: viewerName} {
		user := &api.User{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: api.UserSpec{DisplayName: displayName}}
		if err := k8sClient.Create(context.Background(), user); err != nil {
			t.Fatal(err)
		}
	}

	s.CLIKey = []byte("test-calendar-gateway")
	srv := httptest.NewServer(s.Routes())
	defer srv.Close()
	token := apiCall(t, srv, "POST", "/api/me/tokens", forge(sm, viewer, false),
		`{"name":"calendar","scopes":["reservations:read"]}`, http.StatusCreated)["token"].(string)
	start := now.Truncate(time.Hour).Add(time.Hour)
	if code, out := creditBook(t, s, forge(sm, holder, false), node, start, start.Add(time.Hour),
		map[string]any{"purpose": "calendar test", "resourceType": "gpu", "requestId": "calendar-test"}); code != http.StatusCreated {
		t.Fatalf("book: %d %+v", code, out)
	}

	var items []any
	waitFor(t, func() bool {
		out := apiCall(t, srv, "GET", "/api/reservations?mode=credit", token, "", http.StatusOK)
		items = out["items"].([]any)
		return len(items) == 1
	})
	row := items[0].(map[string]any)
	if row["user"] != holder || row["displayName"] != holderName || row["channel"] != "priority" {
		t.Fatalf("token calendar entry: %v", row)
	}
	for _, field := range []string{"bookingId", "paidUnits"} {
		if _, ok := row[field]; ok {
			t.Fatalf("another user's calendar entry exposes %s", field)
		}
	}
	cli := gatewaycli.NewAPI(srv.URL, string(s.CLIKey))
	raw, err := cli.Do(t.Context(), viewer, "GET", "/api/reservations?mode=credit", nil)
	if err != nil {
		t.Fatal(err)
	}
	var calendar struct {
		Items []any `json:"items"`
	}
	if err := json.Unmarshal(raw, &calendar); err != nil || !reflect.DeepEqual(items, calendar.Items) {
		t.Fatalf("SSH and token calendar differ: %s vs %v (%v)", raw, items, err)
	}
	me := apiCall(t, srv, "GET", "/api/me", token, "", http.StatusOK)
	if _, ok := me["displayName"]; ok {
		t.Fatal("/api/me exposes the token owner's display name")
	}
}

// TestCreditDecorateReadsEachHolderOnce: a timeline of a holder's several
// bookings reads their User (for the display name) once, not per row.
func TestCreditDecorateReadsEachHolderOnce(t *testing.T) {
	s, sm, now, node := rsvRig(t, "deco")
	creditOn(t, s)
	alice, bob := forge(sm, "deco-alice", false), forge(sm, "deco-bob", false)
	hour := now.Truncate(time.Hour).Add(time.Hour)
	book := func(i int) {
		t.Helper()
		if code, r := creditBook(t, s, alice, node, hour.Add(time.Duration(i)*time.Hour), hour.Add(time.Duration(i+1)*time.Hour),
			map[string]any{"purpose": "deco", "resourceType": "gpu", "requestId": fmt.Sprintf("deco-%d", i)}); code != http.StatusCreated {
			t.Fatalf("book %d: %d %+v", i, code, r)
		}
	}
	rec := &recordingReader{}
	s.Client = &recordingClient{Client: s.Client, rec: rec}
	userGets := func(rows int) int {
		t.Helper()
		waitFor(t, func() bool {
			_, out := creditCall(t, s, bob, "GET", "/api/reservations?mode=credit", "")
			items, _ := out["items"].([]any)
			return len(items) == rows
		})
		before := len(rec.seen())
		if code, out := creditCall(t, s, bob, "GET", "/api/reservations?mode=credit", ""); code != http.StatusOK {
			t.Fatalf("timeline: %d %v", code, out)
		}
		n := 0
		for _, k := range rec.seen()[before:] {
			if k == "*v1alpha1.User" {
				n++
			}
		}
		return n
	}
	book(0)
	one := userGets(1)
	book(1)
	book(2)
	if three := userGets(3); three != one {
		t.Fatalf("User reads: %d with one booking, %d with three of the same holder", one, three)
	}
}
