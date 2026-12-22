// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/access"
)

// Node reservations (access control design §12; shares: design
// 2026-11-26): a reservation is one user's share of one reservable
// machine for a while — some of its cards and cores, or all of it. It is
// leave to use that much, not a promise: a machine's reservations may
// overlap past what it has (reservation_capacity.go). It is also the permit the access rules ask
// of some users on some machines. When one starts, whoever is in its way
// is cleared after a notice; when one ends, its holder's DevPods there
// that only it let run are hibernated (reservation_enforce.go).

// ReservationRules are the rule parameters (spec §3.1); nil on Server
// turns reservations off.
type ReservationRules struct {
	Credit      CreditRules
	Granularity time.Duration // starts and ends align to it
	MaxDuration time.Duration // per reservation; 0 = unlimited
	MaxAdvance  time.Duration // how far ahead a start may be; 0 = unlimited
	ClearNotice time.Duration // how long before its end a holder is warned
	Now         func() time.Time
	// Partial: reservations may be of part of a machine, in a cluster no
	// Cluster object of says (a console's own); a Cluster's
	// PartialReservations says for its own
	Partial bool
}

// reservationTZ is the zone times align to and are shown in (spec §3.1).
var reservationTZ = time.FixedZone("Asia/Shanghai", 8*3600)

func (ru *ReservationRules) now() time.Time {
	if ru.Now != nil {
		return ru.Now()
	}
	return time.Now()
}

// aligned: t falls on a granularity boundary of the local day.
func (ru *ReservationRules) aligned(t time.Time) bool {
	_, off := t.In(reservationTZ).Zone()
	return t.Nanosecond() == 0 && (t.Unix()+int64(off))%int64(ru.Granularity/time.Second) == 0
}

// slotStart is the start of the slot holding t.
func (ru *ReservationRules) slotStart(t time.Time) time.Time {
	_, off := t.In(reservationTZ).Zone()
	g := int64(ru.Granularity / time.Second)
	u := t.Unix() + int64(off)
	return time.Unix(u-u%g-int64(off), 0).UTC()
}

// validate checks a period that has not started against the rules.
func (ru *ReservationRules) validate(start, end time.Time) error {
	now := ru.now()
	switch {
	case !ru.aligned(start) || !ru.aligned(end):
		return fmt.Errorf("start and end must fall on %s boundaries", ru.Granularity)
	case !end.After(start):
		return fmt.Errorf("end must be after start")
	case ru.MaxDuration > 0 && end.Sub(start) > ru.MaxDuration:
		return fmt.Errorf("a reservation lasts at most %s", ru.MaxDuration)
	case start.Before(ru.slotStart(now)):
		return fmt.Errorf("start is in the past (the earliest is the current slot)")
	case ru.MaxAdvance > 0 && start.After(now.Add(ru.MaxAdvance)):
		return fmt.Errorf("a reservation starts at most %s ahead", ru.MaxAdvance)
	}
	return nil
}

// validateEnd checks a new end for a reservation that has started.
func (ru *ReservationRules) validateEnd(start, end time.Time) error {
	switch {
	case !ru.aligned(end):
		return fmt.Errorf("the end must fall on a %s boundary", ru.Granularity)
	case !end.After(ru.now()):
		return fmt.Errorf("the end must be in the future (release it to end it now)")
	case ru.MaxDuration > 0 && end.Sub(start) > ru.MaxDuration:
		return fmt.Errorf("a reservation lasts at most %s", ru.MaxDuration)
	}
	return nil
}

func (s *Server) reservationRules(w http.ResponseWriter) (*ReservationRules, bool) {
	if s.Reservations == nil {
		s.writeErr(w, http.StatusNotFound, "RESERVATIONS_DISABLED", "node reservations are not enabled", nil)
		return nil, false
	}
	return s.Reservations, true
}

// pinnedNode is the node a DevPod is pinned to ("" = scheduler's choice).
func pinnedNode(dp *devpodv1alpha1.DevPod) string {
	if dp.Spec.Pod == nil {
		return ""
	}
	return dp.Spec.Pod.Spec.NodeSelector[hostnameLabel]
}

// overAt: when a reservation stops counting — its end, or its cancel.
func overAt(nr *devpodv1alpha1.NodeReservation) time.Time {
	if c := nr.Spec.Cancelled; c != nil && c.At.Time.Before(nr.Spec.End.Time) {
		return c.At.Time
	}
	return nr.Spec.End.Time
}

/* ---- views ---- */

// reservationView is one reservation as the API shows it.
type reservationView struct {
	ResourceType string `json:"resourceType,omitempty"`
	BookingID    string `json:"bookingId,omitempty"`
	Channel      string `json:"channel,omitempty"`
	PaidUnits    *int64 `json:"paidUnits,omitempty"`
	// Cluster: the cluster it is in, in a console of several.
	Cluster     string    `json:"cluster,omitempty"`
	ID          string    `json:"id"`
	Node        string    `json:"node"`
	User        string    `json:"user"`
	DisplayName string    `json:"displayName,omitempty"`
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
	Phase       string    `json:"phase"` // Upcoming | Active | Ended | Cancelled
	Mine        bool      `json:"mine"`
	CancelledBy string    `json:"cancelledBy,omitempty"`
	Purpose     string    `json:"purpose,omitempty"`
	// CanManage: the caller may change or end it — theirs, an admin, or
	// a 管理预约 grant on its machine
	CanManage bool `json:"canManage"`
	// GPU and CPU: the cards and cores it holds; absent, the whole machine
	GPU *int32   `json:"gpu,omitempty"`
	CPU *float64 `json:"cpu,omitempty"`
	// Overbooked: it does not fit beside the machine's other reservations
	// (made before reservations held shares)
	Overbooked bool `json:"overbooked,omitempty"`
}

// mayManageReservation: the caller may run others' reservations of node
// (ctx's cluster) — an admin, or one granted 管理预约 on it (design
// 2026-11-24). A node that cannot be read is judged by its name.
func (s *Server) mayManageReservation(ctx context.Context, sess Session, node string) bool {
	if sess.Admin {
		return true
	}
	gs, groups, err := s.grantsFor(ctx, sess.User)
	if err != nil {
		return false
	}
	var n corev1.Node
	if err := s.kc(ctx).Client.Get(ctx, types.NamespacedName{Name: node}, &n); err != nil {
		n.Name = node
	}
	return gs.Has(devpodv1alpha1.PermManageReservations, sess.User, groups, s.resCluster(ctx), &access.Node{Name: n.Name, Labels: n.Labels})
}

