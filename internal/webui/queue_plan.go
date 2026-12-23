// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// The planner (design 2026-11-26): one cluster's queue against its
// reservable machines, as they are now and as their reservations and
// running jobs say they will be. Higher priority first, then who
// submitted first; a job's ranks start all together or not at all. The
// first job that cannot start (the head) is promised the earliest time
// enough will be free; a job behind it starts only if it will have ended
// by then (EASY backfill), so it never delays the head. A head blocked
// by lower-priority preemptible jobs has the fewest of them stopped.

// qMachine: a machine — what it has, what interactive DevPods (and other
// workloads) take of it outside their owners' reservations, its
// reservations, and whether it is reservable (jobs run only on those).
type qMachine struct {
	Name             string
	Cap, Interactive amount
	Rs               []*devpodv1alpha1.NodeReservation
	Reservable       bool
	Models           []string // its cards' (gpures.Models)
	// Cluster: its cluster, in a view of several (Name is cluster/node there)
	Cluster string
	// DevPods: the DevPods on it outside the jobs running — whose, how
	// much (what holds it, as a waiting job's picture and 集群状态 say)
	DevPods []qDevPod
	// OthersCPU: the cores other pods (not DevPods) hold — counted against
	// a DevPod (its pod asks for all it says), not against a job (its
	// ranks ask Kubernetes for what is left: startJob). Their cards are in
	// Interactive, against both.
	OthersCPU int64
	// DevPodLoad: what a DevPod is judged against when it differs from what
	// a job is (Rs, Interactive) — in a cluster of a reservation mode whose
	// bookings do not cap interactive DevPods (nil: the same).
	DevPodLoad *devPodLoad
}

// devPodLoad: the reservations that cap a DevPod here, and the load
// outside them.
type devPodLoad struct {
	reservations []*devpodv1alpha1.NodeReservation
	interactive  amount
}

// forDevPod: m as a DevPod sees it.
func (m qMachine) forDevPod() qMachine {
	if m.DevPodLoad != nil {
		m.Rs, m.Interactive = m.DevPodLoad.reservations, m.DevPodLoad.interactive
	}
	return m
}

// qDevPod: a DevPod on a machine outside the jobs running, and what it asks.
type qDevPod struct {
	Name, Owner string
	Ask         amount
}

// qEntry: something waiting in the line — a job, or a DevPod to start.
type qEntry struct {
	Key         string                 // a job's id, or "devpod/<name>"
	Job         *devpodv1alpha1.Job    // nil: a DevPod
	DevPod      *devpodv1alpha1.DevPod // nil: a job
	Owner       string
	Priority    int32
	Since       time.Time     // its place in time
	Nodes       int32         // fixed: how many machines (a DevPod: 1); 0: packed, Tasks on as few as fit
	PerMachine  int32         // fixed: ranks on each (0: one); packed: the most on one (0: any)
	Tasks       int32         // packed: how many ranks
	Clusters    []string      // the clusters it may run in (nil: any)
	OneCluster  bool          // all its ranks in one of them
	At          []string      // started this round: where (each rank's machine)
	Ask         amount        // each rank's
	Limit       time.Duration // 0: no end
	Preemptible bool
	NoVictims   bool   // nobody is stopped for it (a job whose ranks once did not all start)
	Only        string // the one machine it may have ("": any)
	Avoid       string // a machine it is not given now ("": none)
	// Parts: a job of roles — its roles, each so many ranks of its own
	// ask, placed together or not at all. Ask and Tasks are then a summary
	// (the largest ask, all the ranks) for what looks ahead.
	Parts []qPart
	// Role: one part of a job of roles being placed (choose): its role.
	Role *devpodv1alpha1.JobRole
}

// qPart: one role of a job of roles as the line has it.
type qPart struct {
	Role  *devpodv1alpha1.JobRole
	Ask   amount
	Tasks int32
}

// perRank: each rank's ask, by rank (nil: all the same, Ask).
func (e qEntry) perRank() []amount {
	if len(e.Parts) == 0 {
		return nil
	}
	var out []amount
	for _, p := range e.Parts {
		for i := int32(0); i < p.Tasks; i++ {
			out = append(out, p.Ask)
		}
	}
	return out
}

// useOn: what e's ranks, placed on machines (by rank), take of machine m.
func (e qEntry) useOn(machines []string, m string) amount {
	return qRun{Machines: machines, Ask: e.Ask, PerRank: e.perRank()}.on(m)
}

