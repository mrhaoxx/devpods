// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/access"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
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
type ReservationRules = reservemode.Rules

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
func overAt(nr *devpodv1alpha1.NodeReservation) time.Time { return reservemode.OverAt(nr) }

/* ---- views ---- */

// reservationView is one reservation as the API shows it.
type reservationView struct {
	// Cluster: the cluster it is in, in a console of several.
	Cluster     string    `json:"cluster,omitempty"`
	ID          string    `json:"id"`
	Node        string    `json:"node"`
	User        string    `json:"user"`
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
	// Extra: a reservation mode's own fields of its rows (Decorate),
	// joining the object (MarshalJSON, modes.go)
	Extra map[string]any `json:"-"`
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

func viewOfReservation(nr *devpodv1alpha1.NodeReservation, me string, now time.Time) reservationView {
	v := reservationView{ID: nr.Name, Node: nr.Spec.Node, User: nr.Spec.User, Start: nr.Spec.Start.Time.UTC(), End: overAt(nr).UTC(), Mine: nr.Spec.User == me, Purpose: nr.Spec.Purpose, CanManage: nr.Spec.User == me}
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
	// ?mode=: the timeline of a reservation mode's clusters (none: of the
	// built-in mode's, the console's own reservations)
	mode, ok := s.asked(w, r)
	if !ok {
		return
	}
	now := ru.Clock()
	from, to := now.Add(-24*time.Hour), now.Add(15*24*time.Hour)
	q := r.URL.Query()
	// mine=1: only the caller's, of any time (unless from/to say);
	// limit=N: a page of them, the latest start first, `next` naming the
	// page after (cursor=)
	mine := q.Get("mine") == "1" || q.Get("mine") == "true"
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
	var all []devpodv1alpha1.NodeReservation
	var err error
	if mine {
		all, err = s.mineOf(r.Context(), mode, sess.User) // the mode's own rows of the caller
	} else {
		all, err = s.calendarOf(r, mode, from, to, sess.User)
	}
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	items := []reservationView{}
	holds := []jobHoldView{}             // the timeline's: what running jobs hold
	var listed []reservemode.ListCluster // the clusters of the mode the caller is shown
	shown := s.clusterGate(r.Context(), sess)
	calendarSession := modeSession(sess)
	calendarSession.CalendarDetails = sess.Token != nil || sess.Via == "cli"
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
		if !s.inMode(ctx, cluster, mode) {
			continue // a cluster of another mode, or paused
		}
		src := all
		open := shown(cc.Name)
		if open { // the mode's fields of a cluster the caller is shown only
			listed = append(listed, reservemode.ListCluster{Name: cluster, Label: s.clusterLabel(cc)})
		}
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
		// others' reservations of a machine the rules keep the caller off
		// are not shown to them, as the machine is not
		var j *judge
		if !sess.Admin {
			if j, err = s.sightJudge(ctx, sess.User); err != nil {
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
		for i := range src {
			if src[i].Spec.Cluster == cluster {
				onNode[src[i].Spec.Node] = append(onNode[src[i].Spec.Node], &src[i])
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
		for i := range src {
			nr := &src[i]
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
				v.Extra = mode.Decorate(ctx, nr, calendarSession) // of a row shown only
				v.Cluster = s.clusterLabel(cc)
				if now.Before(overAt(nr)) && s.limits(nr) {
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
		out := map[string]any{}
		for k, v := range mode.ListFields(r.Context(), listed) {
			out[k] = v
		}
		out["items"] = items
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
	s.writeJSON(w, http.StatusOK, out)
}

// calendarOf: mode's rows of the clusters in it that r covers, for the
// timeline viewer looks at.
func (s *Server) calendarOf(r *http.Request, mode reservemode.Mode, from, to time.Time, viewer string) ([]devpodv1alpha1.NodeReservation, error) {
	var in []string
	for _, cc := range s.ks(r) {
		ctx := s.in(r.Context(), cc)
		if cluster := s.resCluster(ctx); s.inMode(ctx, cluster, mode) {
			in = append(in, cluster)
		}
	}
	if len(in) == 0 {
		return nil, nil
	}
	rows, err := mode.Calendar(r.Context(), in, from, to, viewer)
	for i := range rows {
		rows[i] = markMode(rows[i], mode.Name())
	}
	return rows, err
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

func randSuffix(n int) string { return reservemode.RandSuffix(n) }

// releaseRow: nr's mode releases it now, by whom (a machine closed).
func (s *Server) releaseRow(ctx context.Context, nr *devpodv1alpha1.NodeReservation, by string) error {
	m := s.rowMode(nr)
	if m == nil {
		return fmt.Errorf("reservation %s is of no reservation mode here", nr.Name)
	}
	return m.Release(ctx, nr, by)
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
	cluster, now := s.resCluster(r.Context()), ru.Clock()
	all, err := s.nodeReservations(r.Context())
	if err := knownIn(err, cluster); err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	action, detail := "reservable-on", ""
	if !*req.Reservable {
		action = "reservable-off"
		// closed: every reservation on it that is not over ends, as its owner would end it
		for i := range all {
			nr := &all[i]
			if nr.Spec.Cluster != cluster || nr.Spec.Node != name || !now.Before(overAt(nr)) {
				continue
			}
			if err := s.releaseRow(r.Context(), nr, sess.User); err != nil {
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
	Partial bool      `json:"partial,omitempty"`
	User    string    `json:"user"`
	Until   time.Time `json:"until"`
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
	// ReservationMode: its cluster's reservation mode, when another than
	// the built-in one, or paused (one naming a mode not enabled) — its
	// reservations are not the console's own.
	ReservationMode string `json:"reservationMode,omitempty"`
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
	for _, cc := range s.ks(r) {
		// a cluster the rules keep them off is not shown — unless a 管理预约
		// grant of theirs may hold there
		if !shown(cc.Name) && (gs == nil || !gs.PossibleIn(devpodv1alpha1.PermManageReservations, sess.User, groups, s.resCluster(s.in(r.Context(), cc)))) {
			continue
		}
		part, err := s.nodeChoicesIn(s.in(r.Context(), cc), sess)
		if away(err) {
			continue
		}
		if err != nil {
			s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
			return
		}
		mode := ""
		if name, paused := s.modeOf(r.Context(), s.resCluster(s.in(r.Context(), cc))); paused || name != s.modes().builtinName() {
			mode = name
		}
		for i := range part {
			part[i].Cluster = s.clusterLabel(cc)
			part[i].ReservationMode = mode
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

// nodeChoicesIn: the nodes of ctx's cluster, as the caller may use them.
func (s *Server) nodeChoicesIn(ctx context.Context, sess Session) ([]nodeChoice, error) {
	views, _, _, _ := s.nodeViews(ctx)
	var gs *access.GrantSet
	var groups map[string]bool
	if !sess.Admin {
		var gerr error
		if gs, groups, gerr = s.grantsFor(ctx, sess.User); gerr != nil {
			gs = nil
		}
	}
	var all []devpodv1alpha1.NodeReservation
	now := time.Now()
	if s.Reservations != nil {
		var err error
		if all, err = s.nodeReservations(ctx); knownIn(err, s.resCluster(ctx)) != nil {
			return nil, err
		}
		now = s.Reservations.Clock()
	}
	cluster := s.resCluster(ctx)
	j, err := s.sightJudge(ctx, sess.User) // what is shown: the machines' access as the caches have it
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
				c.Mine = &nodeHold{Partial: s.partialMode(nr) != nil, User: sess.User, Until: overAt(nr).UTC()}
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