// validPurpose: a reservation's purpose — trimmed, one line, at most
// 200 characters.
func validPurpose(p string) (string, error) {
	p = strings.TrimSpace(p)
	if utf8.RuneCountInString(p) > 200 {
		return "", fmt.Errorf("the purpose is longer than 200 characters")
	}
	if strings.IndexFunc(p, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("the purpose is one line, without control characters")
	}
	return p, nil
}

// shareOf: the share a request asks of n — gpu cards and cpu cores; both
// absent, the whole machine (nil, nil). Cards alone take their share of
// the cores (whole cores, rounded down); cores alone take no cards.
func shareOf(n *corev1.Node, gpu *int, cpu *float64) (*int32, *resource.Quantity, *serverErr) {
	if gpu == nil && cpu == nil {
		return nil, nil, nil
	}
	bad := func(format string, a ...any) (*int32, *resource.Quantity, *serverErr) {
		return nil, nil, &serverErr{http.StatusBadRequest, "BAD_REQUEST", fmt.Sprintf(format, a...), nil}
	}
	c := capacityOf(n)
	var share amount
	if gpu != nil {
		switch g := int64(*gpu); {
		case g < 0:
			return bad("gpu must be 0 or more")
		case g > 0 && c.GPU == 0:
			return bad("node %s has no GPUs", n.Name)
		case g > c.GPU:
			return bad("node %s has %d GPUs", n.Name, c.GPU)
		}
		share.GPU = int64(*gpu)
	}
	switch {
	case cpu != nil:
		share.CPU = int64(math.Round(*cpu * 1000))
		if share.CPU <= 0 || math.IsNaN(*cpu) {
			return bad("cpu must be more than 0 cores")
		}
		if share.CPU > c.CPU {
			return bad("node %s has %s cores", n.Name, coresOf(c.CPU))
		}
	case share.GPU > 0:
		share.CPU = c.CPU * share.GPU / c.GPU / 1000 * 1000
	}
	if share.CPU <= 0 {
		return bad("say how many cores (cpu): %d GPUs take none of node %s's", share.GPU, n.Name)
	}
	g := int32(share.GPU)
	return &g, resource.NewMilliQuantity(share.CPU, resource.DecimalSI), nil
}

func viewOfReservation(nr *devpodv1alpha1.NodeReservation, me string, now time.Time) reservationView {
	v := reservationView{ID: nr.Name, Node: nr.Spec.Node, User: nr.Spec.User, Start: nr.Spec.Start.Time.UTC(), End: overAt(nr).UTC(), Mine: nr.Spec.User == me, Purpose: nr.Spec.Purpose, CanManage: nr.Spec.User == me}
	v.ResourceType = nr.Annotations[creditResourceKey]
	if v.ResourceType != "" && v.Mine {
		v.BookingID = nr.Annotations[creditIDKey]
		v.Channel = nr.Annotations[creditChannelKey]
		paid, _ := strconv.ParseInt(nr.Annotations[creditPaidKey], 10, 64)
		v.PaidUnits = &paid
	}
	if !isWhole(nr) {
		gpu, cpu := int32(0), 0.0
		if nr.Spec.GPU != nil {
			gpu = *nr.Spec.GPU
		}
		if nr.Spec.CPU != nil {
			cpu = float64(nr.Spec.CPU.MilliValue()) / 1000
		}
		v.GPU, v.CPU = &gpu, &cpu
	}
	switch {
	case nr.Spec.Cancelled != nil:
		v.Phase, v.CancelledBy = "Cancelled", nr.Spec.Cancelled.By
	case now.Before(nr.Spec.Start.Time):
		v.Phase = "Upcoming"
	case now.Before(nr.Spec.End.Time):
		v.Phase = "Active"
	default:
		v.Phase = "Ended"
	}
	return v
}

/* ---- handlers ---- */

// The calendar uses the same opening times and resource prices as the
// booking calculation. Whole-machine bookings pay both resource prices.
type creditHour struct {
	Start      time.Time `json:"start"`
	Working    bool      `json:"working"`
	PriorityAt time.Time `json:"priorityAt"`
	OpenAt     time.Time `json:"openAt"`
	GPUUnits   int64     `json:"gpuUnits"`
	CPUUnits   int64     `json:"cpuUnits"`
	WholeUnits int64     `json:"wholeUnits"`
}

func (c CreditRules) hours(now time.Time) []creditHour {
	y, m, d := now.In(reservationTZ).Date()
	midnight := time.Date(y, m, d, 0, 0, 0, 0, reservationTZ)
	// Always include the weekly extensions and the full last day of
	// any longer rolling priority window configured by the operator.
	days := max(4, 1+int((now.Sub(midnight)+c.PriorityAdvance)/(24*time.Hour)))
	hours := make([]creditHour, days*24)
	for i := range hours {
		h := midnight.Add(time.Duration(i) * time.Hour)
		gpu, cpu := c.price(h, "gpu"), c.price(h, "cpu")
		hours[i] = creditHour{Start: h, Working: c.working(h), PriorityAt: c.opens(h, true), OpenAt: c.opens(h, false),
			GPUUnits: gpu, CPUUnits: cpu, WholeUnits: gpu + cpu}
	}
	return hours
}

// handleReservationRules serves GET /api/reservations/rules.
func (s *Server) handleReservationRules(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.sessionFrom(w, r); !ok {
		return
	}
	ru, ok := s.reservationRules(w)
	if !ok {
		return
	}
	now, credit := ru.now(), ru.creditRules()
	s.writeJSON(w, http.StatusOK, map[string]any{
		"creditPolicy": map[string]any{
			"weeklyUnits":            credit.WeeklyGrant * creditScale,
			"validityDays":           credit.ValidityDays,
			"priorityAdvanceSeconds": int64(credit.PriorityAdvance / time.Second),
			"openAdvanceSeconds":     int64(credit.OpenAdvance / time.Second),
			"workingStart":           credit.WorkingStart,
			"workingEnd":             credit.WorkingEnd,
			"dailyOpen":              credit.DailyOpen,
		},
		"creditHours":              credit.hours(now),
		"creditFullRefundSeconds":  int64(credit.FullRefundAdvance / time.Second),
		"creditPartialRefundRatio": credit.PartialRefundRatio,
		"creditDefault":            ru.Credit.DefaultEnabled,
		"creditGranularitySeconds": 3600,
		"granularitySeconds":       int64(ru.Granularity / time.Second),
		"maxDurationSeconds":       int64(ru.MaxDuration / time.Second),
		"maxAdvanceSeconds":        int64(ru.MaxAdvance / time.Second),
		"clearNoticeSeconds":       int64(ru.ClearNotice / time.Second),
		"timezone":                 reservationTZ.String(),
		"now":                      now.UTC(),
	})
}

