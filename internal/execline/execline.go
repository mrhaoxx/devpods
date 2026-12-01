// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

// Package execline is how a command is run in a DevPod from outside it
// (design 2026-12-01): the line asked of the DevPod's sshd, what the
// supervisor makes of it there, and the asking itself. Both doors — a
// job's rank reaching a peer straight, the console through the gateway —
// use it, so a command runs the same way whichever it came by: as the
// DevPod's own command does, in a login bash, in the container's working
// directory, with its environment.
//
// It carries nothing of Kubernetes: dp, and the supervisor copied into
// every DevPod, use it.
package execline

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// Bash is the shell a DevPod's own command runs in (the supervisor's).
const Bash = "/opt/devpod/bin/bash"

// Program is the supervisor under the name it runs a command by
// (cmd/supervisor/exec.go).
const Program = "/opt/devpod/bin/devpod-exec"

// Quote is s as one word of a POSIX shell.
func Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Command is the line for argv ("" for none): one word is a script, as
// given; several are a command and its arguments, each kept whole.
// Detached, the command is started and left — its output the DevPod's
// own — and the line ends at once with 0.
//
// The line is Program and plain words (the script as hex), so it means
// the same whatever login shell sshd gives it to, and a DevPod whose
// login is the node's (spec.shell host) runs it in the container: the
// login script keeps /opt/devpod/… there.
func Command(argv []string, detach bool) string {
	if len(argv) == 0 {
		return ""
	}
	script := argv[0]
	if len(argv) > 1 {
		words := make([]string, len(argv))
		for i, a := range argv {
			words[i] = Quote(a)
		}
		script = strings.Join(words, " ")
	}
	line := Program + " " + hex.EncodeToString([]byte(script))
	if detach {
		line += " d"
	}
	return line
}

// Decode is what Program is given, read back: the script, and whether it
// is to be started and left.
func Decode(args []string) (script string, detach bool, err error) {
	if len(args) == 0 || len(args) > 2 || (len(args) == 2 && args[1] != "d") {
		return "", false, errors.New("devpod-exec: a script (hex), and d to start it and leave")
	}
	b, err := hex.DecodeString(args[0])
	if err != nil {
		return "", false, errors.New("devpod-exec: the script is not hex")
	}
	return string(b), len(args) == 2, nil
}

// endGrace: how long a command told to end has before the connection is
// closed under it.
const endGrace = 2 * time.Second

// Run asks line over client, with no terminal: its output to out and
// errw, stdin (nil: none) as its input; the command's exit code, or an
// error when it could not be asked. When ctx ends the command is sent
// SIGTERM (closing the connection alone leaves a command with no terminal
// running until it next writes) and, a little later, the connection is
// closed under it. Run closes client.
func Run(ctx context.Context, client *ssh.Client, line string, stdin io.Reader, out, errw io.Writer) (int, error) {
	defer client.Close()
	sess, err := client.NewSession()
	if err != nil {
		return 0, err
	}
	defer sess.Close()
	sess.Stdout, sess.Stderr = out, errw
	if stdin != nil {
		sess.Stdin = stdin
	}
	stop := context.AfterFunc(ctx, func() {
		_ = sess.Signal(ssh.SIGTERM)
		time.AfterFunc(endGrace, func() { _ = client.Close() })
	})
	defer stop()
	err = sess.Run(line)
	var exit *ssh.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &exit):
		if exit.ExitStatus() == 0 { // ended by a signal, no status said
			return 128, nil
		}
		return exit.ExitStatus(), nil
	}
	return 0, err
}
