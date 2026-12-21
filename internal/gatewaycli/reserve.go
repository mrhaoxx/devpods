// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package gatewaycli

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Reservations are scoped to a cluster. Credit balances span all
// clusters that use credit reservations.
const reserveLong = `reserve [list]             reservations from now on (--days N ahead, default 14)
reserve rules              legacy rules and default credit settings
reserve credits            shared credit balance and grant expiries
reserve add <node> --start T (--end T | --for D) [--purpose P] [resource options]
reserve change <id> [--start T] [--end T] [--purpose P] [resource options]
reserve cancel <id>

Credit clusters: choose --resource gpu, cpu or whole and use whole hours.
Provide --purpose on add. A credit reservation's purpose cannot be cleared.
GPU and CPU bookings can coexist. Each holds all of that resource.
Use --request-id ID on add to retry one submission with the same ID.
Legacy clusters: omit amounts for a whole node, or request --gpus N
and/or --cpus N where enabled. Use --whole to change to the whole node.
Legacy reservations may overlap, even beyond a machine's capacity.

Times: 2026-11-14T09:00 or 09:00 (today) in the console's time zone (reserve
rules), an RFC 3339 time, now, or +2h / +30m from now. --for 4h instead of
--end. Periods are in whole steps of the rules' granularity. --purpose says
what it is for (one line, at most 200 characters). On legacy reservations
it is optional and "" clears it.`

func reserveCommands() []*command {
	return []*command{
		{name: "reserve", aliases: []string{"reservations"}, origin: true,
			args:  "[list [--days N] | rules | credits | add <node> --start T (--end T | --for D) [--resource gpu|cpu|whole] [--request-id ID] [--gpus N] [--cpus N] [--purpose P] | change <id> [--start T] [--end T] [--resource gpu|cpu|whole] [--gpus N] [--cpus N | --whole] [--purpose P] | cancel <id>] [--cluster C]",
			brief: "[list|rules|credits|add|change|cancel …]",
			short: "node reservations: list, the rules, reserve a node, change or cancel one",
			long:  reserveLong,
			vals:  []string{"start", "end", "for", "days", "purpose", "gpus", "cpus", "resource", "request-id"}, bools: []string{"whole"}, run: runReserve},
	}
}

type reservation struct {
	Cluster      string    `json:"cluster"`
	ID           string    `json:"id"`
	Node         string    `json:"node"`
	User         string    `json:"user"`
	Start        time.Time `json:"start"`
	End          time.Time `json:"end"`
	Phase        string    `json:"phase"`
	Mine         bool      `json:"mine"`
	CancelledBy  string    `json:"cancelledBy"`
	Purpose      string    `json:"purpose"`
	ResourceType string    `json:"resourceType"`
	PaidUnits    int64     `json:"paidUnits"`
	// GPU and CPU: the cards and cores it holds; absent, the whole machine
	GPU *int     `json:"gpu"`
	CPU *float64 `json:"cpu"`
}

// amountOf: what a reservation holds, as reserve list says it.
func amountOf(v reservation) string {
	if v.ResourceType != "" {
		return v.ResourceType
	}
	if v.GPU == nil && v.CPU == nil {
		return "whole"
	}
	cpu := ""
	if v.CPU != nil {
		cpu = strconv.FormatFloat(*v.CPU, 'f', -1, 64) + " CPU"
	}
	if v.GPU != nil && *v.GPU > 0 {
		return strings.TrimSuffix(fmt.Sprintf("%d GPU · %s", *v.GPU, cpu), " · ")
	}
	return cpu
}

