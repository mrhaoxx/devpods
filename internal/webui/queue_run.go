// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/access"
	"github.com/mrhaoxx/devpod/internal/audit/store"
	"github.com/mrhaoxx/devpod/internal/gpures"
	"github.com/mrhaoxx/devpod/internal/render"
	"github.com/mrhaoxx/devpod/internal/webui/clusters"
)

// The scheduler (design 2026-11-26), on whichever replica leads: every
// Tick, for each cluster that takes jobs, it follows the jobs running
// there by their rank DevPods (found by label: nothing it made is
// forgotten across restarts), ends those that ended, plans the queue and
// carries the plan out. What it knows of running jobs is their Job
// objects, read afresh each round; ranks are made under fixed names, so
// a rank made twice is found, not doubled.

// jobRankGrace: how long a starting job's rank may be missing (not yet
// seen) before it counts as stopped.
const jobRankGrace = time.Minute

// maxGangTimeouts: how many times a job's ranks may fail to all be on
// their machines in time before the job fails.
const maxGangTimeouts = 3

// jobCleanupTimeout bounds keeping an ended job's output and deleting
// its ranks (in the background, off the round).
const jobCleanupTimeout = 10 * time.Minute

// RunQueue schedules every Tick while leads says this replica leads (nil:
// it always does), until ctx ends. Without the queue it returns at once.
func (s *Server) RunQueue(ctx context.Context, leads func() bool) {
	if s.Queue == nil {
		return
	}
	t := time.NewTicker(s.Queue.Tick)
	defer t.Stop()
	go s.watchQueued(ctx, leads)
	nudged := s.nudges()
	for {
		if leads == nil || leads() {
			s.QueueRound(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-nudged:
		}
	}
}

// rankDevPods: cluster's ranks of jobs (by id), by job — live: by rank,
// not being deleted; all: any, being deleted too. A DevPod that names a
// job but is not a rank the queue made of it (its name, owner) is not
// one: as any other DevPod.
func (s *Server) rankDevPods(ctx context.Context, cc *clusters.ClusterClients, jobs map[string]*devpodv1alpha1.Job) (live map[string]map[int32]*devpodv1alpha1.DevPod, all map[string][]*devpodv1alpha1.DevPod, err error) {
	var l devpodv1alpha1.DevPodList
	if err := cc.Client.List(ctx, &l, client.InNamespace(s.NS), client.HasLabels{jobLabel}); err != nil {
		return nil, nil, err
	}
	live, all = map[string]map[int32]*devpodv1alpha1.DevPod{}, map[string][]*devpodv1alpha1.DevPod{}
	for i := range l.Items {
		d := &l.Items[i]
		if d.Spec.Job == nil {
			continue
		}
		j := jobs[d.Spec.Job.Name]
		if j == nil || !isRankOf(d, j) {
			continue
		}
		all[j.Name] = append(all[j.Name], d)
		if d.DeletionTimestamp != nil {
			continue
		}
		if live[j.Name] == nil {
			live[j.Name] = map[int32]*devpodv1alpha1.DevPod{}
		}
		live[j.Name][d.Spec.Job.Rank] = d
	}
	return live, all, nil
}

// leftover: of a waiting job j's ranks ds, one of a former start (or
// being deleted) is still there. Ranks of the start it is making (made,
// but the round making them did not get to say so) are not.
func leftover(j *devpodv1alpha1.Job, ds []*devpodv1alpha1.DevPod) bool {
	return slices.ContainsFunc(ds, func(d *devpodv1alpha1.DevPod) bool {
		return d.DeletionTimestamp != nil || attemptOf(d) != j.Status.Attempts+1
	})
}

// followJob brings a starting or running job up to date with its ranks:
// all done — Succeeded; one failed — Failed; one stopped or gone —
// Failed; all running — Running; ranks not all running within the gang
// timeout — queued again; out of time — TimedOut; asked to — Cancelled.
func (s *Server) followJob(ctx context.Context, cc *clusters.ClusterClients, j *devpodv1alpha1.Job, ranks map[int32]*devpodv1alpha1.DevPod, now time.Time) {
	if j.Spec.Cancelled != nil {
		s.endJob(ctx, cc, j, devpodv1alpha1.JobCancelled, reasonCancelled, nil, now)
		return
	}
	n := j.Spec.Ranks()
	graceOver := j.Status.Phase == devpodv1alpha1.JobRunning || j.Status.AttemptAt == nil || now.Sub(j.Status.AttemptAt.Time) > jobRankGrace
	status := make([]devpodv1alpha1.JobRank, n)
	for _, r := range j.Status.Ranks {
		if r.Rank >= 0 && r.Rank < n {
			status[r.Rank] = r
		}
	}
	allStarted, allDone := true, true // started: on its machine (the gang)
	var failed, pullFailed *devpodv1alpha1.JobRank
	var pullWhy string
	deadline := false // a rank Kubernetes ended at its deadline
	// a job of roles with a master: only the master's replicas' ends are
	// the job's — another role's replica that ends, fails or is lost is
	// said so in its rank, and the job goes on
	master := j.Spec.MasterRole()
	for r := int32(0); r < n; r++ {
		rk := &status[r]
		rk.Rank = r
		d := ranks[r]
		role, roleIndex := j.Spec.RoleOf(r)
		counts := role == nil || master == nil || role.Master
		if role != nil {
			rk.Role, rk.RoleIndex = role.Name, roleIndex
			// asked of it from inside the job (dp job stop / restart)
			switch {
			case rk.Want == "stop" && d != nil:
				s.deleteRank(ctx, cc, j, r)
			case rk.Want == "stop":
				rk.Want, rk.Phase, rk.ExitCode = "", rankStopped, nil
			case rk.Want == "restart" && d != nil:
				s.deleteRank(ctx, cc, j, r)
				rk.Phase, rk.ExitCode = rankRestarting, nil
				continue
			case rk.Want == "restart":
				rk.Phase, rk.ExitCode = rankRestarting, nil
				if s.remakeRank(ctx, cc, j, r, rk.Node) {
					rk.Want = ""
					rk.Restarts++
				}
				continue
			}
		}
		if d == nil || !d.Spec.Running {
			if !counts {
				// gone, or stopped: ended as far as the job goes
				if rk.Phase != rankStopped && rk.Phase != rankRestarting && graceOver {
					rk.Phase = rankLost
				}
				continue
			}
			if graceOver {
				s.endJob(ctx, cc, j, devpodv1alpha1.JobFailed, reasonRankStopped, map[string]string{"rank": itoa(r)}, now)
				return
			}
			allStarted, allDone = false, false
			continue
		}
		rk.DevPod, rk.Phase, rk.ExitCode = d.Name, string(d.Status.Phase), d.Status.ExitCode
		if node := pinnedNode(d); node != "" {
			rk.Node = node
		}
		switch d.Status.Phase {
		case devpodv1alpha1.DevPodFailed:
			if !counts {
				break // its own end, not the job's
			}
			if failed == nil {
				failed = rk
			}
			if strings.HasPrefix(d.Status.Message, devpodv1alpha1.RankDeadlineMessage) {
				deadline = true
			}
		case devpodv1alpha1.DevPodSucceeded, devpodv1alpha1.DevPodRunning:
		default:
			// a gang is its ranks on their machines together: what comes
			// after — pulling the image, starting — is the job's own time
			placed, pull := s.rankPodNow(ctx, cc, j, r, d)
			switch {
			case pull != "":
				rk.Phase = string(devpodv1alpha1.DevPodFailed)
				if counts && pullFailed == nil {
					pullFailed, pullWhy = rk, pull
				}
			case !placed:
				allStarted = false
			}
		}
		if counts && d.Status.Phase != devpodv1alpha1.DevPodSucceeded {
			allDone = false
		}
	}
	changed := !reflect.DeepEqual(j.Status.Ranks, status)
	j.Status.Ranks = status
	limit := j.Spec.TimeLimit.Duration
	switch {
	case deadline:
		s.endJob(ctx, cc, j, devpodv1alpha1.JobTimedOut, reasonTimeLimit, nil, now)
	case failed != nil:
		detail := map[string]string{"rank": itoa(failed.Rank)}
		if failed.ExitCode != nil {
			detail["exit"] = itoa(*failed.ExitCode)
		}
		s.endJob(ctx, cc, j, devpodv1alpha1.JobFailed, reasonRankFailed, detail, now)
	case pullFailed != nil:
		// its image cannot be pulled: it is not going to start
		s.endJob(ctx, cc, j, devpodv1alpha1.JobFailed, reasonImagePull, map[string]string{"rank": itoa(pullFailed.Rank), "why": pullWhy}, now)
	case allDone:
		s.endJob(ctx, cc, j, devpodv1alpha1.JobSucceeded, "", nil, now)
	case (j.Status.Phase == devpodv1alpha1.JobRunning || j.Status.Phase == devpodv1alpha1.JobStarting) &&
		(j.Status.AttemptAt != nil || j.Status.StartedAt != nil) && !now.Before(jobSince(j, now).Add(limit)):
		// its time, counted from its start being made: starting counts
		s.endJob(ctx, cc, j, devpodv1alpha1.JobTimedOut, reasonTimeLimit, nil, now)
	case j.Status.Phase == devpodv1alpha1.JobStarting && allStarted:
		t := metav1.NewTime(now)
		j.Status.Phase, j.Status.StartedAt = devpodv1alpha1.JobRunning, &t
		s.writeJobStatus(ctx, j)
	case j.Status.Phase == devpodv1alpha1.JobStarting && j.Status.AttemptAt != nil && now.Sub(j.Status.AttemptAt.Time) > s.Queue.GangTimeout:
		j.Status.GangTimeouts++
		if j.Status.GangTimeouts >= maxGangTimeouts {
			// it is not going to start: say what kept it
			s.endJob(ctx, cc, j, devpodv1alpha1.JobFailed, reasonGangTimeout, s.whyNotStarted(ctx, cc, j, ranks), now)
			return
		}
		s.requeueJob(ctx, cc, j, reasonGangTimeout)
	case changed:
		s.writeJobStatus(ctx, j)
	}
}

// A rank's phase when its DevPod is not there to say one: stopped (asked,
// dp job stop), being made again (dp job restart), or gone by itself — of
// a role whose end is not the job's.
const (
	rankStopped    = "Stopped"
	rankRestarting = "Restarting"
	rankLost       = "Lost"
)

// deleteRank deletes rank r's DevPod (gone already: fine).
func (s *Server) deleteRank(ctx context.Context, cc *clusters.ClusterClients, j *devpodv1alpha1.Job, r int32) {
	rctx, rcc := s.rankIn(ctx, cc, j, r)
	if rcc == nil {
		return
	}
	dp := &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: rankNameOf(j, r), Namespace: s.NS}}
	if err := rcc.Client.Delete(rctx, dp); err != nil && !apierrors.IsNotFound(err) {
		slog.Warn("queue_delete_rank", "job", j.Name, "devpod", dp.Name, "err", err)
	}
}

