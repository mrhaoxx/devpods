// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package gatewaycli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Only project booking-related fields of the caller's /api/nodes response.
type creditNode struct {
	Cluster    string `json:"cluster,omitempty"`
	Name       string `json:"name"`
	Ready      bool   `json:"ready"`
	Reservable bool   `json:"reservable"`
	Access     string `json:"access"`
	GPUModel   string `json:"gpuModel,omitempty"`
	GPUTotal   int    `json:"gpuTotal"`
	GPUUsed    int    `json:"gpuUsed"`
	CPU        struct {
		Allocatable float64 `json:"allocatable"`
		Allocated   float64 `json:"allocated"`
	} `json:"cpu"`
}

type creditHour struct {
	Start      time.Time `json:"start"`
	PriorityAt time.Time `json:"priorityAt"`
	OpenAt     time.Time `json:"openAt"`
	creditPrices
	Remaining *creditPrices `json:"remaining,omitempty"`
}

type creditPrices struct {
	GPU   int64 `json:"gpuUnits"`
	CPU   int64 `json:"cpuUnits"`
	Whole int64 `json:"wholeUnits"`
}

type creditMatch struct {
	Cluster    string    `json:"cluster,omitempty"`
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	Channel    string    `json:"channel"`
	Cost       int64     `json:"costUnits"`
	Charge     int64     `json:"chargeUnits"`
	Candidates []string  `json:"candidates"` // cluster/node, as accepted by quote and add
}

type creditSearch struct {
	AsOf     time.Time     `json:"asOf"`
	Timezone string        `json:"timezone"`
	Balance  int64         `json:"balanceUnits"`
	Resource string        `json:"resourceType"`
	Count    int           `json:"nodeCount"`
	Matches  []creditMatch `json:"matches"`
}

func creditNumber(a *parsed, key string, def int) (int, error) {
	v, ok := a.val[key]
	if !ok {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("--%s must be a positive integer", key)
	}
	return n, nil
}

func creditJSON(e *Env, v any) int {
	if err := json.NewEncoder(e.Out).Encode(v); err != nil {
		return fail(e, err)
	}
	return ExitOK
}

func creditNodes(e *Env, a *parsed, r *creditPolicy, available bool) int {
	minGPUs, err := creditNumber(a, "min-gpus", 0)
	if err != nil {
		return usage(e, find("credit"), err.Error())
	}
	model := strings.ToLower(a.val["gpu-model"])
	if e.Cluster != "" && !slices.Contains(r.Clusters, e.Cluster) {
		return fail(e, errors.New("not a visible Credit cluster"))
	}
	var list struct {
		Items []creditNode `json:"items"`
	}
	if _, err := call(e, "GET", scoped(e, "", "/api/nodes"), nil, &list); err != nil {
		return fail(e, err)
	}
	// A cluster can inherit Credit without naming it on the node.
	list.Items = slices.DeleteFunc(list.Items, func(n creditNode) bool {
		return !slices.Contains(r.Clusters, n.Cluster) || !n.Reservable || (n.Access != "ok" && n.Access != "reservation") ||
			n.GPUTotal < minGPUs || !strings.Contains(strings.ToLower(n.GPUModel), model)
	})
	if available {
		return creditAvailable(e, a, r, list.Items)
	}
	if a.json {
		return creditJSON(e, list)
	}
	table(e, "NODE\tREADY\tGPU MODEL\tGPUS", func(w io.Writer) {
		for _, n := range list.Items {
			fmt.Fprintf(w, "%s\t%t\t%s\t%d\n", joinRef(n.Cluster, n.Name), n.Ready, dash(n.GPUModel), n.GPUTotal)
		}
	})
	return ExitOK
}

type creditWindow struct {
	start, end time.Time
	hours      int
}

