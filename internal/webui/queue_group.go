// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/podrules"
	"github.com/mrhaoxx/devpod/internal/webui/clusters"
)

// The round in groups (design 2026-11-28, partitions): the clusters a
// partition links — or the ranks of a job running across them — are
// planned as one view, each machine named cluster/node there; a cluster
// no partition names is a group of its own, planned as it always was.

// QueueRound is one round over every cluster that takes jobs, a group of
// them at a time; ended jobs kept longer than KeepEnded go.
func (s *Server) QueueRound(ctx context.Context) {
	if s.Queue == nil {
		return
	}
	now := s.Queue.now()
	ctx = readReservationsOnce(ctx) // one look at the reservations for all its clusters
	var all devpodv1alpha1.JobList
	if err := s.Reader.List(ctx, &all); err != nil {
		slog.Warn("queue", "err", err)
		return
	}
	byCluster := map[string][]*devpodv1alpha1.Job{}
	endedIn := map[string][]*devpodv1alpha1.Job{}
	var unplaced, endedUnplaced []*devpodv1alpha1.Job // of a partition, not started
	for i := range all.Items {
		j := &all.Items[i]
		if j.DeletionTimestamp != nil {
			continue
		}
		if jobEnded(j.Status.Phase) {
			if j.Status.FinishedAt != nil && now.Sub(j.Status.FinishedAt.Time) > s.Queue.KeepEnded {
				// long ended (its cluster away all along, say): kept as it
				// is, or — nowhere to keep it — let go
				if s.Audit != nil && s.Audit.Store != nil {
					s.keepJob(ctx, j)
				} else if err := s.Client.Delete(ctx, j); err != nil && !apierrors.IsNotFound(err) {
					slog.Warn("queue_prune", "job", j.Name, "err", err)
				}
				continue
			}
			if j.Spec.Partition != "" && j.Status.Cluster == "" {
				endedUnplaced = append(endedUnplaced, j)
				continue
			}
			endedIn[jobCluster(j)] = append(endedIn[jobCluster(j)], j)
			continue
		}
		if j.Spec.Partition != "" && j.Status.Cluster == "" {
			unplaced = append(unplaced, j)
			continue
		}
		byCluster[jobCluster(j)] = append(byCluster[jobCluster(j)], j)
	}
	// every cluster: DevPods wait in line in each, whether or not its
	// controller runs jobs (whose jobs wait for one that does)
	visit := map[string]bool{}
	for cluster := range byCluster {
		visit[cluster] = true
	}
	for cluster := range endedIn {
		visit[cluster] = true
	}
	for _, cluster := range s.knownClusters(ctx) {
		visit[cluster] = true
	}
	// ended of a partition, never started: kept by a round over one of
	// its clusters
	partitions := s.partitionClusters(ctx)
	for _, j := range endedUnplaced {
		for _, c := range partitions[j.Spec.Partition] {
			if visit[c] {
				endedIn[c] = append(endedIn[c], j)
				break
			}
		}
	}
	// the groups: clusters a partition links, or a running job's ranks
	parent := map[string]string{}
	for c := range visit {
		parent[c] = c
	}
	var find func(string) string
	find = func(c string) string {
		if parent[c] == c {
			return c
		}
		parent[c] = find(parent[c])
		return parent[c]
	}
	union := func(a, b string) {
		if ra, rb := find(a), find(b); ra != rb {
			if rb < ra {
				ra, rb = rb, ra
			}
			parent[rb] = ra
		}
	}
	for _, cs := range partitions {
		var in []string
		for _, c := range cs {
			if visit[c] {
				in = append(in, c)
			}
		}
		for _, c := range in[min(1, len(in)):] {
			union(in[0], c)
		}
	}
	for _, js := range byCluster {
		for _, j := range js {
			for _, r := range j.Status.Ranks {
				if c := rankCluster(j, r.Rank); visit[c] {
					union(jobCluster(j), c)
				}
			}
		}
	}
	groups := map[string][]string{}
	for c := range visit {
		groups[find(c)] = append(groups[find(c)], c)
	}
	waitingIn := map[string][]*devpodv1alpha1.Job{} // a group's partition jobs not started
	for _, j := range unplaced {
		for _, c := range partitions[j.Spec.Partition] {
			if visit[c] {
				waitingIn[find(c)] = append(waitingIn[find(c)], j)
				break
			}
		}
	}
	for root, group := range groups {
		slices.Sort(group)
		jobs, ended := map[string][]*devpodv1alpha1.Job{}, map[string][]*devpodv1alpha1.Job{}
		taking := false
		for _, c := range group {
			if s.takesJobs(ctx, c) {
				jobs[c], ended[c], taking = byCluster[c], endedIn[c], true
			}
		}
		var waiting []*devpodv1alpha1.Job
		if taking {
			waiting = waitingIn[root]
		}
		s.queueGroup(ctx, group, jobs, ended, waiting, now)
	}
}