// jobEntry: job j as an entry of the line.
func jobEntry(j *devpodv1alpha1.Job) qEntry {
	e := qEntry{Key: j.Name, Job: j, Owner: j.Spec.Owner, Priority: j.Spec.Priority, Since: j.CreationTimestamp.Time,
		Nodes: j.Spec.Nodes, PerMachine: j.Spec.PerMachine(), Tasks: j.Spec.Ranks(),
		Ask: jobAsk(j), Limit: j.Spec.TimeLimit.Duration, Preemptible: j.Spec.Preemptible, NoVictims: j.Status.GangTimeouts > 0}
	for i := range j.Spec.Roles {
		r := &j.Spec.Roles[i]
		e.Parts = append(e.Parts, qPart{Role: r, Ask: amount{GPU: int64(r.GPUs), CPU: r.CPUs.MilliValue()}, Tasks: r.Replicas})
	}
	if len(e.Parts) > 0 {
		e.Nodes, e.PerMachine = 0, 0 // packed: each role's ranks on as few machines as fit
		// nobody is stopped for it: what would have to go is judged by its
		// summary (the largest ask, all the ranks), which could stop others
		// for room its roles do not then fit
		e.NoVictims = true
	}
	return e
}

// ranks: how many ranks e has.
func (e qEntry) ranks() int32 {
	if e.Nodes > 0 {
		return e.Nodes * max(e.PerMachine, 1)
	}
	return e.Tasks
}

// rankList: the job's ranks e places — one role's (a part), all of them,
// or a DevPod's one.
func (e qEntry) rankList() []int32 {
	if e.Job != nil && e.Role != nil {
		var out []int32
		for r := int32(0); r < e.Job.Spec.Ranks(); r++ {
			if ro, _ := e.Job.Spec.RoleOf(r); ro != nil && ro.Name == e.Role.Name {
				out = append(out, r)
			}
		}
		return out
	}
	n := max(e.ranks(), 1)
	out := make([]int32, n)
	for i := range out {
		out[i] = int32(i)
	}
	return out
}

// perMachine: the ranks of e one machine takes — fixed, exactly so many;
// packed, at most (0: as many as fit).
func (e qEntry) perMachine() int64 {
	if e.Nodes > 0 {
		return int64(max(e.PerMachine, 1))
	}
	return int64(e.PerMachine)
}

// slots: how many ranks asking ask fit in free.
func slots(free, ask amount) int64 {
	if !ask.fits(free) {
		return 0
	}
	n := int64(1 << 20)
	if ask.GPU > 0 {
		n = min(n, free.GPU/ask.GPU)
	}
	if ask.CPU > 0 {
		n = min(n, free.CPU/ask.CPU)
	}
	return n
}

// times: k of a.
func (a amount) times(k int64) amount { return amount{a.GPU * k, a.CPU * k} }

// count: how many of ms are m (a job's ranks on machine m).
func count(ms []string, m string) int64 {
	var n int64
	for _, x := range ms {
		if x == m {
			n++
		}
	}
	return n
}

// on: what the run takes of machine m.
func (r qRun) on(m string) amount {
	if len(r.PerRank) == 0 {
		return r.Ask.times(count(r.Machines, m))
	}
	var a amount
	for i, x := range r.Machines {
		if x == m && i < len(r.PerRank) {
			a = a.add(r.PerRank[i])
		}
	}
	return a
}

// chooseParts is choose for a job of roles: each role's ranks placed in
// turn — the role asking most cards first — beside the runs and the roles
// placed before it; all of them, or none (nil). The machines come by rank.
func (v queueView) chooseParts(e qEntry, runs []qRun, at time.Time, exclude []string) []string {
	placed := slices.Clone(runs)
	got := make([][]string, len(e.Parts))
	for _, i := range e.partOrder() {
		p := e.Parts[i]
		ms := v.choose(e.partEntry(p), placed, at, exclude)
		if ms == nil {
			return nil
		}
		got[i] = ms
		placed = append(placed, qRun{Key: e.Key, Job: e.Job, Machines: ms, Ask: p.Ask, Until: at.Add(v.window(e)), Started: at, Ranks: e.partEntry(p).rankList()})
	}
	var out []string
	for _, ms := range got {
		out = append(out, ms...)
	}
	return out
}

// partOrder: the order e's parts are placed in — a role whose required
// rules name another role's Pods after it, then the one asking most cards
// first, then most cores — as indexes of e.Parts.
func (e qEntry) partOrder() []int {
	order := make([]int, len(e.Parts))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		pa, pb := e.Parts[order[a]].Ask, e.Parts[order[b]].Ask
		if pa.GPU != pb.GPU {
			return pa.GPU > pb.GPU
		}
		return pa.CPU > pb.CPU
	})
	return afterWhatTheyName(e, order)
}

// partEntry: part p of e as an entry of its own — its role, its ranks of its
// ask, packed — as its placement places it.
func (e qEntry) partEntry(p qPart) qEntry {
	sub := e
	sub.Parts, sub.Role, sub.Ask, sub.Tasks, sub.Nodes, sub.PerMachine = nil, p.Role, p.Ask, p.Tasks, 0, 0
	return sub
}

// qRun: a job running (or starting) — where, how much on each machine,
// until when at most.
type qRun struct {
	Key      string              // as its entry's
	Job      *devpodv1alpha1.Job // nil: a DevPod started by this plan
	Machines []string            // each rank's (a machine again for each more rank on it)
	Ask      amount
	// PerRank: a job of roles — each rank's own ask, as Machines (nil: Ask)
	PerRank     []amount
	Until       time.Time
	Preemptible bool
	Priority    int32
	Started     time.Time
	// Ranks: the job's rank each of Machines is (nil: 0, 1, …) — one role
	// of a job of roles placed before the rest
	Ranks []int32
}

