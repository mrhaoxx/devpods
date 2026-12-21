// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/access"
)

// waitView is GET /api/jobs/{id}/wait's answer: a waiting job's picture
// (queue_wait.go) in each view the planner tries it in, beside where it
// stands.
type waitView struct {
	At            time.Time   `json:"at"`
	Position      int32       `json:"position,omitempty"`
	ExpectedStart *time.Time  `json:"expectedStart,omitempty"`
	Reason        string      `json:"reason,omitempty"`
	Placing       bool        `json:"placing"`
	Groups        []waitGroup `json:"groups"`
}

// waitViewTTL: how long one cluster's planner view serves the pictures.
const waitViewTTL = 5 * time.Second

// cachedView: one cluster's planner view (its machines by name), or why
// it could not be read, as of at.
type cachedView struct {
	v     queueView
	nodes map[string]*corev1.Node
	err   error
	at    time.Time
	// gen: the change count it was made at (changeBus): a change said
	// since makes it old, whatever its age
	gen uint64
}

// lazyJobs: every job, listed once — on the first view not kept — and only then.
func (s *Server) lazyJobs(ctx context.Context) func() map[string]*devpodv1alpha1.Job {
	var all map[string]*devpodv1alpha1.Job
	return func() map[string]*devpodv1alpha1.Job {
		if all == nil {
			all = s.jobsByIDFrom(ctx, s.Client) // a picture: from the cache
		}
		return all
	}
}

// waitViewOf: cluster's planner view as the queue would plan from it now
// (the waiting picture's, 集群状态's and the free cards' — the same for
// every viewer, who is judged after)
// (its running jobs, of jobs(); no one waiting), kept waitViewTTL. Built on
// a context that outlives the request: the view's access checks run later.
func (s *Server) waitViewOf(ctx context.Context, cluster string, now time.Time, jobs func() map[string]*devpodv1alpha1.Job) cachedView {
	gen := s.bus().Generation()
	if c, ok := s.waitViews.Load(cluster); ok {
		if cv := c.(cachedView); cv.gen == gen && now.Sub(cv.at) < waitViewTTL && !now.Before(cv.at) {
			return cv
		}
	}
	cctx := s.inCluster(ctx, cluster)
	if cctx == nil {
		return cachedView{err: fmt.Errorf("cluster %s is away", cluster), at: now}
	}
	cctx = context.WithoutCancel(cctx)
	v, nodes, err := s.queueViewFor(cctx, s.kc(cctx), activeIn(jobs(), cluster), nil, now)
	v.QuotaOK = nil // a picture judges no quota: not kept (it holds the cluster's DevPods)
	cv := cachedView{v: v, nodes: nodes, err: err, at: now, gen: gen}
	s.waitViews.Store(cluster, cv)
	return cv
}

// joinViews: one view of several clusters' — machines and runs named
// cluster/machine, as the planner joins a partition that may span them.
func joinViews(clusters []string, views []cachedView) queueView {
	byCluster := map[string]queueView{}
	out := queueView{Room: map[string]int64{}}
	for i, c := range clusters {
		v := views[i].v
		byCluster[c] = v
		out.Now, out.Horizon = v.Now, v.Horizon
		for _, m := range v.Machines {
			m.Cluster, m.Name = c, c+"/"+m.Name
			out.Machines = append(out.Machines, m)
		}
		for name, n := range v.Room {
			out.Room[c+"/"+name] = n
		}
		for _, r := range v.Running {
			ms := make([]string, len(r.Machines))
			for k, m := range r.Machines {
				ms[k] = c + "/" + m
			}
			r.Machines = ms
			out.Running = append(out.Running, r)
		}
	}
	out.Allowed = func(e qEntry, machine string) bool {
		c, name, ok := strings.Cut(machine, "/")
		v, known := byCluster[c]
		return ok && known && (v.Allowed == nil || v.Allowed(e, name))
	}
	return out
}