// groupPart: one cluster's part of a round over a group.
type groupPart struct {
	name    string
	cc      *clusters.ClusterClients
	ctx     context.Context
	live    map[string]map[int32]*devpodv1alpha1.DevPod
	all     map[string][]*devpodv1alpha1.DevPod
	active  []*devpodv1alpha1.Job // jobs with ranks here
	queued  []*devpodv1alpha1.Job // jobs of this cluster waiting
	waiting []qEntry              // DevPods in line here
	v       queueView
	nodes   map[string]*corev1.Node
}

// groupRound: one round in a group of clusters — the clusters of it that
// are here this round (parts; order, as the group has them), whose
// machines the round names cluster/node when the group has several.
type groupRound struct {
	s       *Server
	ctx     context.Context
	now     time.Time
	several bool
	parts   map[string]*groupPart
	order   []string
	// jobsOf: the group's jobs not ended, by cluster — a cluster named
	// (even with none) takes jobs
	jobsOf map[string][]*devpodv1alpha1.Job
}

// queueGroup is one round in a group of clusters (away ones skipped:
// their jobs keep as they are, judged when they are back): jobsOf and
// endedOf by cluster, unplaced the group's jobs of a partition not
// started. Ended jobs' ranks are cleaned up; running ones followed; the
// waiting jobs and DevPods of all its clusters planned as one.
func (s *Server) queueGroup(ctx context.Context, group []string, jobsOf, endedOf map[string][]*devpodv1alpha1.Job, unplaced []*devpodv1alpha1.Job, now time.Time) {
	g := s.groupRoundOf(ctx, group, jobsOf, endedOf, unplaced, now)
	if g == nil {
		return
	}
	g.cleanEnded(endedOf)
	active := g.follow()
	queuedP := g.waitingOfPartitions(unplaced)
	for _, c := range g.order {
		for _, j := range active {
			if jobIn(j, c) {
				g.parts[c].active = append(g.parts[c].active, j)
			}
		}
	}
	if g.readLines()+len(queuedP) == 0 {
		return
	}
	mv, viewed := g.view(queuedP)
	if len(viewed) == 0 {
		return
	}
	plan := planQueue(mv)
	g.stopVictims(plan)
	g.start(plan, mv, active, viewed)
	g.sayWaits(plan, queuedP)
}

// groupRoundOf: the round over group — each of its clusters that is here,
// with the ranks there of the group's jobs; nil: none is.
func (s *Server) groupRoundOf(ctx context.Context, group []string, jobsOf, endedOf map[string][]*devpodv1alpha1.Job, unplaced []*devpodv1alpha1.Job, now time.Time) *groupRound {
	byID := map[string]*devpodv1alpha1.Job{}
	for _, js := range jobsOf {
		for _, j := range js {
			byID[j.Name] = j
		}
	}
	for _, js := range endedOf {
		for _, j := range js {
			byID[j.Name] = j
		}
	}
	for _, j := range unplaced {
		byID[j.Name] = j
	}
	g := &groupRound{s: s, ctx: ctx, now: now, several: len(group) > 1, parts: map[string]*groupPart{}, jobsOf: jobsOf}
	for _, c := range group {
		cc := s.clientsOf(c)
		if cc == nil {
			continue
		}
		p := &groupPart{name: c, cc: cc, ctx: s.in(ctx, cc)}
		var err error
		if p.live, p.all, err = s.rankDevPods(p.ctx, cc, byID); err != nil {
			slog.Warn("queue", "cluster", c, "err", err)
			continue
		}
		g.parts[c] = p
		g.order = append(g.order, c)
	}
	if len(g.order) == 0 {
		return nil
	}
	return g
}

// keyOf: the name the round knows cluster c's machine n by (and a DevPod
// in line there).
func (g *groupRound) keyOf(c, n string) string {
	if g.several {
		return c + "/" + n
	}
	return n
}

