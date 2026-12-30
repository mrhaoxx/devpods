// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
)

type creditTarget struct {
	Cluster string `json:"cluster,omitempty"`
	Node    string `json:"node"`
}
type creditOrder struct {
	Targets      []creditTarget `json:"targets"`
	Start        time.Time      `json:"start"`
	End          time.Time      `json:"end"`
	ResourceType string         `json:"resourceType"`
	Quantity     *int64         `json:"quantity,omitempty"`
	limits       share
	Purpose      *string `json:"purpose,omitempty"`
	User         string  `json:"user,omitempty"`
	ID           string  `json:"id,omitempty"`
	RequestID    string  `json:"requestId,omitempty"`
	QuoteID      string  `json:"quoteId,omitempty"`
	Release      bool    `json:"release,omitempty"`
}

func (s *Mode) handleCredits(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.session(w, r)
	if !ok {
		return
	}
	ru, ok := s.reservationRules(w)
	if !ok {
		return
	}
	now := ru.now()
	a, err := s.creditAccount(r.Context(), sess.User, now)
	if err != nil {
		s.writeServerErr(w, creditUnavailable(err))
		return
	}
	entries := []api.CreditEntry{}
	var used int64
	week := monday(now)
	if a.Spec.ArchivedWeek == week.Unix() {
		used = a.Spec.ArchivedUsage
	}
	// Older clients display a combined ledger. The new calendar only
	// needs unarchived entries; historical details come with their page.
	liveOnly := r.URL.Query().Get("entries") == "live"
	if !liveOnly {
		archived, err := s.recentArchived(r.Context(), a, now)
		if err != nil {
			s.writeServerErr(w, creditUnavailable(err))
			return
		}
		for _, e := range archived {
			if s.h.Reaches(r.Context(), sess, e.Cluster) {
				entries = append(entries, e)
			}
		}
	}
	for _, e := range a.Spec.Entries {
		if !e.At.Time.Before(week) {
			used -= e.DeltaUnits
		}
		if s.h.Reaches(r.Context(), sess, e.Cluster) && (liveOnly || now.Sub(e.At.Time) <= keptFor) {
			entries = append(entries, e)
		}
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].At.Time.Before(entries[j].At.Time) })
	slices.Reverse(entries)
	s.writeJSON(w, http.StatusOK, map[string]any{
		"grants":            a.Spec.Grants,
		"balanceUnits":      balance(&a.Spec),
		"weeklyUnits":       ru.creditRules().WeeklyGrant * creditScale,
		"usedThisWeekUnits": max(used, 0),
		"totalUsedUnits":    a.Spec.TotalUsedUnits,
		"entries":           entries,
	})
}

// Reconstruct the old account response from published records only.
// A shard is sealed before its successor is created, so a predecessor
// cannot contain newer transactions than the successor's creation time.
func (s *Mode) recentArchived(ctx context.Context, a *api.UserCredit, now time.Time) ([]api.CreditEntry, error) {
	const limit = 50
	cutoff := now.Add(-keptFor)
	var entries []api.CreditEntry
	seen := make(map[string]bool)
	for ref := a.Spec.History; ref != nil; {
		if seen[ref.Name] {
			return nil, fmt.Errorf("repeated credit history shard %q", ref.Name)
		}
		seen[ref.Name] = true
		h, err := s.historyShard(ctx, a, *ref)
		if err != nil {
			return nil, err
		}
		// Keep the newest appends first on ties, as in the old cache.
		for i := int(ref.Count) - 1; i >= 0; i-- {
			ledger := h.Spec.Records[i].Entries
			for j := len(ledger) - 1; j >= 0; j-- {
				if !ledger[j].At.Time.Before(cutoff) {
					entries = append(entries, ledger[j])
				}
			}
		}
		sort.SliceStable(entries, func(i, j int) bool { return entries[i].At.Time.After(entries[j].At.Time) })
		if len(entries) >= limit {
			entries = entries[:limit]
			cutoff = entries[limit-1].At.Time
		}
		if !h.CreationTimestamp.IsZero() && h.CreationTimestamp.Time.Before(cutoff) {
			break
		}
		ref = h.Spec.Previous
	}
	slices.Reverse(entries)
	return entries, nil
}

func creditUnavailable(err error) *serverErr {
	slog.Warn("reservation ledger", "err", err)
	return &serverErr{http.StatusServiceUnavailable, "CREDIT_UNAVAILABLE", "暂时无法处理预约，请刷新后重试", nil}
}
func bookingConflict(message string) *serverErr {
	return &serverErr{http.StatusConflict, "RESERVATION_CONFLICT", message, nil}
}