// handleJobWait serves GET /api/jobs/{id}/wait: a waiting job's picture —
// to whoever may read the job; whose work holds a machine said only as
// far as the viewer may see it.
func (s *Server) handleJobWait(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	j, ok := s.jobFor(w, r, sess, false)
	if !ok {
		return
	}
	if j.Status.Phase != devpodv1alpha1.JobQueued || j.Spec.Held {
		s.writeErr(w, http.StatusConflict, "NOT_WAITING", "this job is not waiting in line", nil)
		return
	}
	ctx := r.Context()
	now := s.Queue.now()
	e := jobEntry(j)
	placing := j.Status.Reason == waitCapacity
	clusters := []string{jobCluster(j)}
	if j.Spec.Partition != "" {
		// the partition's clusters that take jobs, as the planner tries
		// them — of those, the ones the viewer is shown (as the free
		// cards are); one away stays, to say so
		shown := s.clusterGate(ctx, sess)
		clusters = nil
		for _, c := range s.partitionClusters(ctx)[j.Spec.Partition] {
			away := s.inCluster(ctx, c) == nil
			if shown(c) && (away || s.takesJobs(ctx, c)) {
				clusters = append(clusters, c)
			}
		}
	}
	out := waitView{At: now, Position: j.Status.Position, ExpectedStart: timeOf(j.Status.ExpectedStart), Reason: j.Status.Reason, Placing: placing, Groups: []waitGroup{}}
	jobs := s.lazyJobs(ctx)
	sees := s.sightOf(ctx, sess)
	views := make([]cachedView, len(clusters))
	for i, c := range clusters {
		views[i] = s.waitViewOf(ctx, c, now, jobs)
		g := waitGroupOf([]string{c}, views[i].v, views[i].err, e, placing)
		sayHolders(c, views[i].nodes, g.Parts, sees)
		out.Groups = append(out.Groups, g)
	}
	if j.Spec.AllowCrossCluster && len(clusters) > 1 {
		var ok []string
		var good []cachedView
		for i, c := range clusters {
			if views[i].err == nil {
				ok, good = append(ok, c), append(good, views[i])
			}
		}
		if len(ok) > 1 {
			g := waitGroupOf(ok, joinViews(ok, good), nil, e, placing)
			for pi := range g.Parts {
				for mi := range g.Parts[pi].Machines {
					m := &g.Parts[pi].Machines[mi]
					m.Name = strings.TrimPrefix(m.Name, m.Cluster+"/")
				}
			}
			for k, c := range ok {
				sayHolders(c, good[k].nodes, g.Parts, sees)
			}
			out.Groups = append(out.Groups, g)
		}
	}
	s.writeJSON(w, http.StatusOK, out)
}

// sightOf: whether sess sees whose work holds a machine — an admin
// everywhere; anyone else on a machine of a cluster they are shown and may
// use (the reservations page's rule). The rules read once per cluster.
func (s *Server) sightOf(ctx context.Context, sess Session) func(cluster string, n *corev1.Node) bool {
	return s.judgedBy(ctx, sess, func(d access.Decision) bool { return d.Allow })
}

// useOf: whether a machine is sess's to use, by the rules — seen, and not
// read-only to them (what is free there is free to them).
func (s *Server) useOf(ctx context.Context, sess Session) func(cluster string, n *corev1.Node) bool {
	return s.judgedBy(ctx, sess, func(d access.Decision) bool { return d.Allow && !d.ReadOnly })
}

// judgedBy: ok of the rules' decision for sess on a machine — an admin's
// always; anyone else's in a cluster they are shown. The rules read once
// per cluster.
func (s *Server) judgedBy(ctx context.Context, sess Session, ok func(access.Decision) bool) func(cluster string, n *corev1.Node) bool {
	if sess.Admin {
		return func(string, *corev1.Node) bool { return true }
	}
	shown := s.clusterGate(ctx, sess)
	// each cluster's judge read once — under a lock: a watch asks from the
	// goroutines of several informers at once
	judgeOf := memoLocked(func(cluster string) *judge {
		if cctx := s.inCluster(ctx, cluster); cctx != nil && shown(cluster) {
			jd, _ := s.policyJudge(cctx, sess.User)
			return jd
		}
		return nil
	})
	return func(cluster string, n *corev1.Node) bool {
		jd := judgeOf(cluster)
		return jd != nil && ok(jd.on(n))
	}
}

// sayHolders: of cluster's machines in parts, those the viewer may know of
// (sees) — the job's are judged for its owner; one another reads is not
// told of a machine they may not use, nor what holds it.
func sayHolders(cluster string, nodes map[string]*corev1.Node, parts []waitPart, sees func(string, *corev1.Node) bool) {
	seen := map[string]bool{}
	for pi := range parts {
		parts[pi].Machines = slices.DeleteFunc(parts[pi].Machines, func(m waitMachine) bool {
			if m.Cluster != "" && m.Cluster != cluster {
				return false
			}
			ok, known := seen[m.Name]
			if !known {
				n := nodes[m.Name]
				if n == nil {
					n = &corev1.Node{}
					n.Name = m.Name // gone, or away: judged by its name alone
				}
				ok = sees(cluster, n)
				seen[m.Name] = ok
			}
			return !ok
		})
	}
}