// splitKey: the cluster and the name keyOf made k of.
func (g *groupRound) splitKey(k string) (string, string) {
	if g.several {
		c, n, _ := strings.Cut(k, "/")
		return c, n
	}
	return g.order[0], k
}

// liveOf: j's live ranks, each read in its own cluster.
func (g *groupRound) liveOf(j *devpodv1alpha1.Job) map[int32]*devpodv1alpha1.DevPod {
	out := map[int32]*devpodv1alpha1.DevPod{}
	for _, r := range j.Status.Ranks {
		if p := g.parts[rankCluster(j, r.Rank)]; p != nil && p.live[j.Name][r.Rank] != nil {
			out[r.Rank] = p.live[j.Name][r.Rank]
		}
	}
	return out
}

// allHere: every cluster j has ranks in is here this round (one away: it
// is kept as it is — not followed, cleaned up or kept — until back).
func (g *groupRound) allHere(j *devpodv1alpha1.Job) bool {
	for _, r := range j.Status.Ranks {
		if g.parts[rankCluster(j, r.Rank)] == nil {
			return false
		}
	}
	return true
}

// holders: the clusters holding ranks of j — of one not known to have
// started (a start whose status was never written), where it is to start
// again.
func (g *groupRound) holders(j *devpodv1alpha1.Job) []string {
	var out []string
	for _, c := range g.order {
		if len(g.parts[c].all[j.Name]) > 0 {
			out = append(out, c)
		}
	}
	return out
}

// allOf: j's ranks in every cluster here, those being deleted too.
func (g *groupRound) allOf(j *devpodv1alpha1.Job) []*devpodv1alpha1.DevPod {
	var out []*devpodv1alpha1.DevPod
	for _, c := range g.order {
		out = append(out, g.parts[c].all[j.Name]...)
	}
	return out
}

// takes: cluster c runs jobs.
func (g *groupRound) takes(c string) bool {
	_, ok := g.jobsOf[c]
	return ok
}

// partOf: the part j is handled in — its cluster's; not started (as far
// as its status says), that of a cluster holding ranks of it, if any.
func (g *groupRound) partOf(j *devpodv1alpha1.Job) *groupPart {
	if p := g.parts[jobCluster(j)]; p != nil {
		return p
	}
	if hs := g.holders(j); len(hs) > 0 {
		return g.parts[hs[0]]
	}
	return g.parts[g.order[0]]
}

// cleanEnded: the ended jobs' ranks are cleaned up; gone, and their
// output kept, the job is kept and out of the cluster.
func (g *groupRound) cleanEnded(endedOf map[string][]*devpodv1alpha1.Job) {
	for _, c := range g.order {
		for _, j := range endedOf[c] {
			if !g.allHere(j) {
				continue
			}
			if len(g.allOf(j)) > 0 {
				p := g.partOf(j)
				g.s.cleanUpJob(p.ctx, p.cc, j)
				continue
			}
			if _, cleaning := g.s.queueCleaning.Load(j.Name); !cleaning {
				g.s.keepJob(g.ctx, j)
			}
		}
	}
}

// follow: the jobs of each cluster — followed while they run (those still
// starting or running after are returned), else put in its part's line.
func (g *groupRound) follow() []*devpodv1alpha1.Job {
	s, now := g.s, g.now
	var active []*devpodv1alpha1.Job
	for _, c := range g.order {
		p := g.parts[c]
		for _, j := range g.jobsOf[c] {
			switch j.Status.Phase {
			case devpodv1alpha1.JobStarting, devpodv1alpha1.JobRunning:
				if !g.allHere(j) { // its machines stay its own meanwhile
					active = append(active, j)
					continue
				}
				s.followJob(p.ctx, p.cc, j, g.liveOf(j), now)
				if j.Status.Phase == devpodv1alpha1.JobStarting || j.Status.Phase == devpodv1alpha1.JobRunning {
					active = append(active, j)
				}
			default:
				if j.Spec.Cancelled != nil {
					s.endJob(p.ctx, p.cc, j, devpodv1alpha1.JobCancelled, reasonCancelled, nil, now)
					continue
				}
				if j.Spec.Held {
					s.holdJob(g.ctx, j)
					continue
				}
				// a former start's ranks still going (being deleted, their
				// Pods in their grace): it waits for them to be gone, or its
				// new ranks would be taken for them
				if leftover(j, g.allOf(j)) {
					continue
				}
				p.queued = append(p.queued, j)
			}
		}
	}
	return active
}