// queueView: what the planner plans from.
type queueView struct {
	Now      time.Time
	Machines []qMachine
	Running  []qRun
	Queued   []qEntry
	// Allowed: the access rules (and its own placement) let the entry's
	// ranks run on machine.
	Allowed func(e qEntry, machine string) bool
	// QuotaOK: the entry's ranks fit its owner's quota now, beside planned
	// (what this plan starts before it), on machines (where it would go:
	// their cluster's quota; nil, if it fits nowhere now).
	QuotaOK func(e qEntry, planned []qEntry, machines []string) bool
	// Horizon: how far ahead a promise is looked for.
	Horizon time.Duration
	// Room: the cores Kubernetes has left on each machine now (its
	// allocatable less every pod's requests), for a rank's request.
	Room map[string]int64
	// Rules: the cluster's scheduler, which must take a rank where the
	// plan puts it (nil: not asked — the planner's own tests)
	Rules schedRules
}

type qStart struct {
	Entry    qEntry
	Machines []string
	// ClearsAt: an entry with no end, started where a reservation will
	// want its room — when (nil: none in sight)
	ClearsAt *time.Time
}

// noEnd: how long an entry with no end is taken to run.
const noEnd = 100 * 365 * 24 * time.Hour

// until: when e, started at from, has ended at the latest.
func (e qEntry) until(from time.Time) time.Time {
	if e.Limit <= 0 {
		return from.Add(noEnd)
	}
	return from.Add(e.Limit)
}

// window: how far ahead e must fit — its time limit, or (no end) all the
// planner sees.
func (v queueView) window(e qEntry) time.Duration {
	if e.Limit <= 0 {
		return v.Horizon
	}
	return e.Limit
}

// mayHave: e may be given machine m — the access rules, and its own one
// machine or the one it avoids.
func (v queueView) mayHave(e qEntry, m qMachine) bool {
	if len(e.Clusters) > 0 && !slices.Contains(e.Clusters, m.Cluster) {
		return false
	}
	if (e.Only != "" && m.Name != e.Only) || (e.Avoid != "" && m.Name == e.Avoid) {
		return false
	}
	return v.Allowed == nil || v.Allowed(e, m.Name)
}

// candidates: the views e is planned in — in a view of several clusters,
// one of its clusters' machines each (its ranks in one of them) and then,
// crossing clusters allowed, all of them; else this one.
func (v queueView) candidates(e qEntry) []queueView {
	if len(e.Clusters) == 0 {
		return []queueView{v}
	}
	var cs []string
	for _, m := range v.Machines {
		if slices.Contains(e.Clusters, m.Cluster) && !slices.Contains(cs, m.Cluster) {
			cs = append(cs, m.Cluster)
		}
	}
	if len(cs) <= 1 {
		return []queueView{v}
	}
	slices.Sort(cs)
	out := make([]queueView, 0, len(cs)+1)
	for _, c := range cs {
		sub := v
		sub.Machines = slices.DeleteFunc(slices.Clone(v.Machines), func(m qMachine) bool { return m.Cluster != c })
		out = append(out, sub)
	}
	if !e.OneCluster {
		out = append(out, v)
	}
	return out
}

// qWait: why a job waits, and its place.
type qWait struct {
	Position int32
	Reason   string // capacity | behind | quota | preempting
	Detail   map[string]string
	Expected *time.Time
}

type queuePlan struct {
	Starts  []qStart
	Preempt []*devpodv1alpha1.Job
	Waits   map[string]qWait
}

// freeFor: what machine m has for [from, from+d) — what it has, less its
// reservations' peak then, the interactive DevPods and the jobs still
// running at from.
func freeFor(m qMachine, running []qRun, from time.Time, d time.Duration) amount {
	free := m.Cap.sub(peakIn(m.Rs, m.Cap, from, from.Add(d))).sub(m.Interactive)
	for _, r := range running {
		if r.Until.After(from) {
			free = free.sub(r.on(m.Name))
		}
	}
	return free
}

// queueOrder: priority, then who came first.
func queueOrder(es []qEntry) []qEntry {
	out := slices.Clone(es)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Priority != b.Priority {
			return a.Priority > b.Priority
		}
		if !a.Since.Equal(b.Since) {
			return a.Since.Before(b.Since)
		}
		return a.Key < b.Key
	})
	return out
}

