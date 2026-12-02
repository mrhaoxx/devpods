// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"k8s.io/apimachinery/pkg/types"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/access"
	"github.com/mrhaoxx/devpod/internal/webui/clusters"
)

// The job queue (design 2026-11-26): users submit jobs — so many machines,
// so many cards and cores on each, for at most so long, at a priority —
// that wait in their cluster's queue for the reservable machines'
// unreserved capacity and run as job ranks (run-to-completion DevPods).
// Jobs (Job) and the priority caps (JobPriorityRule) are kept by the
// console in its own cluster; the leader schedules (queue_run.go).

// QueueRules are the queue's parameters; nil on Server turns it off.
type QueueRules struct {
	DefaultTimeLimit time.Duration // a job's, when it says none
	MaxTimeLimit     time.Duration // the longest, unless a Cluster says less
	GangTimeout      time.Duration // all ranks running within, else requeued
	PreemptGrace     time.Duration // a stopped rank's time to finish
	// LogOpenTimeout: how long stopping a job's ranks waits for each
	// rank's log to open, to keep it (default 15 s); one that does not
	// open in time is left out — the ranks are not kept for it.
	LogOpenTimeout time.Duration
	Tick           time.Duration // how often the scheduler goes round
	KeepEnded      time.Duration // an ended job's object is kept so long
	MaxJobsPerUser int           // jobs one person may have waiting or running in a cluster, unless a job rule says (0: no cap; admins none)
	Now            func() time.Time
}

func (q *QueueRules) now() time.Time {
	if q.Now != nil {
		return q.Now()
	}
	return time.Now()
}

// priorityCap: the highest priority user (in groups) may give a job in
// cluster — the highest of the JobPriorityRules whose condition holds
// for them there (none: 0); unlimited for an admin. A rule that does
// not parse gives nothing.
func (s *Server) priorityCap(ctx context.Context, user string, groups map[string]bool, cluster string) (int32, bool, error) {
	if s.ownerIsAdmin(ctx, user) {
		return 0, true, nil
	}
	rules, there, err := s.priorityRulesNow(ctx)
	if err != nil {
		return 0, false, err
	}
	var best int32
	for i := range rules {
		r := &rules[i]
		e, err := access.Parse(r.Spec.Condition)
		if err == nil && access.Unsound(e, there) != "" {
			err = errors.New(access.Unsound(e, there))
		}
		if err != nil {
			slog.Warn("job_priority_rule", "rule", r.Name, "err", err)
			continue
		}
		if e.Eval(access.Facts{User: &user, Groups: groups, Cluster: &cluster, Partitions: partSet(s.clusterPartitions(ctx)[cluster])}) == access.True && r.Spec.MaxPriority > best {
			best = r.Spec.MaxPriority
		}
	}
	return best, false, nil
}

