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

// Credit reservations (the console's reservation mode "credit"): whole
// hours of a machine's cards, cores or all of it, paid from weekly credits
// that every credit cluster shares. Its own commands, beside reserve.

const creditLong = `credit [account]           your credit balance and when each grant expires
credit list [--days N]     credit bookings from now on (default 14 days ahead)
credit add <node> --start T (--end T | --for D) --resource gpu|cpu|whole --purpose P [--request-id ID]
                           book a node of a credit cluster: all its GPUs, all
                           its CPUs, or the whole machine (GPU and CPU
                           bookings of a node may be of different users)
credit change <id> [--start T] [--end T] [--resource gpu|cpu|whole] [--purpose P]
credit cancel <id>…        cancel one not begun, release one under way
                           (what the rules refund goes back to your grants)

Times are whole hours in the console's time zone: 2026-11-14T09:00 or
09:00 (today), an RFC 3339 time, now, or +2h from now; --for 4h instead of
--end. --purpose (one line, at most 200 characters) is required on add.
--request-id makes a retried add the same booking (default: a new one).
A node in another cluster: <cluster>/<node>, or --cluster C.`

const creditCredit = 512 // units in a credit

func creditCommands() []*command {
	return []*command{
		{name: "credit", aliases: []string{"credits"}, origin: true,
			args:  "[account | list [--days N] | add <node> --start T (--end T | --for D) --resource gpu|cpu|whole --purpose P [--request-id ID] | change <id> [--start T] [--end T] [--resource gpu|cpu|whole] [--purpose P] | cancel <id>…] [--cluster C]",
			brief: "[account|list|add|change|cancel …]",
			short: "credit reservations: your balance, list, book a node, change or cancel a booking",
			long:  creditLong,
			vals:  []string{"start", "end", "for", "days", "purpose", "resource", "request-id"}, run: runCredit},
	}
}

// creditBooking: a credit booking as the console shows it.
type creditBooking struct {
	reservation
	ResourceType string `json:"resourceType"`
	PaidUnits    *int64 `json:"paidUnits"`
}

func creditRules(e *Env, cluster string) (*reserveRules, error) {
	var r reserveRules
	_, err := call(e, "GET", scoped(e, cluster, "/api/reservations/credit/rules"), nil, &r)
	return &r, err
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
	if kind != "gpu" && kind != "cpu" && kind != "whole" {
		return errors.New("--resource takes gpu, cpu or whole")
	}
	body["resourceType"] = kind
	return nil
}