// remakeRank makes rank r of a running job of roles again on node, as
// its start made it (the same name, machine, role and peers); false while
// it cannot be yet (the one before still going).
func (s *Server) remakeRank(ctx context.Context, cc *clusters.ClusterClients, j *devpodv1alpha1.Job, r int32, node string) bool {
	rctx, rcc := s.rankIn(ctx, cc, j, r)
	if rcc == nil || node == "" {
		return false
	}
	// where the others are: by name, or (the host's network) each at its
	// machine's address
	ipOf := func(name string) string {
		var n corev1.Node
		if name == "" || rcc.Client.Get(rctx, types.NamespacedName{Name: name}, &n) != nil {
			return ""
		}
		return internalIP(&n)
	}
	lead := masterRank(j)
	leadNode := ""
	var addrs []string
	for _, rk := range j.Status.Ranks {
		if rk.Rank == lead {
			leadNode = rk.Node
		}
	}
	// the ranks on the host's network are reached at their machine's
	// address (each role's own template says which they are)
	for _, rk := range j.Status.Ranks {
		if int(rk.Rank) < int(j.Spec.Ranks()) && rankHostNet(j, rk.Rank) {
			if addrs == nil {
				addrs = make([]string, j.Spec.Ranks())
			}
			addrs[rk.Rank] = ipOf(rk.Node)
		}
	}
	dp := rankDevPodAt(j, r, node, s.NS, masterAddr(j, rankNameOf(j, lead), s.NS, rankHostNet(j, lead), ipOf(leadNode)), addrs, s.clusterEnvOf(rctx, rcc.Name)...)
	s.markRulesAsWritten(withBound(rctx, j.Spec.Owner, boundOf(j)), dp)
	dp.Annotations[attemptAnnotation] = itoa(j.Status.Attempts) // of this start, not a next one
	if err := rcc.Client.Create(rctx, dp); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			slog.Warn("queue_restart_rank", "job", j.Name, "devpod", dp.Name, "err", err)
		}
		return false
	}
	slog.Info("queue_rank_restart", "job", j.Name, "devpod", dp.Name, "node", node)
	return true
}

