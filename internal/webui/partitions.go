// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// Partitions (design 2026-11-28): a partition is the clusters whose
// Cluster names it (spec.partitions); a job submitted to one starts in
// whichever of them has room first.

// partitionClusters: each partition and its clusters (sorted).
func (s *Server) partitionClusters(ctx context.Context) map[string][]string {
	// a console of one cluster has no Cluster objects, nor (as the chart
	// installs it) leave to read them: asked through the cache, that read
	// would never return
	if !s.managesClusters() {
		return nil
	}
	var list devpodv1alpha1.ClusterList
	if err := s.Client.List(ctx, &list); err != nil {
		return nil
	}
	out := map[string][]string{}
	for _, c := range list.Items {
		for _, p := range c.Spec.Partitions {
			out[p] = append(out[p], c.Name)
		}
	}
	for p := range out {
		slices.Sort(out[p])
	}
	return out
}

// validPartitions: names as a cluster's partitions — DNS labels, none a
// cluster's own name — sorted, once each.
func (s *Server) validPartitions(ctx context.Context, names []string) ([]string, error) {
	if !s.managesClusters() {
		return nil, errors.New("this console manages only the cluster it runs in: it has no partitions")
	}
	var list devpodv1alpha1.ClusterList
	if err := s.Client.List(ctx, &list); err != nil {
		return nil, err
	}
	out := []string{}
	for _, n := range names {
		if len(n) > 63 || !dns1123Label.MatchString(n) {
			return nil, fmt.Errorf("a partition name is 1 to 63 lower-case letters, digits and hyphens (%q is not)", n)
		}
		if slices.ContainsFunc(list.Items, func(c devpodv1alpha1.Cluster) bool { return c.Name == n }) {
			return nil, fmt.Errorf("%q is a cluster's name: a partition is named otherwise", n)
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out, nil
}

// partitionView: a partition and those of its clusters the caller is shown.
type partitionView struct {
	Name     string   `json:"name"`
	Clusters []string `json:"clusters"`
}

// handlePartitions serves GET /api/partitions: the partitions and their
// clusters the caller is shown (a partition of none of them: not listed).
func (s *Server) handlePartitions(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	shown := s.clusterGate(r.Context(), sess)
	items := []partitionView{}
	for p, cs := range s.partitionClusters(r.Context()) {
		var open []string
		for _, c := range cs {
			if shown(c) {
				open = append(open, c)
			}
		}
		if len(open) > 0 {
			items = append(items, partitionView{Name: p, Clusters: open})
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	s.writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// managesClusters: the console keeps Cluster objects (it has a registry
// of clusters) — else it is a console of the one cluster it runs in,
// with none to read and no leave to.
func (s *Server) managesClusters() bool { return s.Clusters != nil || s.clusterObjects }
