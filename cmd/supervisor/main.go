// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

// Command devpod-supervisor is PID 1 inside a DevPod's user target
// container. It spawns the in-container sshd plus (optionally) the
// user's original command, reaps zombies, forwards signals, and exits
// when either tracked child exits so kubelet restarts the container.
//
// It also exposes a `bootstrap` subcommand used by the initContainer
// to populate the shared binaries emptyDir.
package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/mrhaoxx/devpod/internal/dpclient"
	"github.com/mrhaoxx/devpod/internal/telemetry/config"
)

const (
	defaultSshdPath = "/opt/devpod/sbin/sshd"
	defaultSshdArgs = "-D;-e;-f;/opt/devpod/etc/sshd_config"

	defaultBootstrapSrc = "/opt/devpod"
	defaultBootstrapDst = "/devpod-bin"
)

type child struct {
	name string
	cmd  *exec.Cmd
	// exit is non-nil once this child has been reaped; holds the
	// propagated exit code (signal-killed children encode 128+sig).
	exit *int
}

// supervisorPath is where the controller mounts the supervisor in the
// user container.
const supervisorPath = "/opt/devpod/devpod-supervisor"

// inUserContainer: running as a DevPod's supervisor — PID 1, or, in a Pod
// sharing the host's PIDs (hostPID: a host shell), the one mounted at
// supervisorPath. Tests run a build of their own, as neither.
func inUserContainer(pid int, exe string) bool {
	return pid == 1 || exe == supervisorPath
}

// jobLogPath: where a job's rank keeps what sshd and the supervisor say.
const jobLogPath = "/tmp/.devpod-supervisor.log"

// runDir: where what the supervisor writes while it runs goes.
const runDir = config.RunDir