func (s *Mode) creditRequest(w http.ResponseWriter, r *http.Request, quote bool) {
	sess, ok := s.session(w, r)
	if !ok {
		return
	}
	if _, ok := s.reservationRules(w); !ok {
		return
	}
	var req creditOrder
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || (req.Release && (!quote || req.ID == "")) || (!quote && (req.ID != "" || req.RequestID == "")) || r.URL.Query().Has("dryRun") {
		s.writeServerErr(w, badRequest("请提供预约节点、时间、资源类型和请求编号"))
		return
	}
	if !quote {
		var done func()
		r, done = s.bookingWrite(w, r)
		if done == nil {
			return
		}
		defer done()
	}
	s.processCredit(w, r, sess, req, quote, false)
}

func (s *Mode) handleQuote(w http.ResponseWriter, r *http.Request) { s.creditRequest(w, r, true) }
func (s *Mode) handleBook(w http.ResponseWriter, r *http.Request)  { s.creditRequest(w, r, false) }

// Only acquire the writer lease after reading the request body. Its
// deadline also bounds the subsequent checks and the Kubernetes write.
func (s *Mode) bookingWrite(w http.ResponseWriter, r *http.Request) (*http.Request, func()) {
	ctx, unlock, err := s.bookingWriter(r.Context())
	if err != nil {
		s.writeServerErr(w, creditUnavailable(err))
		return nil, nil
	}
	return r.WithContext(ctx), unlock
}

