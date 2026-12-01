// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

// Package peers answers where a peer of a job's rank listens, from a
// cluster's DevPods (see jobpeer).
package peers

import (
	"encoding/json"
	"net/http"
	"strconv"

	"sigs.k8s.io/controller-runtime/pkg/client"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/jobpeer"
)

// JobLabel: on a job's rank, its job (the console writes it).
const JobLabel = "devpod.io/job"

// Handler answers jobpeer.Path from the DevPods of namespace ns that r reads.
//
// What it says is where a rank of the caller's own job listens — an
// address inside the cluster that opens nothing by itself: the peer lets
// in only who holds the job's key. So the caller is taken at its word
// for who it is (its DevPod's UID): it must be a rank, and it is told of
// its own job's ranks only. r is to be a cache: it is read on every
// asking, before the caller is known.
func Handler(r client.Reader, ns string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		rank, err := strconv.Atoi(req.URL.Query().Get("rank"))
		if err != nil || rank < 0 {
			http.Error(w, "rank is a number", http.StatusBadRequest)
			return
		}
		// the ranks alone (a job's rank carries its job's label): not every
		// DevPod of the cluster for each asking
		var list devpodv1alpha1.DevPodList
		if err := r.List(req.Context(), &list, client.InNamespace(ns), client.HasLabels{JobLabel}); err != nil {
			http.Error(w, "the cluster's DevPods cannot be read", http.StatusServiceUnavailable)
			return
		}
		uid, job := req.Header.Get("X-DevPod-UID"), ""
		for i := range list.Items {
			if dp := &list.Items[i]; uid != "" && string(dp.UID) == uid && dp.Spec.Job != nil {
				job = dp.Spec.Job.Name
			}
		}
		if job == "" {
			http.Error(w, "only a job's rank asks where its peers are", http.StatusForbidden)
			return
		}
		for i := range list.Items {
			dp := &list.Items[i]
			if dp.Spec.Job == nil || dp.Spec.Job.Name != job || int(dp.Spec.Job.Rank) != rank {
				continue
			}
			if dp.Status.Phase != devpodv1alpha1.DevPodRunning || dp.Status.Endpoint == "" {
				http.Error(w, dp.Name+" is not running", http.StatusConflict)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(jobpeer.Answer{DevPod: dp.Name, Addr: dp.Status.Endpoint})
			return
		}
		http.Error(w, "the job has no such rank in this cluster", http.StatusNotFound)
	})
}
