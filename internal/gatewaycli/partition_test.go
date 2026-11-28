// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package gatewaycli

import (
	"strings"
	"testing"
)

// -p names a cluster when one has that name, else a partition (posted from
// where the job is made, saying the partition), else neither, said so;
// --allow-cross-cluster is said too. job submit takes them alike.
func TestSubmitToPartition(t *testing.T) {
	f := newFakeAPI(t)
	f.routes["GET /api/partitions"] = map[string]any{"items": []any{map[string]any{"name": "gpu", "clusters": []any{"st", "yc"}}}}
	f.routes["GET /api/clusters"] = map[string]any{"items": []any{map[string]any{"name": "st"}, map[string]any{"name": "yc"}}}
	f.routes["POST /api/clusters/st/jobs"] = map[string]any{"id": "abc12", "phase": "Queued"}
	code, out, errs := f.runFrom("sbatch -p gpu --allow-cross-cluster train.sh", origin, map[string]string{"train.sh": trainScript})
	if code != 0 || strings.TrimSpace(out) != "Submitted batch job abc12" {
		t.Fatalf("sbatch -p gpu: %d %q %q", code, out, errs)
	}
	if b := lastBody(t, f, "POST", "/api/clusters/st/jobs"); b["partition"] != "gpu" || b["allowCrossCluster"] != true {
		t.Fatalf("body %v", b)
	}
	if code, _, errs := f.runFrom("sbatch -p st train.sh", origin, map[string]string{"train.sh": trainScript}); code != 0 {
		t.Fatalf("sbatch -p st: %d %q", code, errs)
	}
	if b := lastBody(t, f, "POST", "/api/clusters/st/jobs"); b["partition"] != nil || b["allowCrossCluster"] != nil {
		t.Fatalf("to a cluster, body %v", b)
	}
	if code, _, errs := f.runFrom("sbatch -p nope train.sh", origin, map[string]string{"train.sh": trainScript}); code == 0 || !strings.Contains(errs, `no cluster or partition named "nope"`) {
		t.Fatalf("sbatch -p nope: %d %q", code, errs)
	}
	if code, _, errs := f.runFrom("job submit -d -p gpu --allow-cross-cluster --gpus 8 -- true", origin, nil); code != 0 {
		t.Fatalf("job submit -p gpu: %d %q", code, errs)
	}
	if b := lastBody(t, f, "POST", "/api/clusters/st/jobs"); b["partition"] != "gpu" || b["allowCrossCluster"] != true {
		t.Fatalf("job submit body %v", b)
	}
}

// sinfo (partitions): each partition, and each cluster by itself, with
// the cards free there by model.
func TestSinfo(t *testing.T) {
	f := newFakeAPI(t)
	f.routes["GET /api/partitions"] = map[string]any{"items": []any{map[string]any{"name": "gpu", "clusters": []any{"st", "yc"}}}}
	f.routes["GET /api/jobs/free"] = map[string]any{"items": []any{
		map[string]any{"cluster": "st", "gpu": 8, "machines": 2, "maxGPU": 8, "models": []any{map[string]any{"model": "H100", "gpu": 8, "total": 16, "machines": 2}}},
		map[string]any{"cluster": "yc", "gpu": 4, "machines": 1, "maxGPU": 4, "models": []any{map[string]any{"model": "A800", "gpu": 4, "total": 8, "machines": 1}}},
	}}
	for _, cmd := range []string{"sinfo", "partitions"} {
		code, out, errs := f.runFrom(cmd, nil, nil)
		if code != 0 {
			t.Fatalf("%s: %d %q", cmd, code, errs)
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if len(lines) != 4 || !strings.HasPrefix(lines[0], "PARTITION") {
			t.Fatalf("%s:\n%s", cmd, out)
		}
		for i, want := range [][]string{{"gpu", "st,yc", "12", "H100 8/16", "A800 4/8"}, {"st", "8", "H100 8/16"}, {"yc", "4", "A800 4/8"}} {
			for _, w := range want {
				if !strings.Contains(lines[i+1], w) {
					t.Errorf("%s: no %q in %q", cmd, w, lines[i+1])
				}
			}
		}
	}
}

// A partition job: the queue says its partition while it waits, where it
// runs once it does; job show says both, and each rank's cluster when it
// spans clusters; squeue's PARTITION is its partition.
func TestJobListShowsPartition(t *testing.T) {
	f := newFakeAPI(t)
	f.routes["GET /api/jobs"] = map[string]any{"items": []any{
		map[string]any{"id": "wait1", "partition": "gpu", "owner": "alice", "phase": "Queued", "nodes": 1, "gpus": 8, "position": 1, "reason": "capacity"},
		map[string]any{"id": "run01", "partition": "gpu", "cluster": "st", "owner": "alice", "phase": "Running", "nodes": 2, "gpus": 8,
			"ranks": []any{map[string]any{"rank": 0, "node": "g1", "cluster": "st"}, map[string]any{"rank": 1, "node": "h1", "cluster": "yc"}}},
	}}
	f.routes["GET /api/jobs/run01"] = map[string]any{"id": "run01", "partition": "gpu", "cluster": "st", "allowCrossCluster": true, "owner": "alice", "phase": "Running", "nodes": 2, "gpus": 8,
		"ranks": []any{map[string]any{"rank": 0, "node": "g1", "cluster": "st"}, map[string]any{"rank": 1, "node": "h1", "cluster": "yc"}}}
	_, out, _ := f.runFrom("job list", nil, nil)
	if !strings.Contains(out, "gpu/wait1") || !strings.Contains(out, "st/run01") {
		t.Fatalf("job list:\n%s", out)
	}
	_, out, _ = f.runFrom("job show run01", nil, nil)
	if !strings.Contains(out, "partition: gpu (across clusters)") || !strings.Contains(out, "CLUSTER") || !strings.Contains(out, "yc") {
		t.Fatalf("job show:\n%s", out)
	}
	_, out, _ = f.runFrom("squeue", nil, nil)
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "run01") && (!strings.Contains(line, " gpu ") || !strings.Contains(line, "st/g1,yc/h1")) {
			t.Fatalf("squeue: %q", line)
		}
	}
}