// priorityRulesNow: the job priority rules, and the groups there are — a
// rule naming one that is not (not a glob) gives nothing: under "not" it
// would hold for everyone.
func (s *Server) priorityRulesNow(ctx context.Context) ([]devpodv1alpha1.JobPriorityRule, map[string]bool, error) {
	var rules devpodv1alpha1.JobPriorityRuleList
	if err := s.Client.List(ctx, &rules); err != nil {
		return nil, nil, err
	}
	there, _, err := s.userGroups(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	return rules.Items, there, nil
}

// jobCap: how many jobs user (in groups) may have waiting or running in
// cluster — the most of the JobPriorityRules that hold for them there and
// say (MaxJobs), else the console's default (0: no cap); none for an
// admin. A rule that does not parse gives nothing.
func (s *Server) jobCap(ctx context.Context, user string, groups map[string]bool, cluster string) (int, error) {
	if s.ownerIsAdmin(ctx, user) {
		return 0, nil
	}
	rules, there, err := s.priorityRulesNow(ctx)
	if err != nil {
		return 0, err
	}
	best, said := 0, false
	for i := range rules {
		r := &rules[i]
		if r.Spec.MaxJobs == nil {
			continue
		}
		e, err := access.Parse(r.Spec.Condition)
		if err != nil || access.Unsound(e, there) != "" {
			continue // priorityCap warns of it
		}
		if e.Eval(access.Facts{User: &user, Groups: groups, Cluster: &cluster, Partitions: partSet(s.clusterPartitions(ctx)[cluster])}) == access.True && int(*r.Spec.MaxJobs) > best {
			best, said = int(*r.Spec.MaxJobs), true
		}
	}
	if !said {
		return s.Queue.MaxJobsPerUser, nil
	}
	return best, nil
}

// maxTimeLimit: the longest time limit a job may ask in cluster — its
// Cluster's JobMaxTimeLimit, else the console's.
func (s *Server) maxTimeLimit(ctx context.Context, cluster string) time.Duration {
	if cluster != "" {
		var c devpodv1alpha1.Cluster
		if err := s.Client.Get(ctx, types.NamespacedName{Name: cluster}, &c); err == nil && c.Spec.JobMaxTimeLimit != nil && c.Spec.JobMaxTimeLimit.Duration > 0 {
			return c.Spec.JobMaxTimeLimit.Duration
		}
	}
	return s.Queue.MaxTimeLimit
}

// partialReservations: cluster's reservations may be of part of a machine
// — as its Cluster says (PartialReservations); a cluster no Cluster object
// is of (a console's own), as the console's rules say (off by default).
func (s *Server) partialReservations(ctx context.Context, cluster string) bool {
	if cluster != "" {
		var c devpodv1alpha1.Cluster
		if s.Client.Get(ctx, types.NamespacedName{Name: cluster}, &c) == nil {
			return c.Spec.PartialReservations
		}
	}
	return s.Reservations != nil && s.Reservations.Partial
}

// Why a job, or a DevPod in line, waits (a Job's status.reason while it
// is Queued; a DevPod's queue state): the CLI and the web read these words.
const (
	waitCapacity   = "capacity"   // not enough free where it may run
	waitBehind     = "behind"     // it would put off the one at the head
	waitQuota      = "quota"      // room, but over its owner's quota
	waitPreempting = "preempting" // jobs are being stopped for it
	waitNever      = "never"      // no machine it may have could ever take it
	waitRules      = "rules"      // room, but the scheduler's rules (of other Pods) take it nowhere now
	waitHeld       = "held"       // held by its owner or an admin
)

// How a job ended, or why it was put back in line (status.reason).
const (
	reasonCancelled     = "cancelled"
	reasonRankStopped   = "rank-stopped"
	reasonRankFailed    = "rank-failed"
	reasonImagePull     = "image-pull"
	reasonTimeLimit     = "time-limit"
	reasonGangTimeout   = "gang-timeout"
	reasonPreempted     = "preempted"
	reasonReserved      = "reserved" // gave way to a reservation made as it started
	reasonMachineClosed = "machine-closed"
)

// quotaOf: owner's compute quota in cc's cluster (one with no User of
// their own: the cluster's).
func (s *Server) quotaOf(ctx context.Context, cc *clusters.ClusterClients, owner string) devpodv1alpha1.UserQuota {
	var u devpodv1alpha1.User
	var up *devpodv1alpha1.User
	if s.Client.Get(ctx, types.NamespacedName{Name: owner}, &u) == nil {
		up = &u
	}
	return EffectiveQuota(up, cc.Name, s.clusterQuota(ctx, cc))
}

// ranksForQuota: job's ranks as the DevPods they would be, for counting
// them against a quota (where they run does not count).
func (s *Server) ranksForQuota(job *devpodv1alpha1.Job) []devpodv1alpha1.DevPod {
	out := make([]devpodv1alpha1.DevPod, 0, job.Spec.Ranks())
	for r := int32(0); r < job.Spec.Ranks(); r++ {
		out = append(out, *rankDevPod(job, r, "x", s.NS, ""))
	}
	return out
}

// plannedRanks: the ranks of owner's jobs among planned (what a round
// starts before the one being judged), which count as running.
func (s *Server) plannedRanks(planned []qEntry, owner string) []devpodv1alpha1.DevPod {
	var out []devpodv1alpha1.DevPod
	for _, pe := range planned {
		if pe.Job != nil && pe.Job.Spec.Owner == owner {
			out = append(out, s.ranksForQuota(pe.Job)...)
		}
	}
	return out
}

// ranksWithinQuota: job's ranks, all running beside existing, keep within
// q (nil: they do).
func (s *Server) ranksWithinQuota(q devpodv1alpha1.UserQuota, existing []devpodv1alpha1.DevPod, job *devpodv1alpha1.Job) *QuotaError {
	ranks := s.ranksForQuota(job)
	if len(ranks) == 0 {
		return nil
	}
	last := len(ranks) - 1
	return CheckQuota(q, append(existing, ranks[:last]...), &ranks[last])
}
