// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package basic

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
)

// apiErr is an API error: status, code, message, detail.
type apiErr struct {
	status  int
	code    string
	message string
	detail  any
}

func badRequest(format string, a ...any) *apiErr {
	return &apiErr{http.StatusBadRequest, "BAD_REQUEST", fmt.Sprintf(format, a...), nil}
}

func noSuchNode(node string) *apiErr { return badRequest("node %q not found", node) }

func wholeOnly() *apiErr {
	return &apiErr{http.StatusBadRequest, "WHOLE_MACHINES",
		"reservations here are of whole machines: an admin may allow reservations of part of a machine (cards and cores) in the cluster's settings", nil}
}

func (m *Mode) fail(w http.ResponseWriter, e *apiErr) {
	m.h.WriteError(w, e.status, e.code, e.message, e.detail)
}

// rules: the console's rules (404 when reservations are off).
func (m *Mode) rules(w http.ResponseWriter) (*reservemode.Rules, bool) {
	ru := m.h.Rules()
	if ru == nil {
		m.h.WriteError(w, http.StatusNotFound, "RESERVATIONS_DISABLED", "node reservations are not enabled", nil)
		return nil, false
	}
	return ru, true
}

// refusal: why basic reservations cannot be made or changed in ctx's
// cluster — it uses another mode, or is paused.
func (m *Mode) refusal(ctx context.Context) *apiErr {
	mode, paused, _ := m.h.ModeOf(ctx, m.h.RequestCluster(ctx), false)
	switch {
	case paused:
		return &apiErr{http.StatusConflict, "RESERVATION_PAUSED", fmt.Sprintf("该集群的预约方式 %s 未启用", mode), map[string]any{"mode": mode}}
	case mode != Name:
		return &apiErr{http.StatusConflict, "RESERVATION_MODE", fmt.Sprintf("该集群使用 %s 预约方式", mode), map[string]any{"mode": mode}}
	}
	return nil
}

// reservable: node of ctx's cluster, which must exist and be marked
// reservable.
func (m *Mode) reservable(ctx context.Context, name string) (*corev1.Node, *apiErr) {
	n, err := m.h.Node(ctx, m.h.RequestCluster(ctx), name)
	if err != nil {
		return nil, noSuchNode(name)
	}
	if n.Labels[v1alpha1.ReservableNodeLabel] != "true" {
		return nil, &apiErr{http.StatusBadRequest, "NOT_RESERVABLE", fmt.Sprintf("node %s is not open for reservation", name), nil}
	}
	return n, nil
}

// mayManage: sess may run others' reservations of node (ctx's cluster).
func (m *Mode) mayManage(ctx context.Context, sess reservemode.Session, node string) bool {
	return m.h.MayManage(ctx, sess, m.h.RequestCluster(ctx), node)
}

// view: the console's view of nr, to its viewer, which may run it.
func (m *Mode) view(nr *v1alpha1.NodeReservation, viewer string) map[string]any {
	v := m.h.View(nr, viewer)
	v["canManage"] = true
	return v
}

// handleRules serves GET /api/reservations/rules.
func (m *Mode) handleRules(w http.ResponseWriter, r *http.Request) {
	if _, ok := m.h.Session(w, r); !ok {
		return
	}
	ru, ok := m.rules(w)
	if !ok {
		return
	}
	m.h.WriteJSON(w, http.StatusOK, map[string]any{
		"granularitySeconds": int64(ru.Granularity / time.Second),
		"maxDurationSeconds": int64(ru.MaxDuration / time.Second),
		"maxAdvanceSeconds":  int64(ru.MaxAdvance / time.Second),
		"clearNoticeSeconds": int64(ru.ClearNotice / time.Second),
		"timezone":           reservemode.Location.String(),
		"now":                ru.Clock().UTC(),
	})
}

