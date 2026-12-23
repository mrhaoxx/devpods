// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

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
