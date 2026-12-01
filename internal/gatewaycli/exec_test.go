// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package gatewaycli

import (
	"strings"
	"testing"
)

// exec: a command run in a DevPod, its output here, its exit code this
// command's — and the same in a job's replica, named by role or by rank.
func TestExec(t *testing.T) {
	f := newFakeAPI(t)
	f.raw["POST /api/devpods/alice-dev/exec"] = `{"o":"hel"}` + "\n\n" + `{"o":"lo\n"}` + "\n" + `{"e":"warn\n"}` + "\n" + `{"x":3}` + "\n"
	code, out, errs := f.run(`exec alice-dev -- python -c "print('a b')"`)
	if code != 3 || out != "hello\n" || errs != "warn\n" {
		t.Fatalf("exec: exit %d out %q err %q", code, out, errs)
	}
	body := lastBody(t, f, "POST", "/api/devpods/alice-dev/exec")
	if argv, _ := body["argv"].([]any); len(argv) != 3 || argv[0] != "python" || argv[2] != "print('a b')" || body["detach"] == true {
		t.Fatalf("sent %v", body)
	}
	// bytes that are no text come as they were written
	f.raw["POST /api/devpods/alice-bin/exec"] = `{"ob":"/wBh"}` + "\n" + `{"eb":"/g=="}` + "\n" + `{"x":0}` + "\n"
	if code, out, errs := f.run(`exec alice-bin -- cat blob`); code != 0 || out != "\xff\x00a" || errs != "\xfe" {
		t.Fatalf("binary: exit %d out %q err %q", code, out, errs)
	}
	// -i: what was given on standard input is the command's
	f.raw["POST /api/devpods/alice-in/exec"] = `{"x":0}` + "\n"
	if code, _, errs := f.runFrom(`exec -i alice-in -- cat`, nil, map[string]string{"-": "piped\x00in"}); code != 0 {
		t.Fatalf("-i: %d %q", code, errs)
	}
	if got := lastBody(t, f, "POST", "/api/devpods/alice-in/exec")["stdin"]; got != "cGlwZWQAaW4=" {
		t.Fatalf("-i sent stdin %v, want the input in base64", got)
	}
	if got, has := lastBody(t, f, "POST", "/api/devpods/alice-dev/exec")["stdin"]; has && got != nil {
		t.Fatalf("without -i stdin was sent: %v", got)
	}
	// -h after -- is the command's own word, not a call for this one's help
	f.raw["POST /api/devpods/alice-ls/exec"] = `{"o":"total 4K\n"}` + "\n" + `{"x":0}` + "\n"
	if code, out, errs := f.run(`exec alice-ls -- ls -h`); code != 0 || out != "total 4K\n" {
		t.Fatalf("exec … -- ls -h: %d %q %q", code, out, errs)
	}
	if argv, _ := lastBody(t, f, "POST", "/api/devpods/alice-ls/exec")["argv"].([]any); len(argv) != 2 || argv[1] != "-h" {
		t.Fatalf("sent %v", argv)
	}
	if code, out, _ := f.run(`exec -h`); code != 0 || !strings.Contains(out, "exec [-d] [-i] <devpod>") {
		t.Fatalf("exec -h: %d %q", code, out)
	}
	// detached; a cluster named
	f.raw["POST /api/clusters/st/devpods/alice-dev/exec"] = `{"x":0}` + "\n"
	if code, _, errs := f.run(`exec -d st/alice-dev -- sleep 9`); code != 0 {
		t.Fatalf("detached: %d %q", code, errs)
	}
	if body := lastBody(t, f, "POST", "/api/clusters/st/devpods/alice-dev/exec"); body["detach"] != true {
		t.Fatalf("detached sent %v", body)
	}
	// the answer ended with no exit code said: not a success
	f.raw["POST /api/devpods/alice-cut/exec"] = `{"o":"x"}` + "\n"
	if code, _, errs := f.run(`exec alice-cut -- true`); code == 0 || !strings.Contains(errs, "ended before") {
		t.Fatalf("cut short: %d %q", code, errs)
	}
	// refused: the API's word, nothing printed as output
	f.routes["POST /api/devpods/alice-off/exec"] = map[string]any{"code": "NOT_RUNNING", "message": "alice-off is not running"}
	f.status["POST /api/devpods/alice-off/exec"] = 409
	if code, out, errs := f.run(`exec alice-off -- true`); code != ExitAPI || out != "" || !strings.Contains(errs, "not running") {
		t.Fatalf("refused: %d %q %q", code, out, errs)
	}
	n := len(f.calls)
	for _, line := range []string{`exec alice-dev`, `exec`, `exec -- true`} {
		if code, _, _ := f.run(line); code != ExitUsage || len(f.calls) != n {
			t.Errorf("%q: exit %d, want a usage error and nothing asked", line, code)
		}
	}
}

