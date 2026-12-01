// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A command run in the DevPod from outside it runs where the DevPod's own
// command started, in a login bash; one started and left writes to the
// DevPod's own output, and is not started where that cannot be written.
// "The DevPod's own" is the supervisor's: its pid is in the run directory
// (in a Pod sharing the node's PIDs, PID 1 is the node's).
func TestExecPlan(t *testing.T) {
	run := t.TempDir()
	hexOf := func(s string) string { return hex.EncodeToString([]byte(s)) }

	// no pid said: PID 1
	p, err := execPlan([]string{hexOf("echo hi")}, filepath.Join(run, "absent.pid"), "/proc", "/bin/bash")
	if err != nil || p.dir != "/proc/1/cwd" || p.detach || strings.Join(p.argv, "|") != "/bin/bash|-lc|--|echo hi" {
		t.Fatalf("plan %+v, %v", p, err)
	}
	// the supervisor's pid, a script that begins with a dash, started and left
	pidFile := filepath.Join(run, "supervisor.pid")
	_ = os.WriteFile(pidFile, []byte("4242\n"), 0o600)
	p, err = execPlan([]string{hexOf("-v"), "d"}, pidFile, "/proc", "/bin/bash")
	if err != nil || p.dir != "/proc/4242/cwd" || !p.detach || p.out != "/proc/4242/fd/1" || p.errOut != "/proc/4242/fd/2" || p.argv[3] != "-v" {
		t.Fatalf("plan %+v, %v", p, err)
	}
	if _, err := execPlan([]string{"zz"}, pidFile, "/proc", "/bin/bash"); err == nil {
		t.Fatal("a script that is not hex: want an error")
	}
}

func TestExecDetached(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash here")
	}
	dir := t.TempDir()
	logPath := filepath.Join(dir, "own-output")
	logf, _ := os.Create(logPath)
	defer logf.Close()
	sup := exec.Command("sleep", "30")
	sup.Dir, sup.Stdout, sup.Stderr = dir, logf, logf
	if err := sup.Start(); err != nil {
		t.Skip("no sleep here")
	}
	defer func() { _ = sup.Process.Kill() }()
	proc := "/proc/" + strconv.Itoa(sup.Process.Pid)

	var said bytes.Buffer
	began := time.Now()
	code := startDetached(execPlanned{dir: proc + "/cwd", argv: []string{bash, "-lc", "--", "sleep 0.3; pwd; echo ERR >&2"}, detach: true, out: proc + "/fd/1", errOut: proc + "/fd/2"}, &said)
	if code != 0 || time.Since(began) > 250*time.Millisecond {
		t.Fatalf("exit %d after %s (%s): want 0 at once", code, time.Since(began), said.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, _ := os.ReadFile(logPath)
		if strings.Contains(string(b), dir) && strings.Contains(string(b), "ERR") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the DevPod's own output has %q: want the directory it ran in, and its error output", b)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// nowhere to write: said, not started
	mark := filepath.Join(dir, "ran")
	said.Reset()
	code = startDetached(execPlanned{dir: dir, argv: []string{bash, "-lc", "--", "touch " + mark}, detach: true, out: "/proc/999999999/fd/1", errOut: "/proc/999999999/fd/2"}, &said)
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(mark); code == 0 || err == nil || !strings.Contains(said.String(), "cannot be written") {
		t.Fatalf("no output to write to: exit %d, said %q, ran %v", code, said.String(), err == nil)
	}
}