func validateReservationMode(mode string) error {
	if mode != "" && mode != "legacy" && mode != "credit" {
		return fmt.Errorf("mode must be legacy or credit")
	}
	return nil
}

// Decide which store supplies each cluster before reading any orders.
func (s *Server) reservationModes(ctx context.Context, mode string) (map[string]bool, error) {
	out := map[string]bool{}
	add := func(cluster string, override *bool) {
		if enabled := s.creditMode(override); mode == "" || enabled == (mode == "credit") {
			out[cluster] = enabled
		}
	}
	if s.Clusters == nil {
		add("", nil)
	} else {
		var clusters devpodv1alpha1.ClusterList
		if err := s.Reader.List(ctx, &clusters); err != nil {
			return nil, err
		}
		for i := range clusters.Items {
			c := &clusters.Items[i]
			add(c.Name, c.Spec.CreditReservations)
		}
	}
	return out, nil
}

func (s *Server) reservationModeFilter(w http.ResponseWriter, r *http.Request) (map[string]bool, bool) {
	mode := r.URL.Query().Get("mode")
	if err := validateReservationMode(mode); err != nil {
		s.writeServerErr(w, badRequest("%s", err))
		return nil, false
	}
	modes, err := s.reservationModes(r.Context(), mode)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return nil, false
	}
	return modes, true
}

// Resolve only visible holders, once per username per response, from the
// hub's User cache. Keep the username usable even if the User is gone.
func (s *Server) reservationNames(ctx context.Context, items []reservationView, holds []jobHoldView) {
	names := make(map[string]string)
	lookup := func(user string) string {
		if name, ok := names[user]; ok {
			return name
		}
		var u devpodv1alpha1.User
		var name string
		if err := s.Client.Get(ctx, types.NamespacedName{Name: user}, &u); err == nil {
			name = strings.TrimSpace(u.Spec.DisplayName)
		}
		names[user] = name
		return name
	}
	for i := range items {
		items[i].DisplayName = lookup(items[i].User)
	}
	for i := range holds {
		holds[i].DisplayName = lookup(holds[i].Owner)
	}
}

// handleListReservations serves GET /api/reservations?from=&to=[&node=]:
// the timeline, visible to everyone (who reserved is public).
func (s *Server) handleListReservations(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	ru, ok := s.reservationRules(w)
	if !ok {
		return
	}
	modes, ok := s.reservationModeFilter(w, r)
	if !ok {
		return
	}
	now := ru.now()
	from, to := now.Add(-24*time.Hour), now.Add(15*24*time.Hour)
	q := r.URL.Query()
	// mine=1: only the caller's, of any time (unless from/to say);
	// limit=N: a page of them, the latest start first, `next` naming the
	// page after (cursor=)
	mine := q.Get("mine") == "1" || q.Get("mine") == "true"
	if mine && q.Get("mode") == "credit" {
		s.creditHistoryPage(w, r, sess.User, modes)
		return
	}
	if mine {
		from, to = time.Time{}, time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	limit := 0
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "limit must be a positive number", nil)
			return
		}
		limit = n
	}
	var after *resCursor
	if v := q.Get("cursor"); v != "" {
		c, err := parseResCursor(v)
		if err != nil {
			s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "cursor is not one this list gave", nil)
			return
		}
		after = &c
	}
	for name, dst := range map[string]*time.Time{"from": &from, "to": &to} {
		if v := q.Get(name); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", name+" must be RFC 3339", nil)
				return
			}
			*dst = t
		}
	}
	all, err := s.displayReservations(r.Context(), modes, sess.User, mine, from, to)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	items := []reservationView{}
	holds := []jobHoldView{} // the timeline's: what running jobs hold
	credit := map[string]bool{}
	partial := map[string]bool{} // by cluster: reservations may be of part of a machine
	shown := s.clusterGate(r.Context(), sess)
	var gs *access.GrantSet
	var groups map[string]bool
	if !sess.Admin {
		var gerr error
		if gs, groups, gerr = s.grantsFor(r.Context(), sess.User); gerr != nil {
			gs = nil // unread: no grant gives anything
		}
	}
	for _, cc := range s.ks(r) {
		ctx := s.in(r.Context(), cc)
		cluster := s.resCluster(ctx)
		enabled, included := modes[cluster]
		if !included {
			continue
		}
		open := shown(cc.Name)
		// the machines whose reservations the caller may run (a grant)
		managed := map[string]bool{}
		manageable := func(node string) bool {
			if sess.Admin {
				return true
			}
			if gs == nil {
				return false
			}
			if ok, seen := managed[node]; seen {
				return ok
			}
			var n corev1.Node
			if err := cc.Client.Get(ctx, types.NamespacedName{Name: node}, &n); err != nil {
				n.Name = node
			}
			managed[node] = gs.Has(devpodv1alpha1.PermManageReservations, sess.User, groups, cluster, &access.Node{Name: n.Name, Labels: n.Labels})
			return managed[node]
		}
		// The node picker also shows machines the caller may manage by
		// grant, even if the cluster is hidden from ordinary use.
		showMode := open
		if !open && gs != nil && gs.PossibleIn(devpodv1alpha1.PermManageReservations, sess.User, groups, cluster) {
			var nodes corev1.NodeList
			if err := cc.Client.List(ctx, &nodes); err == nil {
				for i := range nodes.Items {
					n := &nodes.Items[i]
					if gs.Has(devpodv1alpha1.PermManageReservations, sess.User, groups, cluster, &access.Node{Name: n.Name, Labels: n.Labels}) {
						showMode = true
						break
					}
				}
			}
		}
		if showMode {
			credit[s.clusterLabel(cc)] = enabled
			partial[s.clusterLabel(cc)] = s.partialReservations(ctx, cluster)
		}
		// others' reservations of a machine the rules keep the caller off
		// are not shown to them, as the machine is not
		var j *judge
		if !sess.Admin {
			if j, err = s.policyJudge(ctx, sess.User); err != nil {
				s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
				return
			}
		}
		allowed := map[string]bool{}
		usable := func(node string) bool {
			if j == nil {
				return true
			}
			if ok, seen := allowed[node]; seen {
				return ok
			}
			var n corev1.Node
			if err := cc.Client.Get(ctx, types.NamespacedName{Name: node}, &n); err != nil {
				n.Name = node // gone, or away: judged by its name alone
			}
			allowed[node] = j.on(&n).Allow
			return allowed[node]
		}
		// a machine's reservations that do not fit beside each other (made
		// before shares), worked out once per machine shown
		onNode := map[string][]*devpodv1alpha1.NodeReservation{}
		for i := range all {
			if all[i].Spec.Cluster == cluster {
				// A holder may lose access to a cluster but must still be
				// able to find and release their own bookings on the right
				// page, even for an order outside this timeline window.
				if !showMode && all[i].Spec.User == sess.User {
					credit[s.clusterLabel(cc)] = enabled
				}
				onNode[all[i].Spec.Node] = append(onNode[all[i].Spec.Node], &all[i])
			}
		}
		overOn := map[string]map[string]bool{}
		overbookedOn := func(node string) map[string]bool {
			if o, seen := overOn[node]; seen {
				return o
			}
			var n corev1.Node
			if err := cc.Client.Get(ctx, types.NamespacedName{Name: node}, &n); err != nil {
				overOn[node] = nil // unknown capacity: not said
				return nil
			}
			overOn[node] = overbooked(onNode[node], capacityOf(&n), now)
			return overOn[node]
		}
		for i := range all {
			nr := &all[i]
			if nr.Spec.Cluster != cluster || (q.Get("node") != "" && q.Get("node") != nr.Spec.Node) {
				continue
			}
			v := viewOfReservation(nr, sess.User, now)
			if mine && !v.Mine {
				continue
			}
			v.CanManage = v.Mine || manageable(nr.Spec.Node)
			if !v.CanManage && (!open || !usable(nr.Spec.Node)) {
				continue // others' reservations in a cluster, or of a machine, not shown to them
			}
			if v.Start.Before(to) && from.Before(v.End) {
				v.Cluster = s.clusterLabel(cc)
				// The calendar shows the booking channel alongside the purpose.
				// The booking ID and amount paid remain private to the holder.
				if enabled && !v.Mine && sess.Via == "" {
					v.Channel = nr.Annotations[creditChannelKey]
				}
				if !enabled && now.Before(overAt(nr)) {
					v.Overbooked = overbookedOn(nr.Spec.Node)[nr.Name]
				}
				items = append(items, v)
			}
		}
		if !mine && limit == 0 && after == nil && s.Queue != nil {
			for _, h := range s.jobHoldViews(ctx, cluster, s.clusterLabel(cc), sess.User, func(node string) bool { return open && usable(node) }, now) {
				if (q.Get("node") == "" || q.Get("node") == h.Node) && h.Start.Before(to) && from.Before(h.End) {
					holds = append(holds, h)
				}
			}
		}
	}
	if limit == 0 && after == nil {
		sort.SliceStable(items, func(i, j int) bool { return items[i].Start.Before(items[j].Start) })
		if sess.Via == "" {
			s.reservationNames(r.Context(), items, holds)
		}
		out := map[string]any{"items": items, "partial": partial, "credit": credit}
		if !mine && s.Queue != nil {
			out["jobs"] = holds
		}
		s.writeJSON(w, http.StatusOK, out)
		return
	}
	// a page: the latest start first; those starting together in a fixed
	// order, so a page's edge between them loses or repeats none
	sort.Slice(items, func(i, j int) bool { return cursorOf(items[i]).before(cursorOf(items[j])) })
	if after != nil {
		i := sort.Search(len(items), func(i int) bool { return after.before(cursorOf(items[i])) })
		items = items[i:]
	}
	out := map[string]any{"items": items}
	if limit > 0 && len(items) > limit {
		items = items[:limit]
		out["items"] = items
		out["next"] = cursorOf(items[limit-1]).String()
	}
	if sess.Via == "" {
		s.reservationNames(r.Context(), items, nil)
	}
	s.writeJSON(w, http.StatusOK, out)
}

