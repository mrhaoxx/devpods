// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package gatewaycli

import (
	"strings"
	"testing"
)

// In a job's rank dp does only its own job's business (design
// 2026-12-01): what it runs is a job's code — a repository's, in CI — and
// through dp it reaches nothing that is not its job's.
func TestRankGate(t *testing.T) {
	f := newFakeAPI(t)
	f.routes["GET /api/snapshots/own-1"] = map[string]any{"id": "own-1", "devpod": "alice-abc12-build-0", "phase": "Succeeded"}
	f.routes["GET /api/snapshots/far-1"] = map[string]any{"id": "far-1", "devpod": "alice-dev", "phase": "Succeeded"}
	f.routes["GET /api/jobs/abc12/peers"] = map[string]any{"phase": "Running", "items": []any{
		map[string]any{"rank": 0, "role": "ci", "index": 0, "master": true, "addr": "alice-abc12-ci-0", "state": "running"},
		map[string]any{"rank": 1, "role": "build", "index": 0, "addr": "alice-abc12-build-0", "state": "running"},
		map[string]any{"rank": 2, "role": "build", "index": 1, "addr": "alice-abc12-build-1", "state": "running"},
		map[string]any{"rank": 3, "role": "build", "index": 2, "addr": "alice-abc12-build-2", "state": "running"},
		map[string]any{"rank": 4, "role": "malice", "index": 0, "addr": "alice-abc12-malice-0", "state": "running"},
	}}
	f.routes["POST /api/clusters/st/devpods/alice-abc12-malice-0/snapshots"] = map[string]any{"id": "s4", "devpod": "alice-abc12-malice-0", "image": "r/img:t", "phase": "Pending"}

	rank := &Origin{Cluster: "st", DevPod: "alice-abc12-ci-0", Job: "abc12"}
	const refusal = "dp in a job's rank does only its own job's business"

	for _, line := range []string{
		"job peers", "peers", "job wait build --timeout 20ms", "wait --running build", "job stop build/0", "job restart build/0",
		"job show abc12", "job logs abc12", "job peers --job abc12", "peers abc12",
		"snapshot alice-abc12-build-0 --name img --detach", "snapshot show own-1", "snapshot cancel own-1",
		"whoami", "help",
	} {
		if _, _, errs := f.runFrom(line, rank, nil); strings.Contains(errs, refusal) || strings.Contains(errs, "not available from inside") {
			t.Errorf("%q is the job's own business, refused: %q", line, errs)
		}
	}
	// its own job without saying which; the help of what it may ask; create said in full
	f.routes["GET /api/jobs/abc12"] = map[string]any{"id": "abc12", "phase": "Running", "owner": "alice", "command": "x", "nodes": 1}
	if code, out, errs := f.runFrom("job show", rank, nil); code != 0 || !strings.Contains(out, "abc12") {
		t.Errorf("job show, its own: %d %q %q", code, out, errs)
	}
	for _, line := range []string{"job peers", "peers", "peers abc12"} {
		if code, out, errs := f.runFrom(line, rank, nil); code != 0 || !strings.Contains(out, "alice-abc12-build-0") {
			t.Errorf("%s, its own: %d %q %q", line, code, out, errs)
		}
	}
	if code, out, errs := f.runFrom("job wait -h", rank, nil); code != 0 || !strings.Contains(out, "job wait") {
		t.Errorf("job wait -h: %d %q %q", code, out, errs)
	}
	f.routes["POST /api/clusters/st/devpods/alice-abc12-ci-0/snapshots"] = map[string]any{"id": "s1", "devpod": "alice-abc12-ci-0", "image": "r/img:t", "phase": "Pending"}
	if code, _, errs := f.runFrom("snapshot create ci --name img --detach", rank, nil); code != 0 {
		t.Errorf("snapshot create ci: %d %q", code, errs)
	}
	// a replica is named as the job names it — ROLE/I, ROLE (its first), or
	// a rank's number in a job without roles: its DevPod is worked out
	f.routes["POST /api/clusters/st/devpods/alice-abc12-ci-0/snapshots"] = map[string]any{"id": "s1", "devpod": "alice-abc12-ci-0", "image": "r/img:t", "phase": "Pending"}
	f.routes["POST /api/clusters/st/devpods/alice-abc12-build-2/snapshots"] = map[string]any{"id": "s2", "devpod": "alice-abc12-build-2", "image": "r/img:t", "phase": "Pending"}
	f.routes["POST /api/clusters/st/devpods/alice-abc12-1/snapshots"] = map[string]any{"id": "s3", "devpod": "alice-abc12-1", "image": "r/img:t", "phase": "Pending"}
	for line, want := range map[string]string{
		"snapshot ci --name img --detach":      "POST /api/clusters/st/devpods/alice-abc12-ci-0/snapshots",
		"snapshot build/2 --name img --detach": "POST /api/clusters/st/devpods/alice-abc12-build-2/snapshots",
		// the replica is the word in the DevPod's place, wherever it stands — not a flag's value that reads the same
		"snapshot --name ci ci --detach": `POST /api/clusters/st/devpods/alice-abc12-ci-0/snapshots {"name":"ci"`,
		"snapshot --detach -- ci":        "POST /api/clusters/st/devpods/alice-abc12-ci-0/snapshots",
		// a role whose name holds the owner's ("malice" of alice) is a role all the same
		"snapshot malice --name img --detach": "POST /api/clusters/st/devpods/alice-abc12-malice-0/snapshots",
	} {
		code, _, errs := f.runFrom(line, rank, nil)
		asked := false
		for _, c := range f.calls {
			asked = asked || strings.HasPrefix(c, want)
		}
		if code != 0 || !asked {
			t.Errorf("%q: exit %d %q; asked %v — want %s", line, code, errs, f.calls, want)
		}
	}
	if code, _, errs := f.runFrom("snapshot build --name img", rank, nil); code == 0 || !strings.Contains(errs, "build has 3 replicas") {
		t.Errorf("a role of several, named bare: %d %q", code, errs)
	}
	n := len(f.calls)
	for _, line := range []string{
		"job submit -- x", "jobs submit -- x", "srun x", "sbatch f.sh", "scancel abc12", "squeue", "sinfo",
		"job list", "job cancel abc12", "job priority abc12 5", "job hold abc12", "job resubmit abc12", "job ssh abc12", "job free",
		"job show other", "job logs other", "job peers --job other", "job exec --job other build -- x", "job stop --job other build/0",
		"peers other", "peers st/other", "job peers other",
		"reserve", "reservations", "partitions",
		"snapshot alice-dev --name x", "snapshot st/alice-dev --name x", "snapshot rm own-1", "snapshot retry own-1", "snapshots", "images",
		// in a rank job exec is dp's own, straight to the peer: the console's way (through the
		// gateway) is not a second door from the same place
		"exec alice-abc12-build-0 -- true", "exec build -- true", "job exec build -- true",
		"exec alice-dev -- x", "list", "rm alice-dev", "launch cfg", "configs", "ssh alice-dev", "tokens",
	} {
		code, out, errs := f.runFrom(line, rank, nil)
		if code == 0 || out != "" || !strings.Contains(errs, refusal) {
			t.Errorf("%q: exit %d out %q err %q — want refused as not the job's", line, code, out, errs)
		}
	}
	for _, c := range f.calls[n:] {
		if c != "GET /api/jobs/abc12/peers" { // (who the job's replicas are)
			t.Errorf("a refused command asked the console: %s", c)
		}
	}
	// nothing is ever asked of a DevPod that is not the job's replica
	for _, c := range f.calls {
		if strings.Contains(c, "/devpods/") && !strings.Contains(c, "/devpods/alice-abc12-") {
			t.Errorf("reached a DevPod that is not the job's: %s", c)
		}
	}
	// a snapshot that is not of the job's replica: looked up, then refused
	for _, line := range []string{"snapshot show far-1", "snapshot follow far-1", "snapshot cancel far-1"} {
		if code, _, errs := f.runFrom(line, rank, nil); code == 0 || !strings.Contains(errs, refusal) {
			t.Errorf("%q: exit %d %q — want refused", line, code, errs)
		}
	}
	for _, c := range f.calls[n:] {
		if !strings.HasPrefix(c, "GET /api/snapshots/far-1") && c != "GET /api/jobs/abc12/peers" {
			t.Errorf("a refused snapshot command did %s", c)
		}
	}
	// a DevPod that is no rank: as before (the queue's commands, not its owner's DevPods)
	plain := &Origin{Cluster: "st", DevPod: "alice-dev"}
	if _, _, errs := f.runFrom("job submit --dry-run -- x", plain, nil); strings.Contains(errs, refusal) {
		t.Errorf("a plain DevPod is held as a rank: %q", errs)
	}
	if code, _, errs := f.runFrom("exec alice-other -- x", plain, nil); code == 0 || !strings.Contains(errs, "not available from inside a DevPod") {
		t.Errorf("exec from a plain DevPod: %d %q", code, errs)
	}
}