// amounts reads either a credit resource type or legacy resource counts.
func amounts(a *parsed, body map[string]any, change bool) error {
	if kind, ok := a.val["resource"]; ok {
		if kind != "gpu" && kind != "cpu" && kind != "whole" {
			return errors.New("--resource takes gpu, cpu or whole")
		}
		_, hasGPU := a.val["gpus"]
		_, hasCPU := a.val["cpus"]
		if a.has["whole"] || hasGPU || hasCPU {
			return errors.New("--resource cannot be combined with --gpus, --cpus or --whole")
		}
		body["resourceType"] = kind
		if !change {
			if strings.TrimSpace(a.val["purpose"]) == "" {
				return errors.New("--purpose is required for credit reservations")
			}
			id := a.val["request-id"]
			if id == "" {
				id = rand.Text()
			}
			body["requestId"] = id
		}
		return nil
	}
	if _, ok := a.val["request-id"]; ok {
		return errors.New("--request-id requires --resource on add")
	}
	if s, ok := a.val["gpus"]; ok {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return errors.New("--gpus takes a number of cards")
		}
		body["gpu"] = n
	}
	if s, ok := a.val["cpus"]; ok {
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || !(f > 0) {
			return errors.New("--cpus takes a number of cores")
		}
		body["cpu"] = f
	}
	if a.has["whole"] {
		switch _, g := body["gpu"]; {
		case !change:
			return errors.New("a new reservation is the whole node unless --gpus or --cpus say otherwise: leave out --whole")
		case g || body["cpu"] != nil:
			return errors.New("--whole, or --gpus / --cpus: not both")
		}
		body["whole"] = true
	}
	return nil
}

type reserveRules struct {
	CreditDefault     bool      `json:"creditDefault"`
	CreditGranularity int64     `json:"creditGranularitySeconds"`
	Granularity       int64     `json:"granularitySeconds"`
	MaxDuration       int64     `json:"maxDurationSeconds"`
	MaxAdvance        int64     `json:"maxAdvanceSeconds"`
	ClearNotice       int64     `json:"clearNoticeSeconds"`
	Timezone          string    `json:"timezone"`
	Now               time.Time `json:"now"`
}

func (r *reserveRules) loc() *time.Location {
	if l, err := time.LoadLocation(r.Timezone); err == nil && r.Timezone != "" {
		return l
	}
	return time.Local
}

func rules(e *Env, cluster string) (*reserveRules, []byte, error) {
	var r reserveRules
	raw, err := call(e, "GET", scoped(e, cluster, "/api/reservations/rules"), nil, &r)
	return &r, raw, err
}