// resCursor: a place in a paged list of reservations — the latest start
// first, then by cluster and name.
type resCursor struct {
	start int64 // UnixNano
	key   string
}

func cursorOf(v reservationView) resCursor {
	return resCursor{start: v.Start.UnixNano(), key: v.Cluster + "/" + v.ID}
}

// before: c comes before d in the list.
func (c resCursor) before(d resCursor) bool {
	if c.start != d.start {
		return c.start > d.start
	}
	return c.key < d.key
}

func (c resCursor) String() string { return strconv.FormatInt(c.start, 10) + "~" + c.key }

func parseResCursor(s string) (resCursor, error) {
	at, key, ok := strings.Cut(s, "~")
	n, err := strconv.ParseInt(at, 10, 64)
	if !ok || err != nil || !strings.Contains(key, "/") {
		return resCursor{}, fmt.Errorf("bad cursor %q", s)
	}
	return resCursor{start: n, key: key}, nil
}

// reservableNode: the node, which must exist and be marked reservable.
func (s *Server) reservableNode(ctx context.Context, name string) (*corev1.Node, *serverErr) {
	var n corev1.Node
	if err := s.kc(ctx).Reader.Get(ctx, types.NamespacedName{Name: name}, &n); err != nil {
		return nil, &serverErr{http.StatusBadRequest, "BAD_REQUEST", fmt.Sprintf("node %q not found", name), nil}
	}
	if n.Labels[devpodv1alpha1.ReservableNodeLabel] != "true" {
		return nil, &serverErr{http.StatusBadRequest, "NOT_RESERVABLE", fmt.Sprintf("node %s is not open for reservation", name), nil}
	}
	return &n, nil
}