func planQueue(v queueView) queuePlan {
	plan := queuePlan{Waits: map[string]qWait{}}
	runs := slices.Clone(v.Running)
	var head *qEntry
	var promise time.Time
	promised := false
	var headOn []string // the machines the head is promised
	var planned []qEntry
	var position int32
	wait := func(e qEntry, w qWait) {
		position++
		w.Position = position
		plan.Waits[e.Key] = w
	}
	var clears map[string]time.Time // where the entry at hand would be cleared, when
	start := func(e qEntry, machines []string) {
		st := qStart{Entry: e, Machines: machines}
		if t, ok := clears[machines[0]]; ok && e.ranks() == 1 {
			st.ClearsAt = &t
		}
		plan.Starts = append(plan.Starts, st)
		e.At = machines
		planned = append(planned, e)
		runs = append(runs, qRun{Key: e.Key, Job: e.Job, Machines: machines, Ask: e.Ask, PerRank: e.perRank(), Until: e.until(v.Now),
			Preemptible: e.Preemptible, Priority: e.Priority, Started: v.Now})
	}
	var held []string // machines kept for entries ahead held to one machine
	// a DevPod's pod asks for all it says, beside other pods' cores
	devView := v
	devView.Machines = make([]qMachine, len(v.Machines))
	for i, m := range v.Machines {
		m = m.forDevPod()
		m.Interactive.CPU += m.OthersCPU
		devView.Machines[i] = m
	}
	for _, j := range queueOrder(v.Queued) {
		pv := v // the view it is planned in
		if j.DevPod != nil {
			pv = devView
		}
		cands := pv.candidates(j) // one cluster each first, then (crossing) all
		limit := j.Limit
		clears = nil
		// within its owner's quota where its ranks would go
		quotaAt := func(at []string) bool { return v.QuotaOK == nil || pv.QuotaOK(j, planned, at) }
		// where its ranks would go now, on none of exclude (and, quota, in
		// a cluster whose quota it is within) — one with no end, nowhere
		// beside every reservation known: where the first in its way comes
		// latest
		place := func(exclude []string, quota bool) []string {
			for _, cv := range cands {
				if p := cv.choose(j, runs, v.Now, exclude); p != nil && (!quota || quotaAt(p)) {
					return p
				}
			}
			if j.Limit <= 0 && j.ranks() == 1 && len(cands) == 1 {
				cands, at := pv.soonCleared(j, runs)
				cands = slices.DeleteFunc(cands, func(m string) bool { return slices.Contains(exclude, m) })
				if pv.Rules != nil && len(cands) > 0 {
					// it has room there now: the scheduler must take it now
					vd := pv.Rules.judge(j, j.rankList()[0], cands, runs, v.Now)
					cands = slices.DeleteFunc(cands, func(m string) bool { return !vd[m].Fits })
				}
				if len(cands) > 0 && (!quota || quotaAt(cands[:1])) {
					clears = at
					return cands[:1]
				}
			}
			return nil
		}
		// room within its quota; else room only (it waits for its quota)
		placed := place(held, true)
		fits, quota := placed != nil, true
		if !fits {
			if placed = place(held, false); placed != nil {
				fits, quota = true, false
			}
		}
		if !fits && v.Rules != nil && roomWithoutRules(cands, j, runs, v.Now, held) {
			// room, but the scheduler's rules (of other Pods) take it nowhere
			// now: it waits, holding nobody up, and is judged again each round
			wait(j, qWait{Reason: waitRules, Detail: pv.rulesDetail(j, runs)})
			continue
		}
		if !fits && !slices.ContainsFunc(cands, func(cv queueView) bool { return cv.everPossible(j) }) {
			// no machine it may have could ever take it (too big, its
			// machine gone or cordoned): it waits, holding nobody up
			wait(j, qWait{Reason: waitNever})
			continue
		}
		if !fits && v.Rules != nil && rulesKeepOut(cands, j, v.Now) {
			// with no job running there would be room, and still the
			// scheduler would not take it: its rules, not room, keep it out
			// — it is not the head (it would stop others, or hold machines,
			// for nothing), and waits holding nobody up
			wait(j, qWait{Reason: waitRules, Detail: pv.rulesDetail(j, nil)})
			continue
		}
		if head != nil {
			// behind the head (EASY backfill): a job may start now on
			// machines the head holds nothing on, or on any if it has ended
			// by the promise — either way the head is not put off (a head
			// holding machines with no promise has no time to end by)
			anywhere := len(headOn) == 0 || (promised && limit > 0 && !v.Now.Add(limit).After(promise))
			var away []string
			if fits && quota && !anywhere {
				away = place(append(slices.Clone(held), headOn...), true)
			}
			switch {
			case fits && quota && anywhere:
				start(j, placed)
				continue
			case away != nil:
				start(j, away)
				continue
			}
			if fits && !quota {
				wait(j, qWait{Reason: waitQuota})
				continue
			}
			wait(j, qWait{Reason: waitBehind, Detail: map[string]string{"head": head.Key}})
			continue
		}
		switch {
		case fits && quota:
			start(j, placed)
			continue
		case fits:
			wait(j, qWait{Reason: waitQuota}) // holds up nobody
			continue
		}
		if j.Only != "" {
			// held to one machine (pinned, or its home's): it keeps that one
			// for itself, and is not the head — the next that cannot start is
			held = append(held, j.Only)
			w := qWait{Reason: waitCapacity, Detail: pv.shortfall(j, runs)}
			if t, _, ok := earliestIn(cands, j, runs); ok {
				w.Expected = &t
			}
			wait(j, w)
			continue
		}
		head = &j
		// one whose ranks once did not all start has nobody stopped for
		// it: it may not start this time either
		victims, on := []qRun(nil), []string(nil)
		if !j.NoVictims {
			for _, cv := range cands { // the fewest stopped, among the views it may take
				if vs, o := cv.victimsFor(j, runs); len(vs) > 0 && (victims == nil || len(vs) < len(victims)) && cv.helps(j, runs, vs, held) {
					victims, on = vs, o
				}
			}
		}
		if len(victims) > 0 {
			ids := make([]string, 0, len(victims))
			for _, r := range victims {
				plan.Preempt = append(plan.Preempt, r.Job)
				ids = append(ids, r.Key)
			}
			runs = slices.DeleteFunc(runs, func(r qRun) bool { return slices.Contains(ids, r.Key) })
			promise, promised, headOn = v.Now, true, on // it takes what they leave: nobody slips in there
			wait(j, qWait{Reason: waitPreempting, Detail: map[string]string{"jobs": strings.Join(ids, ",")}})
			continue
		}
		w := qWait{Reason: waitCapacity, Detail: pv.shortfall(j, runs)}
		if t, on, ok := earliestIn(cands, j, runs); ok {
			promise, promised, headOn = t, true, on
			w.Expected = &t
		} else {
			// no time in sight (what is in its way has no end): it holds
			// the machines nearest to taking it all the same
			headOn = cands[0].nearest(j, runs)
		}
		wait(j, w)
	}
	return plan
}