// deleteRanks deletes every rank DevPod of j; false when one could not be.
func (s *Server) deleteRanks(ctx context.Context, cc *clusters.ClusterClients, j *devpodv1alpha1.Job) bool {
	all := true
	for r := int32(0); r < j.Spec.Ranks(); r++ {
		rctx, rcc := s.rankIn(ctx, cc, j, r)
		if rcc == nil {
			all = false // its cluster away: deleted by a round once it is back
			continue
		}
		dp := &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: rankNameOf(j, r), Namespace: s.NS}}
		if err := rcc.Client.Delete(rctx, dp); err != nil && !apierrors.IsNotFound(err) {
			slog.Warn("queue_delete_rank", "job", j.Name, "devpod", dp.Name, "err", err)
			all = false
		}
	}
	return all
}

// rankIn: where rank r of j is reached — in its own cluster (a job
// across clusters: that cluster's clients, ctx in it; none while it is
// away), else in cc, the job's.
func (s *Server) rankIn(ctx context.Context, cc *clusters.ClusterClients, j *devpodv1alpha1.Job, r int32) (context.Context, *clusters.ClusterClients) {
	for _, rk := range j.Status.Ranks {
		if rk.Rank == r && rk.Cluster != "" {
			rcc := s.clientsOf(rk.Cluster)
			if rcc == nil {
				return ctx, nil
			}
			return s.in(ctx, rcc), rcc
		}
	}
	return ctx, cc
}

// endJob ends j as phase (reason, detail); then, off the round, its
// ranks' output is kept (where its status says) and its ranks are
// deleted (a rank still running is told to stop and has its grace).
func (s *Server) endJob(ctx context.Context, cc *clusters.ClusterClients, j *devpodv1alpha1.Job, phase devpodv1alpha1.JobPhase, reason string, detail map[string]string, now time.Time) {
	t := metav1.NewTime(now)
	j.Status.Phase, j.Status.Reason, j.Status.Detail, j.Status.FinishedAt = phase, reason, detail, &t
	j.Status.Position, j.Status.ExpectedStart = 0, nil
	// its ranks still going stop with it (cleanUpJob): said so, not left as
	// last seen — no round looks at an ended job's ranks again
	for i := range j.Status.Ranks {
		switch rk := &j.Status.Ranks[i]; devpodv1alpha1.DevPodPhase(rk.Phase) {
		case devpodv1alpha1.DevPodSucceeded, devpodv1alpha1.DevPodFailed, devpodv1alpha1.DevPodStopped, rankLost:
		default:
			rk.Phase, rk.Want = rankStopped, ""
		}
	}
	if s.keepsRankLogs() {
		for i := range j.Status.Ranks {
			if rk := &j.Status.Ranks[i]; rk.Log == "" {
				rk.Log = store.JobLogKey(logCluster(j), j.Name, rk.Rank)
			}
		}
	}
	if !s.writeJobStatus(ctx, j) {
		return // it changed meanwhile: the next round sees it as it is
	}
	slog.Info("queue_job_end", "job", j.Name, "owner", j.Spec.Owner, "phase", phase, "reason", reason)
	s.recordJob(ctx, systemEvent("system:queue"), j, "end", jobEnd(phase, reason, detail))
	s.cleanUpJob(ctx, cc, j)
}

