// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	resourcehelper "k8s.io/component-helpers/resource"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/agent"
	"github.com/mrhaoxx/devpod/internal/gpures"
)

// Reservations hold shares (design 2026-11-26, reservations v2): a
// reservation is some of a reservable machine's cards and cores, or all
// of it. Reservations may overlap past what the machine has (the user,
// 2026-12-01): a share is leave to use that much — whether the cards are
// free this moment is the scheduler's to say. What reservations hold
// together is never counted for more than the machine (held): where they
// cover it, it is closed to who holds none. This is the arithmetic of it
// — what is held when, what is free, who is in a reservation's way.
// Memory is not counted.

// amount: GPU cards and CPU millicores.
type amount struct{ GPU, CPU int64 }

func (a amount) add(b amount) amount { return amount{a.GPU + b.GPU, a.CPU + b.CPU} }
func (a amount) sub(b amount) amount { return amount{a.GPU - b.GPU, a.CPU - b.CPU} }

// fits: neither is more than c's.
func (a amount) fits(c amount) bool { return a.GPU <= c.GPU && a.CPU <= c.CPU }

// fitsAsked: fits where a asks anything (a resource a does not ask for
// is not refused for being short).
func (a amount) fitsAsked(c amount) bool {
	return (a.GPU <= 0 || a.GPU <= c.GPU) && (a.CPU <= 0 || a.CPU <= c.CPU)
}

func (a amount) clamped() amount { return amount{max(a.GPU, 0), max(a.CPU, 0)} }

func higher(a, b amount) amount { return amount{max(a.GPU, b.GPU), max(a.CPU, b.CPU)} }

// coresOf: millicores as cores, without trailing zeros.
func coresOf(m int64) string { return strconv.FormatFloat(float64(m)/1000, 'f', -1, 64) }

func (a amount) String() string {
	var parts []string
	switch {
	case a.GPU == 1:
		parts = append(parts, "1 GPU")
	case a.GPU > 1:
		parts = append(parts, fmt.Sprintf("%d GPUs", a.GPU))
	}
	if a.CPU > 0 || a.GPU <= 0 {
		unit := " cores"
		if a.CPU == 1000 {
			unit = " core"
		}
		parts = append(parts, coresOf(a.CPU)+unit)
	}
	return strings.Join(parts, " + ")
}

// view: as the API says amounts — cards, and cores.
func (a amount) view() map[string]any {
	return map[string]any{"gpu": a.GPU, "cpu": float64(a.CPU) / 1000}
}

// capacityOf: what a machine has to reserve — its allocatable.
func capacityOf(n *corev1.Node) amount {
	return amount{int64(gpures.Count(n.Status.Allocatable)), n.Status.Allocatable.Cpu().MilliValue()}
}

// isWhole: the reservation is the whole machine (neither amount said).
func isWhole(nr *devpodv1alpha1.NodeReservation) bool {
	return nr.Spec.GPU == nil && nr.Spec.CPU == nil
}

// reservedOf: what nr holds of a machine with capacity c — all of it when
// whole; else what it says (an amount it does not say: none).
func reservedOf(nr *devpodv1alpha1.NodeReservation, c amount) amount {
	if isWhole(nr) {
		return c
	}
	var a amount
	if nr.Spec.GPU != nil {
		a.GPU = int64(*nr.Spec.GPU)
	}
	if nr.Spec.CPU != nil {
		a.CPU = nr.Spec.CPU.MilliValue()
	}
	return a
}

// shareText: nr's amounts as ShareAnnotation says them ("" when whole).
func shareText(nr *devpodv1alpha1.NodeReservation) string {
	if isWhole(nr) {
		return ""
	}
	a := reservedOf(nr, amount{})
	return fmt.Sprintf("gpu=%d,cpu=%s", a.GPU, coresOf(a.CPU))
}

// syncShare makes nr's ShareAnnotation say its amounts.
func syncShare(nr *devpodv1alpha1.NodeReservation) {
	if t := shareText(nr); t != "" {
		if nr.Annotations == nil {
			nr.Annotations = map[string]string{}
		}
		nr.Annotations[devpodv1alpha1.ShareAnnotation] = t
		return
	}
	delete(nr.Annotations, devpodv1alpha1.ShareAnnotation)
}