// processCredit is called with the writer lease held except for quotes.
func (s *Mode) processCredit(w http.ResponseWriter, r *http.Request, sess Session, req creditOrder, quote, single bool) {
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	if len(req.Targets) == 0 || len(req.RequestID) > 128 || (req.ID != "" && len(req.Targets) != 1) {
		s.writeServerErr(w, badRequest("预约参数有误"))
		return
	}
	now := s.now()
	var old *api.NodeReservation
	var a *api.UserCredit
	var idx *creditIndex
	var e error
	if quote {
		idx, e = s.bookingIndexForRead(ctx)
		if e != nil {
			s.writeServerErr(w, creditUnavailable(e))
			return
		}
	}
	if req.ID != "" {
		// PATCH already resolved the owner under the lease. On a quote
		// the index only locates the account, never the refundable amount.
		if quote {
			req.User = idx.owner(req.ID)
			if req.User == "" {
				req.User = sess.User
			}
		}
		a, e = s.creditAccount(ctx, req.User, now)
		if e != nil {
			s.writeServerErr(w, creditUnavailable(e))
			return
		}
		i := bookingIndex(a, req.ID)
		if i < 0 {
			s.writeErr(w, 404, "NOT_FOUND", "预约不存在", nil)
			return
		}
		row := creditReservation(&a.Spec.Bookings[i])
		old = &row
		if req.Targets[0] != (creditTarget{old.Spec.Cluster, old.Spec.Node}) {
			s.writeErr(w, 404, "NOT_FOUND", "预约不存在", nil)
			return
		}
		if req.Start.IsZero() {
			req.Start = old.Spec.Start.Time
		}
		if req.End.IsZero() {
			req.End = old.Spec.End.Time
		}
		if req.ResourceType == "" {
			req.ResourceType = old.Annotations[creditResourceKey]
		}
		if partial(old.Annotations[creditResourceKey]) && req.Quantity == nil && req.ResourceType == old.Annotations[creditResourceKey] {
			req.Quantity = ptr.To(quantity(req.ResourceType, &old.Spec))
		}
		if req.Purpose == nil {
			req.Purpose = &old.Spec.Purpose
		}
	}
	if req.User == "" {
		req.User = sess.User
	}
	if len(validation.IsDNS1123Subdomain(req.User)) != 0 {
		s.writeServerErr(w, badRequest("用户名无效"))
		return
	}
	if req.Purpose != nil {
		p, err := validPurpose(*req.Purpose)
		if err != nil {
			s.writeServerErr(w, badRequest("用途必须为一行，最多 200 个字符"))
			return
		}
		req.Purpose = &p
	}
	// Quotes (including refund previews) are available while the user
	// fills in the form. Every saved credit booking needs a purpose.
	if !quote && (req.Purpose == nil || *req.Purpose == "") {
		s.writeServerErr(w, badRequest("请填写预约用途"))
		return
	}
	req.Start, req.End = req.Start.UTC(), req.End.UTC()
	if err := validateCreditPeriod(req, old, now); err != nil {
		s.writeServerErr(w, err)
		return
	}
	var nodes []amount
	if !partial(req.ResourceType) || req.Release {
		var err *serverErr
		nodes, err = s.creditNodes(ctx, sess, req, old)
		if err != nil {
			s.writeServerErr(w, err)
			return
		}
	} else if !slices.Contains(s.h.Clusters(ctx, sess), req.Targets[0].Cluster) {
		s.writeServerErr(w, badRequest("集群不可用"))
		return
	}
	if !quote {
		s.ensureCreditEpoch(ctx)
	}
	if a == nil {
		a, e = s.creditAccount(ctx, req.User, now)
		if e != nil {
			s.writeServerErr(w, creditUnavailable(e))
			return
		}
	}
	if req.Release {
		// Use the same live grants and per-hour payments as DELETE. This
		// account is a private read and the preview never saves it.
		i := bookingIndex(a, req.ID)
		if i < 0 || !now.Before(overAt(&api.NodeReservation{Spec: a.Spec.Bookings[i].Reservation})) {
			s.writeServerErr(w, bookingConflict("预约已经结束"))
			return
		}
		if req.User != sess.User && !sess.Admin {
			s.writeJSON(w, http.StatusOK, map[string]any{})
			return
		}
		refund := s.rules.refund(&a.Spec, &a.Spec.Bookings[i], nil, now)
		s.writeJSON(w, http.StatusOK, map[string]any{"refundUnits": refund})
		return
	}
	bookingID := fmt.Sprintf("%x", sha256.Sum256([]byte(sess.User+"\x00"+req.User+"\x00"+req.RequestID)))[:32]
	if req.RequestID == "" {
		bookingID = randSuffix(32)
	}
	normalized := req
	normalized.QuoteID = ""
	raw, _ := json.Marshal(normalized)
	hash := fmt.Sprintf("%x", sha256.Sum256(raw))
	if !quote && old == nil {
		existing, retryErr := s.replayCredit(ctx, a, req, bookingID, hash)
		if retryErr != nil {
			s.writeServerErr(w, retryErr)
			return
		}
		if len(existing) > 0 {
			if partial(req.ResourceType) && req.User != sess.User && !s.h.MayManage(ctx, sess, existing[0].Reservation.Cluster, existing[0].Reservation.Node) {
				s.writeErr(w, 403, "FORBIDDEN", "没有代预约权限", nil)
				return
			}
			s.writeBookings(r.Context(), w, existing, sess, now, single, false)
			return
		}

	}
	// Request keys expire, but archived order IDs must stay unique.
	bookingID += "-" + randSuffix(16)
	var all []api.NodeReservation
	if quote {
		all = idx.conflicts(req, a)
	} else {
		all, e = s.liveCredits(ctx)
		if e != nil {
			s.writeServerErr(w, creditUnavailable(e))
			return
		}
	}
	if partial(req.ResourceType) {
		if req.End.After(now.Add(max(72*time.Hour, s.rules.PriorityAdvance+time.Hour))) {
			s.writeServerErr(w, badRequest("所选时段还未开放"))
			return
		}
		if err := s.assignPartial(ctx, sess, &req, all, now); err != nil {
			s.writeServerErr(w, err)
			return
		}
	}
	if !quote && old == nil && !s.h.RequireReservationOwner(ctx, w, req.User) {
		return
	}
	result, q, err := s.priceBooking(a, req, nodes, all, now, bookingID, hash)
	if err != nil {
		s.writeServerErr(w, err)
		return
	}
	if !quote {
		if err := s.recordCreditChanges(ctx, a, result, sess.User, old != nil, q.RefundUnits, now); err != nil {
			s.writeServerErr(w, creditUnavailable(err))
			return
		}
	}
	if !creditFits(a) {
		s.writeServerErr(w, bookingConflict("当前预约记录过多，请在部分预约结束后重新提交"))
		return
	}
	normalized.RequestID = ""
	// A current-hour quote can get cheaper while the user confirms it.
	// Bind the quoted ceiling and all other state, but debit the live price.
	signQuote := func(preview creditQuote) string {
		signature, _ := json.Marshal([]any{normalized, preview, a.ResourceVersion})
		id := s.h.Sign("booking:" + string(signature))
		if preview.Prorated {
			return strconv.FormatInt(preview.CostUnits, 10) + "." + id
		}
		return id
	}
	if quote {
		q.QuoteID = signQuote(q)
		if req.User != sess.User && !sess.Admin {
			s.writeJSON(w, 200, map[string]any{"quoteId": q.QuoteID, "costUnits": q.CostUnits, "prorated": q.Prorated})
			return
		}
		s.writeJSON(w, 200, q)
		return
	}
	if req.QuoteID != "" {
		preview := q
		if q.Prorated {
			raw, _, _ := strings.Cut(req.QuoteID, ".")
			if ceiling, err := strconv.ParseInt(raw, 10, 64); err == nil && ceiling > q.CostUnits {
				preview.CostUnits = ceiling
				preview.ChargeUnits = min(ceiling, q.BalanceUnits+q.RefundUnits)
			}
		}
		if req.QuoteID != signQuote(preview) {
			s.writeErr(w, 409, "QUOTE_CHANGED", "余额或预约已变化，请重新确认", nil)
			return
		}
	}
	if e := s.saveCredit(ctx, a); e != nil {
		s.writeServerErr(w, creditUnavailable(e))
		return
	}
	for i := range result {
		nr := creditReservation(&result[i])
		event := "created"
		if old != nil {
			event = "changed"
		}
		s.history(ctx, &nr, event)
	}
	s.writeBookings(r.Context(), w, result, sess, now, single, old != nil)
}

