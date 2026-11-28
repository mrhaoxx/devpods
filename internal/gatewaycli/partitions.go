// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package gatewaycli

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

// freeIn: the cards free for the queue in a cluster, in all and by model
// (GET /api/jobs/free).
type freeIn struct {
	Cluster string `json:"cluster"`
	GPU     int    `json:"gpu"`
	Models  []struct {
		Model string `json:"model"`
		GPU   int    `json:"gpu"`
		Total int    `json:"total"`
	} `json:"models"`
}

// runPartitions is partitions (and sinfo): what -p can name — each
// partition and its clusters, then each cluster by itself — with the
// cards free there now, by model (free/total).
func runPartitions(e *Env, _ *parsed) int {
	var ps struct {
		Items []struct {
			Name     string   `json:"name"`
			Clusters []string `json:"clusters"`
		} `json:"items"`
	}
	if _, err := call(e, "GET", "/api/partitions", nil, &ps); err != nil {
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound { // a console of before partitions: none
			return fail(e, err)
		}
	}
	var free struct {
		Items []freeIn `json:"items"`
	}
	if _, err := call(e, "GET", "/api/jobs/free", nil, &free); err != nil {
		return fail(e, err)
	}
	byCluster := map[string]freeIn{}
	var clusters []string
	for _, f := range free.Items {
		byCluster[f.Cluster] = f
		clusters = append(clusters, f.Cluster)
	}
	sort.Strings(clusters)
	row := func(w io.Writer, name string, cs []string) {
		gpus := 0
		type count struct{ free, total int }
		models := map[string]*count{}
		var order []string
		for _, c := range cs {
			f := byCluster[c]
			gpus += f.GPU
			for _, m := range f.Models {
				if models[m.Model] == nil {
					models[m.Model] = &count{}
					order = append(order, m.Model)
				}
				models[m.Model].free += m.GPU
				models[m.Model].total += m.Total
			}
		}
		var by []string
		for _, m := range order {
			by = append(by, fmt.Sprintf("%s %d/%d", m, models[m].free, models[m].total))
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", name, strings.Join(cs, ","), strconv.Itoa(gpus), dash(strings.Join(by, ", ")))
	}
	if len(ps.Items) == 0 && len(clusters) == 0 {
		fmt.Fprintln(e.Out, "no cluster here takes jobs")
		return ExitOK
	}
	table(e, "PARTITION\tCLUSTERS\tFREE GPU\tBY MODEL (FREE/ALL)", func(w io.Writer) {
		for _, p := range ps.Items {
			row(w, p.Name, p.Clusters)
		}
		for _, c := range clusters {
			row(w, c, []string{c})
		}
	})
	return ExitOK
}
