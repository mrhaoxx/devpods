// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"fmt"
	"net/http"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/types"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/access"
	"github.com/mrhaoxx/devpod/internal/gpures"
)

// Where a DevPod may run (access control design §5–§7), judged for its
// owner — never the one acting: a DevPod pinned to a machine must fit
// there; one that is not, and that the rules restrict at all, carries the
// console's "only on these machines" — those of its cluster it fits now
// (access.SetAllowed). A machine that joins later is closed to it until it
// is placed again (a start, a redeploy, an edit that remakes its Pod).

// judge is the access rules as they apply to one owner in ctx's cluster,
// read once for the many machines of a cluster.
type judge struct {
	admin    bool
	policy   *access.Policy
	owner    string
	groups   map[string]bool
	cluster  string
	reserved map[string]bool // machines the owner holds a reservation of now
	cpuOnly  map[string]bool // machines with only a full CPU booking in Credit mode
}

// judgeFor: owner's judge for a start on a request — in a cluster of a
// mode whose rows are a cache, the owner's own rows read from the mode
// (ownPermits): a booking just made is a permit at once.
func (s *Server) judgeFor(ctx context.Context, owner string) (*judge, error) {
	return s.judgeWith(ctx, owner, true)
}

// sightJudge is judgeFor by the rows as read (no ownPermits): for what is
// only shown (others' reservations, a job's wait, the admins' access
// check) and for the queue's rounds, which see a booking at the next round
// once the cache has it.
func (s *Server) sightJudge(ctx context.Context, owner string) (*judge, error) {
	return s.judgeWith(ctx, owner, false)
}

func (s *Server) judgeWith(ctx context.Context, owner string, own bool) (*judge, error) {
	j := &judge{owner: owner, cluster: s.resCluster(ctx)}
	// an admin's rules are none, but their reservations are theirs too
	if j.admin = s.ownerIsAdmin(ctx, owner); !j.admin {
		var err error
		if j.policy, j.groups, err = s.accessFor(ctx, owner); err != nil {
			return nil, err
		}
	}
	j.reserved = map[string]bool{}
	if s.Reservations != nil {
		now := s.Reservations.Clock()
		all, err := s.nodeReservations(ctx)
		if err := knownIn(err, j.cluster); err != nil {
			return nil, err
		}
		for i := range all {
			nr := &all[i]
			if nr.Spec.Cluster == j.cluster && nr.Spec.User == owner && !now.Before(nr.Spec.Start.Time) && now.Before(overAt(nr)) {
				j.reserved[nr.Spec.Node] = true
			}
		}
		// in a cluster of a reservation mode, the owner's own bookings as
		// the mode has them: one just made is a permit at once
		if own {
			if err := s.ownPermits(ctx, j, now); err != nil {
				return nil, err
			}
		}
	}
	return j, nil
}

// on: the decision for a machine (allow-all for an admin).
func (j *judge) on(n *corev1.Node) access.Decision {
	if j.admin {
		return access.Decision{AccessEffect: devpodv1alpha1.DefaultAccessEffect(), Rule: -1}
	}
	return j.policy.Decide(j.owner, j.groups, j.cluster, access.Node{Name: n.Name, Labels: n.Labels})
}

// refusal: why the owner may not have a DevPod with needs on n (nil: may).
// forRun adds the reservation the rule may ask for.
func (j *judge) refusal(n *corev1.Node, needs *access.Needs, forRun bool) *serverErr {
	if j.admin {
		return nil
	}
	d := j.on(n)
	if !d.Allow {
		return &serverErr{http.StatusForbidden, "ACL_DENIED", fmt.Sprintf("%s may not use node %s", j.owner, n.Name), map[string]any{"node": n.Name, "rule": d.Rule}}
	}
	if d.ReadOnly {
		return &serverErr{http.StatusForbidden, "READ_ONLY", fmt.Sprintf("node %s is read-only to %s: they may see it, not use it", n.Name, j.owner), map[string]any{"node": n.Name, "rule": d.Rule}}
	}
	if forRun && d.NeedsReservation && !j.reserved[n.Name] {
		return &serverErr{http.StatusConflict, "RESERVATION_REQUIRED", fmt.Sprintf("node %s may be used only under a reservation of %s's: reserve it first", n.Name, j.owner), map[string]any{"node": n.Name, "rule": d.Rule}}
	}
	if needs != nil {
		if r := d.Admits(*needs); r != nil {
			return &serverErr{http.StatusForbidden, r.Code, r.Message, map[string]any{"node": n.Name, "rule": d.Rule}}
		}
	}
	return nil
}