func runCredit(e *Env, a *parsed) int {
	c := find("credit")
	verb, rest := "account", a.pos
	if len(a.pos) > 0 {
		verb, rest = a.pos[0], a.pos[1:]
	}
	if _, ok := a.val["request-id"]; ok && verb != "add" {
		return usage(e, c, "--request-id applies to credit add")
	}
	switch verb {
	case "account", "balance":
		var account struct {
			BalanceUnits int64 `json:"balanceUnits"`
			WeeklyUnits  int64 `json:"weeklyUnits"`
			Grants       []struct {
				RemainingUnits int64     `json:"remainingUnits"`
				ExpiresAt      time.Time `json:"expiresAt"`
			} `json:"grants"`
		}
		raw, err := call(e, "GET", "/api/reservations/credit/account", nil, &account)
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
	case "list", "ls":
		return creditList(e, a)
	case "add":
		if len(rest) != 1 {
			return usage(e, c, "credit add takes one node")
		}
		body := map[string]any{}
		if err := creditResource(a, body); err != nil {
			return usage(e, c, err.Error())
		}
		if body["resourceType"] == nil {
			return usage(e, c, "give --resource gpu, cpu or whole")
		}
		if strings.TrimSpace(a.val["purpose"]) == "" {
			return usage(e, c, "--purpose is required for credit reservations")
		}
		cluster, node := splitRef(rest[0])
		if cluster == "" {
			cluster = e.Cluster
		}
		r, err := creditRules(e, cluster)
		if err != nil {
			return fail(e, err)
		}
		start, end, err := period(e, r, a, true)
		if err != nil {
			return usage(e, c, err.Error())
		}
		id := a.val["request-id"]
		if id == "" {
			id = rand.Text()
		}
		target := map[string]string{"node": node}
		if cluster != "" {
			target["cluster"] = cluster
		}
		body["targets"] = []map[string]string{target}
		body["start"], body["end"] = start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339)
		body["purpose"], body["requestId"] = a.val["purpose"], id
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
			fmt.Fprintf(e.Out, "reserved %s (%s) %s – %s (id %s)\n", node, v.ResourceType, v.Start.In(r.loc()).Format("2006-01-02 15:04"), v.End.In(r.loc()).Format("15:04 MST"), joinRef(cluster, v.ID))
			if v.PaidUnits != nil {
				fmt.Fprintf(e.Out, "paid: %s credits\n", credits(*v.PaidUnits))
			}
		}
		return ExitOK
	case "change":
		if len(rest) != 1 {
			return usage(e, c, "credit change takes one booking id")
		}
		cluster, id := splitRef(rest[0])
		r, err := creditRules(e, cluster)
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
		if err := creditResource(a, body); err != nil {
			return usage(e, c, err.Error())
		}
		if len(body) == 0 {
			return usage(e, c, "give --start, --end, --resource and/or --purpose")
		}
		var v creditBooking
		raw, err := call(e, "PATCH", scoped(e, cluster, "/api/reservations/credit/bookings/"+url.PathEscape(id)), body, &v)
		if err != nil {
			return fail(e, err)
		}
		if a.json {
			printJSON(e, raw)
			return ExitOK
		}
		fmt.Fprintf(e.Out, "%s: now %s – %s, %s\n", rest[0], v.Start.In(r.loc()).Format("2006-01-02 15:04"), v.End.In(r.loc()).Format("15:04 MST"), v.ResourceType)
		return ExitOK
	case "cancel", "rm":
		if len(rest) == 0 {
			return usage(e, c, "credit cancel takes booking ids")
		}
		a.pos = rest
		return each(e, a, c, "cancelled", func(ref string) (string, error) {
			cluster, id := splitRef(ref)
			_, err := call(e, "DELETE", scoped(e, cluster, "/api/reservations/credit/bookings/"+url.PathEscape(id)), nil, nil)
			return "", err
		})
	}
	return usage(e, c, fmt.Sprintf("unknown credit %q: account, list, add, change or cancel", verb))
}

func creditList(e *Env, a *parsed) int {
	days := 14
	if s, ok := a.val["days"]; ok {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return usage(e, find("credit"), "--days takes a number of days")
		}
		days = n
	}
	now := e.Now().UTC()
	q := url.Values{"mode": {"credit"}, "from": {now.Add(-24 * time.Hour).Format(time.RFC3339)}, "to": {now.Add(time.Duration(days) * 24 * time.Hour).Format(time.RFC3339)}}
	var list struct {
		Items []creditBooking `json:"items"`
	}
	raw, err := call(e, "GET", scoped(e, "", "/api/reservations")+"?"+q.Encode(), nil, &list)
	if err != nil {
		return fail(e, err)
	}
	if a.json {
		printJSON(e, raw)
		return ExitOK
	}
	var items []creditBooking
	for _, r := range list.Items {
		if r.End.After(now) && r.Phase != "Cancelled" {
			items = append(items, r)
		}
	}
	if len(items) == 0 {
		fmt.Fprintln(e.Out, "no credit bookings ahead; book a node with `credit add <node> --start T --for D --resource gpu --purpose P`")
		return ExitOK
	}
	r, _ := creditRules(e, "")
	loc := time.Local
	if r != nil {
		loc = r.loc()
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Start.Before(items[j].Start) })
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
				v.Start.In(loc).Format("01-02 15:04"), v.End.In(loc).Format("01-02 15:04"), v.ResourceType, paid, v.Phase, v.Purpose)
		}
	})
	return ExitOK
}