func randSuffix(n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

// handleCreateReservation serves POST /api/reservations {node, start, end,
// user?} (user: an admin reserving for someone). Only where the rules ask
// that user for a reservation.
func (s *Server) handleCreateReservation(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	ru, ok := s.reservationRules(w)
	if !ok {
		return
	}
	// gateways before reservations became permits offer "--dry-run": a
	// preview of DevPods to clear, which no longer exists. Refused, so
	// that the ask does not reserve for real.
	if r.URL.Query().Has("dryRun") {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "there is no dry run: a reservation no longer hibernates anyone when it starts; leave out --dry-run", nil)
		return
	}
	var req struct {
		ResourceType string    `json:"resourceType"`
		RequestID    string    `json:"requestId"`
		QuoteID      string    `json:"quoteId"`
		Node         string    `json:"node"`
		Start        time.Time `json:"start"`
		End          time.Time `json:"end"`
		User         string    `json:"user"`
		Purpose      string    `json:"purpose"`
		GPU          *int      `json:"gpu"`
		CPU          *float64  `json:"cpu"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "malformed request body: "+err.Error(), nil)
		return
	}
	r, done := s.bookingWrite(w, r)
	if done == nil {
		return
	}
	defer done()
	if req.ResourceType != "" {
		if req.GPU != nil || req.CPU != nil {
			s.writeServerErr(w, badRequest("请仅选择资源类型"))
			return
		}
		s.processCredit(w, r, sess, creditOrder{Targets: []creditTarget{{s.resCluster(r.Context()), req.Node}}, Start: req.Start, End: req.End, ResourceType: req.ResourceType, User: req.User, Purpose: &req.Purpose, RequestID: req.RequestID, QuoteID: req.QuoteID}, false, true)
		return
	}
	purpose, err := validPurpose(req.Purpose)
	if err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", err.Error(), nil)
		return
	}
	user := sess.User
	if req.User != "" && req.User != sess.User {
		if !s.mayManageReservation(r.Context(), sess, req.Node) {
			s.writeErr(w, http.StatusForbidden, "FORBIDDEN", "only an admin, or one granted 管理预约 on this machine, reserves for someone else", nil)
			return
		}
		user = req.User
	}
	// a machine the caller may not know of is not there — before it is said
	// to be reservable or not, or how much it has
	if !sess.Admin && !s.mayManageReservation(r.Context(), sess, req.Node) && s.unseenNode(r.Context(), sess, req.Node) {
		s.writeServerErr(w, noSuchNode(req.Node))
		return
	}
	n, apiErr := s.reservableNode(r.Context(), req.Node)
	if apiErr != nil {
		s.writeServerErr(w, apiErr)
		return
	}
	if enabled, err := s.creditReservationsChecked(r.Context(), s.resCluster(r.Context())); err != nil {
		s.writeServerErr(w, creditUnavailable(err))
		return
	} else if enabled {
		s.writeServerErr(w, badRequest("配额制集群请使用 resourceType 选择资源类型"))
		return
	}
	if err := ru.validate(req.Start, req.End); err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", err.Error(), nil)
		return
	}
	cluster := s.resCluster(r.Context())
	if (req.GPU != nil || req.CPU != nil) && !s.partialReservations(r.Context(), cluster) {
		s.writeServerErr(w, wholeOnly())
		return
	}
	gpu, cpu, apiErr := shareOf(n, req.GPU, req.CPU)
	if apiErr != nil {
		s.writeServerErr(w, apiErr)
		return
	}
	d, userAdmin, err := s.decide(r.Context(), user, cluster, access.Node{Name: n.Name, Labels: n.Labels})
	switch {
	case err != nil:
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	case !d.Allow && user == sess.User && !sess.Admin && !s.mayManageReservation(r.Context(), sess, n.Name):
		// one's own, on a machine one may not use: not there (the rules may have changed since the check above)
		s.writeServerErr(w, noSuchNode(n.Name))
		return
	case !d.Allow:
		s.writeErr(w, http.StatusForbidden, "ACL_DENIED", fmt.Sprintf("%s may not use node %s", user, n.Name), nil)
		return
	case d.ReadOnly && !userAdmin:
		// to see, not to use: no reservation of theirs goes there (whoever makes it)
		s.writeErr(w, http.StatusForbidden, "READ_ONLY", fmt.Sprintf("node %s is read-only to %s: they may see it, not reserve it", n.Name, user), nil)
		return
	}
	nr := &devpodv1alpha1.NodeReservation{
		ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("%s-%s-%s", n.Name, user, randSuffix(6)), Annotations: map[string]string{devpodv1alpha1.ClearsAnnotation: "true"}},
		Spec:       devpodv1alpha1.NodeReservationSpec{Cluster: cluster, Node: n.Name, User: user, Start: metav1.NewTime(req.Start.UTC()), End: metav1.NewTime(req.End.UTC()), Purpose: purpose},
	}
	nr.Spec.GPU, nr.Spec.CPU = gpu, cpu
	syncShare(nr)
	// reservations may overlap past what the machine has (the user,
	// 2026-12-01): one is leave to use it up to its share, not a promise
	// of the share — nothing is refused for the room others hold; the list
	// says which are overbooked.

	if err := s.createReservation(r.Context(), nr); err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", rejected("reserve", err), nil)
		return
	}
	s.reservationHistory(r.Context(), nr, "created")
	created := viewOfReservation(nr, sess.User, ru.now())
	created.CanManage = true // made by them: theirs, or one they may run
	s.writeJSON(w, http.StatusCreated, created)
}

// ownReservation loads reservation id of the request's cluster for a change
// by its holder or an admin; not one that is over.
func (s *Server) ownReservation(w http.ResponseWriter, r *http.Request, sess Session, now time.Time) (*devpodv1alpha1.NodeReservation, bool) {
	var nr devpodv1alpha1.NodeReservation
	credit, err := s.creditReservationsChecked(r.Context(), s.resCluster(r.Context()))
	if err != nil {
		s.writeServerErr(w, creditUnavailable(err))
		return nil, false
	}
	id := r.PathValue("id")
	if credit {
		if !strings.HasPrefix(id, "credit-") {
			s.writeServerErr(w, bookingConflict("该集群已切换到 Credit 预约"))
			return nil, false
		}
		row, lookupErr := s.creditByID(r.Context(), id)
		if lookupErr != nil {
			s.writeServerErr(w, creditUnavailable(lookupErr))
			return nil, false
		}
		if row == nil {
			s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "no such reservation", nil)
			return nil, false
		}
		nr = *row
	} else {
		err = s.Reader.Get(r.Context(), types.NamespacedName{Name: id}, &nr)
		restoreShare(&nr)
	}
	if err != nil || nr.Spec.Cluster != s.resCluster(r.Context()) {
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "no such reservation", nil)
		return nil, false
	}
	if nr.Spec.User != sess.User && !s.mayManageReservation(r.Context(), sess, nr.Spec.Node) {
		s.writeErr(w, http.StatusForbidden, "FORBIDDEN", "this is someone else's reservation", nil)
		return nil, false
	}
	if !now.Before(overAt(&nr)) {
		s.writeErr(w, http.StatusConflict, "RESERVATION_OVER", "this reservation is already over", nil)
		return nil, false
	}
	return &nr, true
}

// handlePatchReservation serves PATCH /api/reservations/{id} {start?,
// end?, purpose?}: one that has started can only have its end moved (and
// its purpose changed).
func (s *Server) handlePatchReservation(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	ru, ok := s.reservationRules(w)
	if !ok {
		return
	}
	var req struct {
		Start        *time.Time `json:"start"`
		End          *time.Time `json:"end"`
		Purpose      *string    `json:"purpose"`
		GPU          *int       `json:"gpu"`
		CPU          *float64   `json:"cpu"`
		Whole        *bool      `json:"whole"`
		ResourceType string     `json:"resourceType"`
		QuoteID      string     `json:"quoteId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || (req.Start == nil && req.End == nil && req.Purpose == nil && req.GPU == nil && req.CPU == nil && req.Whole == nil && req.ResourceType == "") {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "send start, end, purpose and / or the amount (gpu, cpu, or whole)", nil)
		return
	}
	whole := req.Whole != nil && *req.Whole
	if whole && (req.GPU != nil || req.CPU != nil) {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "the whole machine, or gpu and cpu: not both", nil)
		return
	}
	purpose := ""
	if req.Purpose != nil {
		var err error
		if purpose, err = validPurpose(*req.Purpose); err != nil {
			s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", err.Error(), nil)
			return
		}
	}
	r, done := s.bookingWrite(w, r)
	if done == nil {
		return
	}
	defer done()
	now := ru.now()
	nr, ok := s.ownReservation(w, r, sess, now)
	if !ok {
		return
	}
	if nr.Annotations[creditResourceKey] != "" {
		if req.GPU != nil || req.CPU != nil || req.Whole != nil {
			s.writeServerErr(w, badRequest("请仅选择资源类型"))
			return
		}
		order := creditOrder{Targets: []creditTarget{{nr.Spec.Cluster, nr.Spec.Node}}, ID: nr.Name, User: nr.Spec.User, ResourceType: req.ResourceType, Purpose: req.Purpose, QuoteID: req.QuoteID}
		if req.Start != nil {
			order.Start = *req.Start
		}
		if req.End != nil {
			order.End = *req.End
		}
		s.processCredit(w, r, sess, order, false, true)
		return
	}
	if req.ResourceType != "" {
		s.writeServerErr(w, badRequest("旧预约不能转换类型"))
		return
	}
	if (req.GPU != nil || req.CPU != nil) && !s.partialReservations(r.Context(), nr.Spec.Cluster) {
		s.writeServerErr(w, wholeOnly())
		return
	}
	start, end := nr.Spec.Start.Time, nr.Spec.End.Time
	if req.Start != nil {
		start = req.Start.UTC()
	}
	if req.End != nil {
		end = req.End.UTC()
	}
	started := !now.Before(nr.Spec.Start.Time)
	moves := req.Start != nil || req.End != nil // a purpose alone: the times are left as they are
	resizes := whole || req.GPU != nil || req.CPU != nil
	var n corev1.Node
	var gpu *int32
	var cpu *resource.Quantity
	if moves || resizes {
		if err := s.kc(r.Context()).Reader.Get(r.Context(), types.NamespacedName{Name: nr.Spec.Node}, &n); err != nil {
			s.writeErr(w, http.StatusConflict, "NODE_UNAVAILABLE", fmt.Sprintf("node %s cannot be read: %v", nr.Spec.Node, err), nil)
			return
		}
		// a change that takes more of the machine — later, elsewhere in
		// time, another amount — is judged by the rules as a new reservation
		// is: its holder must (still) be one who may use it. Ending it
		// sooner always may.
		if resizes || !start.Equal(nr.Spec.Start.Time) || end.After(nr.Spec.End.Time) {
			d, holderAdmin, err := s.decide(r.Context(), nr.Spec.User, nr.Spec.Cluster, access.Node{Name: n.Name, Labels: n.Labels})
			switch {
			case err != nil:
				s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
				return
			case !holderAdmin && !d.Allow:
				s.writeErr(w, http.StatusForbidden, "ACL_DENIED", fmt.Sprintf("%s may not use node %s any more: the reservation can only be ended sooner", nr.Spec.User, n.Name), nil)
				return
			case !holderAdmin && d.ReadOnly:
				s.writeErr(w, http.StatusForbidden, "READ_ONLY", fmt.Sprintf("node %s is read-only to %s now: the reservation can only be ended sooner", n.Name, nr.Spec.User), nil)
				return
			}
		}
		gpu, cpu = nr.Spec.GPU, nr.Spec.CPU
		if resizes && !whole {
			// cores alone keep the cards it holds (all of them, for a whole one)
			cards := req.GPU
			if cards == nil && req.CPU != nil {
				held := int(reservedOf(nr, capacityOf(&n)).GPU)
				cards = &held
			}
			var apiErr *serverErr
			if gpu, cpu, apiErr = shareOf(&n, cards, req.CPU); apiErr != nil {
				s.writeServerErr(w, apiErr)
				return
			}
		} else if whole {
			gpu, cpu = nil, nil
		}
	}
	var err error
	switch {
	case !moves:
	case started && !start.Equal(nr.Spec.Start.Time):
		err = fmt.Errorf("a reservation that has started can only have its end moved")
	case started:
		err = ru.validateEnd(start, end)
	default:
		err = ru.validate(start, end)
	}
	if err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", err.Error(), nil)
		return
	}
	want := nr.DeepCopy()
	if moves || resizes {
		want.Spec.Start, want.Spec.End = metav1.NewTime(start), metav1.NewTime(end)
		want.Spec.GPU, want.Spec.CPU = gpu, cpu
	}
	if resizes || !start.Equal(nr.Spec.Start.Time) || end.After(nr.Spec.End.Time) {
		if n.Labels[devpodv1alpha1.ReservableNodeLabel] != "true" {
			s.writeServerErr(w, bookingConflict("该节点已关闭预约"))
			return
		}

	}
	changed, err := s.changeReservation(r.Context(), nr.Name, func(spec *devpodv1alpha1.NodeReservationSpec) bool {
		if moves || resizes {
			spec.Start, spec.End, spec.GPU, spec.CPU = want.Spec.Start, want.Spec.End, want.Spec.GPU, want.Spec.CPU
		}
		if req.Purpose != nil {
			spec.Purpose = purpose
		}
		return true
	})
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	out := viewOfReservation(changed, sess.User, now)
	out.CanManage = true // they just changed it
	s.writeJSON(w, http.StatusOK, out)
}