// waitingOfPartitions: of unplaced (the group's jobs of a partition not
// started), those in line — one cancelled is ended, one held is held, one
// whose former start's ranks are still going waits for them.
func (g *groupRound) waitingOfPartitions(unplaced []*devpodv1alpha1.Job) []*devpodv1alpha1.Job {
	var queuedP []*devpodv1alpha1.Job
	for _, j := range unplaced {
		switch {
		case j.Spec.Cancelled != nil:
			p := g.partOf(j)
			g.s.endJob(p.ctx, p.cc, j, devpodv1alpha1.JobCancelled, reasonCancelled, nil, g.now)
		case j.Spec.Held:
			g.s.holdJob(g.ctx, j)
		case leftover(j, g.allOf(j)):
		default:
			queuedP = append(queuedP, j)
		}
	}
	return queuedP
}

// readLines: the DevPods waiting in line in each cluster — in the cache,
// as a round reads them — put in its part's; how many jobs and DevPods
// wait in the parts in all. The queue's pins are swept on the way.
func (g *groupRound) readLines() int {
	s, now := g.s, g.now
	lines := 0
	for _, c := range g.order {
		p := g.parts[c]
		var dps devpodv1alpha1.DevPodList
		if err := p.cc.Client.List(p.ctx, &dps, client.InNamespace(s.NS)); err != nil {
			slog.Warn("queue", "cluster", c, "err", err)
			continue
		}
		var pods corev1.PodList
		if err := p.cc.Client.List(p.ctx, &pods, client.InNamespace(s.NS)); err != nil {
			slog.Warn("queue", "cluster", c, "err", err)
			continue
		}
		podOf := map[string]*corev1.Pod{}
		for i := range pods.Items {
			podOf[pods.Items[i].Name] = &pods.Items[i]
		}
		s.sweepAutoPins(p.ctx, p.cc, dps.Items, podOf, now)
		for i := range dps.Items {
			dp := &dps.Items[i]
			since, inLine := queuedAt(dp)
			if !inLine || dp.Spec.Running || dp.DeletionTimestamp != nil || dp.Spec.Pod == nil {
				continue
			}
			// pinned inside its owner's reservation begun meanwhile: that
			// room is theirs, not the line's
			if s.startInOwnReservation(p.ctx, p.cc, dp) {
				continue
			}
			if e, ok := s.lineEntry(p.ctx, p.cc, dp, since, now); ok {
				p.waiting = append(p.waiting, e)
			}
		}
		lines += len(p.queued) + len(p.waiting)
	}
	return lines
}