func (s *Mode) writeBookings(ctx context.Context, w http.ResponseWriter, rows []api.CreditBooking, sess Session, now time.Time, single, edit bool) {
	items := make([]map[string]any, 0, len(rows))
	for i := range rows {
		nr := creditReservation(&rows[i])
		v := s.view(ctx, &nr, sess)
		v["cluster"] = nr.Spec.Cluster
		v["canManage"] = true
		items = append(items, v)
	}
	switch {
	case edit:
		s.writeJSON(w, http.StatusOK, items[0])
	case single:
		s.writeJSON(w, http.StatusCreated, items[0])
	default:
		s.writeJSON(w, http.StatusCreated, map[string]any{"items": items})
	}
}

func validateCreditPeriod(req creditOrder, old *api.NodeReservation, now time.Time) *serverErr {
	if !req.Start.Equal(req.Start.Truncate(time.Hour)) || !req.End.Equal(req.End.Truncate(time.Hour)) || !req.Start.Before(req.End) || !now.Before(req.End) {
		return badRequest("请按整小时预约，结束时间必须晚于当前时间和开始时间")
	}
	if old != nil && !now.Before(overAt(old)) {
		return bookingConflict("预约已结束")
	}
	if old != nil && !now.Before(old.Spec.Start.Time) {
		if !req.Start.Equal(old.Spec.Start.Time) {
			return badRequest("已经开始的预约不能更改开始时间")
		}
	} else if req.Start.Before(now.Truncate(time.Hour)) {
		return badRequest("预约开始时间已过去")
	}
	if old != nil && partial(old.Annotations[creditResourceKey]) != partial(req.ResourceType) {
		return badRequest("部分预约与全部预约不能互相转换")
	}
	if partial(req.ResourceType) {
		if len(req.Targets) != 1 || (old == nil && req.Targets[0].Node != "") {
			return badRequest("部分预约只能选择一个集群，节点由系统分配")
		}
		if old != nil && !req.Release && !now.Before(old.Spec.Start.Time) {
			return bookingConflict("已开始的部分预约只能提前释放")
		}
		return validatePartialQuantity(req)
	}
	if req.Quantity != nil {
		return badRequest("仅部分预约可指定数量")
	}
	switch req.ResourceType {
	case "whole", "gpu", "cpu":
	default:
		return badRequest("请选择 GPU only、CPU only 或整机")
	}
	return nil
}