// nodeErr: may owner's DevPod be on node of ctx's cluster? forRun adds
// the reservation requirement. A node that does not exist is not this
// rule's to say.
func (s *Server) nodeErr(ctx context.Context, owner, node string, forRun bool) *serverErr {
	var n corev1.Node
	if err := s.kc(ctx).Client.Get(ctx, types.NamespacedName{Name: node}, &n); err != nil {
		return nil
	}
	j, err := s.judgeFor(ctx, owner)
	if err != nil {
		return &serverErr{http.StatusInternalServerError, "INTERNAL", err.Error(), nil}
	}
	return j.refusal(&n, nil, forRun)
}

// operatorPin: dp is an admin's own, pinned to its machine by hand (not by
// the queue), and no job's rank — the operator's: the machine is theirs to
// put a container on, whatever is reserved there (the user, 2026-12-01: a
// debugging or a maintenance container). It starts at once (admitStart),
// is not held to reservations (placeDevPod) and no reservation clears it
// (placed.Fixed).
func operatorPin(dp *devpodv1alpha1.DevPod, ownerIsAdmin bool) bool {
	_, _, auto := autoPin(dp)
	return ownerIsAdmin && dp.Spec.Job == nil && pinnedNode(dp) != "" && !auto
}

// placeDevPod is for a DevPod about to run with its Pod (re)created:
// pinned, it must fit its machine; not pinned, it is unrestricted (no
// allow-list) or gets the machines it fits as its allow-list, and needs
// at least one. A machine
// the rules open to the owner only under a reservation is used by pinning
// to it, never by the scheduler's choice, reservation held or not: an
// unpinned DevPod may still be pending when the reservation ends, or have
// its Pod remade later, and would then land there with nothing to end it.
// On a reservable machine a DevPod also gets only the room reservations
// leave it (reservation_capacity.go): pinned, it is refused without; not
// pinned, a machine whose reservations now leave none is left out of its
// allow-list — an admin's or an unrestricted owner's too, which then get
// an allow-list they otherwise would not. An admin's pinned DevPod alone
// is not held to reservations.
func (s *Server) placeDevPod(ctx context.Context, dp *devpodv1alpha1.DevPod) *serverErr {
	if dp.Spec.Pod == nil {
		return nil
	}
	ctx = boundCtx(ctx, dp)
	// about to run with its Pod made anew: its cluster's environment as it
	// is now
	setClusterEnv(dp, s.clusterEnvOf(ctx, s.resCluster(ctx)))
	j, err := s.judgeFor(ctx, dp.Spec.Owner)
	if err != nil {
		return &serverErr{http.StatusInternalServerError, "INTERNAL", err.Error(), nil}
	}
	needs := needsOf(dp)
	ask := askOfPod(&dp.Spec.Pod.Spec)
	checkGPU := dp.Spec.Job == nil && len(j.cpuOnly) > 0 && gpures.Count(QuotaCompute(&dp.Spec.Pod.Spec)) > 0
	if node := pinnedNode(dp); node != "" {
		access.SetAllowed(dp, nil)
		var n corev1.Node
		if err := s.kc(ctx).Client.Get(ctx, types.NamespacedName{Name: node}, &n); err != nil {
			return badRequest("node %q not found", node)
		}
		if e := j.refusal(&n, &needs, true); e != nil {
			return e
		}
		if checkGPU && j.cpuOnly[node] {
			return cpuOnlyError(node)
		}
		if operatorPin(dp, j.admin) {
			return nil
		}
		// what is reserved there is held to by everyone else: it is room,
		// not access
		rm, err := s.roomsIn(ctx, []corev1.Node{n})
		if err != nil {
			return &serverErr{http.StatusServiceUnavailable, "CLUSTER_UNAVAILABLE", err.Error(), nil}
		}
		return rm.refusal(&n, dp.Spec.Owner, !j.admin && j.on(&n).NeedsReservation, dp.Name, ask)
	}
	var nodes corev1.NodeList
	if err := s.kc(ctx).Client.List(ctx, &nodes); err != nil {
		return &serverErr{http.StatusServiceUnavailable, "CLUSTER_UNAVAILABLE", err.Error(), nil}
	}
	rm, err := s.roomsIn(ctx, nodes.Items)
	if err != nil {
		return &serverErr{http.StatusServiceUnavailable, "CLUSTER_UNAVAILABLE", err.Error(), nil}
	}
	// full: a reservable machine whose reservations now leave no room for
	// it (one nobody holds is left to the scheduler, as before)
	full := func(n *corev1.Node) *serverErr {
		if checkGPU && j.cpuOnly[n.Name] {
			return cpuOnlyError(n.Name)
		}
		if !rm.reservedNow(n.Name) {
			return nil
		}
		return rm.refusal(n, dp.Spec.Owner, false, dp.Name, ask)
	}
	if j.admin || j.policy.Unrestricted(j.owner, j.groups, j.cluster, needs) {
		// anywhere — but where it does not fit beside the reservations
		var in []string
		var why *serverErr
		for i := range nodes.Items {
			if e := full(&nodes.Items[i]); e != nil {
				if why == nil {
					why = e
				}
				continue
			}
			in = append(in, nodes.Items[i].Name)
		}
		switch {
		case why == nil:
			access.SetAllowed(dp, nil)
		case len(in) == 0:
			return noRoomAnywhere(dp)
		default:
			access.SetAllowed(dp, in)
		}
		return nil
	}
	var in []string
	var why *serverErr // the refusal of a machine the owner may use at all
	for i := range nodes.Items {
		n := &nodes.Items[i]
		e := j.refusal(n, &needs, true)
		if d := j.on(n); e == nil && d.NeedsReservation {
			e = &serverErr{http.StatusConflict, "RESERVATION_REQUIRED", fmt.Sprintf("node %s may be used under a reservation only by pinning the DevPod to it", n.Name), map[string]any{"node": n.Name, "rule": d.Rule}}
		}
		if e == nil {
			e = full(n)
		}
		if e == nil {
			in = append(in, n.Name)
			continue
		}
		if why == nil && e.Code != "ACL_DENIED" {
			why = e
		}
	}
	// restricted, it runs only where it fits: none, not at all
	if len(in) == 0 {
		if why != nil {
			return &serverErr{why.status, why.Code, fmt.Sprintf("no machine in this cluster takes this DevPod of %s's: %s", dp.Spec.Owner, why.Message), why.Detail}
		}
		return &serverErr{http.StatusForbidden, "ACL_DENIED", fmt.Sprintf("there is no machine in this cluster %s may use for this DevPod", dp.Spec.Owner), nil}
	}
	access.SetAllowed(dp, in)
	return nil
}