func main() {
	// sshd running root's shell for host or a login command (login.go)
	if strings.TrimPrefix(filepath.Base(os.Args[0]), "-") == "devpod-login" {
		os.Exit(runLogin(os.Args[1:]))
	}
	// a command run in the DevPod from outside it (exec.go)
	if filepath.Base(os.Args[0]) == "devpod-exec" {
		os.Exit(runExec(os.Args[1:]))
	}
	// dp, and sbatch / squeue / scancel: the console's CLI (internal/dpclient)
	if name := filepath.Base(os.Args[0]); slices.Contains(dpclient.Names, name) {
		os.Exit(dpclient.Run(name, os.Args[1:]))
	}
	if len(os.Args) >= 2 && os.Args[1] == "bootstrap" {
		os.Exit(runBootstrap())
	}

	// Register signal handling before forking so a SIGTERM racing
	// startup doesn't terminate PID 1 with the default action.
	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT)

	// OpenSSH's privilege-separation chroot path; must exist before
	// sshd starts. We build with --with-privsep-user=root, so the
	// directory just has to exist (no special ownership needed).
	if err := os.MkdirAll("/var/empty", 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "supervisor: mkdir /var/empty: %v\n", err)
	}

	sshdPath := envOr("SUPERVISOR_SSHD_PATH", defaultSshdPath)
	sshdArgs := splitSemis(envOr("SUPERVISOR_SSHD_ARGS", defaultSshdArgs))
	// SUPERVISOR_SSHD_PORT overrides the listen port without
	// touching sshd_config; the controller sets this per-DevPod when
	// the user pod uses hostNetwork (so each DevPod gets a distinct
	// node port).
	if port := os.Getenv("SUPERVISOR_SSHD_PORT"); port != "" {
		sshdArgs = append(sshdArgs, "-p", port)
	}
	// what is written while it runs goes to the directory mounted for it
	run := runtimeDir(runDir)
	if run != "" {
		// which process the supervisor is, for devpod-exec
		_ = os.WriteFile(supervisorPIDFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644)
	}
	// sshd keeps no pid file: the supervisor holds it itself, and
	// /run/sshd.pid only stayed in images
	sshdArgs = append(sshdArgs, "-o", "PidFile=none")
	// Resolve the shell decision ONCE, then use it to (a) patch
	// /etc/passwd so sshd's pre-auth `pw_shell` check passes, and (b)
	// inject sshd SetEnv flags. Doing both from the same decision
	// avoids the loop where patching the passwd file would make the
	// post-patch resolveShell report the patched path as "chosen".
	// Patching only runs inside the user container; otherwise we'd
	// clobber the host's /etc/passwd in unit tests.
	chosen, force := resolveShell(os.Getenv, defaultPasswdReader, os.Stat)
	exe, _ := os.Executable()
	if inUserContainer(os.Getpid(), exe) {
		if err := patchPasswdRootShell(force, os.Getenv("HOME"), defaultPasswdReader, defaultPasswdWriter); err != nil {
			fmt.Fprintf(os.Stderr, "supervisor: patch /etc/passwd: %v\n", err)
		}
		// Make /opt/devpod/bin reachable on PATH after /etc/profile
		// resets it (typical Debian/Ubuntu/Kali behaviour). Non-fatal.
		if err := installProfileScripts(os.MkdirAll, os.ReadFile, os.WriteFile); err != nil {
			fmt.Fprintf(os.Stderr, "supervisor: install profile scripts: %v\n", err)
		}
	}
	// the environment for sessions: in a file only root reads, not on
	// sshd's command line (every process's to read, and the process
	// scan's to send on)
	confDir := run
	if confDir == "" {
		confDir, _ = os.MkdirTemp("", "devpod-sshd-")
	}
	withEnv, err := sshdEnvConfig(sshdArgs, sshdSetEnv(chosen, containerEnvForSetEnv(os.Environ()), filepath.Glob), confDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "supervisor: write sshd's environment: %v\n", err)
		os.Exit(1)
	}
	sshdArgs = withEnv
	// jobMode: this DevPod is a queue job's rank (the controller sets it
	// with spec.job) — its command is the point, and sshd ending does
	// not end it. Its output is the command's alone: what sshd and the
	// supervisor say goes to a file.
	jobMode := os.Getenv("SUPERVISOR_JOB") == "true"
	sshdOut := io.Writer(os.Stderr)
	if jobMode {
		if f, err := os.OpenFile(supervisorLogPath(run), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			sshdOut, infoOut = f, f
		} else {
			sshdOut, infoOut = io.Discard, io.Discard
		}
	}
	sshdCmd := exec.Command(sshdPath, sshdArgs...)
	sshdCmd.Stdout = sshdOut
	sshdCmd.Stderr = sshdOut
	sshdCmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := sshdCmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "supervisor: start sshd %q: %v\n", sshdPath, err)
		os.Exit(1)
	}
	children := []*child{{name: "sshd", cmd: sshdCmd}}
	workloadPid := 0

	userExited := func() {}
	if userArgs := os.Args[1:]; len(userArgs) > 0 {
		uc := exec.Command(userArgs[0], userArgs[1:]...)
		uc.Stdout = os.Stdout
		uc.Stderr = os.Stderr
		uc.Stdin = os.Stdin
		uc.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		// a job's rank its submitter attaches to waits for them (attach.go)
		started := func() {}
		if mode := os.Getenv("SUPERVISOR_ATTACH"); jobMode && mode != "" {
			var err error
			if started, userExited, err = attachedCommand(mode, uc); err != nil {
				fmt.Fprintf(os.Stderr, "supervisor: %v\n", err)
				_ = syscall.Kill(-sshdCmd.Process.Pid, syscall.SIGKILL)
				os.Exit(1)
			}
		}
		if err := uc.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "supervisor: start user cmd %q: %v\n", userArgs[0], err)
			_ = syscall.Kill(-sshdCmd.Process.Pid, syscall.SIGKILL)
			os.Exit(1)
		}
		started()
		children = append(children, &child{name: "user", cmd: uc})
		workloadPid = uc.Process.Pid
	}

	// exitOnUserCmd controls whether the supervisor exits when the
	// user command exits. Default false (the dev-box-friendly choice):
	// sshd stays up so an operator can ssh in to debug a crashed
	// app. Set SUPERVISOR_EXIT_ON_USER_CMD=true (controller injects
	// it from spec.exitOnUserCommandExit) to revert to first-death-
	// wins, useful for service-style workloads.
	exitOnUserCmd := os.Getenv("SUPERVISOR_EXIT_ON_USER_CMD") == "true"

	// Telemetry runs only when the controller handed out a config
	// (spec §5.5), inside this process rather than as a child of its own;
	// a failure or panic restarts it and never decides our exit.
	var tel *telemetryRunner
	if path := envOr("SUPERVISOR_TELEMETRY_CONFIG", config.ConfigPath); fileExists(path) {
		applyTelemetryLimits()
		tel = newTelemetryRunner(agentRun(path, sshdCmd.Process.Pid, workloadPid), telemetryInitialBackoff)
		infof("supervisor: telemetry running in-process")
		tel.start()
	}

	// shuttingDown is set the first time we forward a terminal signal.
	// Under shutdown we wait for all tracked children so we can prefer
	// the user command's exit code.
	var shuttingDown atomic.Bool

	go func() {
		for sig := range sigCh {
			shuttingDown.Store(true)
			tel.stop()
			s := sig.(syscall.Signal)
			for _, c := range children {
				if c.cmd.Process != nil {
					_ = syscall.Kill(-c.cmd.Process.Pid, s)
				}
			}
		}
	}()

	code := waitForChildren(children, &shuttingDown, exitOnUserCmd, jobMode)
	userExited() // what an attached command wrote is out
	tel.stop()
	os.Exit(code)
}

