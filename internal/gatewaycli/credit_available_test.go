// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package gatewaycli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCreditAvailable(t *testing.T) {
	f := newFakeAPI(t)
	f.raw["GET /api/reservations/credit/rules"] = `{
      "clusters":["a","b"],"now":"2026-11-12T09:15:00+08:00","timezone":"Asia/Shanghai",
      "creditHours":[
        {"start":"2026-11-12T10:00:00+08:00","priorityAt":"2026-11-11T10:00:00+08:00","openAt":"2026-11-12T08:00:00+08:00","gpuUnits":384,"cpuUnits":128,"wholeUnits":512},
        {"start":"2026-11-12T11:00:00+08:00","priorityAt":"2026-11-11T11:00:00+08:00","openAt":"2026-11-12T09:00:00+08:00","gpuUnits":96,"cpuUnits":32,"wholeUnits":128},
        {"start":"2026-11-12T12:00:00+08:00","priorityAt":"2026-11-11T12:00:00+08:00","openAt":"2026-11-12T10:00:00+08:00","gpuUnits":96,"cpuUnits":32,"wholeUnits":128}
      ]}`
	f.raw["GET /api/nodes"] = `{"items":[
        {"cluster":"a","name":"n1","access":"reservation","reservable":true,"gpuModel":"NVIDIA-H20","gpuTotal":8,"cpu":{"allocatable":96}},
        {"cluster":"b","name":"n1","access":"ok","reservable":true,"gpuModel":"H20","gpuTotal":8,"cpu":{"allocatable":96}},
        {"cluster":"a","name":"cpu","access":"ok","reservable":true,"cpu":{"allocatable":96}},
        {"cluster":"a","name":"other","access":"ok","reservable":true,"gpuModel":"H100","gpuTotal":8},
        {"cluster":"a","name":"small","access":"ok","reservable":true,"gpuModel":"H20","gpuTotal":4},
        {"cluster":"a","name":"closed","access":"view","reservable":true,"gpuModel":"H20","gpuTotal":8},
        {"cluster":"basic","name":"n1","access":"ok","reservable":true,"gpuModel":"H20","gpuTotal":8}]}`
	const account = "GET /api/reservations/credit/account?entries=live"
	f.raw[account] = `{"balanceUnits":960}`
	const cal = "GET /api/reservations?from=2026-11-12T02%3A00%3A00Z&mode=credit&to=2026-11-12T05%3A00%3A00Z"
	f.raw[cal] = `{"items":[
      {"cluster":"a","node":"n1","resourceType":"cpu","phase":"Active","start":"2026-11-12T01:00:00Z","end":"2026-11-12T04:00:00Z"},
      {"cluster":"b","node":"n1","resourceType":"whole","phase":"Upcoming","start":"2026-11-12T04:00:00Z","end":"2026-11-12T05:00:00Z"},
      {"cluster":"a","node":"n1","resourceType":"gpu","phase":"Cancelled","start":"2026-11-12T02:00:00Z","end":"2026-11-12T04:00:00Z"}]}`
	get := func(args string) []creditMatch {
		t.Helper()
		code, out, err := f.run("credit available --json " + args)
		var result creditSearch
		if code != 0 || json.Unmarshal([]byte(out), &result) != nil || result.Matches == nil {
			t.Fatalf("%s: %d %s %s", args, code, out, err)
		}
		return result.Matches
	}
	const gpu = "--gpu-model h20 --min-gpus 8 --hours 2"
	ms := get(gpu + " --count 2")
	if len(ms) != 1 || !slices.Equal(ms[0].Candidates, []string{"a/n1", "b/n1"}) || ms[0].Channel != "priority" || ms[0].Cost != 960 || ms[0].Charge != 960 {
		t.Fatalf("two-node quote: %+v", ms)
	}
	ms = get(gpu)
	if len(ms) != 2 || !slices.Equal(ms[1].Candidates, []string{"a/n1"}) {
		t.Fatalf("overlap: %+v", ms)
	}
	ms = get("--resource cpu --start 2026-11-12T10:00 --end 2026-11-12T13:00")
	if len(ms) != 1 || !slices.Equal(ms[0].Candidates, []string{"a/cpu"}) || ms[0].Cost != 192 {
		t.Fatalf("cpu: %+v", ms)
	}
	if ms = get("--resource whole --hours 2"); len(ms) != 1 || !slices.Equal(ms[0].Candidates, []string{"b/n1"}) || ms[0].Cost != 640 {
		t.Fatalf("whole: %+v", ms)
	}
	f.raw[account] = `{"balanceUnits":63}`
	if ms = get(gpu); len(ms) != 1 || ms[0].Channel != "open" || ms[0].Charge != 63 || ms[0].Cost != 480 {
		t.Fatalf("open: %+v", ms)
	}
	for _, call := range f.calls {
		if !strings.HasPrefix(call, "GET ") || strings.Contains(call, "/admin/") {
			t.Fatal(call)
		}
	}
	f.status[account] = 403
	delete(f.raw, account)
	f.routes[account] = map[string]string{"code": "FORBIDDEN", "message": "not allowed"}
	if code, _, err := f.run("credit available --hours 2"); code == 0 || !strings.Contains(err, "FORBIDDEN") {
		t.Fatalf("missing permissions: %d %s", code, err)
	}
}