// cleanUpJob deletes the ended job j's ranks, keeping their output to its
// end, in the background (bounded by jobCleanupTimeout), once at a time
// per job; a round that finds its ranks still there asks again.
func (s *Server) cleanUpJob(ctx context.Context, cc *clusters.ClusterClients, j *devpodv1alpha1.Job) {
	s.stopInBackground(ctx, cc, j, func(r int32) string { return store.JobLogKey(logCluster(j), j.Name, r) })
}

// stopInBackground: keepAndStop(j, key), off the round, once at a time
// per job.
func (s *Server) stopInBackground(ctx context.Context, cc *clusters.ClusterClients, j *devpodv1alpha1.Job, key func(rank int32) string) {
	if _, busy := s.queueCleaning.LoadOrStore(j.Name, true); busy {
		return
	}
	j = j.DeepCopy()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), jobCleanupTimeout)
	go func() {
		defer s.queueCleaning.Delete(j.Name)
		defer cancel()
		s.keepAndStop(ctx, cc, j, key)
	}()
}

// stopForOthers stops j, which did nothing wrong (stopped for a job of
// higher priority, a reservation, its machine closed: reason): it waits
// in line again, or — submitted without requeue — ends Cancelled.
func (s *Server) stopForOthers(ctx context.Context, cc *clusters.ClusterClients, j *devpodv1alpha1.Job, reason string) {
	if j.Spec.Requeues() {
		s.requeueJob(ctx, cc, j, reason)
		return
	}
	s.endJob(ctx, cc, j, devpodv1alpha1.JobCancelled, reason, nil, s.Queue.now())
}

// requeueJob puts j back in the queue, keeping its place (its submission
// time), and stops its ranks; it starts again once they are gone.
func (s *Server) requeueJob(ctx context.Context, cc *clusters.ClusterClients, j *devpodv1alpha1.Job, reason string) {
	was := j.DeepCopy() // where its ranks are, for stopping them
	j.Status.Phase, j.Status.Reason, j.Status.Detail = devpodv1alpha1.JobQueued, reason, nil
	j.Status.Ranks, j.Status.AttemptAt, j.Status.StartedAt = nil, nil, nil
	if j.Spec.Partition != "" {
		j.Status.Cluster = "" // its next start finds room where it may
	}
	if reason == reasonPreempted {
		j.Status.Preemptions++
	}
	if !s.writeJobStatus(ctx, j) {
		return // it changed meanwhile: the next round sees it as it is
	}
	ev := systemEvent("system:queue")
	ev.Reason = reason
	s.recordJob(ctx, ev, j, "requeue", "")
	// its ranks go, their output kept as this start's; the job waits for
	// them to be gone
	attempt := j.Status.Attempts
	s.stopInBackground(ctx, cc, was, func(r int32) string { return store.JobAttemptLogKey(logCluster(j), j.Name, attempt, r) })
	slog.Info("queue_job_requeued", "job", j.Name, "owner", j.Spec.Owner, "reason", reason)
}

// writeJobStatus writes j's status, worked out from j as it was read:
// if j has changed since (cancelled, or ended or queued again by the
// reservations' loop), nothing is written and it says false — the next
// round works from j as it is then, so no change is undone.
func (s *Server) writeJobStatus(ctx context.Context, j *devpodv1alpha1.Job) bool {
	if err := s.Client.Status().Update(ctx, j); err != nil {
		if apierrors.IsConflict(err) {
			slog.Info("queue_status_stale", "job", j.Name)
		} else {
			slog.Warn("queue_status", "job", j.Name, "err", err)
		}
		return false
	}
	return true
}

// keepsRankLogs: ended jobs' ranks' output is kept.
func (s *Server) keepsRankLogs() bool {
	return s.PodLogs != nil && s.Audit != nil && s.Audit.Objects != nil
}

// whyNotStarted: what kept j's first rank not running from running —
// for a job failed for not starting.
func (s *Server) whyNotStarted(ctx context.Context, cc *clusters.ClusterClients, j *devpodv1alpha1.Job, ranks map[int32]*devpodv1alpha1.DevPod) map[string]string {
	for r := int32(0); r < j.Spec.Ranks(); r++ {
		d := ranks[r]
		if d != nil && d.Status.Phase == devpodv1alpha1.DevPodRunning {
			continue
		}
		if placed, _ := s.rankPodNow(ctx, cc, j, r, d); placed {
			continue // on its machine: not what kept the gang
		}
		why := "its DevPod is not there"
		if d != nil {
			why = d.Status.Message
			var pod corev1.Pod
			if rctx, rcc := s.rankIn(ctx, cc, j, r); rcc != nil && rcc.Client.Get(rctx, types.NamespacedName{Namespace: s.NS, Name: render.PodName(d)}, &pod) == nil {
				if w := podWaitingFor(&pod); w != "" {
					why = w
				}
			}
			if why == "" {
				why = "its Pod did not start"
			}
		}
		return map[string]string{"rank": itoa(r), "why": why}
	}
	return nil
}

// pullTries: how many failed pulls of a rank's image (the kubelet tries
// again by itself, on its machine) fail its job; a name that is no
// image's (InvalidImageName) fails it at once — no try mends it.
const pullTries = 3

// pullRetried: a container's waiting reasons while its pull fails and the
// kubelet tries again.
var pullRetried = map[string]bool{"ErrImagePull": true, "ImagePullBackOff": true}

