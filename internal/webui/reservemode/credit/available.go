// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"net/http"
	"slices"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
)

type partialMatch struct {
	Cluster string    `json:"cluster"`
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	Channel string    `json:"channel"`
	Cost    int64     `json:"costUnits"`
	Charge  int64     `json:"chargeUnits"`
}

// Search the same read snapshot as a quote. No node is assigned or held.
func (s *Mode) handleAvailable(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.session(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	start, startErr := time.Parse(time.RFC3339, q.Get("start"))
	end, endErr := time.Parse(time.RFC3339, q.Get("end"))
	hours, hoursErr := strconv.Atoi(q.Get("hours"))
	if startErr != nil || endErr != nil || !start.Equal(start.Truncate(time.Hour)) || !end.Equal(end.Truncate(time.Hour)) ||
		hoursErr != nil || hours < 1 || hours > int(end.Sub(start)/time.Hour) {
		s.writeServerErr(w, badRequest("请指定整点起止时间和范围内的正整数小时数"))
		return
	}
	n, err := strconv.ParseInt(q.Get("quantity"), 10, 64)
	req := creditOrder{User: sess.User, ResourceType: q.Get("resourceType"), Quantity: &n, Start: start, End: end}
	if err != nil || !partial(req.ResourceType) {
		s.writeServerErr(w, badRequest("请指定部分预约类型及数量"))
		return
	}
	if e := validatePartialQuantity(req); e != nil {
		s.writeServerErr(w, e)
		return
	}
	ctx, now := r.Context(), s.now()
	idx, err := s.bookingIndexForRead(ctx)
	if err != nil {
		s.writeServerErr(w, creditUnavailable(err))
		return
	}
	a, err := s.creditAccount(ctx, sess.User, now)
	if err != nil {
		s.writeServerErr(w, creditUnavailable(err))
		return
	}
	available := balance(&a.Spec)
	priced := s.rules.partialWindows(req, hours, now, available)
	matches := []partialMatch{}
	clusters := s.h.Clusters(ctx, sess)
	slices.Sort(clusters)
	for _, cluster := range clusters {
		if len(priced) == 0 || !s.h.Shown(ctx, sess, cluster) {
			continue
		}
		nodes, e := s.partialNodes(ctx, cluster)
		if e != nil {
			s.writeServerErr(w, e)
			return
		}
		if len(nodes) == 0 {
			continue
		}
		req.Targets = []creditTarget{{Cluster: cluster}}
		byNode, mine := partialConflicts(req, idx.conflicts(req, a), now)
		windows := priced
		if len(mine) > 0 {
			windows = slices.DeleteFunc(slices.Clone(priced), func(m partialMatch) bool {
				for i := range mine {
					if overlaps(&mine[i], later(m.Start, now), m.End) {
						return true
					}
				}
				return false
			})
		}
		found := make([]bool, len(windows))
		remaining := len(windows)
		for i := range nodes {
			if remaining == 0 {
				break
			}
			node := &nodes[i]
			allowed, e := s.mayBookPartial(ctx, sess, sess.User, cluster, node)
			if e != nil {
				s.writeServerErr(w, e)
				return
			}
			if allowed {
				remaining -= s.rules.markAvailable(found, windows, node, req, byNode[node.Name], now)
			}
		}
		for i, m := range windows {
			if found[i] {
				m.Cluster = cluster
				matches = append(matches, m)
			}
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"asOf": now.UTC(), "timezone": reservationTZ.String(), "balanceUnits": available,
		"resourceType": req.ResourceType, "quantity": n, "matches": matches,
	})
}

// Consecutive hours open on each channel, priced once for all clusters.
// The server's calendar bounds the work even for a much larger query.
func (c CreditRules) partialWindows(req creditOrder, hours int, now time.Time, available int64) []partialMatch {
	rate := partialPrice(req.ResourceType, *req.Quantity)
	horizon := now.Add(max(72*time.Hour, c.PriorityAdvance+time.Hour))
	var matches []partialMatch
	priority, open := 0, 0
	for _, hour := range c.hours(now) {
		if hour.Start.Before(req.Start) || hour.Start.Before(now.Truncate(time.Hour)) {
			continue
		}
		end := hour.Start.Add(time.Hour)
		if end.After(req.End) || end.After(horizon) {
			break
		}
		priority++
		open++
		if hour.PriorityAt.After(now) {
			priority = 0
		}
		if hour.OpenAt.After(now) {
			open = 0
		}
		if max(priority, open) < hours {
			continue
		}
		start := end.Add(-time.Duration(hours) * time.Hour)
		q := creditQuote{CostUnits: int64(hours-1)*rate + remainingPrice(rate, start, now)}
		q.selectChannel(available)
		if q.Channel == "priority" && priority >= hours || q.Channel == "open" && open >= hours {
			matches = append(matches, partialMatch{Start: start.UTC(), End: end.UTC(), Channel: q.Channel, Cost: q.CostUnits, Charge: q.ChargeUnits})
		}
	}
	return matches
}

// Each node has its own run of free hours. A window cannot span two nodes.
func (c CreditRules) markAvailable(found []bool, windows []partialMatch, node *corev1.Node, req creditOrder, rows []api.NodeReservation, now time.Time) int {
	added := 0
	var freeFrom time.Time
	for i, m := range windows {
		if found[i] {
			continue
		}
		req.Start = later(req.Start, m.Start)
		for req.Start.Before(m.End) {
			req.End = req.Start.Add(time.Hour)
			if _, fits := c.fitsPartial(node, req, rows, now); !fits {
				freeFrom = req.End
			}
			req.Start = req.End
		}
		if !m.Start.Before(freeFrom) {
			found[i] = true
			added++
		}
	}
	return added
}