func runReserve(e *Env, a *parsed) int {
	c := find("reserve")
	verb, rest := "list", a.pos
	if len(a.pos) > 0 {
		verb, rest = a.pos[0], a.pos[1:]
	}
	if _, ok := a.val["request-id"]; ok && verb != "add" {
		return usage(e, c, "--request-id applies to reserve add")
	}
	switch verb {
	case "credits":
		var account struct {
			BalanceUnits int64 `json:"balanceUnits"`
			WeeklyUnits  int64 `json:"weeklyUnits"`
			Grants       []struct {
				RemainingUnits int64     `json:"remainingUnits"`
				ExpiresAt      time.Time `json:"expiresAt"`
			} `json:"grants"`
		}
		raw, err := call(e, "GET", "/api/reservations/credits", nil, &account)
		if err != nil {
			return fail(e, err)
		}
		if a.json {
			printJSON(e, raw)
			return ExitOK
		}
		fmt.Fprintf(e.Out, "balance: %g credits (weekly grant: %g)\n", float64(account.BalanceUnits)/512, float64(account.WeeklyUnits)/512)
		for _, g := range account.Grants {
			fmt.Fprintf(e.Out, "%g expires %s\n", float64(g.RemainingUnits)/512, g.ExpiresAt.Format(time.RFC3339))
		}
		return ExitOK
	case "list", "ls":
		return reserveList(e, a)
	case "rules":
		r, raw, err := rules(e, "")
		if err != nil {
			return fail(e, err)
		}
		if a.json {
			printJSON(e, raw)
			return ExitOK
		}
		sec := func(n int64) string { return (time.Duration(n) * time.Second).String() }
		fmt.Fprintf(e.Out, "step:          %s\nlongest:       %s\nahead:         up to %s\nnotice:        %s before a reservation starts, others' DevPods on the node are warned\ntime zone:     %s\n",
			sec(r.Granularity), sec(r.MaxDuration), sec(r.MaxAdvance), sec(r.ClearNotice), r.loc())
		if r.CreditGranularity > 0 {
			fmt.Fprintf(e.Out, "credit step:   %s (default enabled: %t, clusters can override)\n", sec(r.CreditGranularity), r.CreditDefault)
		}
		return ExitOK
	case "add":
		if len(rest) != 1 {
			return usage(e, c, "reserve add takes one node")
		}
		share := map[string]any{}
		if err := amounts(a, share, false); err != nil {
			return usage(e, c, err.Error())
		}
		cluster, node := splitRef(rest[0])
		r, _, err := rules(e, cluster)
		if err != nil {
			return fail(e, err)
		}
		start, end, err := period(e, r, a, true)
		if err != nil {
			return usage(e, c, err.Error())
		}
		path := scoped(e, cluster, "/api/reservations")
		body := map[string]any{"node": node, "start": start.UTC().Format(time.RFC3339), "end": end.UTC().Format(time.RFC3339)}
		for k, v := range share {
			body[k] = v
		}
		if p, ok := a.val["purpose"]; ok {
			body["purpose"] = p
		}
		var v reservation
		raw, err := call(e, "POST", path, body, &v)
		if err != nil {
			return fail(e, err)
		}
		if a.json {
			printJSON(e, raw)
			return ExitOK
		}
		fmt.Fprintf(e.Out, "reserved %s (%s) %s – %s (id %s)\n", node, amountOf(v), v.Start.In(r.loc()).Format("2006-01-02 15:04"), v.End.In(r.loc()).Format("15:04 MST"), joinRef(v.Cluster, v.ID))
		if v.ResourceType != "" {
			fmt.Fprintf(e.Out, "paid: %g credits\n", float64(v.PaidUnits)/512)
		}
		return ExitOK
	case "change":
		if len(rest) != 1 {
			return usage(e, c, "reserve change takes one reservation id")
		}
		cluster, id := splitRef(rest[0])
		r, _, err := rules(e, cluster)
		if err != nil {
			return fail(e, err)
		}
		body := map[string]any{}
		for _, f := range []string{"start", "end"} {
			if s, ok := a.val[f]; ok {
				t, err := when(s, r.loc(), e.Now())
				if err != nil {
					return usage(e, c, err.Error())
				}
				body[f] = t.UTC().Format(time.RFC3339)
			}
		}
		if p, ok := a.val["purpose"]; ok {
			body["purpose"] = p
		}
		if err := amounts(a, body, true); err != nil {
			return usage(e, c, err.Error())
		}
		if len(body) == 0 {
			return usage(e, c, "give --start, --end, --resource, --gpus, --cpus, --whole and/or --purpose")
		}
		var v reservation
		raw, err := call(e, "PATCH", scoped(e, cluster, "/api/reservations/"+url.PathEscape(id)), body, &v)
		if err != nil {
			return fail(e, err)
		}
		if a.json {
			printJSON(e, raw)
			return ExitOK
		}
		fmt.Fprintf(e.Out, "%s: now %s – %s, %s\n", rest[0], v.Start.In(r.loc()).Format("2006-01-02 15:04"), v.End.In(r.loc()).Format("15:04 MST"), amountOf(v))
		return ExitOK
	case "cancel", "rm":
		if len(rest) == 0 {
			return usage(e, c, "reserve cancel takes reservation ids")
		}
		a.pos = rest
		return each(e, a, c, "cancelled", func(ref string) (string, error) {
			cluster, id := splitRef(ref)
			_, err := call(e, "DELETE", scoped(e, cluster, "/api/reservations/"+url.PathEscape(id)), nil, nil)
			return "", err
		})
	}
	return usage(e, c, fmt.Sprintf("unknown reserve %q: list, rules, credits, add, change or cancel", verb))
}

