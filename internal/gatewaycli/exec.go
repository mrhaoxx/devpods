// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package gatewaycli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
)

// exec (design 2026-12-01): a command run in a running DevPod, or in a
// replica of a job, through the SSH gateway — for who may open a terminal
// there. Its output comes here as it is written, its exit code is this
// command's; -d starts it and leaves (its output is then the DevPod's
// own). Inside a job's rank dp does `job exec` itself, straight to the
// peer (dpclient), and this is not for ranks (rank.go): it is for
// everywhere else.

const execLong = `exec [-d] [-i] <devpod> -- command…   run a command in a running DevPod
job exec [-d] [-i] --job ID ROLE[/I] | --rank N -- command…
                                 the same in a replica of a job

The command runs as the DevPod's own does: in a login bash, in the
container's working directory, with its environment. One word is a script
("cd /x && make"); several are a command and its arguments, kept as given.
Its output comes here, its exit code is this command's. -d starts it and
returns at once: its output joins the DevPod's own (a job's: job logs),
and how it ended is not kept. -i gives the command what is on standard
input (dp exec -i … < file): read whole first, then sent with it.`

func execCommands() []*command {
	return []*command{{group: "DevPods", name: "exec", args: "[-d] <devpod> -- command…",
		short: "run a command in a running DevPod (-d: start it and leave)",
		long:  execLong, bools: []string{"d", "detach", "i", "stdin"}, run: runExec}}
}

func runExec(e *Env, a *parsed) int {
	c := find("exec")
	if len(a.pos) < 2 {
		return usage(e, c, "exec takes a DevPod and, after --, a command")
	}
	return execAt(e, dpPath(e, a.pos[0])+"/exec", a.pos[1:], a.has["d"] || a.has["detach"], a.has["i"] || a.has["stdin"])
}

// jobExec: job exec [-d] --job ID ROLE[/I] | --rank N -- command….
func jobExec(e *Env, a *parsed, c *command) int {
	job := a.val["job"]
	if job == "" && e.Origin != nil {
		job = e.Origin.Job
	}
	if job == "" {
		return usage(e, c, "job exec [-d] --job ID ROLE[/I] | --rank N -- command…")
	}
	command := a.pos
	var rank int
	if r, ok := a.val["rank"]; ok {
		n, err := strconv.Atoi(r)
		if err != nil || n < 0 {
			return usage(e, c, "--rank takes a number")
		}
		rank = n
	} else {
		if len(a.pos) == 0 {
			return usage(e, c, "job exec: which replica? ROLE[/I], or --rank N")
		}
		p, err := onePeer(e, job, a.pos[0])
		if err != nil {
			return usage(e, c, err.Error())
		}
		command, rank = a.pos[1:], p.Rank
	}
	if len(command) == 0 {
		return usage(e, c, "job exec: no command (… -- command)")
	}
	return execAt(e, jobPath(job)+"/exec?rank="+strconv.Itoa(rank), command, a.has["d"] || a.has["detach"], a.has["i"] || a.has["stdin"])
}

// execAt asks the exec at path and relays its frames: the command's exit
// code (255 when the answer ended before it said one).
func execAt(e *Env, path string, argv []string, detach, stdin bool) int {
	body := map[string]any{"argv": argv, "detach": detach}
	if stdin {
		// -i: what was on standard input, sent whole with the command (dp
		// sends it as the file "-")
		in, ok := e.Files["-"]
		if !ok {
			fmt.Fprintln(e.Err, "error: -i needs standard input: dp exec -i … < file, or a pipe (over SSH the command line has none)")
			return ExitUsage
		}
		body["stdin"] = []byte(in)
	}
	ctx := e.Session // a command may run long: not held to a command's time limit
	if ctx == nil {
		ctx = e.Ctx
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if e.Interrupt != nil {
		go func() {
			select {
			case <-e.Interrupt:
				cancel() // the request ends: the console tells the command to end
			case <-ctx.Done():
			}
		}()
	}
	code := -1
	err := e.API.Frames(ctx, e.User, path, body, func(f execFrame) {
		switch {
		case f.O != nil:
			_, _ = io.WriteString(e.Out, *f.O)
		case f.E != nil:
			_, _ = io.WriteString(e.Err, *f.E)
		case f.Ob != nil:
			_, _ = e.Out.Write(f.Ob)
		case f.Eb != nil:
			_, _ = e.Err.Write(f.Eb)
		case f.X != nil:
			code = *f.X
		}
	})
	switch {
	case err != nil && ctx.Err() != nil:
		return 130
	case err != nil:
		return fail(e, explain(err))
	case code < 0:
		fmt.Fprintln(e.Err, "error: the answer ended before the command's exit code came (the connection was cut?)")
		return 255
	}
	return code
}

// execFrame is one frame of an exec's answer: output, error output, or
// the exit code.
type execFrame struct {
	O, E   *string
	Ob, Eb []byte // bytes that are no text (base64 in the frame)
	X      *int
}

// Frames posts body to path as user and hands each frame of the answer
// (newline-delimited JSON; empty lines keep the connection alive) to fn.
// A non-2xx answer comes back as *APIError. It has no total time limit.
func (a *API) Frames(ctx context.Context, user, path string, body any, fn func(execFrame)) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := a.newRequest(ctx, user, http.MethodPost, path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.untimed().Do(req) // a.HTTP's total timeout would cut a long command
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &APIError{Code: "UNAVAILABLE", Message: "the DevPod API cannot be reached: " + err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return apiError(resp, raw)
	}
	br := bufio.NewReaderSize(resp.Body, 64<<10)
	for {
		line, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var f execFrame
			if json.Unmarshal(line, &f) == nil {
				fn(f)
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return &APIError{Code: "UNAVAILABLE", Message: "the answer was cut: " + err.Error()}
		}
	}
}