// waitForChildren reaps tracked + orphan children until the supervisor
// decides to exit. Decision rules:
//   - sshd's death always exits the supervisor (it's the only path
//     for new SSH sessions; without it the Pod has no purpose).
//   - user-cmd's death exits the supervisor only when exitOnUserCmd
//     is true (the spec.exitOnUserCommandExit knob). Otherwise we
//     log it and keep waiting for sshd, so an operator can still
//     ssh in and investigate.
//   - During shutdown (we forwarded a terminal signal), wait for all
//     tracked children and prefer the user command's exit code.
//   - In a job (jobMode) sshd's death is logged and the command runs on:
//     only its exit (or a signal) ends the supervisor.
func waitForChildren(children []*child, shuttingDown *atomic.Bool, exitOnUserCmd, jobMode bool) int {
	var firstTrackedExit *int
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, 0, nil)
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			if errors.Is(err, syscall.ECHILD) {
				if firstTrackedExit != nil {
					return *firstTrackedExit
				}
				return 0
			}
			return 1
		}
		var hit *child
		for _, c := range children {
			if c.exit == nil && c.cmd.Process != nil && c.cmd.Process.Pid == pid {
				hit = c
				break
			}
		}
		if hit == nil {
			// an orphan re-parented to us, or the nvidia-smi the in-process
			// telemetry agent runs: reaping it here makes the agent's
			// cmd.Wait fail with ECHILD, which it ignores (its run ends
			// at the end of stdout)
			continue
		}
		code := waitStatusToExit(ws)
		hit.exit = &code
		infof("supervisor: %s (pid %d) exited code=%d", hit.name, pid, code)
		if firstTrackedExit == nil {
			firstTrackedExit = &code
		}

		if shuttingDown.Load() {
			if userReaped(children) || allTrackedReaped(children) {
				return userExitOr(children, *firstTrackedExit)
			}
			continue
		}

		// Non-shutdown: decide based on which child died and whether
		// the user opted into following user-cmd exits.
		switch {
		case hit.name == "sshd" && jobMode && !userReaped(children):
			infof("supervisor: sshd exited with %d; the job's command runs on (no new SSH logins to this rank)", code)
		case hit.name == "sshd":
			// sshd is the load-bearing process; always exit so kubelet
			// restarts the container.
			for _, c := range children {
				if c.exit == nil && c.cmd.Process != nil {
					_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGTERM)
				}
			}
			drainReapsBlocking(children)
			return code
		case hit.name == "user" && exitOnUserCmd:
			// User opted in to "first death wins" semantics.
			for _, c := range children {
				if c.exit == nil && c.cmd.Process != nil {
					_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGTERM)
				}
			}
			drainReapsBlocking(children)
			return code
		case hit.name == "user" && jobMode:
			// a job that keeps its ranks: this one stays to be looked round in
			fmt.Fprintf(os.Stderr, "supervisor: user command exited with %d; the job keeps this rank (ssh in to look round; it ends with the job)\n", code)
		default:
			// User cmd died but follow-user-cmd is off: keep waiting
			// for sshd so debugging stays possible.
			fmt.Fprintf(os.Stderr, "supervisor: user command exited with %d; keeping sshd alive (set spec.exitOnUserCommandExit=true to follow)\n", code)
		}
	}
}