func reserveList(e *Env, a *parsed) int {
	days := 14
	if s, ok := a.val["days"]; ok {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return usage(e, find("reserve"), "--days takes a number of days")
		}
		days = n
	}
	now := e.Now().UTC()
	q := url.Values{"from": {now.Add(-24 * time.Hour).Format(time.RFC3339)}, "to": {now.Add(time.Duration(days) * 24 * time.Hour).Format(time.RFC3339)}}
	var list struct {
		Items []reservation `json:"items"`
	}
	raw, err := call(e, "GET", scoped(e, "", "/api/reservations")+"?"+q.Encode(), nil, &list)
	if err != nil {
		return fail(e, err)
	}
	if a.json {
		printJSON(e, raw)
		return ExitOK
	}
	var items []reservation
	for _, r := range list.Items {
		if r.End.After(now) && r.Phase != "Cancelled" {
			items = append(items, r)
		}
	}
	if len(items) == 0 {
		fmt.Fprintln(e.Out, "no reservations ahead; reserve a node with `reserve add <node> --start T --for D`")
		return ExitOK
	}
	r, _, _ := rules(e, "")
	loc := time.Local
	if r != nil {
		loc = r.loc()
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Start.Before(items[j].Start) })
	table(e, "ID\tNODE\tUSER\tSTART\tEND\tAMOUNT\tPHASE\tPURPOSE", func(w io.Writer) {
		for _, v := range items {
			user := v.User
			if v.Mine {
				user += " (you)"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", joinRef(v.Cluster, v.ID), joinRef(v.Cluster, v.Node), user,
				v.Start.In(loc).Format("01-02 15:04"), v.End.In(loc).Format("01-02 15:04"), amountOf(v), v.Phase, v.Purpose)
		}
	})
	return ExitOK
}

// period reads --start and --end (or --for).
func period(e *Env, r *reserveRules, a *parsed, need bool) (start, end time.Time, err error) {
	s, ok := a.val["start"]
	if !ok && need {
		return start, end, errors.New("give --start")
	}
	if start, err = when(s, r.loc(), e.Now()); err != nil {
		return
	}
	switch {
	case a.val["end"] != "" && a.val["for"] != "":
		return start, end, errors.New("give --end or --for, not both")
	case a.val["for"] != "":
		d, derr := time.ParseDuration(a.val["for"])
		if derr != nil || d <= 0 {
			return start, end, fmt.Errorf("--for takes a duration like 4h or 90m, not %q", a.val["for"])
		}
		end = start.Add(d)
	case a.val["end"] != "":
		if end, err = when(a.val["end"], r.loc(), e.Now()); err != nil {
			return
		}
	default:
		return start, end, errors.New("give --end or --for")
	}
	if !end.After(start) {
		return start, end, errors.New("the end must be after the start")
	}
	return start, end, nil
}

// when reads a time: RFC 3339, 2006-01-02T15:04 or 15:04 in loc, now, +2h.
func when(s string, loc *time.Location, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(s)
	switch {
	case s == "now":
		return now, nil
	case strings.HasPrefix(s, "+"):
		d, err := time.ParseDuration(s[1:])
		if err != nil {
			return time.Time{}, fmt.Errorf("%q: +2h, +30m … from now", s)
		}
		return now.Add(d), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	for _, f := range []string{"2006-01-02T15:04", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(f, s, loc); err == nil {
			return t, nil
		}
	}
	if t, err := time.ParseInLocation("15:04", s, loc); err == nil {
		n := now.In(loc)
		return time.Date(n.Year(), n.Month(), n.Day(), t.Hour(), t.Minute(), 0, 0, loc), nil
	}
	return time.Time{}, fmt.Errorf("%q is not a time: 2026-11-14T09:00, 09:00, now, +2h or RFC 3339", s)
}