// Resolve each target through the caller's allowed cluster set. Check
// ownership grants and the effective user's access on every node.
func (s *Mode) creditNodes(ctx context.Context, sess Session, req creditOrder, old *api.NodeReservation) ([]amount, *serverErr) {
	seen := map[creditTarget]bool{}
	capacities := make([]amount, len(req.Targets))
	clusters := s.h.Clusters(ctx, sess)
	for i, target := range req.Targets {
		if seen[target] || target.Node == "" {
			return nil, badRequest("节点重复或为空")
		}
		seen[target] = true
		if !slices.Contains(clusters, target.Cluster) {
			return nil, noSuchNode(target.Node)
		}
		rd, reachable := s.h.ClusterReader(target.Cluster)
		if !reachable {
			return nil, bookingConflict("目标集群已离线")
		}
		if req.User != sess.User && !s.h.MayManage(ctx, sess, target.Cluster, target.Node) {
			return nil, &serverErr{403, "FORBIDDEN", "没有代预约权限", nil}
		}
		enabled, err := s.inCredit(ctx, target.Cluster)
		if err != nil {
			return nil, creditUnavailable(err)
		}
		if !enabled {
			return nil, bookingConflict("只能在采用配额制的集群中提交配额预约")
		}
		if old != nil && req.ResourceType == old.Annotations[creditResourceKey] && req.Start.Equal(old.Spec.Start.Time) && !req.End.After(old.Spec.End.Time) {
			continue
		}
		if !sess.Admin && !s.h.MayManage(ctx, sess, target.Cluster, target.Node) && s.h.Unseen(ctx, sess, target.Cluster, target.Node) {
			return nil, noSuchNode(target.Node)
		}
		var n corev1.Node
		if err := rd.Get(ctx, types.NamespacedName{Name: target.Node}, &n); err != nil {
			return nil, noSuchNode(target.Node)
		}
		if n.Labels[api.ReservableNodeLabel] != "true" {
			return nil, bookingConflict("该节点已关闭预约")
		}
		d, admin, err := s.h.Decide(ctx, req.User, target.Cluster, &n)
		if err != nil {
			return nil, creditUnavailable(err)
		}
		if !admin && (!d.Allow || d.ReadOnly) {
			return nil, &serverErr{403, "FORBIDDEN", "该用户无权预约所选节点", nil}
		}
		capacities[i] = capacityOf(&n)
		if capacities[i].GPU == 0 && req.ResourceType != "cpu" {
			return nil, badRequest("无 GPU 节点只允许 CPU only")
		}
		if capacities[i].CPU <= 0 && req.ResourceType != "gpu" {
			return nil, badRequest("节点未报告可用 CPU")
		}
	}
	return capacities, nil
}

func (s *Mode) priceBooking(a *api.UserCredit, req creditOrder, caps []amount, all []api.NodeReservation, now time.Time, bookingID, hash string) ([]api.CreditBooking, creditQuote, *serverErr) {
	rules := s.rules
	spec := &a.Spec
	q := creditQuote{BalanceUnits: balance(spec)}
	var slots []creditSlot
	first := len(spec.Bookings)
	var paidBefore int64
	for j, t := range req.Targets {
		var old *api.CreditBooking
		var b *api.CreditBooking
		if req.ID != "" {
			first = bookingIndex(a, req.ID)
			if first < 0 {
				return nil, q, bookingConflict("预约已变化，请刷新")
			}
			b = &spec.Bookings[first]
			snapshotLegacy(b, now)
			snapshot := *b
			old = &snapshot
			q.Channel = b.Channel
		} else {
			spec.Bookings = append(spec.Bookings, api.CreditBooking{ID: fmt.Sprintf("credit-%s-%d", bookingID, j), BookingID: bookingID, RequestHash: hash, RequestUntil: req.End.Unix()})
			b = &spec.Bookings[len(spec.Bookings)-1]
		}
		b.ResourceType = req.ResourceType
		r := &b.Reservation
		r.Start, r.End = metav1.NewTime(req.Start.UTC()), metav1.NewTime(req.End.UTC())
		r.Cluster, r.Node, r.User = t.Cluster, t.Node, req.User
		if req.Purpose != nil {
			r.Purpose = *req.Purpose
		}
		if partial(b.ResourceType) {
			r.GPU = ptr.To(int32(req.limits.gpu))
			r.CPU = resource.NewQuantity(req.limits.cpu, resource.DecimalSI)
			r.MemoryMiB = req.limits.memoryMiB
		} else if old == nil || old.ResourceType != b.ResourceType {
			r.GPU, r.CPU = nil, nil
			switch b.ResourceType {
			case "gpu":
				r.GPU = ptr.To(int32(caps[j].GPU))
				r.CPU = resource.NewQuantity(0, resource.DecimalSI)
			case "cpu":
				r.GPU = ptr.To(int32(0))
				r.CPU = resource.NewMilliQuantity(caps[j].CPU, resource.DecimalSI)
			}
		}
		// Bound work by the configured booking horizon before expanding
		// untrusted dates into hours (weekend extensions are under 72 hours).
		if r.End.Time.After(now.Add(max(72*time.Hour, rules.PriorityAdvance+time.Hour))) {
			return nil, q, badRequest("所选时段还未开放")
		}
		if old != nil {
			q.RefundUnits = rules.refund(spec, old, b, now)
			b.Payments, b.PaidUnits = old.Payments, old.PaidUnits
			if q.RefundUnits > 0 {
				entry(a, b, now, q.RefundUnits, "refund")
			}
			paidBefore = b.PaidUnits
		}
		slots = append(slots, rules.additions(first+j, b, old)...)
	}
	for _, slot := range slots {
		if partial(slot.kind) {
			continue
		}
		b := &spec.Bookings[slot.index]
		r := &b.Reservation
		if slot.hour.Before(now.Truncate(time.Hour)) {
			return nil, q, badRequest("不能修改已结束时段的资源类型")
		}
		for i := range all {
			nr := &all[i]
			if nr.Name == req.ID || nr.Spec.Cluster != r.Cluster || nr.Spec.Node != r.Node || !overlaps(nr, later(now, slot.hour), slot.hour.Add(time.Hour)) {
				continue
			}
			if kind := nr.Annotations[creditResourceKey]; partial(kind) || kind == "whole" || kind == slot.kind {
				return nil, q, bookingConflict(fmt.Sprintf("%s 在 %s 已有 %s 预约", r.Node, slot.hour.In(reservationTZ).Format("01-02 15:04"), strings.ToUpper(slot.kind)))
			}
		}
	}
	if err := rules.charge(spec, slots, now, &q); err != nil {
		return nil, q, &serverErr{409, "WINDOW_CLOSED", err.Error(), nil}
	}
	if len(slots) > 0 {
		for i := first; i < first+len(req.Targets); i++ {
			b := &spec.Bookings[i]
			entry(a, b, now, paidBefore-b.PaidUnits, "book")
		}
	}
	return slices.Clone(spec.Bookings[first : first+len(req.Targets)]), q, nil
}

