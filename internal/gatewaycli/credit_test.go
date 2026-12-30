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

func TestCreditPartial(t *testing.T) {
	f := newFakeAPI(t)
	f.raw["GET /api/clusters/a/reservations/credit/rules"] = `{"timezone":"Asia/Shanghai"}`
	f.raw["POST /api/reservations/credit/quote"] = `{"quoteId":"q","chargeUnits":4}`
	cmd := "credit quote --cluster a --start 2026-11-12T10:00 --for 1h --resource partial-cpu --quantity "
	if code, _, err := f.run(cmd + "4"); code != 0 {
		t.Fatal(err)
	}
	call := f.calls[len(f.calls)-1]
	if !strings.Contains(call, `"targets":[{"cluster":"a","node":""}]`) || !strings.Contains(call, `"quantity":4`) {
		t.Fatal(call)
	}
	for _, arg := range []string{"3", "4 node1", "33"} {
		if code, _, _ := f.run(cmd + arg); code == 0 {
			t.Errorf("accepted %s", arg)
		}
	}
}

func TestCreditQueries(t *testing.T) {
	f := newFakeAPI(t)
	const rules = `{"timezone":"Asia/Shanghai","clusters":["a"],"creditHours":[{"gpuUnits":384}]}`
	f.raw["GET /api/reservations/credit/rules"] = rules
	f.raw["GET /api/clusters/a/reservations/credit/rules"] = rules
	f.raw["GET /api/nodes"] = `{"items":[
        {"name":"visible","cluster":"a","access":"reservation","reservable":true,"gpuModel":"H20","gpuTotal":8,"cpu":{"allocatable":96}},
        {"name":"basic","cluster":"b","access":"ok","reservable":true},
        {"name":"read-only","cluster":"a","access":"view","reservable":true},
        {"name":"denied","cluster":"a","access":"denied","reservable":true},
        {"name":"closed","cluster":"a","access":"ok","reservable":false}]}`
	if code, out, err := f.run("credit nodes --json"); code != 0 || !strings.Contains(out, "visible") || !strings.Contains(out, "H20") || strings.Count(out, `"name"`) != 1 {
		t.Fatalf("node selection: %d %s %s", code, out, err)
	}
	for _, tc := range []struct{ cmd, path, reply string }{
		{"rules", "/api/reservations/credit/rules", rules},
		{"account --live", "/api/reservations/credit/account?entries=live", `{"balanceUnits":500,"totalUsedUnits":200}`},
		{"history --cluster a --active --node n1 --limit 2 --cursor abc.xyz", "/api/clusters/a/reservations/credit/history?active=1&cursor=abc.xyz&limit=2&node=n1", `{"items":[{"entries":[{"deltaUnits":-33}]}],"next":"n"}`},
		{"list --cluster a --start 2026-11-12T10:00 --end 2026-11-12T12:00 --node n1 --mine", "/api/clusters/a/reservations?from=2026-11-12T02%3A00%3A00Z&mine=1&mode=credit&node=n1&to=2026-11-12T04%3A00%3A00Z", `{"items":[{"mine":true,"id":"r1"}]}`},
	} {
		f.raw["GET "+tc.path] = tc.reply
		if code, out, err := f.run("credit " + tc.cmd + " --json"); code != 0 || strings.TrimSpace(out) != tc.reply {
			t.Errorf("%s: %d %s %s", tc.cmd, code, out, err)
		}
	}
}

func TestCreditQuoteAndGuards(t *testing.T) {
	f := newFakeAPI(t)
	f.raw["GET /api/clusters/a/reservations/credit/rules"] = `{"timezone":"Asia/Shanghai"}`
	f.raw["POST /api/reservations/credit/quote"] = `{"quoteId":"q","chargeUnits":768}`
	f.raw["POST /api/reservations/credit/book"] = `{"items":[{"id":"r1"},{"id":"r2"}]}`
	f.raw["PATCH /api/clusters/a/reservations/credit/bookings/r1"] = `{"id":"r1"}`
	cancel := "DELETE /api/clusters/a/reservations/credit/bookings/r1?expectedEnd=2026-11-12T03%3A00%3A00Z&expectedPhase=Upcoming&expectedResourceType=gpu&expectedStart=2026-11-12T02%3A00%3A00Z"
	f.routes[cancel] = nil
	run := func(cmd string) string {
		t.Helper()
		if code, out, err := f.run("credit " + cmd); code != 0 || !json.Valid([]byte(out)) {
			t.Fatalf("%s: %d %s %s", cmd, code, out, err)
		}
		return f.calls[len(f.calls)-1]
	}
	const order = ` --json --start 2026-11-12T10:00 --for 1h --resource gpu '--purpose=测试 job' -- a/n1 b/n2`
	q := run("quote" + order)
	if !strings.HasPrefix(q, "POST /api/reservations/credit/quote ") || !strings.Contains(q, `"targets":[{"cluster":"a","node":"n1"},{"cluster":"b","node":"n2"}]`) {
		t.Fatal(q)
	}
	add := run("add --quote-id=q --request-id=one" + order)
	want := strings.Replace(q, "credit/quote", "credit/book", 1)
	want = strings.Replace(want, `"resourceType"`, `"quoteId":"q","requestId":"one","resourceType"`, 1)
	if add != want {
		t.Fatalf("different order: %s vs %s", add, want)
	}
	if call := run("quote a/n1 --id r1 --end 2026-11-12T12:00 --json"); !strings.Contains(call, `"end":"2026-11-12T04:00:00Z","id":"r1"`) {
		t.Fatal(call)
	}
	if call := run("change a/r1 --end 2026-11-12T12:00 --quote-id q --json"); !strings.HasSuffix(call, `{"end":"2026-11-12T04:00:00Z","quoteId":"q"}`) {
		t.Fatal(call)
	}
	if call := run("quote a/n1 --id r1 --release --json"); !strings.Contains(call, `"id":"r1","release":true`) {
		t.Fatal(call)
	}
	if call := run("cancel a/r1 --expected-phase Upcoming --expected-start 2026-11-12T02:00:00Z --expected-end 2026-11-12T03:00:00Z --expected-resource gpu --json"); call != cancel {
		t.Fatal(call)
	}
	for _, cmd := range []string{"cancel a/r1 --expected-phase Upcoming", "cancel a/r1 --quote-id q", "add a/n1 --release", "history --user bob", "change a/r1 --purpose x --quote-id="} {
		n := len(f.calls)
		if code, _, _ := f.run("credit " + cmd); code == 0 || len(f.calls) != n {
			t.Errorf("accepted %s", cmd)
		}
	}
}
