// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/mrhaoxx/devpod/internal/execline"
)

// devpod-exec: the supervisor run by that name is how a command is run in
// the DevPod from outside it (internal/execline: a job's rank reaching a
// peer, the console through the gateway). sshd gives it the script as hex
// and, to start it and leave, "d". It runs the script as the DevPod's own
// command runs — a login bash, in the directory that command started in —
// and becomes it, so signals and the exit code are the script's. Started
// and left, the script's output is the DevPod's own, and no terminal's
// end reaches it.

// supervisorPIDFile: where the supervisor says which process it is, for
// devpod-exec: the DevPod's own directory and output are /proc/<pid>'s
// (in a Pod sharing the node's PIDs, PID 1 is the node's).
var supervisorPIDFile = filepath.Join(runDir, "supervisor.pid")

// execPlanned is what devpod-exec does: argv run in dir; detach, with its
// output appended to out and errOut.
type execPlanned struct {
	dir         string
	argv        []string
	detach      bool
	out, errOut string
}

// execPlan reads devpod-exec's arguments: the supervisor is the process
// pidFile names (PID 1 when it names none), seen under proc.
func execPlan(args []string, pidFile, proc, bash string) (execPlanned, error) {
	script, detach, err := execline.Decode(args)
	if err != nil {
		return execPlanned{}, err
	}
	pid := "1"
	if b, err := os.ReadFile(pidFile); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > 0 {
			pid = strconv.Itoa(n)
		}
	}
	of := filepath.Join(proc, pid)
	// (--: a script that begins with a dash is not the shell's option)
	return execPlanned{dir: of + "/cwd", argv: []string{bash, "-lc", "--", script}, detach: detach, out: of + "/fd/1", errOut: of + "/fd/2"}, nil
}

// realDir: the directory dir (a /proc/<pid>/cwd) stands for, by its own
// name — so the command's $PWD is the directory, not the way to it; dir
// itself where it cannot be read.
func realDir(dir string) string {
	if to, err := os.Readlink(dir); err == nil && filepath.IsAbs(to) {
		return to
	}
	return dir
}

// startDetached starts p's command and leaves it: 0 once it has started.
// Where the DevPod's own output cannot be written it is not started.
func startDetached(p execPlanned, errw io.Writer) int {
	out, err := os.OpenFile(p.out, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		fmt.Fprintf(errw, "exec -d: the DevPod's own output cannot be written from here (%v): not started\n", err)
		return 1
	}
	defer out.Close()
	errOut, err := os.OpenFile(p.errOut, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		errOut = out
	} else {
		defer errOut.Close()
	}
	cmd := exec.Command(p.argv[0], p.argv[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = realDir(p.dir), out, errOut
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // its own session: the end of this one is nothing to it
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(errw, "exec -d: %v\n", err)
		return 1
	}
	_ = cmd.Process.Release()
	return 0
}

// runExec is the supervisor run as devpod-exec.
func runExec(args []string) int {
	p, err := execPlan(args, supervisorPIDFile, "/proc", execline.Bash)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if p.detach {
		return startDetached(p, os.Stderr)
	}
	_ = os.Chdir(realDir(p.dir)) // where the DevPod's own command started; else where sshd put us
	if err := syscall.Exec(p.argv[0], p.argv, os.Environ()); err != nil {
		fmt.Fprintf(os.Stderr, "devpod-exec: %s: %v\n", p.argv[0], err)
	}
	return 126
}