// The server supplies the clock, the search horizon and the hourly tariffs.
// A duration alone means full future hours, not the remainder of this hour.
func searchWindow(a *parsed, r *creditPolicy) (creditWindow, error) {
	var w creditWindow
	if r.Now.IsZero() || len(r.Hours) == 0 {
		return w, errors.New("missing Credit clock or hourly rules")
	}
	w.start = r.Now.Truncate(time.Hour)
	if w.start.Before(r.Now) {
		w.start = w.start.Add(time.Hour)
	}
	w.end = r.Hours[len(r.Hours)-1].Start.Add(time.Hour)
	for k, dst := range map[string]*time.Time{"start": &w.start, "end": &w.end} {
		if v := a.val[k]; v != "" {
			t, err := when(v, r.loc(), r.Now)
			if err != nil {
				return w, err
			}
			if !t.Equal(t.Truncate(time.Hour)) {
				return w, errors.New("use whole hours for --start and --end")
			}
			*dst = t
		}
	}
	if a.val["hours"] == "" && (a.val["start"] == "" || a.val["end"] == "") {
		return w, errors.New("give --hours or both --start and --end")
	}
	span := int(w.end.Sub(w.start) / time.Hour)
	n, err := creditNumber(a, "hours", span)
	if err != nil || n < 1 || n > span {
		return w, errors.New("a positive whole number of hours must fit in the search window")
	}
	w.hours = n
	return w, nil
}

func creditPartialAvailable(e *Env, a *parsed, r *creditPolicy) int {
	c := find("credit")
	for _, key := range []string{"count", "gpu-model", "min-gpus"} {
		if _, ok := a.val[key]; ok {
			return usage(e, c, "--"+key+" cannot be used for partial bookings")
		}
	}
	if e.Cluster != "" && !slices.Contains(r.Clusters, e.Cluster) {
		return fail(e, errors.New("not a visible Credit cluster"))
	}
	kind := a.val["resource"]
	quantity, err := creditQuantity(kind, a.val["quantity"])
	if err != nil {
		return usage(e, c, err.Error())
	}
	window, err := searchWindow(a, r)
	if err != nil {
		return usage(e, c, err.Error())
	}
	q := url.Values{
		"resourceType": {kind}, "quantity": {strconv.Itoa(quantity)}, "hours": {strconv.Itoa(window.hours)},
		"start": {window.start.UTC().Format(time.RFC3339)}, "end": {window.end.UTC().Format(time.RFC3339)},
	}
	var result creditSearch
	raw, err := call(e, "GET", scoped(e, "", "/api/reservations/credit/available")+"?"+q.Encode(), nil, &result)
	if err != nil {
		return fail(e, err)
	}
	if a.json {
		printJSON(e, raw)
		return ExitOK
	}
	if len(result.Matches) == 0 {
		fmt.Fprintln(e.Out, "no matching Credit slots")
		return ExitOK
	}
	loc := r.loc()
	table(e, "CLUSTER\tSTART\tEND\tCHANNEL\tCOST\tCHARGE", func(w io.Writer) {
		for _, m := range result.Matches {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", dash(m.Cluster), m.Start.In(loc).Format("01-02 15:04"), m.End.In(loc).Format("01-02 15:04"), m.Channel, credits(m.Cost), credits(m.Charge))
		}
	})
	return ExitOK
}