// replayCredit only consults history for a known retry. A partially released
// multi-node order can have rows in both stores. Preserve the request order.
func (s *Mode) replayCredit(ctx context.Context, a *api.UserCredit, req creditOrder, key, hash string) ([]api.CreditBooking, *serverErr) {
	matches := func(id string) bool { return id == key || strings.HasPrefix(id, key+"-") }
	byTarget := map[creditTarget]api.CreditBooking{}
	add := func(b *api.CreditBooking) *serverErr {
		if b == nil || !matches(b.BookingID) || b.RequestHash != hash {
			return bookingConflict("请求编号已用于其他预约")
		}
		byTarget[creditTarget{b.Reservation.Cluster, b.Reservation.Node}] = *b
		return nil
	}
	for i := range a.Spec.Bookings {
		b := &a.Spec.Bookings[i]
		if matches(b.BookingID) {
			if err := add(b); err != nil {
				return nil, err
			}
		}
	}
	shards := map[string]*api.UserCreditHistory{}
	for _, retry := range a.Spec.Replays {
		if !matches(retry.BookingID) {
			continue
		}
		ref := retry.Location
		h := shards[ref.Name]
		if h == nil {
			var err error
			h, err = s.historyShard(ctx, a, ref)
			if err != nil {
				return nil, creditUnavailable(err)
			}
			shards[ref.Name] = h
		}
		if ref.Count < 1 || int(ref.Count) > len(h.Spec.Records) {
			return nil, creditUnavailable(fmt.Errorf("invalid replay location %s", ref.Name))
		}
		if err := add(h.Spec.Records[ref.Count-1].Booking); err != nil {
			return nil, err
		}
	}
	if len(byTarget) == 0 {
		return nil, nil
	}
	if partial(req.ResourceType) && len(byTarget) == 1 {
		for _, b := range byTarget {
			return []api.CreditBooking{b}, nil
		}
	}
	rows := make([]api.CreditBooking, 0, len(req.Targets))
	for _, target := range req.Targets {
		b, ok := byTarget[target]
		if !ok {
			return nil, bookingConflict("原预约记录不完整，请检查已有订单")
		}
		rows = append(rows, b)
	}
	return rows, nil
}

func validatePartialQuantity(req creditOrder) *serverErr {
	if req.ResourceType == partialCPU && (req.Quantity == nil || *req.Quantity < 4 || *req.Quantity > 32) {
		return badRequest("部分 CPU 预约须为 4–32 核")
	}
	if req.ResourceType == partialGPU && (req.Quantity == nil || *req.Quantity < 1 || *req.Quantity > 4) {
		return badRequest("部分 GPU 预约须为 1–4 张")
	}
	return nil
}
