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
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Credit reservations (the console's reservation mode "credit"): whole
// hours of a machine's cards, cores or all of it, paid from weekly credits
// that every credit cluster shares. Its own commands, beside reserve.

const creditLong = `credit [account] [--live]  your credit balance and when each grant expires
credit rules               clusters, clock, hourly prices and opening times
credit nodes [--gpu-model M] [--min-gpus N]    your reservable Credit nodes
credit available [--start T] [--end T] [--hours N] [--count N] [--resource gpu|cpu|whole]
                 [--gpu-model M] [--min-gpus N] [--cluster C]
                           GPU model matches a case-insensitive substring.
                           Minimum GPUs counts all cards on each node.
                           Find N consecutive hours within a window, or check
                           an exact --start and --end without --hours. Defaults:
                           one GPU-only node, next whole hour through the rules'
                           horizon. Estimates only; quote selected nodes together.
credit available --resource partial-cpu|partial-gpu --quantity N [--cluster C]
                 [--start T] [--end T] [--hours N]
                           find 4–32 cores or 1–4 GPUs on one auto-assigned node
                           in each accessible Credit cluster, or only in C
credit list [--days N | --start T --end T] [--node N] [--mine]
                           calendar (default 14 days ahead)
credit history [--active] [--node N] [--start T] [--end T] [--cursor C] [--limit N]
                           your bookings and their transactions, up to 10 per page
credit quote|add --cluster C --resource partial-cpu|partial-gpu --quantity N --start T --for D --purpose P
                           auto-assign a node for 4–32 cores or 1–4 GPUs
credit quote <node>… --start T (--end T | --for D) --resource gpu|cpu|whole [--purpose P]
credit quote <node> --id ID [--start T] [--end T] [--resource R] [--purpose P] [--release]
                           preview an order, an edit or a refund without booking
credit add <node>… --start T (--end T | --for D) --resource gpu|cpu|whole --purpose P [--request-id ID] [--quote-id Q]
                           book all named nodes together, GPUs, CPUs or the whole machine
credit change <id> [--start T] [--end T] [--resource R] [--quantity N] [--purpose P] [--quote-id Q]
credit cancel <id>…        cancel one not begun, release one under way
                           for a single id guard against changes with all four:
                           --expected-phase P --expected-start T --expected-end T --expected-resource R

Use --json for the full response. Use the per-node id for edits and releases.
--quote-id checks the quote for the same arguments, including the purpose.
Times are whole hours in the console's time zone: 2026-11-14T09:00 or
09:00 (today), an RFC 3339 time, now, or +2h from now; --for 4h instead of
--end. --purpose (one line, at most 200 characters) is required on add.
--request-id makes a retried add the same booking (default: a new one).
A node in another cluster: <cluster>/<node>, or --cluster C.`

const creditCredit = 512 // units in a credit

func creditCommands() []*command {
	return []*command{
		{name: "credit", aliases: []string{"credits"}, origin: true,
			args:  "[account|rules|nodes|available|list|history|quote|add|change|cancel …] [--cluster C] [--json]",
			brief: "[available|list|quote|add|…]",
			short: "Credit reservations: check nodes, balance and history, quote, book, change or cancel",
			long:  creditLong,
			bools: []string{"mine", "active", "release", "live"},
			vals: []string{"quantity", "gpu-model", "min-gpus", "hours", "count", "start", "end", "for", "days", "purpose", "resource", "request-id", "quote-id", "node", "limit", "cursor", "id",
				"expected-start", "expected-end", "expected-phase", "expected-resource"}, run: runCredit},
	}
}

// creditBooking: a credit booking as the console shows it.
type creditBooking struct {
	Quantity int64 `json:"quantity"`
	reservation
	ResourceType string `json:"resourceType"`
	PaidUnits    *int64 `json:"paidUnits"`
}

func (b creditBooking) label() string {
	if b.Quantity > 0 {
		return fmt.Sprintf("%s × %d", b.ResourceType, b.Quantity)
	}
	return b.ResourceType
}

type creditPolicy struct {
	reserveRules
	Clusters []string     `json:"clusters"`
	Hours    []creditHour `json:"creditHours"`
	Policy   struct {
		PriorityAdvance int64 `json:"priorityAdvanceSeconds"`
	} `json:"creditPolicy"`
}

func creditRules(e *Env, cluster string) (*creditPolicy, []byte, error) {
	var r creditPolicy
	raw, err := call(e, "GET", scoped(e, cluster, "/api/reservations/credit/rules"), nil, &r)
	return &r, raw, err
}

func credits(units int64) string {
	return strconv.FormatFloat(float64(units)/creditCredit, 'g', -1, 64)
}

// creditResource reads --resource into body.
func creditResource(a *parsed, body map[string]any) error {
	kind, ok := a.val["resource"]
	if !ok {
		return nil
	}
	if kind != "gpu" && kind != "cpu" && kind != "whole" && kind != "partial-cpu" && kind != "partial-gpu" {
		return errors.New("--resource takes gpu, cpu or whole, partial-cpu or partial-gpu")
	}
	body["resourceType"] = kind
	return nil
}

func creditQuantity(kind, raw string) (int, error) {
	n, err := strconv.Atoi(raw)
	switch kind {
	case "partial-cpu":
		if err == nil && n >= 4 && n <= 32 {
			return n, nil
		}
	case "partial-gpu":
		if err == nil && n >= 1 && n <= 4 {
			return n, nil
		}
	case "": // An edit can inherit the booking's resource type.
		if err == nil && n >= 1 && n <= 32 {
			return n, nil
		}
	}
	return 0, errors.New("--quantity takes 4–32 for partial-cpu or 1–4 for partial-gpu")
}

func runCredit(e *Env, a *parsed) int {
	c := find("credit")
	verb, rest := "account", a.pos
	if len(a.pos) > 0 {
		verb, rest = a.pos[0], a.pos[1:]
	}
	// Reject misplaced guards instead of silently issuing a different operation.
	flags := map[string]string{
		"account": "live", "balance": "live",
		"list": "start end days mine node", "ls": "start end days mine node",
		"history":   "start end node cursor limit active",
		"nodes":     "gpu-model min-gpus",
		"available": "start end resource quantity hours count gpu-model min-gpus",
		"add":       "start end for purpose resource quantity request-id quote-id",
		"quote":     "start end for purpose resource quantity id release",
		"change":    "start end purpose resource quantity quote-id",
		"cancel":    "expected-phase expected-start expected-end expected-resource",
	}
	flags["rm"] = flags["cancel"]
	allowed := strings.Fields(flags[verb])
	for flag, values := range a.all {
		if len(values) != 1 || !slices.Contains(allowed, flag) || (flag != "purpose" && strings.TrimSpace(values[0]) == "") {
			return usage(e, c, "invalid --"+flag+" for credit "+verb)
		}
	}
	for flag := range a.has {
		if !slices.Contains(allowed, flag) {
			return usage(e, c, "invalid --"+flag+" for credit "+verb)
		}
	}
	// An in-pod dp command can be invoked by a collaborator of the owner.
	// Keep the new inventory and private history queries out of that session.
	if e.Origin != nil && (verb == "nodes" || verb == "available" || verb == "history" || a.has["mine"]) {
		return fail(e, errors.New("use the SSH CLI for this Credit query"))
	}
	if len(rest) > 0 && !slices.Contains([]string{"quote", "add", "change", "cancel", "rm"}, verb) {
		return usage(e, c, "unexpected arguments to credit "+verb)
	}
	switch verb {
	case "rules", "nodes", "available":
		rules, raw, err := creditRules(e, "")
		if err != nil {
			return fail(e, err)
		}
		if verb == "rules" {
			printJSON(e, raw)
			return ExitOK
		}
		if verb == "available" {
			if kind := a.val["resource"]; kind == "partial-cpu" || kind == "partial-gpu" {
				return creditPartialAvailable(e, a, rules)
			}
			if a.val["quantity"] != "" {
				return usage(e, c, "--quantity requires --resource partial-cpu or partial-gpu")
			}
		}
		return creditNodes(e, a, rules, verb == "available")
	case "account", "balance":
		var account struct {
			BalanceUnits int64 `json:"balanceUnits"`
			WeeklyUnits  int64 `json:"weeklyUnits"`
			Grants       []struct {
				RemainingUnits int64     `json:"remainingUnits"`
				ExpiresAt      time.Time `json:"expiresAt"`
			} `json:"grants"`
		}
		path := "/api/reservations/credit/account"
		if a.has["live"] {
			path += "?entries=live"
		}
		raw, err := call(e, "GET", path, nil, &account)
		if err != nil {
			return fail(e, err)
		}
		if a.json {
			printJSON(e, raw)
			return ExitOK
		}
		fmt.Fprintf(e.Out, "balance: %s credits (weekly grant: %s)\n", credits(account.BalanceUnits), credits(account.WeeklyUnits))
		for _, g := range account.Grants {
			fmt.Fprintf(e.Out, "%s expires %s\n", credits(g.RemainingUnits), g.ExpiresAt.UTC().Format(time.RFC3339))
		}
		return ExitOK
	case "list", "ls", "history":
		return creditList(e, a, verb == "history")
	case "add", "quote", "change":
		return creditOrder(e, a, verb, rest)
	case "cancel", "rm":
		if len(rest) == 0 {
			return usage(e, c, "credit cancel takes booking ids")
		}
		q := url.Values{}
		for field, param := range map[string]string{"expected-phase": "expectedPhase", "expected-start": "expectedStart", "expected-end": "expectedEnd", "expected-resource": "expectedResourceType"} {
			if v, ok := a.val[field]; ok {
				q.Set(param, v)
			}
		}
		suffix := ""
		if len(q) > 0 {
			if len(q) != 4 || len(rest) != 1 {
				return usage(e, c, "guarded cancellation takes one booking id and all four --expected-* flags")
			}
			suffix = "?" + q.Encode()
		}
		a.pos = rest
		return each(e, a, c, "cancelled", func(ref string) (string, error) {
			cluster, id := splitRef(ref)
			_, err := call(e, "DELETE", scoped(e, cluster, "/api/reservations/credit/bookings/"+url.PathEscape(id))+suffix, nil, nil)
			return "", err
		})
	}
	return usage(e, c, fmt.Sprintf("unknown credit command %q", verb))
}

// A quote and its write must describe the same targets, period and purpose.
func creditOrder(e *Env, a *parsed, verb string, refs []string) int {
	c := find("credit")
	id, editing := a.val["id"]
	partial := a.val["resource"] == "partial-cpu" || a.val["resource"] == "partial-gpu"
	if partial && !editing && verb != "change" {
		if len(refs) > 0 {
			return usage(e, c, "a partial booking takes --cluster instead of a node")
		}
		if a.val["quantity"] == "" {
			return usage(e, c, "give --quantity for a partial booking")
		}
		refs = []string{""}
	}
	if len(refs) == 0 || (editing || verb == "change") && len(refs) != 1 {
		return usage(e, c, "give one or more nodes, or a single reference for an edit")
	}
	if a.has["release"] && !editing {
		return usage(e, c, "give --id for an edit or release quote")
	}
	body := map[string]any{}
	if err := creditResource(a, body); err != nil {
		return usage(e, c, err.Error())
	}
	if raw, ok := a.val["quantity"]; ok {
		n, err := creditQuantity(a.val["resource"], raw)
		if err != nil {
			return usage(e, c, err.Error())
		}
		body["quantity"] = n
	}
	if p, ok := a.val["purpose"]; ok {
		body["purpose"] = p
	}
	if verb == "add" && strings.TrimSpace(a.val["purpose"]) == "" {
		return usage(e, c, "--purpose is required for credit reservations")
	}
	cluster, ref := splitRef(refs[0])
	r, _, err := creditRules(e, cluster)
	if err != nil {
		return fail(e, err)
	}
	if verb == "change" || editing {
		if _, ok := a.val["for"]; ok {
			return usage(e, c, "use --end for edits")
		}
		for _, f := range []string{"start", "end"} {
			if v, ok := a.val[f]; ok {
				t, err := when(v, r.loc(), e.Now())
				if err != nil {
					return usage(e, c, err.Error())
				}
				body[f] = t.UTC().Format(time.RFC3339)
			}
		}
		if verb == "change" && len(body) == 0 {
			return usage(e, c, "give --start, --end, --resource, --quantity and/or --purpose")
		}
		if editing {
			body["id"] = id
			if a.has["release"] {
				body["release"] = true
			}
		}
	} else {
		if body["resourceType"] == nil {
			return usage(e, c, "give --resource gpu, cpu or whole")
		}
		start, end, err := period(e, &r.reserveRules, a, true)
		if err != nil {
			return usage(e, c, err.Error())
		}
		body["start"], body["end"] = start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339)
	}
	if q := a.val["quote-id"]; q != "" {
		body["quoteId"] = q
	}
	if verb == "change" {
		var v creditBooking
		raw, err := call(e, "PATCH", scoped(e, cluster, "/api/reservations/credit/bookings/"+url.PathEscape(ref)), body, &v)
		if err != nil {
			return fail(e, err)
		}
		if a.json {
			printJSON(e, raw)
		} else {
			fmt.Fprintf(e.Out, "%s: now %s – %s, %s\n", refs[0], v.Start.In(r.loc()).Format("2006-01-02 15:04"), v.End.In(r.loc()).Format("15:04 MST"), v.label())
		}
		return ExitOK
	}
	targets := make([]map[string]string, 0, len(refs))
	for _, v := range refs {
		cl, n := splitRef(v)
		if cl == "" {
			cl = e.Cluster
		}
		target := map[string]string{"node": n}
		if cl != "" {
			target["cluster"] = cl
		}
		targets = append(targets, target)
	}
	body["targets"] = targets
	if verb == "quote" {
		raw, err := call(e, "POST", "/api/reservations/credit/quote", body, nil)
		if err != nil {
			return fail(e, err)
		}
		printJSON(e, raw)
		return ExitOK
	}
	requestID := a.val["request-id"]
	if requestID == "" {
		requestID = rand.Text()
	}
	body["requestId"] = requestID
	var out struct {
		Items []creditBooking `json:"items"`
	}
	raw, err := call(e, "POST", "/api/reservations/credit/book", body, &out)
	if err != nil {
		return fail(e, err)
	}
	if a.json {
		printJSON(e, raw)
		return ExitOK
	}
	for _, v := range out.Items {
		fmt.Fprintf(e.Out, "reserved %s (%s) %s – %s (id %s)\n", joinRef(v.Cluster, v.Node), v.label(), v.Start.In(r.loc()).Format("2006-01-02 15:04"), v.End.In(r.loc()).Format("15:04 MST"), joinRef(v.Cluster, v.ID))
		if v.PaidUnits != nil {
			fmt.Fprintf(e.Out, "paid: %s credits\n", credits(*v.PaidUnits))
		}
	}
	return ExitOK
}