// handleDeleteReservation serves DELETE /api/reservations/{id}: one that
// has not started goes; one that has ends now. Holders and admins.
func (s *Server) handleDeleteReservation(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	ru, ok := s.reservationRules(w)
	if !ok {
		return
	}
	r, done := s.bookingWrite(w, r)
	if done == nil {
		return
	}
	defer done()
	now := ru.now()
	nr, ok := s.ownReservation(w, r, sess, now)
	if !ok {
		return
	}
	// A cancellation dialog can outlive an edit or the start of a
	// reservation. Compare the displayed schedule under the write lock.
	if q := r.URL.Query(); q.Has("expectedPhase") {
		start, startErr := time.Parse(time.RFC3339, q.Get("expectedStart"))
		end, endErr := time.Parse(time.RFC3339, q.Get("expectedEnd"))
		v := viewOfReservation(nr, sess.User, now)
		if startErr != nil || endErr != nil || !v.Start.Equal(start) || !v.End.Equal(end) ||
			v.Phase != q.Get("expectedPhase") || v.ResourceType != q.Get("expectedResourceType") {
			s.writeErr(w, http.StatusConflict, "RESERVATION_CHANGED", "预约时段、资源或状态已变化，请重新确认", nil)
			return
		}
	}
	if err := s.cancelReservationLocked(r.Context(), nr, sess.User, now); err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// cancelReservation: one not begun is deleted; one under way is cancelled
// now (its end is then handled as any end is).
func (s *Server) cancelReservation(ctx context.Context, nr *devpodv1alpha1.NodeReservation, by string, now time.Time) error {
	ctx, unlock, err := s.bookingWriter(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	enabled, err := s.creditReservationsChecked(ctx, nr.Spec.Cluster)
	if err != nil || enabled != (nr.Annotations[creditResourceKey] != "") {
		return err
	}
	if !enabled {
		var latest devpodv1alpha1.NodeReservation
		if err := s.Reader.Get(ctx, types.NamespacedName{Name: nr.Name}, &latest); err != nil {
			return client.IgnoreNotFound(err)
		}
		nr = &latest
	}
	now = s.Reservations.now()
	if !now.Before(overAt(nr)) {
		return nil
	}
	return s.cancelReservationLocked(ctx, nr, by, now)
}

func (s *Server) cancelReservationLocked(ctx context.Context, nr *devpodv1alpha1.NodeReservation, by string, now time.Time) error {
	if nr.Annotations[creditResourceKey] != "" {
		return s.releaseCreditLocked(ctx, nr, by)
	}
	if now.Before(nr.Spec.Start.Time) {
		err := s.deleteReservation(ctx, nr.Name)
		if err == nil {
			s.reservationHistory(ctx, nr, "deleted")
		}
		return err
	}
	_, err := s.changeReservation(ctx, nr.Name, func(spec *devpodv1alpha1.NodeReservationSpec) bool {
		spec.Cancelled = &devpodv1alpha1.ReservationCancel{By: by, At: metav1.NewTime(now.UTC().Truncate(time.Second))}
		return true
	})
	return err
}

// handleSetReservable serves PUT /api/admin/nodes/{name}/reservable
// {reservable}: the node label that opens a node for reservation.
// Turning it off cancels the machine's reservations not over, and the
// next round of the reservations ends what relied on it being reservable
// (sweepClosed): its queue jobs stop, and the DevPods there only by a
// reservation are hibernated. Who turned it off is kept on the Node for
// that round's record.
func (s *Server) handleSetReservable(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	// an admin, or one granted it on this machine (design 2026-11-20 §6.1)
	if !sess.Admin {
		var n corev1.Node
		if err := s.k(r).Client.Get(r.Context(), types.NamespacedName{Name: r.PathValue("name")}, &n); err != nil {
			if apierrors.IsNotFound(err) {
				s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "node not found", nil)
				return
			}
			s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
			return
		}
		gs, groups, err := s.grantsFor(r.Context(), sess.User)
		if err != nil {
			s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
			return
		}
		if !gs.Has(devpodv1alpha1.PermSetReservable, sess.User, groups, s.resCluster(r.Context()), &access.Node{Name: n.Name, Labels: n.Labels}) {
			if s.unseenNode(r.Context(), sess, n.Name) { // not one to know of: as if not there
				s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "node not found", nil)
				return
			}
			s.writeErr(w, http.StatusForbidden, "FORBIDDEN", "you may not switch this machine reservable", nil)
			return
		}
	}
	ru, ok := s.reservationRules(w)
	if !ok {
		return
	}
	var req struct {
		Reservable *bool `json:"reservable"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Reservable == nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "send {reservable: true|false}", nil)
		return
	}
	r, done := s.bookingWrite(w, r)
	if done == nil {
		return
	}
	defer done()
	name := r.PathValue("name")
	var value, closedBy any = nil, sess.User // null removes the label; who closed it, for the record
	if *req.Reservable {
		value, closedBy = "true", nil
	}
	patch, _ := json.Marshal(map[string]any{"metadata": map[string]any{
		"labels":      map[string]any{devpodv1alpha1.ReservableNodeLabel: value},
		"annotations": map[string]any{devpodv1alpha1.ClosedByAnnotation: closedBy},
	}})
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if err := s.k(r).Client.Patch(r.Context(), node, client.RawPatch(types.MergePatchType, patch)); err != nil {
		if apierrors.IsNotFound(err) {
			s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "node not found", nil)
			return
		}
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	all, err := s.nodeReservations(r.Context())
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	cluster, now := s.resCluster(r.Context()), ru.now()
	action, detail := "reservable-on", ""
	if !*req.Reservable {
		action = "reservable-off"
		// closed: every reservation on it that is not over ends, as its owner would end it
		for i := range all {
			nr := &all[i]
			if nr.Spec.Cluster != cluster || nr.Spec.Node != name || !now.Before(overAt(nr)) {
				continue
			}
			if err := s.cancelReservationLocked(r.Context(), nr, sess.User, now); err != nil {
				s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
				return
			}
			detail += nr.Name + " cancelled; "
		}
		all = nil
	}
	s.recordMachine(r.Context(), cluster, eventFrom(r, sess), name, action, strings.TrimSuffix(detail, "; "))
	s.writeJSON(w, http.StatusOK, map[string]any{"reservable": *req.Reservable, "pending": pendingOn(all, cluster, name, now)})
}

// pendingOn counts the node's reservations that are not over.
func pendingOn(all []devpodv1alpha1.NodeReservation, cluster, node string, now time.Time) int {
	n := 0
	for i := range all {
		if all[i].Spec.Cluster == cluster && all[i].Spec.Node == node && now.Before(overAt(&all[i])) {
			n++
		}
	}
	return n
}

/* ---- node choices ---- */

// nodeHold: a reservation of the caller's that covers now, until when.
type nodeHold struct {
	User  string    `json:"user"`
	Until time.Time `json:"until"`
}

// nodeChoice is one node in GET /api/nodes.
type nodeChoice struct {
	// Cluster: the cluster it is in, in a console of several.
	Cluster string `json:"cluster,omitempty"`
	Name    string `json:"name"`
	Ready   bool   `json:"ready"`
	// Labels: the machine's labels — what a DevPod's or a job's own
	// placement (nodeSelector, node affinity) is matched against, by
	// Kubernetes and by the queue alike.
	Labels     map[string]string `json:"labels"`
	CPU        resView           `json:"cpu"`
	Mem        resView           `json:"mem"`
	GPUModel   string            `json:"gpuModel,omitempty"`
	GPUTotal   int               `json:"gpuTotal"`
	GPUUsed    int               `json:"gpuUsed"`
	Reservable bool              `json:"reservable"`
	// Access: what it is to the caller — "ok", "reservation" (the rules
	// ask for one they do not hold now), "view" (read-only to them) or
	// "denied".
	Access string `json:"access"`
	// ReservationRequired: the caller may use it only under a reservation.
	ReservationRequired bool      `json:"reservationRequired"`
	Pending             int       `json:"pending"` // reservations not over yet
	Mine                *nodeHold `json:"mine"`    // the caller's reservation covering now
	// ManageReservations: the caller may run others' reservations here
	// (an admin, or a 管理预约 grant) — listed even where the rules keep
	// them off it.
	ManageReservations bool `json:"manageReservations,omitempty"`
	// Selectable: the caller's own DevPods may be pinned here now.
	Selectable bool   `json:"selectable"`
	Reason     string `json:"reason,omitempty"`
}

// handleNodes serves GET /api/nodes: the nodes a user may pick for a
// DevPod, with capacity and reservation state but nothing about other
// users' DevPods.
func (s *Server) handleNodes(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	items := []nodeChoice{}
	shown := s.clusterGate(r.Context(), sess)
	var gs *access.GrantSet
	var groups map[string]bool
	if !sess.Admin {
		var gerr error
		if gs, groups, gerr = s.grantsFor(r.Context(), sess.User); gerr != nil {
			gs = nil
		}
	}
	byCluster, err := s.nodeChoiceReservations(r.Context())
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	for _, cc := range s.ks(r) {
		// a cluster the rules keep them off is not shown — unless a 管理预约
		// grant of theirs may hold there
		if !shown(cc.Name) && (gs == nil || !gs.PossibleIn(devpodv1alpha1.PermManageReservations, sess.User, groups, s.resCluster(s.in(r.Context(), cc)))) {
			continue
		}
		ctx := s.in(r.Context(), cc)
		part, err := s.nodeChoicesIn(ctx, sess, byCluster[s.resCluster(ctx)])
		if away(err) {
			continue
		}
		if err != nil {
			s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
			return
		}
		for i := range part {
			part[i].Cluster = s.clusterLabel(cc)
		}
		items = append(items, part...)
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Cluster != items[j].Cluster {
			return items[i].Cluster < items[j].Cluster
		}
		return items[i].Name < items[j].Name
	})
	s.writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// The node picker accompanies the calendar. Read the active stores once
// per request even when it includes several legacy and Credit clusters.
func (s *Server) nodeChoiceReservations(ctx context.Context) (map[string][]devpodv1alpha1.NodeReservation, error) {
	if s.Reservations == nil {
		return nil, nil
	}
	modes, err := s.reservationModes(ctx, "")
	if err != nil {
		return nil, err
	}
	now := s.Reservations.now()
	rows, err := s.displayReservations(ctx, modes, "", false, now, time.Time{})
	if err != nil {
		return nil, err
	}
	byCluster := map[string][]devpodv1alpha1.NodeReservation{}
	for i := range rows {
		if now.Before(overAt(&rows[i])) {
			cluster := rows[i].Spec.Cluster
			byCluster[cluster] = append(byCluster[cluster], rows[i])
		}
	}
	return byCluster, nil
}

// nodeChoicesIn: the nodes of ctx's cluster, as the caller may use them.
func (s *Server) nodeChoicesIn(ctx context.Context, sess Session, all []devpodv1alpha1.NodeReservation) ([]nodeChoice, error) {
	views, _, _, _ := s.nodeViews(ctx)
	var gs *access.GrantSet
	var groups map[string]bool
	if !sess.Admin {
		var gerr error
		if gs, groups, gerr = s.grantsFor(ctx, sess.User); gerr != nil {
			gs = nil
		}
	}
	now := time.Now()
	if s.Reservations != nil {
		now = s.Reservations.now()
	}
	cluster := s.resCluster(ctx)
	j, err := s.policyJudge(ctx, sess.User)
	if err != nil {
		return nil, err
	}
	items := make([]nodeChoice, 0, len(views))
	for _, v := range views {
		c := nodeChoice{Name: v.Name, Ready: v.Ready, GPUModel: v.GPU.Model, GPUTotal: v.GPU.Total, GPUUsed: v.GPU.Used,
			CPU: resView{Allocatable: v.CPU.Allocatable, Allocated: v.CPU.Allocated}, Mem: resView{Allocatable: v.Mem.Allocatable, Allocated: v.Mem.Allocated},
			Reservable: v.Labels[devpodv1alpha1.ReservableNodeLabel] == "true", Pending: pendingOn(all, cluster, v.Name, now), Selectable: true}
		if c.Labels = v.Labels; c.Labels == nil {
			c.Labels = map[string]string{}
		}
		for i := range all {
			nr := &all[i]
			if nr.Spec.Cluster == cluster && nr.Spec.Node == v.Name && nr.Spec.User == sess.User && !now.Before(nr.Spec.Start.Time) && now.Before(overAt(nr)) {
				c.Mine = &nodeHold{User: sess.User, Until: overAt(nr).UTC()}
				j.reserved[v.Name] = true
			}
		}
		var d access.Decision
		c.Access, d = j.accessOf(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: v.Name, Labels: v.Labels}})
		c.ReservationRequired = d.NeedsReservation && !j.admin
		c.ManageReservations = sess.Admin || (gs != nil && gs.Has(devpodv1alpha1.PermManageReservations, sess.User, groups, cluster, &access.Node{Name: v.Name, Labels: v.Labels}))
		switch c.Access {
		case "denied":
			if !sess.Admin && !c.ManageReservations {
				continue // a machine the rules keep them off is not shown to them (unless its reservations are theirs to run)
			}
			c.Selectable, c.Reason = false, "no access"
		case "view":
			c.Selectable, c.Reason = false, "read-only"
		case "reservation":
			c.Selectable, c.Reason = false, "reservation required"
		}
		items = append(items, c)
	}
	return items, nil
}

// wholeOnly: a reservation of part of a machine where reservations are of
// whole machines.
func wholeOnly() *serverErr {
	return &serverErr{http.StatusBadRequest, "WHOLE_MACHINES",
		"reservations here are of whole machines: an admin may allow reservations of part of a machine (cards and cores) in the cluster's settings", nil}
}
