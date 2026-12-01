// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

// 集群状态 (design 2026-11-30): every machine one may use, what is free
// there and what holds it — the jobs running, the DevPods, the reservations
// — for a tile each and its timeline. A machine the access rules keep the
// viewer off is never sent: for them it does not exist.

import (
	"log/slog"
	"net/http"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// machineHolder: what holds a machine, or will (a reservation).
type machineHolder struct {
	What  string     `json:"what"` // job, devpod, reservation
	ID    string     `json:"id,omitempty"`
	Owner string     `json:"owner"`
	Mine  bool       `json:"mine,omitempty"`
	GPUs  int64      `json:"gpus"`
	CPUs  float64    `json:"cpus"`
	From  *time.Time `json:"from,omitempty"`  // a reservation's start
	Until *time.Time `json:"until,omitempty"` // a job's limit's end, a reservation's end
}

// clusterMachine: a machine as its tile says it.
type clusterMachine struct {
	Cluster  string          `json:"cluster,omitempty"`
	Name     string          `json:"name"`
	Model    string          `json:"model,omitempty"` // its cards' models
	GPU      int64           `json:"gpu"`             // free now
	GPUTotal int64           `json:"gpuTotal"`
	CPU      float64         `json:"cpu"`
	CPUTotal float64         `json:"cpuTotal"`
	Holders  []machineHolder `json:"holders"`
	// ReadOnly: the viewer may see it, not use it (the access rules).
	ReadOnly bool `json:"readOnly,omitempty"`
}

// clusterState: a cluster's machines (error: it could not be read; away:
// it is gone, since when).
type clusterState struct {
	Cluster  string           `json:"cluster,omitempty"`
	Error    string           `json:"error,omitempty"`
	Away     *time.Time       `json:"away,omitempty"`
	Machines []clusterMachine `json:"machines"`
}

// machinesOf: the reservable machines of v that sees lets the viewer (me)
// know of, as their tiles say them — free now as the queue counts it; held
// by the jobs running there (what they take there, until their limit's
// end), its DevPods, its reservations not cancelled and not over within the
// horizon (the cards they ask, none for a whole machine: a reservation is a
// permit, not a hold).
func (v queueView) machinesOf(cluster, me string, sees func(machine string) bool) []clusterMachine {
	out := []clusterMachine{}
	for _, m := range v.Machines {
		if !m.Reservable || !sees(m.Name) {
			continue // the queue's jobs run only on reservable machines
		}
		free := freeFor(m, v.Running, v.Now, time.Minute).clamped()
		cm := clusterMachine{Cluster: cluster, Name: m.Name, Model: strings.Join(m.Models, " / "), GPU: free.GPU, GPUTotal: m.Cap.GPU,
			CPU: float64(free.CPU) / 1000, CPUTotal: float64(m.Cap.CPU) / 1000, Holders: []machineHolder{}}
		for _, r := range v.Running {
			on := r.on(m.Name)
			if r.Job == nil || (on.GPU == 0 && on.CPU == 0) {
				continue
			}
			until := r.Until
			cm.Holders = append(cm.Holders, machineHolder{What: "job", ID: r.Key, Owner: r.Job.Spec.Owner, Mine: r.Job.Spec.Owner == me,
				GPUs: on.GPU, CPUs: float64(on.CPU) / 1000, Until: &until})
		}
		for _, d := range m.DevPods {
			cm.Holders = append(cm.Holders, machineHolder{What: "devpod", Owner: d.Owner, Mine: d.Owner == me, GPUs: d.Ask.GPU, CPUs: float64(d.Ask.CPU) / 1000})
		}
		for _, nr := range m.Rs {
			if !reservationLive(nr, v.Now, v.Horizon) {
				continue
			}
			h := machineHolder{What: "reservation", Owner: nr.Spec.User, Mine: nr.Spec.User == me}
			if nr.Spec.GPU != nil {
				h.GPUs = int64(*nr.Spec.GPU)
			}
			from, until := nr.Spec.Start.Time, nr.Spec.End.Time
			h.From, h.Until = &from, &until
			cm.Holders = append(cm.Holders, h)
		}
		out = append(out, cm)
	}
	return out
}

// handleCluster serves GET /api/cluster: of each cluster shown to the
// caller that takes jobs, the machines they may use (an admin: all), as
// machinesOf says them.
func (s *Server) handleCluster(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	if s.Queue == nil {
		s.writeErr(w, http.StatusNotFound, "QUEUE_OFF", "the queue is not on in this console", nil)
		return
	}
	sight := s.sightOf(r.Context(), sess)
	uses := s.useOf(r.Context(), sess)
	items := []clusterState{}
	s.eachQueueCluster(r, sess, func(label, cluster string, cv cachedView, away *time.Time) {
		if away != nil {
			items = append(items, clusterState{Cluster: label, Away: away, Machines: []clusterMachine{}})
			return
		}
		v, nodes := cv.v, cv.nodes
		if cv.err != nil {
			slog.Warn("cluster_state", "cluster", cluster, "err", cv.err)
			items = append(items, clusterState{Cluster: label, Error: cv.err.Error(), Machines: []clusterMachine{}})
			return
		}
		sees := func(name string) bool {
			n := nodes[name]
			if n == nil {
				n = &corev1.Node{}
				n.Name = name
			}
			return sight(cluster, n)
		}
		st := clusterState{Cluster: label, Machines: v.machinesOf(label, sess.User, sees)}
		for i := range st.Machines {
			if n := nodes[st.Machines[i].Name]; n != nil && !uses(cluster, n) {
				st.Machines[i].ReadOnly = true
			}
		}
		items = append(items, st)
	})
	s.writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// eachQueueCluster: of the clusters shown to sess, each taking jobs with
// its kept view (the same for every viewer: kept a few seconds), and each
// gone away with since when (its view not read).
func (s *Server) eachQueueCluster(r *http.Request, sess Session, fn func(label, cluster string, cv cachedView, away *time.Time)) {
	now := s.Queue.now()
	jobs := s.lazyJobs(r.Context())
	shown := s.clusterGate(r.Context(), sess)
	for _, cc := range s.ks(r) {
		if !shown(cc.Name) {
			continue
		}
		ctx := s.in(r.Context(), cc)
		cluster, label := s.resCluster(ctx), s.clusterLabel(cc)
		if s.Clusters != nil {
			if since, stale := s.Clusters.Stale(cc.Name); stale {
				fn(label, cluster, cachedView{}, &since)
				continue
			}
		}
		if !s.takesJobs(ctx, cluster) {
			continue
		}
		fn(label, cluster, s.waitViewOf(r.Context(), cluster, now, jobs), nil)
	}
}

// reservationLive: nr not cancelled, not over at now, beginning within the
// horizon from now — what holds or will hold its machine.
func reservationLive(nr *devpodv1alpha1.NodeReservation, now time.Time, horizon time.Duration) bool {
	return nr.Spec.Cancelled == nil && nr.Spec.End.After(now) && (horizon <= 0 || !nr.Spec.Start.After(now.Add(horizon)))
}