// restoreShare puts back amounts a writer that did not know them dropped:
// a spec without amounts whose ShareAnnotation has them. True when it did.
func restoreShare(nr *devpodv1alpha1.NodeReservation) bool {
	t := nr.Annotations[devpodv1alpha1.ShareAnnotation]
	if t == "" || !isWhole(nr) {
		return false
	}
	var gpu *int32
	var cpu *resource.Quantity
	for _, kv := range strings.Split(t, ",") {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "gpu":
			n, err := strconv.ParseInt(v, 10, 32)
			if err != nil || n < 0 {
				return false
			}
			g := int32(n)
			gpu = &g
		case "cpu":
			q, err := resource.ParseQuantity(v)
			if err != nil {
				return false
			}
			cpu = &q
		}
	}
	if gpu == nil || cpu == nil {
		return false
	}
	nr.Spec.GPU, nr.Spec.CPU = gpu, cpu
	return true
}

// askOfPod: what a Pod takes of a machine, as the scheduler counts it
// (resourcehelper.PodRequests): its containers' together with its native
// sidecars, or an init container's if more; the Pod's own resources
// where it says them. A limit with no request is the request, as the API
// server makes it — GPUs are written as limits.
func askOfPod(spec *corev1.PodSpec) amount {
	p := &corev1.Pod{Spec: *spec.DeepCopy()}
	requestsAsLimits := func(r *corev1.ResourceRequirements) {
		for name, q := range r.Limits {
			if _, ok := r.Requests[name]; !ok {
				if r.Requests == nil {
					r.Requests = corev1.ResourceList{}
				}
				r.Requests[name] = q
			}
		}
	}
	for _, cs := range [][]corev1.Container{p.Spec.Containers, p.Spec.InitContainers} {
		for i := range cs {
			requestsAsLimits(&cs[i].Resources)
		}
	}
	if p.Spec.Resources != nil {
		requestsAsLimits(p.Spec.Resources)
	}
	req := resourcehelper.PodRequests(p, resourcehelper.PodResourcesOptions{})
	cpu := req[corev1.ResourceCPU]
	return amount{int64(gpures.Count(req)), cpu.MilliValue()}
}

// inForce: nr holds its share at t.
func inForce(nr *devpodv1alpha1.NodeReservation, t time.Time) bool {
	return !t.Before(nr.Spec.Start.Time) && t.Before(overAt(nr))
}

// overlaps: nr holds its share at some time in [start, end).
func overlaps(nr *devpodv1alpha1.NodeReservation, start, end time.Time) bool {
	over := overAt(nr)
	return nr.Spec.Start.Time.Before(over) && nr.Spec.Start.Time.Before(end) && start.Before(over)
}

// held: what rs hold of a machine with capacity c at t — never more than
// the machine: reservations may overlap past what it has, and where they
// cover it, it is all held.
func held(rs []*devpodv1alpha1.NodeReservation, c amount, t time.Time) amount {
	var sum amount
	for _, nr := range rs {
		if inForce(nr, t) {
			sum = sum.add(reservedOf(nr, c))
		}
	}
	return amount{GPU: min(sum.GPU, c.GPU), CPU: min(sum.CPU, c.CPU)}
}

// peakIn: the most rs hold together at any time in [from, to) — at from,
// or when one of them starts (a total only grows then).
func peakIn(rs []*devpodv1alpha1.NodeReservation, c amount, from, to time.Time) amount {
	peak := held(rs, c, from)
	for _, nr := range rs {
		if s := nr.Spec.Start.Time; s.After(from) && s.Before(to) {
			peak = higher(peak, held(rs, c, s))
		}
	}
	return peak
}