func creditList(e *Env, a *parsed, history bool) int {
	now := e.Now().UTC()
	q := url.Values{}
	path := "/api/reservations"
	if history {
		path += "/credit/history"
		for _, f := range []string{"limit", "cursor"} {
			if v := a.val[f]; v != "" {
				q.Set(f, v)
			}
		}
		if a.has["active"] {
			q.Set("active", "1")
		}
	} else {
		days := 14
		if s, ok := a.val["days"]; ok {
			n, err := strconv.Atoi(s)
			if err != nil || n < 1 || a.val["start"] != "" || a.val["end"] != "" {
				return usage(e, find("credit"), "use a positive --days or an explicit time range")
			}
			days = n
		}
		q.Set("mode", "credit")
		if a.has["mine"] {
			q.Set("mine", "1")
		}
		q.Set("from", now.Add(-24*time.Hour).Format(time.RFC3339))
		q.Set("to", now.Add(time.Duration(days)*24*time.Hour).Format(time.RFC3339))
	}
	if node := a.val["node"]; node != "" {
		q.Set("node", node)
	}
	loc := time.Local
	if !a.json || a.val["start"] != "" || a.val["end"] != "" {
		r, _, err := creditRules(e, "")
		if err != nil && (a.val["start"] != "" || a.val["end"] != "") {
			return fail(e, err)
		}
		if err == nil {
			loc = r.loc()
		}
		for k, param := range map[string]string{"start": "from", "end": "to"} {
			if v := a.val[k]; v != "" {
				t, err := when(v, loc, now)
				if err != nil {
					return usage(e, find("credit"), err.Error())
				}
				q.Set(param, t.UTC().Format(time.RFC3339))
			}
		}
	}
	var list struct {
		Items []creditBooking `json:"items"`
		Next  string          `json:"next"`
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	raw, err := call(e, "GET", scoped(e, "", path), nil, &list)
	if err != nil {
		return fail(e, err)
	}
	if a.json {
		printJSON(e, raw)
		return ExitOK
	}
	var items []creditBooking
	for _, r := range list.Items {
		if history || r.End.After(now) && r.Phase != "Cancelled" {
			items = append(items, r)
		}
	}
	if len(items) == 0 && !history {
		fmt.Fprintln(e.Out, "no credit bookings ahead; book a node with `credit add <node> --start T --for D --resource gpu --purpose P`")
		return ExitOK
	}
	if !history {
		sort.Slice(items, func(i, j int) bool { return items[i].Start.Before(items[j].Start) })
	}
	table(e, "ID\tNODE\tUSER\tSTART\tEND\tRESOURCE\tPAID\tPHASE\tPURPOSE", func(w io.Writer) {
		for _, v := range items {
			user, paid := v.User, ""
			if v.Mine {
				user += " (you)"
			}
			if v.PaidUnits != nil {
				paid = credits(*v.PaidUnits)
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", joinRef(v.Cluster, v.ID), joinRef(v.Cluster, v.Node), user,
				v.Start.In(loc).Format("01-02 15:04"), v.End.In(loc).Format("01-02 15:04"), v.label(), paid, v.Phase, v.Purpose)
		}
	})
	if list.Next != "" {
		fmt.Fprintf(e.Out, "next: --cursor %s\n", list.Next)
	}
	return ExitOK
}