// view: the views of each part made one, with all that waits (queuedP:
// the partitions' jobs) as its entries; and the clusters viewed (a
// cluster whose view could not be read is left out; none: no view).
func (g *groupRound) view(queuedP []*devpodv1alpha1.Job) (queueView, []string) {
	s, now, parts := g.s, g.now, g.parts
	var viewed []string
	for _, c := range g.order {
		p := parts[c]
		v, nodes, err := s.queueViewFor(p.ctx, p.cc, p.active, nil, now)
		if err != nil {
			slog.Warn("queue", "cluster", c, "err", err)
			continue
		}
		p.v, p.nodes = v, nodes
		viewed = append(viewed, c)
	}
	if len(viewed) == 0 {
		return queueView{}, nil
	}
	var mv queueView
	var entries []qEntry
	if !g.several {
		p := parts[viewed[0]]
		mv = p.v
		for _, j := range p.queued {
			entries = append(entries, jobEntry(j))
		}
		if g.takes(p.name) {
			for _, j := range queuedP {
				entries = append(entries, jobEntry(j))
			}
		}
		entries = append(entries, p.waiting...)
		mv.Queued = entries
		return mv, viewed
	}
	mv = queueView{Now: now, Horizon: parts[viewed[0]].v.Horizon, Room: map[string]int64{}}
	for _, c := range viewed {
		p := parts[c]
		for _, m := range p.v.Machines {
			m.Name, m.Cluster = g.keyOf(c, m.Name), c
			mv.Machines = append(mv.Machines, m)
		}
		for _, r := range p.v.Running {
			ms := make([]string, len(r.Machines))
			for i, n := range r.Machines {
				ms[i] = g.keyOf(c, n)
			}
			r.Machines = ms
			mv.Running = append(mv.Running, r)
		}
		for n, left := range p.v.Room {
			mv.Room[g.keyOf(c, n)] = left
		}
		for _, j := range p.queued {
			e := jobEntry(j)
			e.Clusters = []string{c}
			entries = append(entries, e)
		}
		for _, e := range p.waiting {
			e.Key, e.Clusters = g.keyOf(c, e.Key), []string{c} // a name may wait in two clusters
			if e.Only != "" {
				e.Only = g.keyOf(c, e.Only)
			}
			if e.Avoid != "" {
				e.Avoid = g.keyOf(c, e.Avoid)
			}
			entries = append(entries, e)
		}
	}
	mv.Allowed = func(e qEntry, name string) bool {
		c, n := g.splitKey(name)
		p := parts[c]
		return p != nil && p.v.Machines != nil && (p.v.Allowed == nil || p.v.Allowed(e, n))
	}
	rules := rulesAcross{parts: map[string]schedRules{}, split: g.splitKey, key: g.keyOf}
	for _, c := range viewed {
		if p := parts[c]; p != nil && p.v.Rules != nil {
			rules.parts[c] = p.v.Rules
		}
	}
	mv.Rules = rules
	mv.QuotaOK = quotaAcross(func(c string) func(qEntry, []qEntry, []string) bool {
		if p := parts[c]; p != nil {
			return p.v.QuotaOK
		}
		return nil
	})
	members := s.partitionClusters(g.ctx)
	for _, j := range queuedP {
		e := jobEntry(j)
		takes := g.takes
		if slices.ContainsFunc(jobSpecs(j), podrules.HasInterPodRules) {
			// its rules see only its owner's Pods where the controller
			// narrows them: elsewhere they would see everyone's
			takes = func(c string) bool { return g.takes(c) && g.s.narrowsRules(g.ctx, c) }
		}
		if e.Clusters = partitionEntryClusters(members[j.Spec.Partition], g.holders(j), viewed, takes); len(e.Clusters) == 0 {
			continue // none of its clusters here this round
		}
		e.OneCluster = !j.Spec.AllowCrossCluster
		entries = append(entries, e)
	}
	mv.Queued = entries
	return mv, viewed
}

// stopVictims: the jobs plan stops for another are stopped.
func (g *groupRound) stopVictims(plan queuePlan) {
	for _, victim := range plan.Preempt {
		p := g.partOf(victim)
		g.s.recordJob(p.ctx, systemEvent("system:queue"), victim, "preempted", "for "+preemptedFor(plan, victim.Name))
		g.s.stopForOthers(p.ctx, p.cc, victim, reasonPreempted)
	}
}

// start carries out plan's starts in the view mv it was made from (of the
// clusters viewed): a DevPod is started where it says; a job's ranks are
// made — one that may not be stopped gives way to a reservation made
// meanwhile.
func (g *groupRound) start(plan queuePlan, mv queueView, active []*devpodv1alpha1.Job, viewed []string) {
	s, ctx, now, parts := g.s, g.ctx, g.now, g.parts
	// the port blocks running jobs have, by machine
	ports := map[string]map[int32]bool{}
	for _, j := range active {
		lo, _ := jobPortsOf(j)
		for _, r := range j.Status.Ranks {
			k := g.keyOf(rankCluster(j, r.Rank), r.Node)
			if ports[k] == nil {
				ports[k] = map[int32]bool{}
			}
			ports[k][lo] = true
		}
	}
	if s.queueBeforeStarts != nil {
		s.queueBeforeStarts()
	}
	// what runs while the jobs start: not the jobs stopped for others, and
	// each started one from its start on
	runs := slices.DeleteFunc(slices.Clone(mv.Running), func(r qRun) bool {
		return slices.ContainsFunc(plan.Preempt, func(p *devpodv1alpha1.Job) bool { return p.Name == r.Key })
	})
	placesOf := func(ms []string) []rankPlace {
		out := make([]rankPlace, 0, len(ms))
		for _, k := range ms {
			c, n := g.splitKey(k)
			p := parts[c]
			out = append(out, rankPlace{cluster: c, cc: p.cc, ctx: p.ctx, node: n, key: k, obj: p.nodes[n], room: p.v.Room})
		}
		return out
	}
	for _, st := range plan.Starts {
		places := placesOf(st.Machines)
		if st.Entry.DevPod != nil {
			pl := places[0]
			s.startQueuedDevPod(pl.ctx, pl.cc, st.Entry.DevPod, pl.node, st.ClearsAt)
			continue
		}
		j := st.Entry.Job
		if !s.startJobAt(ctx, j, places, ports, now) {
			continue
		}
		// a job that may not be stopped, once it has said it starts, looks
		// at the reservations afresh: one made since the plan was read
		// (whose own look did not see this job yet) is given way to
		if !j.Spec.Preemptible && s.Reservations != nil {
			if fresh, err := s.nodeReservations(readReservationsAfresh(ctx)); knownIn(err, viewed...) == nil {
				kept := true
				for _, c := range viewed {
					local := st
					local.Machines = nil
					for _, pl := range places {
						if pl.cluster == c {
							local.Machines = append(local.Machines, pl.node)
						}
					}
					if len(local.Machines) > 0 && !keptBesideReservations(parts[c].v, local, fresh, s.resCluster(parts[c].ctx), localRuns(runs, c, g.several)) {
						kept = false
					}
				}
				if !kept {
					p := parts[places[0].cluster]
					s.requeueJob(p.ctx, p.cc, j, reasonReserved)
					continue
				}
			}
		}
		runs = append(runs, qRun{Key: st.Entry.Key, Job: j, Machines: st.Machines, Ask: st.Entry.Ask, PerRank: st.Entry.perRank(), Until: now.Add(st.Entry.Limit),
			Preemptible: st.Entry.Preemptible, Priority: st.Entry.Priority, Started: now})
	}
}