// handleCreate serves POST /api/reservations {node, start, end, user?}
// (user: an admin reserving for someone). Only where the rules ask that
// user for a reservation.
func (m *Mode) handleCreate(w http.ResponseWriter, r *http.Request) {
	sess, ok := m.h.Session(w, r)
	if !ok {
		return
	}
	ru, ok := m.rules(w)
	if !ok {
		return
	}
	ctx := r.Context()
	// gateways before reservations became permits offer "--dry-run": a
	// preview of DevPods to clear, which no longer exists. Refused, so
	// that the ask does not reserve for real.
	if r.URL.Query().Has("dryRun") {
		m.fail(w, badRequest("there is no dry run: a reservation no longer hibernates anyone when it starts; leave out --dry-run"))
		return
	}
	if e := m.refusal(ctx); e != nil {
		m.fail(w, e) // a cluster of another reservation mode, or paused
		return
	}
	var req struct {
		Node    string    `json:"node"`
		Start   time.Time `json:"start"`
		End     time.Time `json:"end"`
		User    string    `json:"user"`
		Purpose string    `json:"purpose"`
		GPU     *int      `json:"gpu"`
		CPU     *float64  `json:"cpu"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		m.fail(w, badRequest("malformed request body: %s", err.Error()))
		return
	}
	purpose, err := reservemode.ValidPurpose(req.Purpose)
	if err != nil {
		m.fail(w, badRequest("%s", err.Error()))
		return
	}
	user := sess.User
	if req.User != "" && req.User != sess.User {
		if !m.mayManage(ctx, sess, req.Node) {
			m.h.WriteError(w, http.StatusForbidden, "FORBIDDEN", "only an admin, or one granted 管理预约 on this machine, reserves for someone else", nil)
			return
		}
		user = req.User
	}
	cluster := m.h.RequestCluster(ctx)
	// a machine the caller may not know of is not there — before it is said
	// to be reservable or not, or how much it has
	if !sess.Admin && !m.mayManage(ctx, sess, req.Node) && m.h.Unseen(ctx, sess, cluster, req.Node) {
		m.fail(w, noSuchNode(req.Node))
		return
	}
	n, e := m.reservable(ctx, req.Node)
	if e != nil {
		m.fail(w, e)
		return
	}
	if err := ru.Validate(req.Start, req.End); err != nil {
		m.fail(w, badRequest("%s", err.Error()))
		return
	}
	if (req.GPU != nil || req.CPU != nil) && !m.h.Partial(ctx, cluster) {
		m.fail(w, wholeOnly())
		return
	}
	gpu, cpu, e := shareOf(n, req.GPU, req.CPU)
	if e != nil {
		m.fail(w, e)
		return
	}
	d, userAdmin, err := m.h.Decide(ctx, user, cluster, n)
	switch {
	case err != nil:
		m.h.WriteError(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	case !d.Allow && user == sess.User && !sess.Admin && !m.mayManage(ctx, sess, n.Name):
		// one's own, on a machine one may not use: not there (the rules may have changed since the check above)
		m.fail(w, noSuchNode(n.Name))
		return
	case !d.Allow:
		m.h.WriteError(w, http.StatusForbidden, "ACL_DENIED", fmt.Sprintf("%s may not use node %s", user, n.Name), nil)
		return
	case d.ReadOnly && !userAdmin:
		// to see, not to use: no reservation of theirs goes there (whoever makes it)
		m.h.WriteError(w, http.StatusForbidden, "READ_ONLY", fmt.Sprintf("node %s is read-only to %s: they may see it, not reserve it", n.Name, user), nil)
		return
	}
	if !m.h.RequireReservationOwner(ctx, w, user) {
		return
	}
	nr := &v1alpha1.NodeReservation{
		ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("%s-%s-%s", n.Name, user, reservemode.RandSuffix(6)), Annotations: map[string]string{v1alpha1.ClearsAnnotation: "true"}},
		Spec:       v1alpha1.NodeReservationSpec{Cluster: cluster, Node: n.Name, User: user, Start: metav1.NewTime(req.Start.UTC()), End: metav1.NewTime(req.End.UTC()), Purpose: purpose},
	}
	nr.Spec.GPU, nr.Spec.CPU = gpu, cpu
	syncShare(nr)
	// reservations may overlap past what the machine has (the user,
	// 2026-12-01): one is leave to use it up to its share, not a promise
	// of the share — nothing is refused for the room others hold; the list
	// says which are overbooked.
	if err := m.create(ctx, nr); err != nil {
		m.fail(w, badRequest("%s", m.h.Rejected("reserve", err)))
		return
	}
	m.h.History(ctx, nr, "created")
	m.h.WriteJSON(w, http.StatusCreated, m.view(nr, sess.User)) // made by them: theirs, or one they may run
}

// own loads reservation id of the request's cluster for a change by its
// holder or one who may run it; not one that is over.
func (m *Mode) own(w http.ResponseWriter, r *http.Request, sess reservemode.Session, now time.Time) (*v1alpha1.NodeReservation, bool) {
	ctx := r.Context()
	var nr v1alpha1.NodeReservation
	err := m.h.Reader().Get(ctx, client.ObjectKey{Name: r.PathValue("id")}, &nr)
	restoreShare(&nr)
	if err != nil || nr.Spec.Cluster != m.h.RequestCluster(ctx) {
		m.h.WriteError(w, http.StatusNotFound, "NOT_FOUND", "no such reservation", nil)
		return nil, false
	}
	if e := m.refusal(ctx); e != nil {
		m.fail(w, e) // its cluster now uses another mode, or is paused
		return nil, false
	}
	if nr.Spec.User != sess.User && !m.mayManage(ctx, sess, nr.Spec.Node) {
		m.h.WriteError(w, http.StatusForbidden, "FORBIDDEN", "this is someone else's reservation", nil)
		return nil, false
	}
	if !now.Before(reservemode.OverAt(&nr)) {
		m.h.WriteError(w, http.StatusConflict, "RESERVATION_OVER", "this reservation is already over", nil)
		return nil, false
	}
	return &nr, true
}

// handlePatch serves PATCH /api/reservations/{id} {start?, end?,
// purpose?}: one that has started can only have its end moved (and its
// purpose changed).
func (m *Mode) handlePatch(w http.ResponseWriter, r *http.Request) {
	sess, ok := m.h.Session(w, r)
	if !ok {
		return
	}
	ru, ok := m.rules(w)
	if !ok {
		return
	}
	ctx := r.Context()
	var req struct {
		Start   *time.Time `json:"start"`
		End     *time.Time `json:"end"`
		Purpose *string    `json:"purpose"`
		GPU     *int       `json:"gpu"`
		CPU     *float64   `json:"cpu"`
		Whole   *bool      `json:"whole"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || (req.Start == nil && req.End == nil && req.Purpose == nil && req.GPU == nil && req.CPU == nil && req.Whole == nil) {
		m.fail(w, badRequest("send start, end, purpose and / or the amount (gpu, cpu, or whole)"))
		return
	}
	whole := req.Whole != nil && *req.Whole
	if whole && (req.GPU != nil || req.CPU != nil) {
		m.fail(w, badRequest("the whole machine, or gpu and cpu: not both"))
		return
	}
	purpose := ""
	if req.Purpose != nil {
		var err error
		if purpose, err = reservemode.ValidPurpose(*req.Purpose); err != nil {
			m.fail(w, badRequest("%s", err.Error()))
			return
		}
	}
	now := ru.Clock()
	nr, ok := m.own(w, r, sess, now)
	if !ok {
		return
	}
	if (req.GPU != nil || req.CPU != nil) && !m.h.Partial(ctx, nr.Spec.Cluster) {
		m.fail(w, wholeOnly())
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
	var gpu *int32
	var cpu *resource.Quantity
	if moves || resizes {
		n, err := m.h.Node(ctx, nr.Spec.Cluster, nr.Spec.Node)
		if err != nil {
			m.h.WriteError(w, http.StatusConflict, "NODE_UNAVAILABLE", fmt.Sprintf("node %s cannot be read: %v", nr.Spec.Node, err), nil)
			return
		}
		// a change that takes more of the machine — later, elsewhere in
		// time, another amount — is judged by the rules as a new reservation
		// is: its holder must (still) be one who may use it. Ending it
		// sooner always may.
		if resizes || !start.Equal(nr.Spec.Start.Time) || end.After(nr.Spec.End.Time) {
			d, holderAdmin, err := m.h.Decide(ctx, nr.Spec.User, nr.Spec.Cluster, n)
			switch {
			case err != nil:
				m.h.WriteError(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
				return
			case !holderAdmin && !d.Allow:
				m.h.WriteError(w, http.StatusForbidden, "ACL_DENIED", fmt.Sprintf("%s may not use node %s any more: the reservation can only be ended sooner", nr.Spec.User, n.Name), nil)
				return
			case !holderAdmin && d.ReadOnly:
				m.h.WriteError(w, http.StatusForbidden, "READ_ONLY", fmt.Sprintf("node %s is read-only to %s now: the reservation can only be ended sooner", n.Name, nr.Spec.User), nil)
				return
			}
		}
		gpu, cpu = nr.Spec.GPU, nr.Spec.CPU
		if resizes && !whole {
			// cores alone keep the cards it holds (all of them, for a whole one)
			cards := req.GPU
			if cards == nil && req.CPU != nil {
				held := int(reservemode.ReservedOf(nr, reservemode.CapacityOf(n)).GPU)
				cards = &held
			}
			var e *apiErr
			if gpu, cpu, e = shareOf(n, cards, req.CPU); e != nil {
				m.fail(w, e)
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
		err = ru.ValidateEnd(start, end)
	default:
		err = ru.Validate(start, end)
	}
	if err != nil {
		m.fail(w, badRequest("%s", err.Error()))
		return
	}
	want := nr.DeepCopy()
	if moves || resizes {
		want.Spec.Start, want.Spec.End = metav1.NewTime(start), metav1.NewTime(end)
		want.Spec.GPU, want.Spec.CPU = gpu, cpu
	}
	changed, err := m.change(ctx, nr.Name, func(spec *v1alpha1.NodeReservationSpec) bool {
		if moves || resizes {
			spec.Start, spec.End, spec.GPU, spec.CPU = want.Spec.Start, want.Spec.End, want.Spec.GPU, want.Spec.CPU
		}
		if req.Purpose != nil {
			spec.Purpose = purpose
		}
		return true
	})
	if err != nil {
		m.h.WriteError(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	m.h.WriteJSON(w, http.StatusOK, m.view(changed, sess.User)) // they just changed it
}

// handleDelete serves DELETE /api/reservations/{id}: one that has not
// started goes; one that has ends now. Holders and those who may run it.
func (m *Mode) handleDelete(w http.ResponseWriter, r *http.Request) {
	sess, ok := m.h.Session(w, r)
	if !ok {
		return
	}
	ru, ok := m.rules(w)
	if !ok {
		return
	}
	now := ru.Clock()
	nr, ok := m.own(w, r, sess, now)
	if !ok {
		return
	}
	if err := m.release(r.Context(), nr, sess.User, now); err != nil {
		m.h.WriteError(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