// noRoomAnywhere: every machine dp could run on is held by reservations.
func noRoomAnywhere(dp *devpodv1alpha1.DevPod) *serverErr {
	return &serverErr{http.StatusConflict, "NO_ROOM", fmt.Sprintf("no machine in this cluster has room for this DevPod of %s's outside reservations", dp.Spec.Owner), nil}
}

// accessOf: what a node is to the caller in the node choices — "ok",
// "reservation" (needs one they do not hold now), "view" (read-only to
// them: seen, not used) or "denied".
func (j *judge) accessOf(n *corev1.Node) (string, access.Decision) {
	d := j.on(n)
	switch {
	case !d.Allow:
		return "denied", d
	case d.ReadOnly && !j.admin:
		return "view", d
	case d.NeedsReservation && !j.admin && !j.reserved[n.Name]:
		return "reservation", d
	}
	return "ok", d
}

// remakesPod: after's Pod is made anew from what it says — its pod spec,
// shell, home, or the cluster's environment (which fills what it mounts) —
// so it is judged, and its cluster's environment put in, again.
func remakesPod(before, after *devpodv1alpha1.DevPod) bool {
	return !equality.Semantic.DeepEqual(before.Spec.Pod, after.Spec.Pod) || before.Spec.Shell != after.Spec.Shell ||
		before.Spec.Home != after.Spec.Home || before.Spec.ClusterEnv != after.Spec.ClusterEnv
}

// placeOnChange applies the access rules to a change of a DevPod: running
// and started, moved, or with its Pod's spec changed → placeDevPod;
// stopped and moved to a machine → nodeErr (no reservation needed yet).
// Nothing else is checked: a running DevPod edited in what does not
// remake its Pod keeps its spec as it is.
func (s *Server) placeOnChange(ctx context.Context, before, dp *devpodv1alpha1.DevPod) *serverErr {
	ctx = boundCtx(ctx, dp)
	moved := pinnedNode(dp) != pinnedNode(before)
	remade := remakesPod(before, dp)
	switch {
	case dp.Spec.Running && before.Spec.Running && remade && !moved:
		if e := s.fitsWhereItIs(ctx, before, dp); e != nil {
			return e
		}
		return s.placeDevPod(ctx, dp)
	case dp.Spec.Running && (!before.Spec.Running || moved || remade):
		return s.placeDevPod(ctx, dp)
	case !dp.Spec.Running && moved && pinnedNode(dp) != "":
		return s.nodeErr(ctx, dp.Spec.Owner, pinnedNode(dp), false)
	}
	return nil
}