func waitStatusToExit(ws syscall.WaitStatus) int {
	switch {
	case ws.Exited():
		return ws.ExitStatus()
	case ws.Signaled():
		return 128 + int(ws.Signal())
	default:
		return 1
	}
}

func userReaped(children []*child) bool {
	for _, c := range children {
		if c.name == "user" {
			return c.exit != nil
		}
	}
	return false
}

func allTrackedReaped(children []*child) bool {
	for _, c := range children {
		if c.exit == nil {
			return false
		}
	}
	return true
}

func userExitOr(children []*child, fallback int) int {
	for _, c := range children {
		if c.name == "user" && c.exit != nil {
			return *c.exit
		}
	}
	return fallback
}

func drainReapsBlocking(children []*child) {
	for {
		any := false
		for _, c := range children {
			if c.exit == nil && c.cmd.Process != nil {
				any = true
				break
			}
		}
		if !any {
			return
		}
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, 0, nil)
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			return
		}
		for _, c := range children {
			if c.exit == nil && c.cmd.Process != nil && c.cmd.Process.Pid == pid {
				code := waitStatusToExit(ws)
				c.exit = &code
				break
			}
		}
	}
}

// runBootstrap recursively copies SUPERVISOR_BOOTSTRAP_SRC (default
// /opt/devpod) to SUPERVISOR_BOOTSTRAP_DST (default /devpod-bin),
// preserving file modes. Used as the initContainer entrypoint.
func runBootstrap() int {
	src := envOr("SUPERVISOR_BOOTSTRAP_SRC", defaultBootstrapSrc)
	dst := envOr("SUPERVISOR_BOOTSTRAP_DST", defaultBootstrapDst)
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.MkdirAll(target, info.Mode().Perm())
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			_ = os.Remove(target)
			return os.Symlink(link, target)
		default:
			return copyFile(path, target, info.Mode().Perm())
		}
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "supervisor bootstrap: %v\n", err)
		return 1
	}
	// the login program for host and login commands: this binary, by name.
	// Without it only those shells fall back (to bash, sshd failing the
	// login program); the Pod must still start.
	link := filepath.Join(dst, "bin", "devpod-login")
	_ = os.MkdirAll(filepath.Dir(link), 0o755)
	_ = os.Remove(link)
	if err := os.Symlink("../devpod-supervisor", link); err != nil {
		fmt.Fprintf(os.Stderr, "supervisor bootstrap: devpod-login: %v\n", err)
	}
	for _, name := range append([]string{"devpod-exec"}, dpclient.Names...) {
		_ = os.Remove(filepath.Join(dst, "bin", name)) // (bootstrapped again over the same volume)
		if err := os.Symlink("../devpod-supervisor", filepath.Join(dst, "bin", name)); err != nil {
			fmt.Fprintf(os.Stderr, "supervisor bootstrap: %s: %v\n", name, err)
		}
	}
	return 0
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func splitSemis(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ";")
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