func TestCreditAvailableCurrentHour(t *testing.T) {
	h := time.Date(2026, 11, 12, 2, 0, 0, 0, time.UTC)
	s := creditSearch{AsOf: h.Add(20 * time.Minute), Resource: "whole", Count: 2, Balance: 682}
	slots := []creditHour{{Start: h, PriorityAt: h, creditPrices: creditPrices{Whole: 512}, Remaining: &creditPrices{Whole: 341}}}
	m, ok := s.estimate(slots, h, h.Add(time.Hour))
	if !ok || m.Cost != 682 || m.Charge != 682 || m.Channel != "priority" {
		t.Fatalf("current hour: %+v, ok %v", m, ok)
	}
}

func TestCreditSearchWindow(t *testing.T) {
	now := time.Date(2026, 11, 12, 2, 10, 0, 0, time.UTC)
	r := &creditPolicy{reserveRules: reserveRules{Now: now, Timezone: "Asia/Shanghai"}, Hours: []creditHour{{Start: now.Truncate(time.Hour).Add(10 * time.Hour)}}}
	for _, args := range []map[string]string{
		{}, {"hours": "0"}, {"start": "10:20", "end": "12:00"}, {"start": "12:00", "end": "11:00"}, {"hours": "3", "start": "10:00", "end": "12:00"},
	} {
		if _, err := searchWindow(&parsed{val: args}, r); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	w, err := searchWindow(&parsed{val: map[string]string{"hours": "2"}}, r)
	if err != nil || w.hours != 2 || w.start.Hour() != 3 {
		t.Fatalf("default start: %+v %v", w, err)
	}
}

func TestCreditAvailablePartial(t *testing.T) {
	f := newFakeAPI(t)
	const rules = `{"clusters":["a","b"],"now":"2026-11-12T09:15:00+08:00","timezone":"Asia/Shanghai","creditHours":[{"start":"2026-11-12T11:00:00+08:00"}]}`
	f.raw["GET /api/reservations/credit/rules"] = rules
	f.raw["GET /api/clusters/a/reservations/credit/rules"] = rules
	const path = "/reservations/credit/available?end=2026-11-12T04%3A00%3A00Z&hours=2&quantity="
	const reply = `{"resourceType":"partial-gpu","quantity":2,"matches":[{"cluster":"b","start":"2026-11-12T02:00:00Z","end":"2026-11-12T04:00:00Z","channel":"priority","costUnits":256,"chargeUnits":256}]}`
	f.raw["GET /api"+path+"2&resourceType=partial-gpu&start=2026-11-12T02%3A00%3A00Z"] = reply
	f.raw["GET /api/clusters/a"+path+"4&resourceType=partial-cpu&start=2026-11-12T02%3A00%3A00Z"] = `{"matches":[]}`
	const cmd = "credit available --hours 2 --resource partial-gpu --quantity 2"
	if code, out, err := f.run(cmd + " --json"); code != 0 || strings.TrimSpace(out) != reply {
		t.Fatalf("all clusters: %d %s %s", code, out, err)
	}
	if code, out, err := f.run(cmd); code != 0 || !strings.Contains(out, "CLUSTER") || !strings.Contains(out, "10:00") || !strings.Contains(out, "0.5") || strings.Contains(out, "CANDIDATES") {
		t.Fatalf("table: %d %s %s", code, out, err)
	}
	if code, out, err := f.run("credit available --cluster a --start 2026-11-12T10:00 --end 2026-11-12T12:00 --resource partial-cpu --quantity 4"); code != 0 || !strings.Contains(out, "no matching") {
		t.Fatalf("exact interval: %d %s %s", code, out, err)
	}
	for _, args := range []string{"partial-cpu", "partial-cpu --quantity 3", "partial-gpu --quantity 5", "gpu --quantity 2",
		"partial-gpu --quantity 2 --count 1", "partial-gpu --quantity 2 --gpu-model h20", "partial-cpu --quantity 4 --min-gpus 8"} {
		if code, _, _ := f.run("credit available --hours 2 --resource " + args); code == 0 {
			t.Errorf("accepted %s", args)
		}
	}
}
