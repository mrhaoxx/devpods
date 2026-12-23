// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
)

type adminCredit struct {
	User           string            `json:"user"`
	DisplayName    string            `json:"displayName,omitempty"`
	BalanceUnits   int64             `json:"balanceUnits"`
	TotalUsedUnits int64             `json:"totalUsedUnits"`
	Grants         []api.CreditGrant `json:"grants"`
}

// Page the user directory first, including people who have never booked.
// Read only that page's accounts from the controller cache. Grant accrual
// runs on private copies, without persisting grants or loading history.
func (s *Mode) handleAdminCredits(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	ru, ok := s.reservationRules(w)
	if !ok {
		return
	}
	q := r.URL.Query()
	page := 1
	if v := q.Get("page"); v != "" {
		n, err := strconv.ParseInt(v, 10, 32)
		if err != nil || n < 1 {
			s.writeServerErr(w, badRequest("invalid page"))
			return
		}
		page = int(n)
	}
	ctx := r.Context()
	var users api.UserList
	if err := s.h.Client().List(ctx, &users); err != nil {
		s.writeServerErr(w, creditUnavailable(err))
		return
	}
	search := strings.ToLower(strings.TrimSpace(q.Get("q")))
	users.Items = slices.DeleteFunc(users.Items, func(u api.User) bool {
		return !strings.Contains(u.Name, search) && !strings.Contains(strings.ToLower(u.Spec.DisplayName), search)
	})
	slices.SortFunc(users.Items, func(a, b api.User) int { return strings.Compare(a.Name, b.Name) })
	const size = 10
	total := len(users.Items)
	page = min(page, max(1, (total+size-1)/size))
	start := (page - 1) * size
	now := ru.now()
	epoch, err := s.creditEpoch(ctx, now)
	if err != nil {
		s.writeServerErr(w, creditUnavailable(err))
		return
	}
	rules := ru.creditRules()
	items := make([]adminCredit, 0, size)
	for _, u := range users.Items[start:min(start+size, total)] {
		var a api.UserCredit
		if err := s.h.Client().Get(ctx, types.NamespacedName{Name: u.Name}, &a); err != nil && !apierrors.IsNotFound(err) {
			s.writeServerErr(w, creditUnavailable(err))
			return
		}
		since := epoch
		if u.CreationTimestamp.Time.Before(now) {
			since = later(since, u.CreationTimestamp.Time)
		}
		rules.accrue(&a.Spec, since, now)
		items = append(items, adminCredit{User: u.Name, DisplayName: u.Spec.DisplayName, BalanceUnits: balance(&a.Spec), TotalUsedUnits: a.Spec.TotalUsedUnits, Grants: a.Spec.Grants})
	}
	s.writeJSON(w, 200, map[string]any{"items": items, "total": total, "page": page, "pageSize": size, "weeklyUnits": rules.WeeklyGrant * creditScale})
}
