// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"net/http"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/access"
)

// GET /api/reservations/next (design 2026-12-01, 预约's strip): the
// caller's own — the reservation they are in now with what its end does
// to their DevPods there, and their next one with what its start will
// clear. Read only: it says what the clearing and the ending would do,
// by their own rules, and does none of it.

// nextReservation: one of the caller's reservations, as the strip says it.
type nextReservation struct {
	reservationView
	// AtEnd (the one in force): their DevPods there that its end hibernates
	// — those on a machine the rules open to them only under a reservation,
	// no other of theirs taking over.
	AtEnd []string `json:"atEnd,omitempty"`
	// Clears (the next): what its start will clear from its machine.
	Clears []nextCleared `json:"clears,omitempty"`
}

// nextCleared: a DevPod a reservation's start will hibernate, and when
// (no sooner than the notice from now). Whose it is, to one the machine
// is shown to, as its page says; which, only to its owner and admins.
type nextCleared struct {
	DevPod string    `json:"devpod"`
	Owner  string    `json:"owner"`
	At     time.Time `json:"at"`
}

func (s *Server) handleNextReservations(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	ru, ok := s.reservationRules(w)
	if !ok {
		return
	}
	mode, ok := s.asked(w, r)
	if !ok {
		return
	}
	ctx, now := r.Context(), ru.Clock()
	all, err := s.nodeReservations(ctx)
	if err := knownOf(err, mode.Name()); err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	// the caller's own of the mode asked for (?mode=): of a mode whose Live
	// is a cache, read from that mode itself, as just booked
	mine := all
	if cached(mode) {
		if mine, err = s.mineOf(ctx, mode, sess.User); err != nil {
			s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
			return
		}
	}
	var current, next *devpodv1alpha1.NodeReservation
	for i := range mine {
		nr := &mine[i]
		if s.rowMode(nr) != mode {
			continue // another mode's (or, asked for a mode, the console's own)
		}
		if nr.Spec.User != sess.User || !nr.Spec.Start.Time.Before(overAt(nr)) || !overAt(nr).After(now) {
			continue // another's, cancelled before it began, or over
		}
		switch {
		case inForce(nr, now):
			if current == nil || overAt(nr).Before(overAt(current)) {
				current = nr
			}
		case nr.Spec.Start.Time.After(now):
			if next == nil || nr.Spec.Start.Time.Before(next.Spec.Start.Time) {
				next = nr
			}
		}
	}
	out := map[string]any{}
	view := func(nr *devpodv1alpha1.NodeReservation) nextReservation {
		v := viewOfReservation(nr, sess.User, now)
		v.Extra = mode.Decorate(ctx, nr, modeSession(sess)) // a mode's own fields (credit's: its cluster)
		v.CanManage = true                                  // one's own
		return nextReservation{reservationView: v}
	}
	if current != nil {
		v := view(current)
		v.AtEnd = s.hibernatedAtEnd(ctx, current, all)
		out["current"] = v
	}
	if next != nil {
		v := view(next)
		v.Clears = s.clearedAtStart(ctx, sess, next, all, now, ru.ClearNotice)
		out["next"] = v
	}
	s.writeJSON(w, http.StatusOK, out)
}

// hibernatedAtEnd: the holder's DevPods on nr's machine that its end
// hibernates, as endIn would (reservation_enforce.go).
func (s *Server) hibernatedAtEnd(ctx context.Context, nr *devpodv1alpha1.NodeReservation, all []devpodv1alpha1.NodeReservation) []string {
	cc := s.clientsOf(nr.Spec.Cluster)
	if cc == nil {
		return nil
	}
	cctx := s.in(ctx, cc)
	on, err := s.devPodsByNode(cctx, cc)
	if err != nil || len(on[nr.Spec.Node]) == 0 {
		return nil
	}
	var node corev1.Node
	if err := cc.Client.Get(cctx, types.NamespacedName{Name: nr.Spec.Node}, &node); err != nil {
		return nil
	}
	d, admin, err := s.decide(cctx, nr.Spec.User, nr.Spec.Cluster, access.Node{Name: nr.Spec.Node, Labels: node.Labels})
	if err != nil || admin || !d.NeedsReservation {
		return nil // the rules let them in without one: nothing ends with it
	}
	if covered(all, nr.Spec.Cluster, nr.Spec.Node, nr.Spec.User, overAt(nr)) {
		return nil // another of theirs takes over
	}
	var names []string
	for _, p := range on[nr.Spec.Node] {
		if p.Job == nil && p.DP.Spec.Owner == nr.Spec.User {
			names = append(names, p.DP.Name)
		}
	}
	return names
}

// clearedAtStart: the DevPods nr's start will clear from its machine, as
// clearIn would at that moment (toClear) from what is there now — none
// for a reservation that clears nobody (made before reservations held
// shares). A preemptible job's ranks in its way are stopped with their
// job, not listed here.
func (s *Server) clearedAtStart(ctx context.Context, sess Session, nr *devpodv1alpha1.NodeReservation, all []devpodv1alpha1.NodeReservation, now time.Time, notice time.Duration) []nextCleared {
	if nr.Annotations[devpodv1alpha1.ClearsAnnotation] != "true" || !s.limits(nr) {
		return nil
	}
	cc := s.clientsOf(nr.Spec.Cluster)
	if cc == nil {
		return nil
	}
	cctx := s.in(ctx, cc)
	var node corev1.Node
	if err := cc.Client.Get(cctx, types.NamespacedName{Name: nr.Spec.Node}, &node); err != nil || node.Labels[devpodv1alpha1.ReservableNodeLabel] != "true" {
		return nil
	}
	on, err := s.devPodsByNode(cctx, cc)
	if err != nil {
		return nil
	}
	var rs []*devpodv1alpha1.NodeReservation
	for i := range all {
		if o := &all[i]; o.Spec.Cluster == nr.Spec.Cluster && o.Spec.Node == nr.Spec.Node && o.Annotations[devpodv1alpha1.ClearsAnnotation] == "true" && s.limits(o) {
			rs = append(rs, o)
		}
	}
	sees := s.sightOf(ctx, sess)(nr.Spec.Cluster, &node)
	start := nr.Spec.Start.Time
	at := later(start, now.Add(notice))
	var out []nextCleared
	for _, p := range toClear(capacityOf(&node), rs, on[nr.Spec.Node], s.othersOn(nr.Spec.Cluster)[nr.Spec.Node], start) {
		if p.Job != nil {
			continue
		}
		// whose it is, as 集群状态 says a machine's holders: to one the
		// machine is shown to (the rules may have changed since they
		// reserved it); which, to its owner and admins only
		c := nextCleared{At: at}
		if sees {
			c.Owner = p.DP.Spec.Owner
		}
		if sess.Admin || p.DP.Spec.Owner == sess.User {
			c.DevPod, c.Owner = p.DP.Name, p.DP.Spec.Owner
		}
		out = append(out, c)
	}
	return out
}