// choose: the machine of each of e's ranks from at for its time limit,
// on none of exclude — fixed, Nodes machines taking PerMachine each, the
// snuggest after them first; packed, the snuggest one machine taking them
// all, else the machines taking the most first (as few as can), at most
// PerMachine on one. A machine's ranks are in a row; nil: they do not all
// fit.
func (v queueView) choose(e qEntry, runs []qRun, at time.Time, exclude []string) []string {
	if len(e.Parts) > 0 {
		return v.chooseParts(e, runs, at, exclude)
	}
	if v.Rules != nil && v.Rules.ruled(e) {
		return v.chooseOneByOne(e, runs, at, exclude) // its ranks' rules see one another
	}
	type cand struct {
		name string
		n    int64 // ranks it takes
		free amount
	}
	per := e.perMachine()
	var cs []cand
	for _, m := range v.Machines {
		if !v.mayHave(e, m) || slices.Contains(exclude, m.Name) {
			continue
		}
		f := freeFor(m, runs, at, v.window(e))
		n := slots(f, e.Ask)
		if per > 0 {
			n = min(n, per)
		}
		if n == 0 || (e.Nodes > 0 && n < per) {
			continue
		}
		cs = append(cs, cand{m.Name, n, f})
	}
	// the cluster's scheduler takes it there too (a rank's, as the first)
	var score map[string]int64
	if v.Rules != nil && len(cs) > 0 {
		names := make([]string, len(cs))
		for i, c := range cs {
			names[i] = c.name
		}
		verdict := v.Rules.judge(e, e.rankList()[0], names, runs, at)
		score = map[string]int64{}
		cs = slices.DeleteFunc(cs, func(c cand) bool { return !verdict[c.name].Fits })
		for n, vd := range verdict {
			score[n] = vd.Score
		}
	}
	snuggest := func(cs []cand, k int64) {
		sort.Slice(cs, func(a, b int) bool {
			if score[cs[a].name] != score[cs[b].name] {
				return score[cs[a].name] > score[cs[b].name] // what its rules prefer
			}
			la, lb := cs[a].free.sub(e.Ask.times(k)), cs[b].free.sub(e.Ask.times(k))
			if la.GPU != lb.GPU {
				return la.GPU < lb.GPU
			}
			if la.CPU != lb.CPU {
				return la.CPU < lb.CPU
			}
			return cs[a].name < cs[b].name
		})
	}
	var out []string
	put := func(name string, k int64) {
		for range k {
			out = append(out, name)
		}
	}
	if e.Nodes > 0 {
		if len(cs) < int(e.Nodes) {
			return nil
		}
		snuggest(cs, per)
		for _, c := range cs[:e.Nodes] {
			put(c.name, per)
		}
		return out
	}
	t := int64(e.Tasks)
	if t <= 0 {
		return nil
	}
	var whole []cand
	for _, c := range cs {
		if c.n >= t {
			whole = append(whole, c)
		}
	}
	if len(whole) > 0 {
		snuggest(whole, t)
		put(whole[0].name, t)
		return out
	}
	sort.Slice(cs, func(a, b int) bool {
		if cs[a].n != cs[b].n {
			return cs[a].n > cs[b].n
		}
		return cs[a].name < cs[b].name
	})
	for _, c := range cs {
		put(c.name, min(c.n, t-int64(len(out))))
		if int64(len(out)) == t {
			return out
		}
	}
	return nil
}