// rankPodNow: of rank r's Pod (d's) — whether it is on its machine
// (scheduled), and why its image cannot be pulled ("" for nothing of the
// kind).
func (s *Server) rankPodNow(ctx context.Context, cc *clusters.ClusterClients, j *devpodv1alpha1.Job, r int32, d *devpodv1alpha1.DevPod) (placed bool, pullFailed string) {
	if d == nil {
		return false, ""
	}
	rctx, rcc := s.rankIn(ctx, cc, j, r)
	var pod corev1.Pod
	if rcc == nil || rcc.Client.Get(rctx, types.NamespacedName{Namespace: s.NS, Name: render.PodName(d)}, &pod) != nil {
		return false, ""
	}
	for _, cs := range append(slices.Clone(pod.Status.InitContainerStatuses), pod.Status.ContainerStatuses...) {
		w := cs.State.Waiting
		if w == nil || (w.Reason != "InvalidImageName" && !pullRetried[w.Reason]) {
			continue
		}
		why := w.Reason
		if w.Message != "" {
			why += ": " + w.Message
		}
		if w.Reason == "InvalidImageName" {
			return true, why
		}
		if n := s.failedPulls(rctx, rcc, &pod); n >= pullTries {
			return true, fmt.Sprintf("%s (%d failed pulls)", why, n)
		}
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodScheduled {
			return c.Status == corev1.ConditionTrue, ""
		}
	}
	return false, ""
}

// failedPulls: how many times pod's image pulls failed, as the kubelet's
// events say ("Failed to pull image …") — of this Pod, not of an earlier
// one of its name.
func (s *Server) failedPulls(ctx context.Context, rcc *clusters.ClusterClients, pod *corev1.Pod) int {
	var evs corev1.EventList
	if rcc.Reader.List(ctx, &evs, client.InNamespace(pod.Namespace), client.MatchingFields{"involvedObject.name": pod.Name}) != nil {
		return 0
	}
	n := 0
	for _, e := range evs.Items {
		if e.InvolvedObject.UID != pod.UID || e.Reason != "Failed" || !strings.HasPrefix(e.Message, "Failed to pull image") {
			continue
		}
		switch {
		case e.Series != nil:
			n += int(e.Series.Count)
		case e.Count > 0:
			n += int(e.Count)
		default:
			n++
		}
	}
	return n
}

// podWaitingFor: why a Pod is not running — not placed, or a container
// waiting (an image not pulled).
func podWaitingFor(pod *corev1.Pod) string {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Message != "" {
			return c.Message
		}
	}
	for _, cs := range pod.Status.ContainerStatuses {
		if w := cs.State.Waiting; w != nil && w.Reason != "" {
			if w.Message != "" {
				return w.Reason + ": " + w.Message
			}
			return w.Reason
		}
	}
	return ""
}

// internalIP: a machine's InternalIP ("" unknown).
func internalIP(n *corev1.Node) string {
	if n == nil {
		return ""
	}
	for _, a := range n.Status.Addresses {
		if a.Type == corev1.NodeInternalIP {
			return a.Address
		}
	}
	return ""
}

// activeIn: of jobs, those starting or running in cluster.
func activeIn(jobs map[string]*devpodv1alpha1.Job, cluster string) []*devpodv1alpha1.Job {
	var out []*devpodv1alpha1.Job
	for _, j := range jobs {
		if jobIn(j, cluster) && (j.Status.Phase == devpodv1alpha1.JobStarting || j.Status.Phase == devpodv1alpha1.JobRunning) {
			out = append(out, j)
		}
	}
	return out
}

// jobSince: when job's time began — its attempt's start (its start being
// made: starting counts against its time limit), else when its ranks all
// ran (a job of before attempts were kept), else now.
func jobSince(j *devpodv1alpha1.Job, now time.Time) time.Time {
	switch {
	case j.Status.AttemptAt != nil:
		return j.Status.AttemptAt.Time
	case j.Status.StartedAt != nil:
		return j.Status.StartedAt.Time
	}
	return now
}