func TestJobExec(t *testing.T) {
	f := newFakeAPI(t)
	f.routes["GET /api/jobs/abc12/peers"] = map[string]any{"phase": "Running", "items": []any{
		map[string]any{"rank": 0, "role": "ps", "index": 0, "addr": "alice-abc12-ps-0", "state": "running"},
		map[string]any{"rank": 1, "role": "worker", "index": 0, "master": true, "addr": "alice-abc12-worker-0", "state": "running"},
		map[string]any{"rank": 2, "role": "worker", "index": 1, "master": true, "addr": "alice-abc12-worker-1", "state": "running"},
	}}
	f.raw["POST /api/jobs/abc12/exec?rank=2"] = `{"o":"w1\n"}` + "\n" + `{"x":0}` + "\n"
	f.raw["POST /api/jobs/abc12/exec?rank=0"] = `{"x":4}` + "\n"
	if code, out, errs := f.run(`job exec --job abc12 worker/1 -- hostname`); code != 0 || out != "w1\n" {
		t.Fatalf("job exec: %d %q %q", code, out, errs)
	}
	if argv, _ := lastBody(t, f, "POST", "/api/jobs/abc12/exec?rank=2")["argv"].([]any); len(argv) != 1 || argv[0] != "hostname" {
		t.Fatalf("sent %v", argv)
	}
	// a role of one replica by its name alone; by rank
	if code, _, _ := f.run(`job exec --job abc12 ps -- false`); code != 4 {
		t.Fatalf("a role of one: %d", code)
	}
	if code, _, _ := f.run(`job exec --job abc12 --rank 0 -- sh -c "exit 4"`); code != 4 {
		t.Fatalf("by rank: %d", code)
	}
	if argv, _ := lastBody(t, f, "POST", "/api/jobs/abc12/exec?rank=0")["argv"].([]any); len(argv) != 3 || argv[0] != "sh" {
		t.Fatalf("by rank sent %v", argv)
	}
	n := len(f.calls)
	for line, want := range map[string]string{
		`job exec --job abc12 worker -- true`:   "worker has 2 replicas",
		`job exec --job abc12 nope -- true`:     "no replica nope",
		`job exec --job abc12 worker/1`:         "no command",
		`job exec worker/1 -- true`:             "--job",
		`job exec --job abc12 worker/9 -- true`: "no replica worker/9",
	} {
		code, _, errs := f.run(line)
		if code == 0 || !strings.Contains(errs, want) {
			t.Errorf("%q: exit %d %q, want %q", line, code, errs, want)
		}
	}
	for _, c := range f.calls[n:] {
		if strings.HasPrefix(c, "POST") {
			t.Errorf("a refused job exec asked %s", c)
		}
	}
}

// Replicas are equal: any stops or starts another (not only the master's).
func TestAnyReplicaStopsAnother(t *testing.T) {
	f := newFakeAPI(t)
	f.routes["GET /api/jobs/abc12/peers"] = map[string]any{"phase": "Running", "items": []any{
		map[string]any{"rank": 0, "role": "ps", "index": 0, "addr": "alice-abc12-ps-0", "state": "running"},
		map[string]any{"rank": 1, "role": "worker", "index": 0, "master": true, "addr": "alice-abc12-worker-0", "state": "running"},
		map[string]any{"rank": 2, "role": "aux", "index": 0, "addr": "alice-abc12-aux-0", "state": "running"},
	}}
	f.routes["POST /api/jobs/abc12/peers/aux/0/stop"] = map[string]any{"want": "stop"}
	ps := &Origin{Cluster: "st", DevPod: "alice-abc12-ps-0", Job: "abc12"}
	if code, out, errs := f.runFrom("job stop aux/0", ps, nil); code != 0 || !strings.Contains(out, "aux/0: stop asked") {
		t.Fatalf("a replica that is not the master's stops another: %d %q %q", code, out, errs)
	}
}