// earliest: the first time (a running job's end, a reservation's start or
// end) within the horizon from which j's ranks would all fit, and the
// machines they would take then.
func (v queueView) earliest(j qEntry, runs []qRun) (time.Time, []string, bool) {
	end := v.Now.Add(v.Horizon)
	var events []time.Time
	add := func(t time.Time) {
		if t.After(v.Now) && !t.After(end) {
			events = append(events, t)
		}
	}
	for _, r := range runs {
		add(r.Until)
	}
	for _, m := range v.Machines {
		for _, nr := range m.Rs {
			add(nr.Spec.Start.Time)
			add(overAt(nr))
		}
	}
	slices.SortFunc(events, func(a, b time.Time) int { return a.Compare(b) })
	for _, t := range slices.Compact(events) {
		if p := v.choose(j, runs, t, nil); p != nil {
			return t, p, true
		}
	}
	return time.Time{}, nil, false
}

// victimsFor: the fewest running jobs, preemptible and of lower priority
// than j, whose stopping lets j's ranks start now — chosen machine by
// machine (those needing the fewest stopped first) — and the machine of
// each rank j would have; none when that is not enough. A machine is made
// room on for its share (fixed); a packed j is packedVictims'.
func (v queueView) victimsFor(j qEntry, runs []qRun) ([]qRun, []string) {
	if j.Nodes == 0 {
		return v.packedVictims(j, runs)
	}
	per := j.perMachine()
	// each machine that takes its share: with the fewest stopped there
	type option struct {
		machine string
		step    victimStep
	}
	var opts []option
	for _, m := range v.Machines {
		if !v.mayHave(j, m) {
			continue
		}
		steps := v.victimSteps(j, m, runs, per)
		if last := steps[len(steps)-1]; last.ranks >= per {
			opts = append(opts, option{m.Name, last})
		}
	}
	sort.SliceStable(opts, func(a, b int) bool {
		x, y := opts[a], opts[b]
		if len(x.step.victims) != len(y.step.victims) {
			return len(x.step.victims) < len(y.step.victims)
		}
		if x.step.prio != y.step.prio {
			return x.step.prio < y.step.prio
		}
		return x.machine < y.machine
	})
	// as many machines as it has, those stopping the fewest
	if len(opts) < int(j.Nodes) {
		return nil, nil
	}
	var out []qRun
	var on []string
	for _, o := range opts[:j.Nodes] {
		for range per {
			on = append(on, o.machine)
		}
		for _, r := range o.step.victims {
			if !slices.ContainsFunc(out, func(x qRun) bool { return x.Key == r.Key }) {
				out = append(out, r)
			}
		}
	}
	return out, on
}

// victimSteps: the preemptible runs of lower priority than j on machine
// m, those to stop first first, as steps — after each, the victims so far
// and the ranks of j m then takes (at most limit) — from none stopped.
func (v queueView) victimSteps(j qEntry, m qMachine, runs []qRun, limit int64) []victimStep {
	f := freeFor(m, runs, v.Now, v.window(j))
	steps := []victimStep{{ranks: min(slots(f, j.Ask), limit)}}
	var cands []qRun
	for _, r := range runs {
		if r.Preemptible && r.Job != nil && r.Priority < j.Priority && slices.Contains(r.Machines, m.Name) {
			cands = append(cands, r)
		}
	}
	sort.SliceStable(cands, func(a, b int) bool {
		if cands[a].Priority != cands[b].Priority {
			return cands[a].Priority < cands[b].Priority
		}
		if cands[a].Ask.GPU != cands[b].Ask.GPU {
			return cands[a].Ask.GPU > cands[b].Ask.GPU
		}
		return cands[a].Started.After(cands[b].Started)
	})
	var vs []qRun
	var prio int64
	for _, c := range cands {
		if steps[len(steps)-1].ranks >= limit {
			break
		}
		vs = append(vs, c)
		prio += int64(c.Priority)
		f = f.add(c.on(m.Name))
		if n := min(slots(f, j.Ask), limit); n > steps[len(steps)-1].ranks {
			steps = append(steps, victimStep{victims: slices.Clone(vs), ranks: n, prio: prio})
		}
	}
	return steps
}

type victimStep struct {
	victims []qRun
	ranks   int64
	prio    int64
}