func creditAvailable(e *Env, a *parsed, r *creditPolicy, nodes []creditNode) int {
	c := find("credit")
	kind := a.val["resource"]
	if kind == "" {
		kind = "gpu"
	}
	if kind != "gpu" && kind != "cpu" && kind != "whole" {
		return usage(e, c, "--resource takes gpu, cpu, whole, partial-cpu or partial-gpu")
	}
	count, err := creditNumber(a, "count", 1)
	if err != nil {
		return usage(e, c, err.Error())
	}
	window, err := searchWindow(a, r)
	if err != nil {
		return usage(e, c, err.Error())
	}
	result := creditSearch{AsOf: r.Now, Timezone: r.Timezone, Resource: kind, Count: count, Matches: []creditMatch{}}
	if _, err := call(e, "GET", "/api/reservations/credit/account?entries=live", nil, &result); err != nil {
		return fail(e, err)
	}
	q := url.Values{"mode": {"credit"}, "from": {window.start.UTC().Format(time.RFC3339)}, "to": {window.end.UTC().Format(time.RFC3339)}}
	var cal struct {
		Items []creditBooking `json:"items"`
	}
	if _, err := call(e, "GET", scoped(e, "", "/api/reservations")+"?"+q.Encode(), nil, &cal); err != nil {
		return fail(e, err)
	}
	result.search(r, window, nodes, cal.Items)
	if a.json {
		return creditJSON(e, result)
	}
	if len(result.Matches) == 0 {
		fmt.Fprintln(e.Out, "no matching Credit slots")
		return ExitOK
	}
	loc := r.loc()
	table(e, "START\tEND\tCHANNEL\tCOST\tCHARGE\tCANDIDATES", func(w io.Writer) {
		for _, m := range result.Matches {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", m.Start.In(loc).Format("01-02 15:04"), m.End.In(loc).Format("01-02 15:04"), m.Channel, credits(m.Cost), credits(m.Charge), strings.Join(m.Candidates, ", "))
		}
	})
	return ExitOK
}

// Search one window per possible start, not every combination of machines.
// A quote validates the selected subset. No slot is held by this read.
func (s *creditSearch) search(r *creditPolicy, w creditWindow, nodes []creditNode, rows []creditBooking) {
	if w.hours > len(r.Hours) || s.Count > len(nodes) {
		return
	}
	busy := map[string][]creditBooking{}
	for _, b := range rows {
		if b.Phase != "Active" && b.Phase != "Upcoming" {
			continue
		}
		if s.Resource == "gpu" && b.ResourceType == "cpu" || s.Resource == "cpu" && b.ResourceType == "gpu" {
			continue
		}
		ref := joinRef(b.Cluster, b.Node)
		busy[ref] = append(busy[ref], b)
	}
	horizon := r.Now.Add(max(72*time.Hour, time.Duration(r.Policy.PriorityAdvance)*time.Second+time.Hour))
	for i := 0; i+w.hours <= len(r.Hours); i++ {
		slots := r.Hours[i : i+w.hours]
		start := slots[0].Start
		end := start.Add(time.Duration(w.hours) * time.Hour)
		if start.Before(w.start) || start.Before(r.Now.Truncate(time.Hour)) || end.After(w.end) || end.After(horizon) {
			continue
		}
		match, ok := s.estimate(slots, start, end)
		if !ok {
			continue
		}
		for _, n := range nodes {
			if (s.Resource != "cpu" && n.GPUTotal <= 0) || (s.Resource != "gpu" && n.CPU.Allocatable <= 0) {
				continue
			}
			ref := joinRef(n.Cluster, n.Name)
			if !slices.ContainsFunc(busy[ref], func(b creditBooking) bool {
				return b.Start.Before(end) && start.Before(b.End) && r.Now.Before(b.End)
			}) {
				match.Candidates = append(match.Candidates, ref)
			}
		}
		if len(match.Candidates) >= s.Count {
			s.Matches = append(s.Matches, match)
		}
	}
}

func (s *creditSearch) estimate(slots []creditHour, start, end time.Time) (creditMatch, bool) {
	m := creditMatch{Start: start, End: end}
	for i, h := range slots {
		if !h.Start.Equal(start.Add(time.Duration(i) * time.Hour)) {
			return m, false
		}
		prices := h.creditPrices
		if h.Remaining != nil {
			prices = *h.Remaining
		}
		switch s.Resource {
		case "gpu":
			m.Cost += prices.GPU
		case "cpu":
			m.Cost += prices.CPU
		case "whole":
			m.Cost += prices.Whole
		}
	}
	m.Cost *= int64(s.Count)
	m.Charge = min(s.Balance, m.Cost)
	m.Channel = "priority"
	if s.Balance < m.Cost {
		m.Channel = "open"
	}
	for _, h := range slots {
		opens := h.PriorityAt
		if m.Channel == "open" {
			opens = h.OpenAt
		}
		if opens.IsZero() || opens.After(s.AsOf) {
			return m, false
		}
	}
	return m, true
}