// queueViewFor: what the planner plans cluster's queue from — its
// reservable, ready machines with their reservations and what
// interactive DevPods take outside reservations, the jobs running, the
// jobs waiting; who may run where (the access rules, with the jobs'
// privileges) and whose quota has room. Also the machines by name.
func (s *Server) queueViewFor(ctx context.Context, cc *clusters.ClusterClients, active []*devpodv1alpha1.Job, queued []qEntry, now time.Time) (queueView, map[string]*corev1.Node, error) {
	var nodes corev1.NodeList
	if err := cc.Client.List(ctx, &nodes); err != nil {
		return queueView{}, nil, err
	}
	all, err := s.nodeReservations(ctx)
	if err != nil {
		return queueView{}, nil, err
	}
	on, _, err := s.devPodsOn(ctx, cc)
	if err != nil {
		return queueView{}, nil, err
	}
	cluster := s.resCluster(ctx)
	credit := s.creditReservations(ctx, cluster)
	others := s.othersOn(cluster) // what other workloads hold, by machine
	room := map[string]int64{}    // the cores Kubernetes has left, by machine
	activeByID := map[string]*devpodv1alpha1.Job{}
	for _, j := range active {
		activeByID[j.Name] = j
	}
	byName := map[string]*corev1.Node{}
	var machines []qMachine
	for i := range nodes.Items {
		n := &nodes.Items[i]
		byName[n.Name] = n
		if !readyOrUnknown(n) || n.Spec.Unschedulable {
			continue
		}
		reservable := n.Labels[devpodv1alpha1.ReservableNodeLabel] == "true"
		var rs []*devpodv1alpha1.NodeReservation
		for k := range all {
			if all[k].Spec.Cluster == cluster && all[k].Spec.Node == n.Name {
				rs = append(rs, &all[k])
			}
		}
		// what DevPods take here — but a running job's ranks, which the
		// jobs' own accounts hold
		var interactive []placed
		for _, p := range on[n.Name] {
			if p.Job != nil {
				if j := activeByID[p.Job.ID]; j != nil && isRankOf(p.DP, j) {
					continue
				}
			}
			interactive = append(interactive, p)
		}
		var devpods []qDevPod
		for _, p := range interactive {
			if p.DP != nil {
				devpods = append(devpods, qDevPod{Name: p.DP.Name, Owner: p.DP.Spec.Owner, Ask: p.Ask})
			}
		}
		c := capacityOf(n)
		// other pods' cards are no one's; their cores are not counted
		// against a job, whose ranks are made to fit beside them (a
		// DevPod's room counts them: planQueue)
		outside := func(reservations []*devpodv1alpha1.NodeReservation) amount {
			return loadAt(c, reservations, interactive, now, "").with(amount{GPU: others[n.Name].GPU}).outside()
		}
		var load *devPodLoad
		if shares := devPodShares(rs, credit); len(shares) != len(rs) {
			load = &devPodLoad{reservations: shares, interactive: outside(shares)}
		}
		machines = append(machines, qMachine{Name: n.Name, Cap: c, Interactive: outside(rs), Rs: rs, Reservable: reservable, DevPodLoad: load,
			Models: gpures.Models(n), OthersCPU: others[n.Name].CPU, DevPods: devpods})
		left := c.CPU - others[n.Name].CPU
		for _, p := range on[n.Name] {
			left -= p.Ask.CPU
		}
		room[n.Name] = left
	}
	var running []qRun
	for _, j := range active {
		var ms []string
		var each []amount // a job of roles: each rank's own ask
		for _, r := range j.Status.Ranks {
			if r.Node != "" && rankCluster(j, r.Rank) == cluster { // a job spanning clusters: its ranks here
				ms = append(ms, r.Node)
				if j.Spec.HasRoles() {
					each = append(each, rankAsk(j, r.Rank))
				}
			}
		}
		since := jobSince(j, now)
		running = append(running, qRun{Key: j.Name, Job: j, Machines: ms, Ask: jobAsk(j), PerRank: each, Until: since.Add(j.Spec.TimeLimit.Duration),
			Preemptible: j.Spec.Preemptible, Priority: j.Spec.Priority, Started: since})
	}
	// the access rules: each owner's read once, each job's judged per
	// machine in memory
	owners := map[string]*ownerAccessOf{}
	allowed := map[string]bool{}
	// a job's ranks run only on reservable machines, where its source's
	// placement and the rules let them; a DevPod on any machine its own
	// spec fits that its owner may use without a reservation
	var mu sync.Mutex // its answers are filled as asked, and a view may serve several at once (the wait view's)
	mayRun := func(e qEntry, machine string) bool {
		mu.Lock()
		defer mu.Unlock()
		key := e.Key + "/" + machine
		if e.Role != nil {
			key = e.Key + "/" + e.Role.Name + "/" + machine
		}
		if v, seen := allowed[key]; seen {
			return v
		}
		// what a token with rules made is judged inside them
		bound, home := "", ""
		switch {
		case e.Job != nil:
			bound, home = boundOf(e.Job), e.Job.Spec.Home
			if e.Role != nil {
				home = e.Role.Home
			}
		case e.DevPod != nil:
			bound = boundOf(e.DevPod)
		}
		okey := e.Owner + "\x00" + bound
		oa, seen := owners[okey]
		if !seen {
			var err error
			if oa, err = s.ownerAccess(withBound(ctx, e.Owner, bound), e.Owner); err != nil {
				slog.Warn("queue_access", "owner", e.Owner, "err", err)
			}
			owners[okey] = oa
		}
		n := byName[machine]
		ok := false
		switch {
		case n == nil || oa == nil:
		case e.Job != nil:
			if j := e.Job; n.Labels[devpodv1alpha1.ReservableNodeLabel] == "true" && machineFitsRole(j, e.Role, n) {
				tmpl := &j.Spec.Template.Spec
				if e.Role != nil {
					tmpl = &e.Role.Template.Spec
				}
				d, admin := oa.decide(cluster, access.Node{Name: n.Name, Labels: n.Labels})
				declines := j.Spec.ClusterEnv
				if e.Role != nil && declines == "" {
					declines = e.Role.ClusterEnv
				}
				ok = admin || (d.Allow && d.Admits(needsOfRank(&devpodv1alpha1.PodWorkloadSpec{Spec: *tmpl}, home, s.jobClusterVars(s.inCluster(ctx, cluster), declines))) == nil)
			}
		case e.DevPod != nil && e.DevPod.Spec.Pod != nil:
			if spec := &e.DevPod.Spec.Pod.Spec; podFits(spec, n) {
				d, admin := oa.decide(cluster, access.Node{Name: n.Name, Labels: n.Labels})
				ok = admin || (d.Allow && !d.NeedsReservation && d.Admits(needsOf(e.DevPod)) == nil)
			}
		}
		allowed[key] = ok
		return ok
	}
	var dps devpodv1alpha1.DevPodList
	if err := cc.Client.List(ctx, &dps, client.InNamespace(s.NS)); err != nil {
		return queueView{}, nil, err
	}
	quotaOK := func(e qEntry, planned []qEntry, _ []string) bool {
		if s.ownerIsAdmin(ctx, e.Owner) {
			return true
		}
		if e.DevPod != nil {
			return s.devPodQuotaOK(ctx, cc, e.DevPod, dps.Items, planned)
		}
		j := e.Job
		var existing []devpodv1alpha1.DevPod
		for _, d := range dps.Items {
			if d.Spec.Owner == j.Spec.Owner && d.DeletionTimestamp == nil {
				existing = append(existing, d)
			}
		}
		// the owner's jobs this round starts before it count as running
		existing = append(existing, s.plannedRanks(planned, j.Spec.Owner)...)
		return s.ranksWithinQuota(s.quotaOf(ctx, cc, j.Spec.Owner), existing, j) == nil
	}
	return queueView{Now: now, Machines: machines, Running: running, Queued: queued, Allowed: mayRun, QuotaOK: quotaOK, Horizon: 14 * 24 * time.Hour, Room: room,
		Rules: s.rulesFor(ctx, cluster, running, queued, dps.Items)}, byName, nil
}

