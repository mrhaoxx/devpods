// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/access"
	"github.com/mrhaoxx/devpod/internal/audit/store"
	"github.com/mrhaoxx/devpod/internal/render"
	"github.com/mrhaoxx/devpod/internal/webui/clusters"
)

// The console carries the reservations out itself, on whichever replica
// leads. When a reservation starts, it gets its share: of the DevPods on
// the machine whose owners hold none of the reservations in force, as
// many as it takes (the newest first) are marked — the notice, at least
// ClearNotice long, the web shows — and hibernated when it runs out
// (clearIn). When a reservation ends (its time is up, or it is released),
// its holder's DevPods on the machine that only it let run are hibernated
// — those whose owner the access rules ask for a reservation there and
// who holds no other reservation covering now.

// reservationTick: how often the reservations are carried out.
const reservationTick = 15 * time.Second

// RunReservations carries the reservations out every reservationTick
// while leads says this replica leads (nil: it always does), until ctx
// ends. Without reservations it returns at once.
func (s *Server) RunReservations(ctx context.Context, leads func() bool) {
	if s.Reservations == nil {
		return
	}
	s.modeLeads.Store(&leads)
	t := time.NewTicker(reservationTick)
	defer t.Stop()
	for {
		if leads == nil || leads() {
			s.EnforceReservations(ctx)
		} else {
			s.loseLead()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// loseLead: this replica no longer leads — when it leads again it sweeps
// every cluster with reservations once more (another leader's marks).
func (s *Server) loseLead() { s.clearSwept.Store(false) }

// clientsOf: a cluster's clients by the name reservations give it ("" is
// the console's own, in a console of one cluster); nil when away.
func (s *Server) clientsOf(cluster string) *clusters.ClusterClients {
	if s.Clusters == nil {
		if cluster == "" {
			return s.local()
		}
		return nil
	}
	cc, err := s.Clusters.Clients(cluster)
	if err != nil {
		return nil
	}
	return cc
}

// EnforceReservations is one round: reservations over for keptFor go;
// the end of every reservation that ended is carried out.
func (s *Server) EnforceReservations(ctx context.Context) {
	all, err := s.nodeReservations(ctx)
	var unknown *rowsUnknown
	switch {
	case errors.As(err, &unknown):
		// a mode whose rows are not known now: its clusters wait for a round
		// that knows them; the others go on
		slog.Warn("reservations", "err", err, "clusters", slices.Sorted(maps.Keys(unknown.clusters)))
	case err != nil:
		slog.Warn("reservations", "err", err)
		return
	}
	known := func(cluster string) bool { return unknown == nil || !unknown.clusters[cluster] }
	now := s.Reservations.Clock()
	// machines closed first: what relied on them goes now. Their
	// reservations, cancelled meanwhile, are still in force in all: they
	// clear nobody below (clearIn clears only on a machine still labelled
	// reservable), and their ends are carried out next round.
	for _, cluster := range s.knownClusters(ctx) {
		if known(cluster) {
			s.sweepClosed(ctx, cluster, all, now)
		}
	}
	ended := map[modeKey][]string{}                          // by mode and cluster: rows whose end is due
	expired := map[string][]devpodv1alpha1.NodeReservation{} // by mode: rows over for keptFor
	for i := range all {
		nr := &all[i]
		over := overAt(nr)
		m := s.rowMode(nr)
		if m == nil || now.Before(over) {
			continue
		}
		// a row long over is its mode's to tidy (Round; no end of it is
		// carried out late); others end inside its mode's EndRound
		switch {
		case now.Sub(over) > keptFor:
			expired[m.Name()] = append(expired[m.Name()], *nr)
		case !nr.Status.Ended:
			k := modeKey{nr.Spec.Cluster, m.Name()}
			ended[k] = append(ended[k], nr.Name)
		}
	}
	s.endModeRows(ctx, ended, all)
	for cluster := range s.clearingClusters(all, now, known) {
		s.clearIn(ctx, cluster, all, now)
	}
	s.settleSweep(unknown != nil)
	// each mode's upkeep last, a round's time at most: one that is stuck
	// (its cache not syncing) holds back no other mode's ends or clearing
	for _, m := range s.modes().all.Modes() {
		rctx, cancel := context.WithTimeout(ctx, reservationTick)
		m.Round(rctx, expired[m.Name()])
		cancel()
	}
}

// settleSweep: after a round that did (unknown: did not) know every
// cluster's rows.
func (s *Server) settleSweep(unknown bool) {
	switch {
	case unknown:
		s.sweepOwed.Store(true) // the clusters it skipped are swept once all are known
	case s.sweepOwed.Swap(false):
		s.clearSwept.Store(false) // the next round sweeps every cluster, once
	}
}

// clearingClusters: the clusters to clear in — those with a reservation
// in force or starting within the notice, those this replica has marked
// DevPods in, and (once, after it starts) every cluster with reservations,
// whose marks another replica may have left.
func (s *Server) clearingClusters(all []devpodv1alpha1.NodeReservation, now time.Time, known func(string) bool) map[string]bool {
	out := map[string]bool{}
	sweep := !s.clearSwept.Swap(true)
	soon := now.Add(s.Reservations.ClearNotice)
	for i := range all {
		nr := &all[i]
		if sweep || (nr.Spec.Start.Time.Before(overAt(nr)) && !soon.Before(nr.Spec.Start.Time) && now.Before(overAt(nr))) {
			out[nr.Spec.Cluster] = true
		}
	}
	s.clearMarked.Range(func(k, _ any) bool {
		out[k.(string)] = true
		return true
	})
	for cluster := range out {
		if !known(cluster) {
			delete(out, cluster) // its rows are not known now: nothing is cleared, or let go, there
		}
	}
	return out
}

// clearedFor: of rs, the reservation in force at t that DevPods are
// cleared for — the latest to start, then the greater name.
func clearedFor(rs []*devpodv1alpha1.NodeReservation, t time.Time) string {
	var best *devpodv1alpha1.NodeReservation
	for _, nr := range rs {
		if !inForce(nr, t) {
			continue
		}
		if best == nil || nr.Spec.Start.Time.After(best.Spec.Start.Time) || (nr.Spec.Start.Time.Equal(best.Spec.Start.Time) && nr.Name > best.Name) {
			best = nr
		}
	}
	if best == nil {
		return ""
	}
	return best.Name
}

// clearIn gives cluster's reservations in force now, and those starting
// within the notice, their shares (all: every reservation). A DevPod in
// the way is marked with when it goes and for which reservation — no
// sooner than ClearNotice after it is first marked — and hibernated when
// that time comes; one no longer in the way loses its mark.
func (s *Server) clearIn(ctx context.Context, cluster string, all []devpodv1alpha1.NodeReservation, now time.Time) {
	s.clearInWith(ctx, cluster, all, now, false)
}

// clearInWith is clearIn; fresh: all was read for it, not at the round's
// start. Before it stops anything (a DevPod whose time is up, a job in the
// way) on rows read at the start, it reads them afresh and judges again: a
// reservation cancelled meanwhile clears no one.
func (s *Server) clearInWith(ctx context.Context, cluster string, all []devpodv1alpha1.NodeReservation, now time.Time, fresh bool) {
	cc := s.clientsOf(cluster)
	if cc == nil {
		return // away: done when it is back
	}
	notice := s.Reservations.ClearNotice
	// only reservations made since they hold shares clear anyone (one made
	// before was a permit, and its holder never asked for that)
	byNode := map[string][]*devpodv1alpha1.NodeReservation{}
	for i := range all {
		if nr := &all[i]; nr.Spec.Cluster == cluster && nr.Annotations[devpodv1alpha1.ClearsAnnotation] == "true" {
			byNode[nr.Spec.Node] = append(byNode[nr.Spec.Node], nr)
		}
	}
	on, stopped, err := s.devPodsOn(ctx, cc)
	if err != nil {
		slog.Warn("reservation_clear", "cluster", cluster, "err", err)
		return
	}
	// queue jobs' ranks: whether their job may be stopped
	jobs := s.jobsByID(ctx)
	for _, ps := range on {
		for i := range ps {
			if ps[i].Job != nil {
				if j := jobs[ps[i].Job.ID]; j != nil && jobIn(j, cluster) && isRankOf(ps[i].DP, j) {
					ps[i].Job.Preemptible = j.Spec.Preemptible
				} else {
					ps[i].Job = nil // its job is gone (or it is none of its): as any DevPod
				}
			}
		}
	}
	stillMarked := false
	// stopped (by its owner, after the notice): the mark goes with it
	for _, dp := range stopped {
		if !s.unmarkClearing(ctx, cc, dp) {
			stillMarked = true
		}
	}
	type mark struct {
		at    time.Time
		forID string
	}
	want := map[string]mark{}     // by DevPod name
	requeue := map[string]bool{}  // preemptible jobs in the way, by id
	hold := map[string]bool{}     // on a machine not judged now: left as they are
	others := s.othersOn(cluster) // what other workloads hold, by machine
	for node, rs := range byNode {
		var moments []time.Time
		for _, nr := range rs {
			start := nr.Spec.Start.Time
			switch {
			case !start.Before(overAt(nr)):
			case inForce(nr, now):
				moments = append(moments, now)
			case start.After(now) && !start.After(now.Add(notice)):
				moments = append(moments, start)
			}
		}
		if len(moments) == 0 || len(on[node]) == 0 {
			continue
		}
		var n corev1.Node
		if err := cc.Client.Get(ctx, types.NamespacedName{Name: node}, &n); err != nil || n.Labels[devpodv1alpha1.ReservableNodeLabel] != "true" {
			continue
		}
		slices.SortFunc(moments, func(a, b time.Time) int { return a.Compare(b) })
		moments = slices.Compact(moments)
		c, left := capacityOf(&n), slices.Clone(on[node])
		// not ready, or reporting less than its reservations hold (a device
		// plugin restarting): what it has is not known — nobody is marked or
		// hibernated there until it is back
		// (reservations may overlap past what a machine has, so their sum
		// says nothing: it is one reservation alone holding more than the
		// machine reports that tells of a machine reporting less)
		if !readyOrUnknown(&n) || slices.ContainsFunc(rs, func(nr *devpodv1alpha1.NodeReservation) bool {
			return slices.ContainsFunc(moments, func(t time.Time) bool { return inForce(nr, t) }) && !reservedOf(nr, c).fits(c)
		}) {
			for _, p := range on[node] {
				hold[p.DP.Name] = true
			}
			continue
		}
		lim := s.limiting(rs) // rs, but in a console with modes
		for _, t := range moments {
			id := clearedFor(lim, t)
			victims := toClear(c, rs, left, others[node], t)
			if len(lim) != len(rs) {
				// queue jobs yield to every reservation; interactive DevPods
				// only to those that cap them
				for _, p := range victims {
					if p.Job != nil {
						requeue[p.Job.ID] = true
						left = slices.DeleteFunc(left, func(q placed) bool { return q.Job != nil && q.Job.ID == p.Job.ID })
					}
				}
				victims = nil
				if id != "" {
					victims = toClear(c, lim, left, others[node], t)
				}
			}
			for _, p := range victims {
				if p.Job != nil {
					// a preemptible job's rank: its job stops at once and waits again
					requeue[p.Job.ID] = true
					left = slices.DeleteFunc(left, func(q placed) bool { return q.Job != nil && q.Job.ID == p.Job.ID })
					continue
				}
				// cleared for the reservation it was marked for, while that
				// one is in force then
				forID := id
				if was := p.DP.Annotations[devpodv1alpha1.ClearForAnnotation]; was != "" && slices.ContainsFunc(lim, func(nr *devpodv1alpha1.NodeReservation) bool { return nr.Name == was && inForce(nr, t) }) {
					forID = was
				}
				want[p.DP.Name] = mark{at: later(t, now.Add(notice)), forID: forID}
				left = slices.DeleteFunc(left, func(q placed) bool { return q.DP.Name == p.DP.Name })
			}
		}
	}
	if !fresh && (len(requeue) > 0 || dueToClear(on, want, hold, now)) {
		rows, err := s.nodeReservations(readReservationsAfresh(ctx))
		if knownIn(err, cluster) != nil {
			slog.Warn("reservation_clear", "cluster", cluster, "err", err)
			s.clearMarked.Store(cluster, true) // not known now: nothing stopped, looked at again next round
			return
		}
		s.clearInWith(ctx, cluster, rows, now, true)
		return
	}
	for id := range requeue {
		if j := jobs[id]; j != nil {
			s.stopForOthers(ctx, cc, j, reasonPreempted)
		}
	}
	cleared := map[string][]string{} // by reservation
	for _, ps := range on {
		for _, p := range ps {
			dp := p.DP
			atText, has := dp.Annotations[devpodv1alpha1.ClearAtAnnotation]
			forID := dp.Annotations[devpodv1alpha1.ClearForAnnotation]
			if hold[dp.Name] {
				if has || forID != "" {
					stillMarked = true
				}
				continue
			}
			if p.Job != nil && requeue[p.Job.ID] {
				continue // gone with its job
			}
			m, listed := want[dp.Name]
			if !listed {
				if (has || forID != "") && !s.unmarkClearing(ctx, cc, dp) {
					stillMarked = true
				}
				continue
			}
			at, err := time.Parse(time.RFC3339, atText)
			switch {
			case !has || err != nil:
				// not told yet: the notice
				s.markClearing(ctx, cc, dp, m.at, m.forID)
				stillMarked = true
			case now.Before(at):
				// told: the time stands (another reservation starting meanwhile
				// does not put it off); only what it is for may change
				if forID != m.forID {
					s.markClearing(ctx, cc, dp, at, m.forID)
				}
				stillMarked = true
			case s.hibernateFor(ctx, cc, dp, "reservation/"+m.forID):
				cleared[m.forID] = append(cleared[m.forID], dp.Name)
			default:
				stillMarked = true
			}
		}
	}
	if stillMarked {
		s.clearMarked.Store(cluster, true)
	} else {
		s.clearMarked.Delete(cluster)
	}
	for id, names := range cleared {
		i := slices.IndexFunc(all, func(nr devpodv1alpha1.NodeReservation) bool { return nr.Name == id })
		if i < 0 {
			continue
		}
		if m := s.rowMode(&all[i]); m != nil {
			if err := m.Cleared(ctx, &all[i], names); err != nil {
				slog.Warn("reservation_cleared", "mode", m.Name(), "reservation", id, "err", err)
			}
		}
	}
}

// dueToClear: some DevPod of on is to be hibernated now — wanted cleared,
// told, its time up.
func dueToClear[M any](on map[string][]placed, want map[string]M, hold map[string]bool, now time.Time) bool {
	for _, ps := range on {
		for _, p := range ps {
			dp := p.DP
			if _, listed := want[dp.Name]; !listed || hold[dp.Name] || (p.Job != nil) {
				continue
			}
			at, err := time.Parse(time.RFC3339, dp.Annotations[devpodv1alpha1.ClearAtAnnotation])
			if err == nil && !now.Before(at) {
				return true
			}
		}
	}
	return false
}

// readyOrUnknown: n says it is Ready, or says nothing either way.
func readyOrUnknown(n *corev1.Node) bool {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return true
}

// markClearing notes on dp when it is to be hibernated, and for which
// reservation; false when it could not.
func (s *Server) markClearing(ctx context.Context, cc *clusters.ClusterClients, dp *devpodv1alpha1.DevPod, at time.Time, forID string) bool {
	return s.setClearMark(ctx, cc, dp, map[string]any{devpodv1alpha1.ClearAtAnnotation: at.UTC().Format(time.RFC3339), devpodv1alpha1.ClearForAnnotation: forID})
}

// unmarkClearing takes dp's mark off.
func (s *Server) unmarkClearing(ctx context.Context, cc *clusters.ClusterClients, dp *devpodv1alpha1.DevPod) bool {
	return s.setClearMark(ctx, cc, dp, map[string]any{devpodv1alpha1.ClearAtAnnotation: nil, devpodv1alpha1.ClearForAnnotation: nil})
}

// setClearMark merges anns (nil: remove) into dp's annotations — the metadata
// only: nothing about how it runs changes.
func (s *Server) setClearMark(ctx context.Context, cc *clusters.ClusterClients, dp *devpodv1alpha1.DevPod, anns map[string]any) bool {
	patch, _ := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": anns}})
	if err := cc.Client.Patch(ctx, dp, client.RawPatch(types.MergePatchType, patch)); err != nil {
		slog.Warn("reservation_clear_mark", "cluster", cc.Name, "devpod", dp.Name, "err", err)
		return false
	}
	slog.Info("reservation_clear_mark", "cluster", cc.Name, "devpod", dp.Name, "owner", dp.Spec.Owner, "mark", anns)
	return true
}

// covered: does user hold a reservation of cluster's node covering t?
func covered(all []devpodv1alpha1.NodeReservation, cluster, node, user string, t time.Time) bool {
	for i := range all {
		nr := &all[i]
		if nr.Spec.Cluster == cluster && nr.Spec.Node == node && nr.Spec.User == user && !t.Before(nr.Spec.Start.Time) && t.Before(overAt(nr)) {
			return true
		}
	}
	return false
}

// continued keeps the oldest running DevPods that fit a following
// partial booking. A smaller or CPU-only booking must not extend an
// earlier permit for resources it no longer covers.
func (s *Server) continued(node *corev1.Node, all []devpodv1alpha1.NodeReservation, previous *devpodv1alpha1.NodeReservation, on []placed, now time.Time) func(string) bool {
	old := previous.Spec
	for i := range all {
		r := &all[i]
		if r.Spec.User != old.User || r.Spec.Node != old.Node || r.Spec.Cluster != old.Cluster || !inForce(r, now) {
			continue
		}
		sm := s.partialMode(r)
		if sm == nil {
			return func(string) bool { return true }
		}
		memoryMiB := sm.PartialMemoryMiB(node, r)
		keep := map[string]bool{}
		var others []devpodv1alpha1.DevPod
		ordered := slices.Clone(on)
		slices.SortFunc(ordered, func(a, b placed) int {
			if cmp := a.Since.Compare(b.Since); cmp != 0 {
				return cmp
			}
			return strings.Compare(a.DP.Name, b.DP.Name)
		})
		for _, p := range ordered {
			dp := p.DP
			if p.Job != nil || dp.Spec.Owner != old.User || dp.Spec.Pod == nil {
				continue
			}
			// A running container without limits cannot be capped without a restart.
			candidate := dp.DeepCopy()
			if limitToShare(&r.Spec, memoryMiB, candidate, others, nil) != nil || !equality.Semantic.DeepEqual(candidate.Spec.Pod, dp.Spec.Pod) {
				continue
			}
			keep[dp.Name] = true
			others = append(others, *dp)
		}
		return func(name string) bool { return keep[name] }
	}
	return func(string) bool { return false }
}

// endInWith carries out the end of cluster's reservations rs (all: the
// others, that may still cover their holder), recording each end through
// record (the mode's End). An end not carried out in full — the machine,
// the rules or a hibernation could not be had — is not marked done: the
// next round tries it again.
func (s *Server) endInWith(ctx context.Context, cluster string, rs []*devpodv1alpha1.NodeReservation, all []devpodv1alpha1.NodeReservation, now time.Time, record func(nr *devpodv1alpha1.NodeReservation, names []string, done bool)) {
	cc := s.clientsOf(cluster)
	if cc == nil {
		return // away: done when it is back
	}
	on, err := s.devPodsByNode(ctx, cc)
	if err != nil {
		slog.Warn("reservations", "cluster", cluster, "err", err)
		return
	}
	for _, nr := range rs {
		var names []string
		done := true
		if nr.Spec.Start.Time.Before(overAt(nr)) && len(on[nr.Spec.Node]) > 0 { // it was in force, and someone is there
			var node corev1.Node
			if err := cc.Client.Get(ctx, types.NamespacedName{Name: nr.Spec.Node}, &node); err != nil && !apierrors.IsNotFound(err) {
				slog.Warn("reservation_end", "reservation", nr.Name, "err", err)
				continue
			}
			keep := s.continued(&node, all, nr, on[nr.Spec.Node], now)
			for _, p := range on[nr.Spec.Node] {
				dp := p.DP
				// a queue job's rank runs outside reservations: their end is
				// nothing to it
				if p.Job != nil || dp.Spec.Owner != nr.Spec.User || keep(dp.Name) {
					continue
				}
				d, admin, err := s.decide(boundCtx(ctx, dp), dp.Spec.Owner, cluster, access.Node{Name: nr.Spec.Node, Labels: node.Labels})
				switch {
				case err != nil:
					slog.Warn("reservation_end", "reservation", nr.Name, "devpod", dp.Name, "err", err)
					done = false
				case admin || !d.NeedsReservation:
					// the rules let them in without one
				case s.hibernateFor(ctx, cc, dp, "reservation-end/"+nr.Name):
					names = append(names, dp.Name)
				default:
					done = false
				}
			}
		}
		record(nr, names, done)
	}
}

// devPodsByNode: a cluster's running DevPods by the node they are on —
// where their Pod is, or, not placed yet, where they are pinned — with
// what they take and since when (their Pod's, else their own).
func (s *Server) devPodsByNode(ctx context.Context, cc *clusters.ClusterClients) (map[string][]placed, error) {
	on, _, err := s.devPodsOn(ctx, cc)
	return on, err
}

// devPodsOn: devPodsByNode, and the stopped DevPods still marked to be
// cleared.
func (s *Server) devPodsOn(ctx context.Context, cc *clusters.ClusterClients) (map[string][]placed, []*devpodv1alpha1.DevPod, error) {
	var dps devpodv1alpha1.DevPodList
	if err := cc.Client.List(ctx, &dps, client.InNamespace(s.NS)); err != nil {
		return nil, nil, err
	}
	var pods corev1.PodList
	if err := cc.Client.List(ctx, &pods, client.InNamespace(s.NS)); err != nil {
		return nil, nil, err
	}
	podOf := map[string]*corev1.Pod{}
	for i := range pods.Items {
		podOf[pods.Items[i].Name] = &pods.Items[i]
	}
	out, admins := map[string][]placed{}, map[string]bool{}
	var stopped []*devpodv1alpha1.DevPod
	for i := range dps.Items {
		dp := &dps.Items[i]
		if !dp.Spec.Running || !dp.DeletionTimestamp.IsZero() {
			if _, marked := dp.Annotations[devpodv1alpha1.ClearAtAnnotation]; marked && dp.DeletionTimestamp.IsZero() {
				stopped = append(stopped, dp)
			}
			continue
		}
		p := placed{DP: dp, Since: dp.CreationTimestamp.Time}
		if rankShaped(dp) {
			p.Job = &jobRef{ID: dp.Spec.Job.Name}
		} else if pinnedNode(dp) != "" {
			// an operator's pin (who is an admin is asked once an owner)
			is, seen := admins[dp.Spec.Owner]
			if !seen {
				is = s.ownerIsAdmin(ctx, dp.Spec.Owner)
				admins[dp.Spec.Owner] = is
			}
			p.Fixed = operatorPin(dp, is)
		}
		if dp.Spec.Pod != nil {
			p.Ask = askOfPod(&dp.Spec.Pod.Spec)
		}
		node := ""
		// a Pod that has finished (evicted, done) holds nothing
		if pod := podOf[render.PodName(dp)]; pod != nil && pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed {
			// what holds the machine is its Pod, as it was made
			node, p.Since, p.Ask = pod.Spec.NodeName, pod.CreationTimestamp.Time, askOfPod(&pod.Spec)
		}
		if node == "" {
			node = pinnedNode(dp)
		}
		if node != "" {
			out[node] = append(out[node], p)
		}
	}
	return out, stopped, nil
}

// hibernateFor stops dp on behalf of a reservation (by, which the web
// reads to say why); false when it could not.
func (s *Server) hibernateFor(ctx context.Context, cc *clusters.ClusterClients, dp *devpodv1alpha1.DevPod, by string) bool {
	ev := systemEvent("system:reservation")
	ev.Reason = by
	return s.hibernateWith(ctx, cc, dp, by, ev)
}

// hibernateWith stops dp as by (which the web reads to say why), and
// records it as ev says; false when it could not.
func (s *Server) hibernateWith(ctx context.Context, cc *clusters.ClusterClients, dp *devpodv1alpha1.DevPod, by string, ev store.EventRow) bool {
	before := dp.DeepCopy()
	dp.Spec.Running = false
	if dp.Annotations == nil {
		dp.Annotations = map[string]string{}
	}
	dp.Annotations[devpodv1alpha1.HibernatedByAnnotation] = by
	delete(dp.Annotations, devpodv1alpha1.ClearAtAnnotation)
	delete(dp.Annotations, devpodv1alpha1.ClearForAnnotation)
	if err := cc.Client.Patch(ctx, dp, client.MergeFrom(before)); err != nil {
		slog.Warn("reservation_hibernate", "cluster", cc.Name, "devpod", dp.Name, "by", by, "err", err)
		return false
	}
	slog.Info("reservation_hibernate", "cluster", cc.Name, "devpod", dp.Name, "owner", dp.Spec.Owner, "by", by)
	s.recordDevPod(ctx, cc.Name, ev, dp, "hibernate", "")
	return true
}

// knownClusters: the console's clusters ("" alone, in a console of one).
func (s *Server) knownClusters(ctx context.Context) []string {
	if s.Clusters == nil {
		return []string{""}
	}
	return s.clusterNames(ctx)
}

// sweepClosed stamps cluster's reservable machines as seen so, and on a
// machine stamped but reservable no more — closed, by the console's
// switch or its label taken off by hand — ends what relied on it being
// reservable (closeMachine), then takes the stamp off. A machine never
// stamped (a Node made anew, or unlabelled before the console looked) is
// not closed; nor is anything done in a cluster whose machines cannot be
// read.
func (s *Server) sweepClosed(ctx context.Context, cluster string, all []devpodv1alpha1.NodeReservation, now time.Time) {
	cc := s.clientsOf(cluster)
	if cc == nil {
		return // away: done when it is back
	}
	ctx = s.in(ctx, cc)
	var nodes corev1.NodeList
	if err := cc.Client.List(ctx, &nodes); err != nil {
		slog.Warn("machine_sweep", "cluster", cluster, "err", err)
		return
	}
	for i := range nodes.Items {
		n := &nodes.Items[i]
		reservable := n.Labels[devpodv1alpha1.ReservableNodeLabel] == "true"
		_, seen := n.Annotations[devpodv1alpha1.ReservableSeenAnnotation]
		switch {
		case reservable && !seen:
			s.annotateNode(ctx, cc, n.Name, map[string]any{devpodv1alpha1.ReservableSeenAnnotation: "true"})
		case !reservable && seen:
			if s.closeMachine(ctx, cc, cluster, n, all, now) &&
				s.annotateNode(ctx, cc, n.Name, map[string]any{devpodv1alpha1.ReservableSeenAnnotation: nil, devpodv1alpha1.ClosedByAnnotation: nil}) {
				s.closedSaid.Delete(cluster + "/" + n.Name)
			}
		}
	}
}

// annotateNode merges ann into the annotations of the machine name (a
// null takes one off); false when it could not.
func (s *Server) annotateNode(ctx context.Context, cc *clusters.ClusterClients, name string, ann map[string]any) bool {
	patch, _ := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": ann}})
	if err := cc.Client.Patch(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}}, client.RawPatch(types.MergePatchType, patch)); err != nil {
		slog.Warn("node_annotate", "node", name, "err", err)
		return false
	}
	return true
}

// closeMachine ends what relied on n being reservable, n closed: its
// reservations not over are cancelled; queue jobs with a rank there stop
// (waiting again, or ended, as each was submitted); a DevPod there whose
// owner may have the machine only under a reservation (or not at all) is
// hibernated — one whose owner may use it anyway runs on. True when all
// of it was done (else the next round tries again).
func (s *Server) closeMachine(ctx context.Context, cc *clusters.ClusterClients, cluster string, n *corev1.Node, all []devpodv1alpha1.NodeReservation, now time.Time) bool {
	closer := n.Annotations[devpodv1alpha1.ClosedByAnnotation]
	if closer == "" {
		closer = "system:label-removed"
	}
	done := true
	var cancelled, stopped, hibernated []string
	for i := range all {
		nr := &all[i]
		if nr.Spec.Cluster != cluster || nr.Spec.Node != n.Name || !now.Before(overAt(nr)) {
			continue
		}
		if err := s.releaseRow(ctx, nr, "machine-closed"); err != nil {
			slog.Warn("machine_closed_reservation", "node", n.Name, "reservation", nr.Name, "err", err)
			done = false
			continue
		}
		cancelled = append(cancelled, nr.Name)
	}
	on, _, err := s.devPodsOn(ctx, cc)
	if err != nil {
		slog.Warn("machine_closed", "node", n.Name, "err", err)
		return false
	}
	jobs := s.jobsByID(ctx)
	owners := map[string]*ownerAccessOf{}
	ev := store.EventRow{Actor: closer, Via: "system", Reason: "machine-closed"}
	for _, p := range on[n.Name] {
		if p.Job != nil {
			if j := jobs[p.Job.ID]; j != nil && jobIn(j, cluster) && isRankOf(p.DP, j) {
				if (j.Status.Phase == devpodv1alpha1.JobStarting || j.Status.Phase == devpodv1alpha1.JobRunning) && !slices.Contains(stopped, j.Name) {
					s.stopForOthers(ctx, cc, j, reasonMachineClosed)
					stopped = append(stopped, j.Name)
				}
				continue
			}
		}
		owner := p.DP.Spec.Owner
		key := owner + "\x00" + boundOf(p.DP) // what a token made: inside its rules
		oa, seen := owners[key]
		if !seen {
			if oa, err = s.ownerAccess(boundCtx(ctx, p.DP), owner); err != nil {
				slog.Warn("machine_closed_access", "owner", owner, "err", err)
			}
			owners[key] = oa
		}
		if oa == nil {
			done = false // what the owner may cannot be told now
			continue
		}
		if d, admin := oa.decide(cluster, access.Node{Name: n.Name, Labels: n.Labels}); admin || (d.Allow && !d.ReadOnly && !d.NeedsReservation) {
			continue
		}
		if !s.hibernateWith(ctx, cc, p.DP, "machine-closed", ev) {
			done = false
			continue
		}
		hibernated = append(hibernated, p.DP.Name)
	}
	if !done {
		return false
	}
	var detail []string
	for _, part := range []struct {
		what  string
		names []string
	}{{"reservations cancelled", cancelled}, {"jobs stopped", stopped}, {"DevPods hibernated", hibernated}} {
		if len(part.names) > 0 {
			detail = append(detail, part.what+": "+strings.Join(part.names, ","))
		}
	}
	// once: a stamp that could not be taken off brings it here again
	if _, said := s.closedSaid.LoadOrStore(cluster+"/"+n.Name, true); !said {
		s.recordMachine(ctx, s.clusterLabel(cc), store.EventRow{Actor: closer, Via: "system"}, n.Name, "closed", strings.Join(detail, "; "))
		slog.Info("machine_closed", "cluster", cluster, "node", n.Name, "by", closer, "reservations", cancelled, "jobs", stopped, "devpods", hibernated)
	}
	return true
}