// sayWaits: where each waiting DevPod and job stands by plan, written
// only when it changed (a DevPod's on the copy the round read: changed
// meanwhile, the next round writes it).
func (g *groupRound) sayWaits(plan queuePlan, queuedP []*devpodv1alpha1.Job) {
	for _, c := range g.order {
		p := g.parts[c]
		for _, e := range p.waiting {
			w, ok := plan.Waits[g.keyOf(c, e.Key)]
			if !ok {
				continue
			}
			cp := e.DevPod.DeepCopy()
			if !setQueueState(cp, queueState{Position: w.Position, Reason: w.Reason, Detail: w.Detail, Expected: w.Expected}) {
				continue
			}
			if err := p.cc.Client.Update(p.ctx, cp); err != nil && !apierrors.IsConflict(err) {
				slog.Warn("queue_devpod_state", "devpod", cp.Name, "err", err)
			}
		}
	}
	waitingJobs := slices.Clone(queuedP)
	for _, c := range g.order {
		waitingJobs = append(waitingJobs, g.parts[c].queued...)
	}
	for _, j := range waitingJobs {
		w, ok := plan.Waits[j.Name]
		if !ok {
			continue
		}
		var exp *metav1.Time
		if w.Expected != nil {
			t := metav1.NewTime(*w.Expected)
			exp = &t
		}
		if j.Status.Phase == devpodv1alpha1.JobQueued && j.Status.Position == w.Position && j.Status.Reason == w.Reason &&
			maps.Equal(j.Status.Detail, w.Detail) && reflect.DeepEqual(timeOf(j.Status.ExpectedStart), timeOf(exp)) {
			continue
		}
		j.Status.Phase, j.Status.Position, j.Status.Reason, j.Status.Detail, j.Status.ExpectedStart = devpodv1alpha1.JobQueued, w.Position, w.Reason, w.Detail, exp
		g.s.writeJobStatus(g.ctx, j)
	}
}

// localRuns: of a group's runs, those on cluster c's machines, by their
// own names (a group of several names them cluster/node).
func localRuns(runs []qRun, c string, several bool) []qRun {
	if !several {
		return runs
	}
	var out []qRun
	for _, r := range runs {
		var ms []string
		for _, k := range r.Machines {
			if kc, n, _ := strings.Cut(k, "/"); kc == c {
				ms = append(ms, n)
			}
		}
		if len(ms) > 0 {
			r.Machines = ms
			out = append(out, r)
		}
	}
	return out
}

// rankPlace: where one rank of a start goes — its cluster (clients, a
// context in it), the machine (and its Node), the name the round knows
// the machine by, and that cluster's room by machine.
type rankPlace struct {
	cluster string
	cc      *clusters.ClusterClients
	ctx     context.Context
	node    string
	key     string
	obj     *corev1.Node
	room    map[string]int64
}