// jobsByID: the queue's jobs not ended, by id (none with the queue off).
func (s *Server) jobsByID(ctx context.Context) map[string]*devpodv1alpha1.Job {
	return s.jobsByIDFrom(ctx, s.Reader)
}

// jobsByIDFrom: jobsByID as from says — the API server (the scheduler's
// and the reservations' look), or the cache (a page's picture, asked for
// by many and often).
func (s *Server) jobsByIDFrom(ctx context.Context, from client.Reader) map[string]*devpodv1alpha1.Job {
	out := map[string]*devpodv1alpha1.Job{}
	if s.Queue == nil {
		return out
	}
	var all devpodv1alpha1.JobList
	if err := from.List(ctx, &all); err != nil {
		slog.Warn("queue", "err", err)
		return out
	}
	for i := range all.Items {
		if !jobEnded(all.Items[i].Status.Phase) {
			out[all.Items[i].Name] = &all.Items[i]
		}
	}
	return out
}

// queueFree: what the queue can use in one cluster now — free cards and
// cores on its reservable machines (outside the reservations in force,
// what DevPods and running jobs take), and the most cards one machine has.
type queueFree struct {
	Cluster  string      `json:"cluster,omitempty"`
	GPU      int64       `json:"gpu"`
	CPU      float64     `json:"cpu"`
	MaxGPU   int64       `json:"maxGPU"`
	Machines int         `json:"machines"`
	Models   []modelFree `json:"models"`
}

// modelFree: one model's cards on the queue's machines — free now, and
// in all; and on each machine (free cards spread thin are not a machine's).
type modelFree struct {
	Model    string     `json:"model"`
	GPU      int64      `json:"gpu"`
	Total    int64      `json:"total"`
	Machines int        `json:"machines"`
	Nodes    []nodeFree `json:"nodes"`
}

// nodeFree: one machine's cards — free now, and in all.
type nodeFree struct {
	Name  string `json:"name"`
	GPU   int64  `json:"gpu"`
	Total int64  `json:"total"`
}

// handleJobsFree serves GET /api/jobs/free: queueFree of each cluster
// shown to the caller that takes jobs — over the machines they may use (an
// admin: all); one the access rules keep them off is in no count.
func (s *Server) handleJobsFree(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	if s.Queue == nil {
		s.writeErr(w, http.StatusNotFound, "QUEUE_OFF", "the queue is not on in this console", nil)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"items": s.queueFreeFor(r, sess)})
}

// queueFreeFor: what the queue can use now in each cluster sess is shown,
// on the machines they may use (GET /api/jobs/free, and 任务's strip).
func (s *Server) queueFreeFor(r *http.Request, sess Session) []queueFree {
	now := s.Queue.now()
	sight := s.useOf(r.Context(), sess) // free to them: on the machines they may use
	items := []queueFree{}
	s.eachQueueCluster(r, sess, func(label, cluster string, cv cachedView, away *time.Time) {
		if away != nil {
			return // what is free there is not known
		}
		v, nodes := cv.v, cv.nodes
		if cv.err != nil {
			slog.Warn("queue_free", "cluster", cluster, "err", cv.err)
			return
		}
		f := queueFree{Cluster: label, Models: []modelFree{}}
		var sum amount
		byModel := map[string]*modelFree{}
		for _, m := range v.Machines {
			if !m.Reservable {
				continue // the queue's jobs run only on reservable machines
			}
			if n := nodes[m.Name]; n == nil || !sight(cluster, n) {
				continue
			}
			f.Machines++
			free := freeFor(m, v.Running, now, time.Minute).clamped()
			sum = sum.add(free)
			f.MaxGPU = max(f.MaxGPU, free.GPU)
			if len(m.Models) > 0 && m.Cap.GPU > 0 {
				name := strings.Join(m.Models, " / ")
				if byModel[name] == nil {
					byModel[name] = &modelFree{Model: name}
				}
				mf := byModel[name]
				mf.GPU, mf.Total, mf.Machines = mf.GPU+free.GPU, mf.Total+m.Cap.GPU, mf.Machines+1
				mf.Nodes = append(mf.Nodes, nodeFree{Name: m.Name, GPU: free.GPU, Total: m.Cap.GPU})
			}
		}
		f.GPU, f.CPU = sum.GPU, float64(sum.CPU)/1000
		for _, mf := range byModel {
			slices.SortFunc(mf.Nodes, func(a, b nodeFree) int { return cmp.Compare(a.Name, b.Name) })
			f.Models = append(f.Models, *mf)
		}
		slices.SortFunc(f.Models, func(a, b modelFree) int { return cmp.Compare(a.Model, b.Model) })
		items = append(items, f)
	})
	return items
}

