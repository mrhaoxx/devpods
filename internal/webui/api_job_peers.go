// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"fmt"
	"net/http"
	"strconv"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// The replicas of a job as its own ranks ask of them (dp job peers, wait,
// stop, restart — design 2026-11-29) and as its page shows them.

// jobPeer: one replica of a job.
type jobPeer struct {
	Rank   int32  `json:"rank"`
	Role   string `json:"role,omitempty"`
	Index  int32  `json:"index"`
	Master bool   `json:"master,omitempty"`
	// Addr: where the others reach it (its DevPod's name).
	Addr string `json:"addr"`
	Node string `json:"node,omitempty"`
	// State: waiting (not started yet), starting, running, ended (its
	// command has: ExitCode), stopped (asked to), restarting, lost (gone
	// otherwise).
	State    string `json:"state"`
	ExitCode *int32 `json:"exitCode,omitempty"`
	Restarts int32  `json:"restarts,omitempty"`
	// Want: asked of it and not done yet (stop, restart).
	Want string `json:"want,omitempty"`
}

// peerState: a rank's state in a word.
func peerState(rk *devpodv1alpha1.JobRank) string {
	switch rk.Phase {
	case "":
		return "waiting"
	case string(devpodv1alpha1.DevPodRunning):
		return "running"
	case string(devpodv1alpha1.DevPodSucceeded), string(devpodv1alpha1.DevPodFailed):
		return "ended"
	case rankStopped:
		return "stopped"
	case rankRestarting:
		return "restarting"
	case rankLost:
		return "lost"
	}
	return "starting"
}

// peersOf: every replica of j, by rank.
func peersOf(j *devpodv1alpha1.Job) []jobPeer {
	byRank := map[int32]*devpodv1alpha1.JobRank{}
	for i := range j.Status.Ranks {
		byRank[j.Status.Ranks[i].Rank] = &j.Status.Ranks[i]
	}
	out := make([]jobPeer, 0, j.Spec.Ranks())
	for r := int32(0); r < j.Spec.Ranks(); r++ {
		p := jobPeer{Rank: r, Index: r, Addr: rankNameOf(j, r), State: "waiting"}
		if role, i := j.Spec.RoleOf(r); role != nil {
			p.Role, p.Index, p.Master = role.Name, i, role.Master
		}
		if rk := byRank[r]; rk != nil {
			p.Node, p.State, p.ExitCode, p.Restarts, p.Want = rk.Node, peerState(rk), rk.ExitCode, rk.Restarts, rk.Want
		}
		out = append(out, p)
	}
	return out
}

// handleJobPeers serves GET /api/jobs/{id}/peers: the job's replicas, to
// its owner (and admins).
func (s *Server) handleJobPeers(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	j, ok := s.jobFor(w, r, sess, true)
	if !ok {
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"id": j.Name, "phase": j.Status.Phase, "items": peersOf(j)})
}

// handleJobPeerAction serves POST /api/jobs/{id}/peers/{role}/{index}/
// {stop|restart}: a replica of a role whose end is not the job's is
// stopped, or — one not running — started again where it was. Done by
// the queue's next round.
func (s *Server) handleJobPeerAction(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	j, ok := s.jobFor(w, r, sess, true)
	if !ok {
		return
	}
	if e := boundMayChange(sess, j, "change"); e != nil {
		s.writeServerErr(w, e)
		return
	}
	roleName, action := r.PathValue("role"), r.PathValue("action")
	index, err := strconv.Atoi(r.PathValue("index"))
	first, n := j.Spec.RoleRanks(roleName)
	var role *devpodv1alpha1.JobRole
	if n > 0 {
		role, _ = j.Spec.RoleOf(first)
	}
	conflict := func(format string, args ...any) {
		s.writeErr(w, http.StatusConflict, "CONFLICT", fmt.Sprintf(format, args...), nil)
	}
	switch {
	case action != "stop" && action != "restart":
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "a replica is stopped or restarted", nil)
		return
	case role == nil:
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", fmt.Sprintf("job %s has no role %q", j.Name, roleName), nil)
		return
	case err != nil || index < 0 || index >= int(n):
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", fmt.Sprintf("role %s has replicas 0 to %d", roleName, n-1), nil)
		return
	case j.Spec.MasterRole() == nil || role.Master:
		conflict("%s/%d is the job's own: its end is the job's end — cancel the job instead (only replicas of a role that is not the master are stopped or restarted)", roleName, index)
		return
	case j.Status.Phase != devpodv1alpha1.JobRunning && j.Status.Phase != devpodv1alpha1.JobStarting:
		conflict("job %s is not running", j.Name)
		return
	}
	rank := first + int32(index)
	var done *devpodv1alpha1.JobRank
	werr := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur devpodv1alpha1.Job
		if err := s.Reader.Get(r.Context(), types.NamespacedName{Name: j.Name}, &cur); err != nil {
			return err
		}
		for i := range cur.Status.Ranks {
			rk := &cur.Status.Ranks[i]
			if rk.Rank != rank {
				continue
			}
			state := peerState(rk)
			refuse := func(format string, args ...any) error {
				return apierrors.NewConflict(devpodv1alpha1.GroupVersion.WithResource("jobs").GroupResource(), j.Name, fmt.Errorf(format, args...))
			}
			if cur.Status.Phase != devpodv1alpha1.JobRunning && cur.Status.Phase != devpodv1alpha1.JobStarting {
				return refuse("job %s is not running", j.Name)
			}
			if action == "restart" {
				switch {
				case rk.Want == "restart" || state == "restarting":
					done = rk
					return nil // being started again already: asked once
				case state == "running" || state == "starting":
					return refuse("%s/%d is %s: stop it first, or wait for it to end", roleName, index, state)
				}
			}
			if action == "stop" && state == "stopped" {
				done = rk
				return nil // as asked already
			}
			rk.Want = action
			done = rk
			return s.Client.Status().Update(r.Context(), &cur)
		}
		return fmt.Errorf("%s/%d has not started yet", roleName, index)
	})
	if werr != nil {
		conflict("%s", apiStatusMessage(werr))
		return
	}
	s.nudgeQueue()
	s.recordJob(r.Context(), eventFrom(r, sess), j, "replica-"+action, fmt.Sprintf("%s/%d", roleName, index))
	s.writeJSON(w, http.StatusOK, map[string]any{"role": roleName, "index": index, "want": done.Want, "state": peerState(done)})
}

// apiStatusMessage: an API error's own words.
func apiStatusMessage(err error) string {
	if st, ok := err.(apierrors.APIStatus); ok {
		for _, c := range st.Status().Details.Causes {
			return c.Message
		}
		if st.Status().Message != "" {
			return st.Status().Message
		}
	}
	return err.Error()
}