// startJobAt makes j's ranks where places say (rank r at places[r]) and
// marks it Starting — of a partition, in places[0]'s cluster; across
// clusters, each rank its own. A rank found made already (a round that
// did not get to say so) is taken as it is; any other failure takes back
// what was made.
func (s *Server) startJobAt(ctx context.Context, j *devpodv1alpha1.Job, places []rankPlace, ports map[string]map[int32]bool, now time.Time) bool {
	keys := make([]string, len(places))
	spans := false
	for i, pl := range places {
		keys[i] = pl.key
		spans = spans || pl.cluster != places[0].cluster
	}
	// a port block no job on these machines has
	j.Status.PortBase = pickPorts(j, keys, ports)
	// a job across clusters is on the host network (its submission says
	// so): every rank finds rank 0 at its machine's address. (A job of
	// roles: the master role's first replica.)
	lead := masterRank(j)
	if int(lead) >= len(places) {
		lead = 0
	}
	hostNet := j.Spec.Template.Spec.HostNetwork
	master := masterAddr(j, rankNameOf(j, lead), s.NS, hostNet, internalIP(places[lead].obj))
	// a job of roles tells each replica where the others are: by name, or
	// (the host's network) each at its machine's address
	var addrs []string
	if j.Spec.HasRoles() && hostNet {
		for _, pl := range places {
			addrs = append(addrs, internalIP(pl.obj))
		}
	}
	ranks := make([]devpodv1alpha1.JobRank, 0, len(places))
	type madeAt struct {
		dp *devpodv1alpha1.DevPod
		pl rankPlace
	}
	var made []madeAt
	undo := func() {
		for _, m := range made {
			if err := m.pl.cc.Client.Delete(m.pl.ctx, m.dp); err != nil && !apierrors.IsNotFound(err) {
				slog.Warn("queue_start_undo", "job", j.Name, "devpod", m.dp.Name, "err", err)
			}
		}
	}
	// each rank's place among the job's on its machine, and how many are there
	here, local := map[string]int{}, make([]int, len(places))
	for r, pl := range places {
		local[r] = here[pl.key]
		here[pl.key]++
	}
	// each rank's cores asked of Kubernetes: what other pods (and all else
	// there) leave it, when that is less than its cores — its limit stays
	// its cores, all of which it may use
	cores := j.Spec.CPUsPerNode.MilliValue()
	request := map[string]int64{}
	for _, pl := range places {
		request[pl.key] = cores
		if left, ok := pl.room[pl.node]; ok && left > 0 && left/int64(here[pl.key]) < cores {
			request[pl.key] = left / int64(here[pl.key])
		}
	}
	for r, pl := range places {
		dp := rankDevPodAt(j, int32(r), pl.node, s.NS, master, addrs, s.clusterEnvOf(pl.ctx, pl.cluster)...)
		s.markRulesAsWritten(withBound(pl.ctx, j.Spec.Owner, boundOf(j)), dp)
		c := &dp.Spec.Pod.Spec.Containers[0]
		cores := rankAsk(j, int32(r)).CPU // a job of roles: its role's
		c.Env = append(c.Env, corev1.EnvVar{Name: "DEVPOD_LOCAL_TASK", Value: strconv.Itoa(local[r])},
			corev1.EnvVar{Name: "DEVPOD_TASKS_HERE", Value: strconv.Itoa(here[pl.key])})
		if req := request[pl.key]; req < cores && c.Resources.Requests != nil {
			c.Resources.Requests[corev1.ResourceCPU] = *resource.NewMilliQuantity(req, resource.DecimalSI)
		}
		if j.Spec.Attach != "" && s.Queue.GangTimeout > 0 {
			// it waits for its submitter as long as this start may take (the
			// others' images may be slow to come) and a little: it is gone
			// with the start, if that times out
			c.Env = append(c.Env, corev1.EnvVar{Name: "SUPERVISOR_ATTACH_WAIT", Value: (s.Queue.GangTimeout + time.Minute).String()})
		}
		node := pl.node
		if err := pl.cc.Client.Create(pl.ctx, dp); err != nil {
			if !apierrors.IsAlreadyExists(err) {
				slog.Warn("queue_start", "job", j.Name, "rank", r, "cluster", pl.cluster, "err", err)
				undo()
				return false
			}
			// made already: taken as it is only if it is this start's
			// (one of a former start is going: this start waits for it)
			var cur devpodv1alpha1.DevPod
			if err := pl.cc.Reader.Get(pl.ctx, types.NamespacedName{Namespace: s.NS, Name: dp.Name}, &cur); err != nil ||
				!isRankOf(&cur, j) || cur.DeletionTimestamp != nil || attemptOf(&cur) != j.Status.Attempts+1 {
				slog.Info("queue_start_waits", "job", j.Name, "devpod", dp.Name)
				undo()
				return false
			}
			if pinnedNode(&cur) != "" {
				node = pinnedNode(&cur)
			}
			if r == 0 { // made by a round that did not get to say so: its block is the job's
				for _, e := range cur.Spec.Pod.Spec.Containers[0].Env {
					if b, err := strconv.Atoi(e.Value); e.Name == "MASTER_PORT" && err == nil {
						j.Status.PortBase = int32(b)
					}
				}
			}
		} else {
			made = append(made, madeAt{dp, pl})
		}
		rk := devpodv1alpha1.JobRank{Rank: int32(r), Node: node, DevPod: dp.Name}
		if role, i := j.Spec.RoleOf(int32(r)); role != nil {
			rk.Role, rk.RoleIndex = role.Name, i
		}
		if spans {
			rk.Cluster = pl.cluster
		}
		ranks = append(ranks, rk)
	}
	t := metav1.NewTime(now)
	j.Status.Phase, j.Status.AttemptAt, j.Status.Ranks = devpodv1alpha1.JobStarting, &t, ranks
	if j.Spec.Partition != "" {
		j.Status.Cluster = places[0].cluster
	}
	j.Status.Attempts++
	j.Status.Reason, j.Status.Detail, j.Status.Position, j.Status.ExpectedStart, j.Status.StartedAt = "", nil, 0, nil, nil
	written := s.writeJobStatus(ctx, j)
	if written {
		// what the next start this round has left
		for _, pl := range places {
			if _, ok := pl.room[pl.node]; ok {
				pl.room[pl.node] -= request[pl.key]
			}
		}
		slog.Info("queue_job_start", "job", j.Name, "owner", j.Spec.Owner, "machines", keys)
		ev := systemEvent("system:queue")
		ev.Node = places[0].node
		s.recordJob(ctx, ev, j, "start", strings.Join(keys, ","))
	}
	for _, k := range keys {
		if ports[k] == nil {
			ports[k] = map[int32]bool{}
		}
		ports[k][j.Status.PortBase] = true
	}
	// not written (cancelled meanwhile): its ranks are cleaned up by the
	// rounds that find them, as an ended job's
	return written
}

