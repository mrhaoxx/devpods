// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// A signed cursor cannot point past the committed prefix or into another
// account. Once paging archives it is independent of subsequent appends.
type creditPage struct {
	LiveVersion string
	Offset      int
	History     *api.CreditHistoryRef
}

func (s *Mode) handleCreditAudit(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	user := r.PathValue("name")
	if len(validation.IsDNS1123Subdomain(user)) != 0 {
		s.writeServerErr(w, badRequest("用户名无效"))
		return
	}
	s.creditHistoryPage(w, r, sess, user, nil)
}

// nil modes is the admin audit view, including inactive and removed
// clusters. Personal history adds just that node's ledger to the reservation.
func (s *Mode) creditHistoryPage(w http.ResponseWriter, r *http.Request, sess Session, user string, modes map[string]bool) {
	q := r.URL.Query()
	projection := ""
	limit, maxLimit := 10, 10
	if modes == nil {
		limit, maxLimit = 50, 200 // Admin audit exports.
		projection = q.Get("view")
		if projection != "" && projection != "bookings" && projection != "entries" {
			s.writeServerErr(w, badRequest("invalid credit history view"))
			return
		}
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			s.writeServerErr(w, badRequest("invalid limit"))
			return
		}
		limit = min(n, maxLimit)
	}
	var from, to time.Time
	for name, dst := range map[string]*time.Time{"from": &from, "to": &to} {
		if v := q.Get(name); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				s.writeServerErr(w, badRequest("invalid %s", name))
				return
			}
			*dst = t
		}
	}
	if !to.IsZero() && !from.Before(to) {
		s.writeServerErr(w, badRequest("invalid credit history time range"))
		return
	}
	ctx := r.Context()
	var a api.UserCredit
	if err := s.h.Reader().Get(ctx, types.NamespacedName{Name: user}, &a); err != nil {
		if apierrors.IsNotFound(err) {
			s.writeJSON(w, 200, map[string]any{"items": []any{}})
			return
		}
		s.writeServerErr(w, creditUnavailable(err))
		return
	}
	page := creditPage{LiveVersion: a.ResourceVersion, History: a.Spec.History}
	sign := func(payload string) string { return s.h.Sign("credit-page:" + string(a.UID) + ":" + payload) }
	if v := q.Get("cursor"); v != "" {
		data, mac, ok := strings.Cut(v, ".")
		raw, err := base64.RawURLEncoding.DecodeString(data)
		if !ok || err != nil || !hmac.Equal([]byte(mac), []byte(sign(data))) || json.Unmarshal(raw, &page) != nil {
			s.writeServerErr(w, badRequest("invalid credit history cursor"))
			return
		}
		if page.LiveVersion != "" && page.LiveVersion != a.ResourceVersion {
			s.writeServerErr(w, bookingConflict("预约已更新，请刷新后重试"))
			return
		}
	}
	now := s.now()
	var uid string
	if modes != nil {
		holder, err := s.creditIdentity(ctx, user)
		if err != nil {
			s.writeServerErr(w, creditUnavailable(err))
			return
		}
		uid = string(holder.UID)
	}
	items := []any{}
	activeOnly := modes != nil && q.Get("active") == "1"
	if activeOnly {
		page.History = nil
	}
	only := q.Get("cluster")
	if scoped := s.h.Clusters(ctx, sess); len(scoped) == 1 && scoped[0] != "" {
		only = scoped[0] // a request of one cluster (/api/clusters/{c}/…)
	}

	accept := func(cluster, node string) bool {
		return s.h.Reaches(ctx, sess, cluster) && (modes == nil || modes[cluster]) && (q.Get("node") == "" || q.Get("node") == node) && (only == "" || only == cluster)
	}
	view := func(row api.CreditHistoryRecord) any {
		b := row.Booking
		// The ledger is filtered by transaction date, even for orders
		// scheduled outside the range. Keep each node's entries together.
		if b == nil || projection == "entries" {
			if modes != nil || projection == "bookings" {
				return nil
			}
			filtered := api.CreditHistoryRecord{}
			for _, e := range row.Entries {
				if accept(e.Cluster, e.Node) && !e.At.Time.Before(from) && (to.IsZero() || e.At.Time.Before(to)) {
					filtered.Entries = append(filtered.Entries, e)
				}
			}
			if len(filtered.Entries) > 0 {
				return filtered
			}
			return nil
		}
		if b.Reservation.User != user || !accept(b.Reservation.Cluster, b.Reservation.Node) {
			return nil
		}
		nr := creditReservation(b)
		v := s.view(r.Context(), &nr, Session{User: user})
		start, end := nr.Spec.Start.Time.UTC(), overAt(&nr).UTC()
		if projection == "bookings" {
			// A cancellation can precede the scheduled start. The admin
			// view displays and filters by the reserved period in that case.
			end = b.Reservation.End.Time.UTC()
			v["end"], v["mine"], v["canManage"] = end, false, false
		}
		if !from.Before(end) || !to.IsZero() && !start.Before(to) {
			return nil
		}
		if modes == nil && projection == "" {
			return row
		}
		if (modes != nil && b.UserUID != "" && b.UserUID != uid) || (activeOnly && (b.Status.Ended || !now.Before(overAt(&nr)))) {
			return nil
		}
		if modes != nil {
			entries := []api.CreditEntry{}
			for _, e := range row.Entries {
				if entryKey(e) == bookingKey(b) {
					entries = append(entries, e)
				}
			}
			v["entries"] = entries
		}
		v["cluster"] = b.Reservation.Cluster
		delete(v, "displayName")
		if b.DisplayName != "" {
			v["displayName"] = b.DisplayName
		}
		return v
	}
	if page.LiveVersion != "" {
		live := make([]api.CreditHistoryRecord, 0, len(a.Spec.Bookings))
		for i := range a.Spec.Bookings {
			b := &a.Spec.Bookings[i]
			live = append(live, api.CreditHistoryRecord{Booking: b})
		}
		sort.SliceStable(live, func(i, j int) bool {
			x, y := live[i].Booking, live[j].Booking
			return x.Reservation.Start.After(y.Reservation.Start.Time)
		})
		if projection != "bookings" {
			byKey := entriesByBooking(&a)
			for i := range live {
				live[i].Entries = byKey[bookingKey(live[i].Booking)]
			}
		}
		if modes == nil && projection != "bookings" {
			if entries := orphanEntries(&a); len(entries) > 0 {
				live = append(live, api.CreditHistoryRecord{Entries: entries})
			}
		}
		for page.Offset < len(live) {
			if v := view(live[page.Offset]); v != nil {
				if len(items) == limit {
					break
				}
				items = append(items, v)
			}
			page.Offset++
		}
		if page.Offset >= len(live) {
			page.LiveVersion = ""
			page.Offset = 0
		}
	}
	// Bound work even if a filter excludes an entire shard.
	for reads := 0; reads < 4 && page.History != nil && len(items) < limit; reads++ {
		h, err := s.historyShard(ctx, &a, *page.History)
		if err != nil {
			s.writeServerErr(w, creditUnavailable(err))
			return
		}
		for page.History.Count > 0 {
			if v := view(h.Spec.Records[page.History.Count-1]); v != nil {
				if len(items) == limit {
					break
				}
				items = append(items, v)
			}
			page.History.Count--
		}
		if page.History.Count == 0 {
			page.History = h.Spec.Previous
		}
	}
	out := map[string]any{"items": items}
	if page.LiveVersion != "" || page.History != nil {
		raw, _ := json.Marshal(page)
		data := base64.RawURLEncoding.EncodeToString(raw)
		out["next"] = data + "." + sign(data)
	}
	s.writeJSON(w, 200, out)
}