// packedVictims: victimsFor of a packed j. Each machine's steps (victims
// stopped, ranks it then takes) are advanced one at a time — the step
// that gains the most ranks for each one stopped first — until all of j's
// ranks have room; then each machine is given its ranks (those stopping
// nobody first) and stops only what its share needs.
func (v queueView) packedVictims(j qEntry, runs []qRun) ([]qRun, []string) {
	need := int64(j.Tasks)
	limit := need
	if per := j.perMachine(); per > 0 {
		limit = min(limit, per)
	}
	type machine struct {
		name  string
		steps []victimStep
		at    int
	}
	var ms []*machine
	var total int64
	for _, m := range v.Machines {
		if !v.mayHave(j, m) {
			continue
		}
		steps := v.victimSteps(j, m, runs, limit)
		ms = append(ms, &machine{name: m.Name, steps: steps})
		total += steps[0].ranks
	}
	for total < need {
		var best *machine
		var gain, added int64
		for _, m := range ms {
			if m.at+1 >= len(m.steps) {
				continue
			}
			cur, next := m.steps[m.at], m.steps[m.at+1]
			g, a := next.ranks-cur.ranks, int64(len(next.victims)-len(cur.victims))
			// more ranks for each one stopped; then fewer stopped, the lower
			// their priority, by name
			if best == nil || g*added > gain*a || (g*added == gain*a && (a < added || (a == added && m.name < best.name))) {
				best, gain, added = m, g, a
			}
		}
		if best == nil {
			return nil, nil
		}
		total += gain
		best.at++
	}
	sort.SliceStable(ms, func(a, b int) bool {
		va, vb := len(ms[a].steps[ms[a].at].victims), len(ms[b].steps[ms[b].at].victims)
		if va != vb {
			return va < vb
		}
		if ra, rb := ms[a].steps[ms[a].at].ranks, ms[b].steps[ms[b].at].ranks; ra != rb {
			return ra > rb
		}
		return ms[a].name < ms[b].name
	})
	var out []qRun
	var on []string
	left := need
	for _, m := range ms {
		k := min(m.steps[m.at].ranks, left)
		if k == 0 {
			continue
		}
		left -= k
		for range k {
			on = append(on, m.name)
		}
		// the fewest stopped that give it k
		i := slices.IndexFunc(m.steps, func(s victimStep) bool { return s.ranks >= k })
		for _, r := range m.steps[i].victims {
			if !slices.ContainsFunc(out, func(x qRun) bool { return x.Key == r.Key }) {
				out = append(out, r)
			}
		}
	}
	return out, on
}

// shortfall: what j needs in all, what its machines have free now, and
// how much of it fits (fixed: the machines with room for their share;
// packed: the ranks), for saying why it waits.
func (v queueView) shortfall(j qEntry, runs []qRun) map[string]string {
	if len(j.Parts) > 0 {
		return v.partsShortfall(j, runs)
	}
	ask := j.Ask
	per := j.perMachine()
	var free amount
	var fit int64
	for _, m := range v.Machines {
		if !v.mayHave(j, m) {
			continue
		}
		f := freeFor(m, runs, v.Now, v.window(j))
		free = free.add(f.clamped())
		n := slots(f, ask)
		switch {
		case j.Nodes > 0 && n >= per:
			fit++
		case j.Nodes == 0 && per > 0:
			fit += min(n, per)
		case j.Nodes == 0:
			fit += n
		}
	}
	n := int64(j.ranks())
	return map[string]string{
		"need": strconv.FormatInt(ask.GPU*n, 10), "free": strconv.FormatInt(free.GPU, 10),
		"needCPU": coresOf(ask.CPU * n), "freeCPU": coresOf(free.CPU),
		"fit": strconv.FormatInt(fit, 10),
	}
}

// partsShortfall: shortfall of a job of roles — what its roles ask added
// up (not its summary: the largest ask times all the ranks); the cards
// free on the machines a role with cards may have, the cores on those any
// of its roles may; and how many of its ranks the room there is now takes,
// placed role by role as chooseParts does (the largest ask first), each
// rank where its role may go.
func (v queueView) partsShortfall(j qEntry, runs []qRun) map[string]string {
	now, left := map[string]amount{}, map[string]amount{}
	cards, cores := map[string]bool{}, map[string]bool{}
	var need, free amount
	var fit int64
	for _, i := range j.partOrder() {
		p := j.Parts[i]
		sub := j.partEntry(p)
		need = need.add(p.Ask.times(int64(p.Tasks)))
		var may []string
		for _, m := range v.Machines {
			if !v.mayHave(sub, m) {
				continue
			}
			if _, seen := now[m.Name]; !seen {
				now[m.Name] = freeFor(m, runs, v.Now, v.window(j))
				left[m.Name] = now[m.Name]
			}
			f := now[m.Name].clamped()
			if p.Ask.GPU > 0 && !cards[m.Name] {
				cards[m.Name], free.GPU = true, free.GPU+f.GPU
			}
			if !cores[m.Name] {
				cores[m.Name], free.CPU = true, free.CPU+f.CPU
			}
			may = append(may, m.Name)
		}
		for range p.Tasks {
			for _, name := range may {
				if p.Ask.fits(left[name]) {
					left[name] = left[name].add(p.Ask.times(-1))
					fit++
					break
				}
			}
		}
	}
	return map[string]string{
		"need": strconv.FormatInt(need.GPU, 10), "free": strconv.FormatInt(free.GPU, 10),
		"needCPU": coresOf(need.CPU), "freeCPU": coresOf(free.CPU),
		"fit": strconv.FormatInt(fit, 10),
	}
}

