// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package gatewaycli

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestCreditCommands: credit's own commands, beside a reserve as before.
func TestCreditCommands(t *testing.T) {
	f := newFakeAPI(t)
	last := func() string { return f.calls[len(f.calls)-1] }
	f.routes["GET /api/reservations/credit/rules"] = map[string]any{"timezone": "Asia/Shanghai", "creditGranularitySeconds": 3600}
	f.routes["GET /api/reservations/credit/account"] = map[string]any{"balanceUnits": 25 * 512, "weeklyUnits": 25 * 512,
		"grants": []any{map[string]any{"remainingUnits": 25 * 512, "expiresAt": "2026-12-09T16:00:00Z"}}}
	if code, out, _ := f.runAs("credit", "", false); code != 0 || !strings.HasPrefix(out, "balance: 25 credits (weekly grant: 25)\n") || !strings.Contains(out, "25 expires 2026-12-09T16:00:00Z") {
		t.Fatalf("credit: %d %q", code, out)
	}
	f.routes["POST /api/reservations/credit/book"] = map[string]any{"items": []any{map[string]any{"id": "credit-x-0", "node": "g1", "resourceType": "gpu",
		"start": "2026-11-12T02:00:00Z", "end": "2026-11-12T04:00:00Z", "paidUnits": 384}}}
	if code, out, _ := f.runAs("credit add g1 --start 2026-11-12T10:00 --for 2h --resource gpu --purpose x", "", false); code != 0 ||
		!strings.Contains(out, "reserved g1 (gpu) 2026-11-12 10:00 – 12:00 CST (id credit-x-0)") || !strings.Contains(out, "paid: 0.75 credits") {
		t.Fatalf("credit add: %d %q %s", code, out, last())
	}
	call := strings.TrimPrefix(last(), "POST /api/reservations/credit/book ")
	var body map[string]any
	if err := json.Unmarshal([]byte(call), &body); err != nil {
		t.Fatalf("credit add body %q: %v", call, err)
	}
	targets, _ := body["targets"].([]any)
	if len(targets) != 1 || targets[0].(map[string]any)["node"] != "g1" || body["resourceType"] != "gpu" || body["purpose"] != "x" ||
		body["requestId"] == "" || body["start"] != "2026-11-12T02:00:00Z" || body["end"] != "2026-11-12T04:00:00Z" {
		t.Fatalf("credit add body: %v", body)
	}
	if code, _, errs := f.runAs("credit add g1 --start 2026-11-12T10:00 --for 2h --resource gpu", "", false); code == 0 || !strings.Contains(errs, "--purpose is required") {
		t.Fatalf("credit add without a purpose: %d %q", code, errs)
	}
	if code, _, errs := f.runAs("credit add g1 --start 2026-11-12T10:00 --for 2h --resource half --purpose x", "", false); code == 0 || !strings.Contains(errs, "--resource takes gpu, cpu or whole") {
		t.Fatalf("credit add --resource half: %d %q", code, errs)
	}
	f.routes["PATCH /api/reservations/credit/bookings/credit-x-0"] = map[string]any{"id": "credit-x-0", "node": "g1", "resourceType": "whole",
		"start": "2026-11-12T02:00:00Z", "end": "2026-11-12T05:00:00Z", "paidUnits": 1024}
	if code, out, _ := f.runAs("credit change credit-x-0 --end 2026-11-12T13:00 --resource whole", "", false); code != 0 ||
		last() != `PATCH /api/reservations/credit/bookings/credit-x-0 {"end":"2026-11-12T05:00:00Z","resourceType":"whole"}` || !strings.Contains(out, "now 2026-11-12 10:00 – 13:00 CST, whole") {
		t.Fatalf("credit change: %d %q %s", code, out, last())
	}
	f.routes["DELETE /api/clusters/st2/reservations/credit/bookings/credit-y-0"] = nil
	if code, out, _ := f.runAs("credit cancel st2/credit-y-0", "", false); code != 0 || last() != "DELETE /api/clusters/st2/reservations/credit/bookings/credit-y-0" || !strings.Contains(out, "cancelled") {
		t.Fatalf("credit cancel: %d %q %s", code, out, last())
	}
	if _, out, _ := f.runAs("help reserve", "", false); strings.Contains(out, "credit") {
		t.Fatalf("reserve's help speaks of credit:\n%s", out)
	}
}