// jobHoldView: a running job's rank on a machine, as the reservation
// timeline draws it — what it takes there and until when at most.
type jobHoldView struct {
	DisplayName string    `json:"displayName,omitempty"`
	Cluster     string    `json:"cluster,omitempty"`
	ID          string    `json:"id"`
	Title       string    `json:"title,omitempty"`
	Owner       string    `json:"owner"`
	Mine        bool      `json:"mine"`
	Rank        int32     `json:"rank"`
	Node        string    `json:"node"`
	GPU         int32     `json:"gpu"`
	CPU         float64   `json:"cpu"`
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
	Preemptible bool      `json:"preemptible,omitempty"`
}

// jobHoldViews: cluster's running (or starting) jobs' ranks, for user,
// on the machines show lets them see.
func (s *Server) jobHoldViews(ctx context.Context, cluster, label, user string, show func(node string) bool, now time.Time) []jobHoldView {
	var out []jobHoldView
	for _, j := range s.jobsByID(ctx) {
		if !jobIn(j, cluster) || (j.Status.Phase != devpodv1alpha1.JobStarting && j.Status.Phase != devpodv1alpha1.JobRunning) {
			continue
		}
		since := jobSince(j, now)
		for _, r := range j.Status.Ranks {
			if r.Node == "" || rankCluster(j, r.Rank) != cluster || (j.Spec.Owner != user && !show(r.Node)) {
				continue
			}
			out = append(out, jobHoldView{Cluster: label, ID: j.Name, Title: j.Spec.Title, Owner: j.Spec.Owner, Mine: j.Spec.Owner == user, Rank: r.Rank,
				Node: r.Node, GPU: int32(rankAsk(j, r.Rank).GPU), CPU: float64(rankAsk(j, r.Rank).CPU) / 1000,
				Start: since, End: since.Add(j.Spec.TimeLimit.Duration), Preemptible: j.Spec.Preemptible})
		}
	}
	slices.SortFunc(out, func(a, b jobHoldView) int {
		return cmp.Or(strings.Compare(a.Node, b.Node), a.Start.Compare(b.Start), strings.Compare(a.ID, b.ID))
	})
	return out
}

// ranksMachines: the machines ranks are on.
func ranksMachines(ranks []devpodv1alpha1.JobRank) []string {
	out := make([]string, 0, len(ranks))
	for _, r := range ranks {
		out = append(out, r.Node)
	}
	return out
}

// keptBesideReservations: st's ranks still have room on each of their
// machines beside the reservations as they are now (fresh) and runs.
func keptBesideReservations(v queueView, st qStart, fresh []devpodv1alpha1.NodeReservation, cluster string, runs []qRun) bool {
	limit := st.Entry.Limit
	distinct := slices.Clone(st.Machines)
	slices.Sort(distinct)
	for _, name := range slices.Compact(distinct) {
		i := slices.IndexFunc(v.Machines, func(m qMachine) bool { return m.Name == name })
		if i < 0 {
			continue
		}
		m := v.Machines[i]
		m.Rs = nil
		for k := range fresh {
			if fresh[k].Spec.Cluster == cluster && fresh[k].Spec.Node == name {
				m.Rs = append(m.Rs, &fresh[k])
			}
		}
		// all of its ranks there
		if !st.Entry.useOn(st.Machines, name).fits(freeFor(m, runs, v.Now, limit)) {
			return false
		}
	}
	return true
}

// preemptedFor: the job a plan stops victim for — the one waiting with
// reason "preempting" that names it.
func preemptedFor(plan queuePlan, victim string) string {
	for id, w := range plan.Waits {
		if w.Reason == waitPreempting && slices.Contains(strings.Split(w.Detail["jobs"], ","), victim) {
			return id
		}
	}
	return ""
}

// lineEntry: dp, in line since since, as an entry of the line at now —
// held to its pin (not a former run's from the queue) or its home's
// machine; false when where its home is cannot be told now (it waits).
func (s *Server) lineEntry(ctx context.Context, cc *clusters.ClusterClients, dp *devpodv1alpha1.DevPod, since, now time.Time) (qEntry, bool) {
	only := pinnedNode(dp)
	if _, _, auto := autoPin(dp); auto {
		only = "" // a former run's: placed anew
	}
	if only == "" {
		home, told := s.homeNodeOf(ctx, cc, dp)
		if !told {
			return qEntry{}, false
		}
		only = home
	}
	return devPodEntry(dp, since, queuePriority(dp), only, avoiding(dp, now)), true
}

// holdJob writes a held job's status — waiting, held, with no place in
// line and no promise — when it says otherwise.
func (s *Server) holdJob(ctx context.Context, j *devpodv1alpha1.Job) {
	st := &j.Status
	if st.Phase == devpodv1alpha1.JobQueued && st.Reason == waitHeld && st.Position == 0 && st.ExpectedStart == nil && len(st.Detail) == 0 {
		return
	}
	st.Phase, st.Reason, st.Position, st.Detail, st.ExpectedStart = devpodv1alpha1.JobQueued, waitHeld, 0, nil, nil
	s.writeJobStatus(ctx, j)
}