// soonCleared: for e with no end, the machines it fits on now though a
// reservation known will want its room — the one whose first such
// reservation comes latest first, then the snuggest — and when each
// would clear it.
func (v queueView) soonCleared(e qEntry, runs []qRun) ([]string, map[string]time.Time) {
	type cand struct {
		name string
		at   time.Time
		left amount
	}
	var cs []cand
	for _, m := range v.Machines {
		if !v.mayHave(e, m) {
			continue
		}
		now := freeFor(m, runs, v.Now, time.Millisecond)
		if !e.Ask.fits(now) {
			continue
		}
		var starts []time.Time
		for _, nr := range m.Rs {
			if t := nr.Spec.Start.Time; t.After(v.Now) && !t.After(v.Now.Add(v.Horizon)) {
				starts = append(starts, t)
			}
		}
		slices.SortFunc(starts, func(a, b time.Time) int { return a.Compare(b) })
		for _, t := range starts {
			if !e.Ask.fits(freeFor(m, runs, t, time.Millisecond)) {
				cs = append(cs, cand{m.Name, t, now.sub(e.Ask)})
				break
			}
		}
	}
	sort.Slice(cs, func(a, b int) bool {
		if !cs[a].at.Equal(cs[b].at) {
			return cs[a].at.After(cs[b].at)
		}
		if cs[a].left.GPU != cs[b].left.GPU {
			return cs[a].left.GPU < cs[b].left.GPU
		}
		return cs[a].name < cs[b].name
	})
	names := make([]string, len(cs))
	at := map[string]time.Time{}
	for i, c := range cs {
		names[i], at[c.name] = c.name, c.at
	}
	return names, at
}

// nearest: the machines e may have that could ever take its share (one
// rank, its PerMachine fixed), those one rank lacks the least on now first
// (cards, then cores) — as many as it needs: what a head no time can be
// promised holds.
func (v queueView) nearest(e qEntry, runs []qRun) []string {
	type cand struct {
		name string
		lack amount
		hold int64 // ranks it holds empty
	}
	per := e.perMachine()
	var cs []cand
	for _, m := range v.Machines {
		hold := slots(m.Cap, e.Ask)
		if per > 0 {
			hold = min(hold, per)
		}
		if !v.mayHave(e, m) || hold == 0 || (e.Nodes > 0 && hold < per) {
			continue
		}
		free := freeFor(m, runs, v.Now, v.window(e)).clamped()
		cs = append(cs, cand{m.Name, e.Ask.sub(free).clamped(), hold})
	}
	sort.Slice(cs, func(a, b int) bool {
		if cs[a].lack.GPU != cs[b].lack.GPU {
			return cs[a].lack.GPU < cs[b].lack.GPU
		}
		if cs[a].lack.CPU != cs[b].lack.CPU {
			return cs[a].lack.CPU < cs[b].lack.CPU
		}
		return cs[a].name < cs[b].name
	})
	var out []string
	var held int64
	for _, c := range cs {
		if (e.Nodes > 0 && len(out) >= int(e.Nodes)) || (e.Nodes == 0 && held >= int64(e.Tasks)) {
			break
		}
		out = append(out, c.name)
		held += c.hold
	}
	return out
}

// everPossible: machines e may have could ever take its ranks (load
// aside) — fixed, enough that take its share; packed, room for all its
// ranks between them.
func (v queueView) everPossible(e qEntry) bool {
	// a job of roles: all its roles placed together on the machines as if
	// they were empty (each role alone may fit where they do not together)
	if len(e.Parts) > 0 {
		empty := v
		empty.Running = nil
		empty.Machines = make([]qMachine, len(v.Machines))
		for i, m := range v.Machines {
			m.Interactive, m.Rs, m.OthersCPU = amount{}, nil, 0
			empty.Machines[i] = m
		}
		if v.Rules != nil {
			empty.Rules = staticRules{v.Rules}
		}
		return empty.chooseParts(e, nil, v.Now, nil) != nil
	}
	per := e.perMachine()
	var machines, ranks int64
	for _, m := range v.Machines {
		if !v.mayHave(e, m) || (v.Rules != nil && !v.Rules.static(e, m.Name)) {
			continue
		}
		n := slots(m.Cap, e.Ask)
		if per > 0 {
			n = min(n, per)
		}
		if e.Nodes > 0 && n >= per {
			machines++
		}
		ranks += n
	}
	if e.Nodes > 0 {
		return machines >= int64(e.Nodes)
	}
	return ranks >= int64(e.Tasks)
}

// earliestIn: the earliest of the views' earliest times e would fit, and
// where.
func earliestIn(views []queueView, e qEntry, runs []qRun) (time.Time, []string, bool) {
	var at time.Time
	var on []string
	found := false
	for _, v := range views {
		if t, o, ok := v.earliest(e, runs); ok && (!found || t.Before(at)) {
			at, on, found = t, o, true
		}
	}
	return at, on, found
}