// fitsIn: a reservation of ask (whole: the whole machine) in [start, end)
// fits beside others — none of them is left short by it.
func fitsIn(others []*devpodv1alpha1.NodeReservation, c, ask amount, whole bool, start, end time.Time) bool {
	if !start.Before(end) {
		return true // no time at all (over before from): nothing to fit
	}
	var over []*devpodv1alpha1.NodeReservation
	var sum amount
	for _, o := range others {
		if overlaps(o, start, end) {
			if isWhole(o) {
				return false
			}
			over = append(over, o)
		}
	}
	if whole && len(over) > 0 {
		return false
	}
	// (their sum uncapped: this asks whether they add up to more than the machine)
	for _, t := range append([]time.Time{start}, startsIn(over, start, end)...) {
		sum = amount{}
		for _, o := range over {
			if inForce(o, t) {
				sum = sum.add(reservedOf(o, c))
			}
		}
		if !sum.add(ask).fits(c) {
			return false
		}
	}
	return true
}

// startsIn: when those of rs that start inside (from, to) do.
func startsIn(rs []*devpodv1alpha1.NodeReservation, from, to time.Time) []time.Time {
	var out []time.Time
	for _, nr := range rs {
		if s := nr.Spec.Start.Time; s.After(from) && s.Before(to) {
			out = append(out, s)
		}
	}
	return out
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// overbooked: by name, those of rs (one machine's) that do not fit beside
// the others from from on — reservations may overlap past what the
// machine has, and these are the ones that do: their holders share the
// machine.
func overbooked(rs []*devpodv1alpha1.NodeReservation, c amount, from time.Time) map[string]bool {
	out := map[string]bool{}
	for _, nr := range rs {
		var others []*devpodv1alpha1.NodeReservation
		for _, o := range rs {
			if o.Name != nr.Name {
				others = append(others, o)
			}
		}
		if !fitsIn(others, c, reservedOf(nr, c), isWhole(nr), later(nr.Spec.Start.Time, from), overAt(nr)) {
			out[nr.Name] = true
		}
	}
	return out
}

// placed: a running DevPod on a machine — what it takes, and since when;
// Job when it is a queue job's rank.
type placed struct {
	DP    *devpodv1alpha1.DevPod
	Ask   amount
	Since time.Time
	Job   *jobRef
	// Fixed: put there by an admin, by hand (operatorPin): no reservation
	// clears it
	Fixed bool
}

// jobRef: the queue job a rank is of, and whether it may be stopped.
type jobRef struct {
	ID          string
	Preemptible bool
}

// nodeLoad: one machine at one time — its capacity, what its reservations
// in force hold (together, and by holder), what each owner's running
// DevPods take.
type nodeLoad struct {
	Cap, Booked amount
	Held, Use   map[string]amount
	// Other: what workloads that are not DevPods hold (the agent says):
	// outside every reservation, and nobody's to clear
	Other amount
}

// with: l, other workloads holding other.
func (l nodeLoad) with(other amount) nodeLoad {
	l.Other = other
	return l
}

// loadAt: the machine (capacity c, reservations rs, DevPods on) at t,
// leaving out the DevPod skip.
func loadAt(c amount, rs []*devpodv1alpha1.NodeReservation, on []placed, t time.Time, skip string) nodeLoad {
	l := nodeLoad{Cap: c, Held: map[string]amount{}, Use: map[string]amount{}}
	l.Booked = held(rs, c, t)
	for _, nr := range rs {
		if inForce(nr, t) {
			l.Held[nr.Spec.User] = l.Held[nr.Spec.User].add(reservedOf(nr, c))
		}
	}
	for _, p := range on {
		if p.DP.Name != skip {
			l.Use[useKey(p)] = l.Use[useKey(p)].add(p.Ask)
		}
	}
	return l
}

// useKey: whose use p is — its owner's; a queue job's rank's is its job's
// (the queue places ranks outside reservations, its owner's too, so what
// a rank takes never counts as inside one).
func useKey(p placed) string {
	if p.Job != nil {
		return "job:" + p.Job.ID
	}
	return p.DP.Spec.Owner
}

// outside: what DevPods take beyond their owners' reservations, and
// other workloads take.
func (l nodeLoad) outside() amount {
	o := l.Other
	for u, use := range l.Use {
		o = o.add(use.sub(l.Held[u]).clamped())
	}
	return o
}

// refusal: why owner may not add a DevPod taking ask (nil: may). It
// judges shares — what the owner holds, what no reservation holds — not
// whether the machine has ask free this moment: reservations may overlap,
// a job or an operator's container may be there, and none of that says a
// new container cannot be placed. That is the scheduler's to say; one it
// cannot place yet waits there until it can. needsRes:
// the rules let them on the machine only under a reservation — it must
// fit theirs; anyone else's, past their own reservations, must fit what
// no reservation holds and no one else takes.
func (l nodeLoad) refusal(node, owner string, needsRes bool, ask amount) *serverErr {
	use, held := l.Use[owner], l.Held[owner]
	if needsRes {
		// only what it asks for is judged: an old overrun of another
		// resource is not this DevPod's
		over := use.add(ask).sub(held)
		if (ask.GPU <= 0 || over.GPU <= 0) && (ask.CPU <= 0 || over.CPU <= 0) {
			return nil
		}
		return &serverErr{http.StatusConflict, "RESERVATION_TOO_SMALL",
			fmt.Sprintf("%s holds %s of node %s and uses %s: this DevPod takes %s more", owner, held, node, use, ask),
			map[string]any{"node": node, "held": held.view(), "used": use.view(), "ask": ask.view()}}
	}
	added := use.add(ask).sub(held).clamped().sub(use.sub(held).clamped())
	free := l.Cap.sub(l.Booked).sub(l.outside())
	if added.fitsAsked(free) {
		return nil
	}
	return &serverErr{http.StatusConflict, "NO_ROOM",
		fmt.Sprintf("node %s has %s free outside reservations: this DevPod takes %s", node, free.clamped(), ask),
		map[string]any{"node": node, "free": free.clamped().view(), "ask": ask.view()}}
}

// toClear: the DevPods to hibernate (or, a preemptible job's rank, to
// requeue) so that the reservations in force at t get their shares — of
// those beyond their owner's reservations (all of a non-holder's; a
// holder's past what they hold), preemptible jobs' ranks first, then the
// newest first (then the later name), only while one makes a shortage
// smaller; never a rank of a job that may not be stopped.
func toClear(c amount, rs []*devpodv1alpha1.NodeReservation, on []placed, other amount, t time.Time) []placed {
	l := loadAt(c, rs, on, t, "").with(other)
	short := l.outside().sub(c.sub(l.Booked))
	if short.GPU <= 0 && short.CPU <= 0 {
		return nil
	}
	beyond := map[string]amount{} // by owner (a rank: its job): what they use past what they hold
	for u, use := range l.Use {
		beyond[u] = use.sub(l.Held[u]).clamped()
	}
	var cand []placed
	for _, p := range on {
		if p.Fixed || (p.Job != nil && !p.Job.Preemptible) {
			continue // an operator's pin, a job that may not be stopped: never in a reservation's way
		}
		if b := beyond[useKey(p)]; b.GPU > 0 || b.CPU > 0 {
			cand = append(cand, p)
		}
	}
	// preemptible jobs' ranks first; then the newest first (the later name)
	sort.SliceStable(cand, func(i, j int) bool {
		if (cand[i].Job != nil) != (cand[j].Job != nil) {
			return cand[i].Job != nil
		}
		if !cand[i].Since.Equal(cand[j].Since) {
			return cand[i].Since.After(cand[j].Since)
		}
		return cand[i].DP.Name > cand[j].DP.Name
	})
	var out []placed
	for _, p := range cand {
		if short.GPU <= 0 && short.CPU <= 0 {
			break
		}
		// what going frees beyond its owner's reservations
		b := beyond[useKey(p)]
		freed := amount{min(p.Ask.GPU, b.GPU), min(p.Ask.CPU, b.CPU)}
		if (short.GPU > 0 && freed.GPU > 0) || (short.CPU > 0 && freed.CPU > 0) {
			out = append(out, p)
			short = short.sub(freed)
			beyond[useKey(p)] = b.sub(freed)
		}
	}
	return out
}

// devPodShares selects the claims that restrict interactive DevPods. All
// reservations still grant access and participate in end-of-booking checks.
// Queue jobs are separate and must keep clear of every reservation.
func devPodShares(rs []*devpodv1alpha1.NodeReservation, credit bool) []*devpodv1alpha1.NodeReservation {
	if credit {
		return nil
	}
	for _, r := range rs {
		if r.Annotations[creditResourceKey] != "" {
			return slices.DeleteFunc(slices.Clone(rs), func(nr *devpodv1alpha1.NodeReservation) bool { return nr.Annotations[creditResourceKey] != "" })
		}
	}
	return rs
}

// rooms: the reservable machines of one cluster now — their capacity,
// reservations and running DevPods — for judging starts there.
type rooms struct {
	cap map[string]amount
	rs  map[string][]*devpodv1alpha1.NodeReservation
	on  map[string][]placed
	now time.Time
	// other: what workloads that are not DevPods hold, by machine
	other map[string]amount
}

// roomsIn: ctx's cluster's reservable machines among nodes; nil when
// reservations are off or do not constrain interactive DevPods.
func (s *Server) roomsIn(ctx context.Context, nodes []corev1.Node) (*rooms, error) {
	if s.Reservations == nil || s.creditReservations(ctx, s.resCluster(ctx)) {
		return nil, nil
	}
	r := &rooms{cap: map[string]amount{}, rs: map[string][]*devpodv1alpha1.NodeReservation{}, now: s.Reservations.now()}
	for i := range nodes {
		if nodes[i].Labels[devpodv1alpha1.ReservableNodeLabel] == "true" {
			r.cap[nodes[i].Name] = capacityOf(&nodes[i])
		}
	}
	if len(r.cap) == 0 {
		return r, nil
	}
	all, err := s.nodeReservations(ctx)
	if err != nil {
		return nil, err
	}
	cluster := s.resCluster(ctx)
	for i := range all {
		if nr := &all[i]; nr.Spec.Cluster == cluster && nr.Annotations[creditResourceKey] == "" {
			if _, ok := r.cap[nr.Spec.Node]; ok {
				r.rs[nr.Spec.Node] = append(r.rs[nr.Spec.Node], nr)
			}
		}
	}
	if r.on, err = s.devPodsByNode(ctx, s.kc(ctx)); err != nil {
		return nil, err
	}
	r.other = s.othersOn(cluster)
	return r, nil
}

// refusal: why owner may not add a DevPod (named skip, if it is there
// already) taking ask on n now — nil on a machine that is not reservable,
// that nothing is reserved on now, or whose capacity is not reported.
func (r *rooms) refusal(n *corev1.Node, owner string, needsRes bool, skip string, ask amount) *serverErr {
	if r == nil {
		return nil
	}
	// judged only while a reservation of it is in force, and only when
	// what it has is reported
	c, ok := r.cap[n.Name]
	if !ok || c == (amount{}) || !r.reservedNow(n.Name) {
		return nil
	}
	return loadAt(c, r.rs[n.Name], r.on[n.Name], r.now, skip).with(r.other[n.Name]).refusal(n.Name, owner, needsRes, ask)
}

// reservedNow: a reservation of n is in force.
func (r *rooms) reservedNow(node string) bool {
	if r == nil {
		return false
	}
	for _, nr := range r.rs[node] {
		if inForce(nr, r.now) {
			return true
		}
	}
	return false
}

// othersOn: what workloads that are not DevPods hold on cluster's machines,
// by machine, as its agent says (none known: nil — a console of its own
// cluster, without an agent, cannot see them).
func (s *Server) othersOn(cluster string) map[string]amount {
	f := s.otherUsage
	if f == nil {
		if s.Clusters == nil {
			return nil
		}
		f = func(c string) map[string]agent.NodeUsage {
			in, _ := s.Clusters.Info(c)
			return in.Nodes
		}
	}
	out := map[string]amount{}
	for node, u := range f(cluster) {
		out[node] = amount{GPU: int64(u.GPU), CPU: int64(math.Ceil(u.CPU * 1000))}
	}
	return out
}