// quotaAcross: the QuotaOK of a group of several clusters (machines named
// cluster/node) — an entry within its owner's quota in each cluster its
// ranks would go to (at), judged there by that cluster's own (quotaIn; nil:
// none there) with its ranks there only, beside the entries the round
// started there (with theirs there only).
func quotaAcross(quotaIn func(c string) func(qEntry, []qEntry, []string) bool) func(qEntry, []qEntry, []string) bool {
	return func(e qEntry, planned []qEntry, at []string) bool {
		for c, n := range ranksIn(at) {
			ok := quotaIn(c)
			if ok == nil {
				continue
			}
			var there []qEntry
			for _, p := range planned {
				if k := ranksIn(p.At)[c]; k > 0 {
					there = append(there, withRanks(p, k))
				}
			}
			if !ok(withRanks(e, n), there, nil) {
				return false
			}
		}
		return true
	}
}

// ranksIn: of ranks' machines (cluster/node), how many are in each cluster.
func ranksIn(at []string) map[string]int {
	out := map[string]int{}
	for _, k := range at {
		c, _, _ := strings.Cut(k, "/")
		out[c]++
	}
	return out
}

// withRanks: e as n ranks (those of it in one cluster), packed; its job
// copied to say so when it has other than n.
func withRanks(e qEntry, n int) qEntry {
	e.Nodes, e.PerMachine, e.Tasks = 0, 0, int32(n)
	if e.Job != nil && e.Job.Spec.Ranks() != int32(n) {
		j := e.Job.DeepCopy()
		j.Spec.Tasks = int32(n)
		e.Job = j
	}
	return e
}

// partitionEntryClusters: where a waiting job of a partition (of members)
// may start this round — those of its clusters here that run jobs; its
// ranks made already by a start never said (holders), only where they
// are, to be taken as they are. None: not this round.
func partitionEntryClusters(members, holders, here []string, takes func(string) bool) []string {
	may := members
	if len(holders) > 0 {
		may = holders
	}
	var out []string
	for _, c := range may {
		if slices.Contains(here, c) && takes(c) {
			out = append(out, c)
		}
	}
	return out
}
