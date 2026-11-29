// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package gatewaycli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The replicas of a job of roles — or the DevPods of a launched group —
// as each of them sees the others from inside (design 2026-11-29): dp job
// peers, wait, restart, stop; dp peers, dp wait.

// peer: one replica.
type peer struct {
	Rank     int    `json:"rank"`
	Role     string `json:"role,omitempty"`
	Index    int    `json:"index"`
	Master   bool   `json:"master,omitempty"`
	Addr     string `json:"addr"`
	Node     string `json:"node,omitempty"`
	State    string `json:"state"`
	ExitCode *int   `json:"exitCode,omitempty"`
	Restarts int    `json:"restarts,omitempty"`
	Want     string `json:"want,omitempty"`
}

// name: role/index (a job without roles: its rank).
func (p peer) name() string {
	if p.Role == "" {
		return strconv.Itoa(p.Rank)
	}
	return p.Role + "/" + strconv.Itoa(p.Index)
}

// started: its container runs, or has (a replica that ran and ended did start).
func (p peer) started() bool { return p.State == "running" || p.State == "ended" }

// over: it is not running and will not by itself.
func (p peer) over() bool { return p.State == "ended" || p.State == "stopped" || p.State == "lost" }

// peerWaitPoll: how often a wait looks again.
var peerWaitPoll = 2 * time.Second

func peersCommands() []*command {
	return []*command{
		{group: "Queue", name: "peers", brief: "[--json]", args: "[--json]",
			short: "inside a job of roles or a launched group: the other replicas, their addresses and states",
			long:  "peers lists the replicas of the set this DevPod is one of — a job's ranks (as `job peers`), or the DevPods launched together under a prefix: role, index, address, state.",
			run:   func(e *Env, a *parsed) int { return runPeers(e, a, find("peers"), "") }},
		{group: "Queue", name: "wait", brief: "[--running] [ROLE[/I]]… [--port N] [--timeout D]", args: "[--running] [ROLE[/I]]… [--port N] [--timeout D]",
			short: "inside a job of roles or a launched group: wait for other replicas to have started (or ended)",
			long:  waitLong, vals: []string{"timeout", "port", "job"}, bools: []string{"running", "addrs"},
			run: func(e *Env, a *parsed) int { return runWait(e, a, find("wait"), a.val["job"]) }},
	}
}

const waitLong = `wait [--running] [ROLE[/I]]… [--port N] [--timeout D]

Without --running: returns when the replicas named have ended, with the first
exit code among them that is not 0. With --running: when they have started
(their containers run) — none named: every other replica. Several may be
named, each a role (all its replicas) or one replica: wait --running ps db
worker/0.

--port N (inside a DevPod, with --running): waits on, until each of them
accepts connections on that port — a program may take a while after its
container starts. --timeout D (30s, 5m) gives up, exit code 124.`

// setOf: the replicas e's caller is one of, and how to read them again —
// the job id's (given, or the caller's own), else the caller's launched
// group.
func setOf(e *Env, job string) (list func() ([]peer, string, error), what string, err error) {
	if job == "" && e.Origin != nil {
		job = e.Origin.Job
	}
	if job != "" {
		_, id := splitRef(job)
		return func() ([]peer, string, error) {
			var out struct {
				Phase string `json:"phase"`
				Items []peer `json:"items"`
			}
			if _, err := call(e, http.MethodGet, "/api/jobs/"+url.PathEscape(id)+"/peers", nil, &out); err != nil {
				return nil, "", err
			}
			return out.Items, out.Phase, nil
		}, "job " + id, nil
	}
	if e.Origin == nil || e.Origin.Group == "" {
		return nil, "", errors.New("this is for inside a job's rank or a DevPod launched with others (config launch --prefix): say the job with --job ID")
	}
	group := e.Origin.Group
	return func() ([]peer, string, error) {
		var out struct {
			Items []struct {
				Metadata struct {
					Name        string            `json:"name"`
					Labels      map[string]string `json:"labels"`
					Annotations map[string]string `json:"annotations"`
				} `json:"metadata"`
				Status struct {
					Phase string `json:"phase"`
				} `json:"status"`
			} `json:"items"`
		}
		if _, err := call(e, http.MethodGet, scoped(e, e.Origin.Cluster, "/api/devpods"), nil, &out); err != nil {
			return nil, "", err
		}
		var ps []peer
		for _, d := range out.Items {
			if d.Metadata.Labels["devpod.io/group"] != group {
				continue
			}
			rank, _ := strconv.Atoi(d.Metadata.Annotations["devpod.io/group-index"])
			state := "starting"
			switch d.Status.Phase {
			case "Running":
				state = "running"
			case "Stopped", "Hibernated", "":
				state = "stopped"
			case "Failed":
				state = "lost"
			}
			ps = append(ps, peer{Rank: rank, Role: d.Metadata.Annotations["devpod.io/config-role"], Addr: d.Metadata.Name, State: state})
		}
		sort.Slice(ps, func(i, j int) bool { return ps[i].Rank < ps[j].Rank })
		seen := map[string]int{}
		for i := range ps {
			ps[i].Index = seen[ps[i].Role]
			seen[ps[i].Role]++
		}
		return ps, "", nil
	}, "group " + group, nil
}

// runPeers: peers [--json] — job peers too (job: the job said, "" the caller's).
func runPeers(e *Env, a *parsed, c *command, job string) int {
	if len(a.pos) > 1 || (len(a.pos) == 1 && job != "") {
		return usage(e, c, "peers takes at most a job id")
	}
	if len(a.pos) == 1 {
		job = a.pos[0]
	}
	list, _, err := setOf(e, job)
	if err != nil {
		return usage(e, c, err.Error())
	}
	ps, phase, err := list()
	if err != nil {
		return fail(e, err)
	}
	if a.json {
		b, _ := json.Marshal(map[string]any{"phase": phase, "items": ps})
		printJSON(e, b)
		return ExitOK
	}
	table(e, "ROLE\tINDEX\tADDR\tSTATE\tEXIT\tRESTARTS", func(w io.Writer) {
		for _, p := range ps {
			role, exit := p.Role, "-"
			if role == "" {
				role = "-"
			}
			if p.Master {
				role += "*"
			}
			if p.ExitCode != nil {
				exit = strconv.Itoa(*p.ExitCode)
			}
			state := p.State
			if p.Want != "" {
				state += " (" + p.Want + " asked)"
			}
			fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%s\t%d\n", role, p.Index, p.Addr, state, exit, p.Restarts)
		}
	})
	return ExitOK
}

// pick: the replicas of ps the targets name (ROLE, ROLE/I, or a rank's
// number) — none named: all but the caller's own.
func pick(e *Env, ps []peer, targets []string) ([]peer, error) {
	if len(targets) == 0 {
		var out []peer
		for _, p := range ps {
			if e.Origin == nil || p.Addr != e.Origin.DevPod {
				out = append(out, p)
			}
		}
		return out, nil
	}
	var out []peer
	for _, t := range targets {
		role, idx, one := strings.Cut(t, "/")
		n := -1
		if one {
			var err error
			if n, err = strconv.Atoi(idx); err != nil || n < 0 {
				return nil, fmt.Errorf("%s: a replica is ROLE/N", t)
			}
		}
		found := false
		for _, p := range ps {
			if (p.Role == role || (p.Role == "" && strconv.Itoa(p.Rank) == role)) && (n < 0 || p.Index == n) {
				out, found = append(out, p), true
			}
		}
		if !found {
			return nil, fmt.Errorf("no replica %s here (peers lists them)", t)
		}
	}
	return out, nil
}

// runWait: wait [--running] [ROLE[/I]]… [--timeout D] [--addrs].
func runWait(e *Env, a *parsed, c *command, job string) int {
	list, what, err := setOf(e, job)
	if err != nil {
		return usage(e, c, err.Error())
	}
	var deadline time.Time
	if s := a.val["timeout"]; s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return usage(e, c, "--timeout takes a duration: 30s, 5m")
		}
		deadline = time.Now().Add(d)
	}
	if a.val["port"] != "" {
		// dp probes the port itself and takes --port out: here nobody is
		// where the replicas' addresses lead
		return usage(e, c, "--port is tried from inside a DevPod (dp wait --running … --port N)")
	}
	running := a.has["running"]
	ctx := e.Session
	if ctx == nil {
		ctx = e.Ctx
	}
	for {
		ps, phase, err := list()
		if err != nil {
			return fail(e, err)
		}
		targets, err := pick(e, ps, a.pos)
		if err != nil {
			return usage(e, c, err.Error())
		}
		done, code := true, 0
		var waiting []string
		for _, p := range targets {
			ok := p.over()
			if running {
				ok = p.started()
			}
			if !ok {
				done = false
				waiting = append(waiting, p.name())
			}
			if !running && p.over() && code == 0 {
				switch {
				case p.ExitCode != nil:
					code = *p.ExitCode
				case p.State != "ended":
					code = 1 // stopped or lost: it did not end by itself
				}
			}
		}
		if done {
			if a.has["addrs"] { // for dp: where to try the port
				for _, p := range targets {
					fmt.Fprintln(e.Out, p.Addr)
				}
			}
			return code
		}
		// the job over: what has not started (or ended) will not
		if phase == "Succeeded" || phase == "Failed" || phase == "Cancelled" || phase == "TimedOut" {
			fmt.Fprintf(e.Err, "%s has ended (%s): %s did not %s\n", what, phase, strings.Join(waiting, ", "), map[bool]string{true: "start", false: "end"}[running])
			return 1
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			fmt.Fprintf(e.Err, "timed out waiting for %s\n", strings.Join(waiting, ", "))
			return 124
		}
		select {
		case <-ctx.Done():
			return 1
		case <-e.Interrupt:
			return 130
		case <-time.After(peerWaitPoll):
		}
	}
}

// jobPeerAction: job stop|restart ROLE[/I] — from inside a job only a
// rank of its master role may (a job without one: none of its roles is
// stopped or restarted).
func jobPeerAction(e *Env, a *parsed, c *command, action string) int {
	job := a.val["job"]
	if job == "" && e.Origin != nil {
		job = e.Origin.Job
	}
	if job == "" || len(a.pos) != 1 {
		return usage(e, c, fmt.Sprintf("job %s ROLE/I — inside a rank of the job, or with --job ID", action))
	}
	if e.Origin != nil && e.Origin.Job != "" && !e.Origin.Master {
		return fail(e, fmt.Errorf("only the job's master role stops and restarts the others (this is %s)", e.Origin.Role))
	}
	list, _, err := setOf(e, job)
	if err != nil {
		return usage(e, c, err.Error())
	}
	ps, _, err := list()
	if err != nil {
		return fail(e, err)
	}
	target := a.pos[0]
	if action == "restart" && !strings.Contains(target, "/") {
		return usage(e, c, "job restart takes one replica: ROLE/N")
	}
	targets, err := pick(e, ps, []string{target})
	if err != nil {
		return usage(e, c, err.Error())
	}
	_, id := splitRef(job)
	code := ExitOK
	for _, p := range targets {
		path := fmt.Sprintf("/api/jobs/%s/peers/%s/%d/%s", url.PathEscape(id), url.PathEscape(p.Role), p.Index, action)
		if _, err := call(e, http.MethodPost, path, nil, nil); err != nil {
			fmt.Fprintf(e.Err, "error: %s: %v\n", p.name(), err)
			code = ExitAPI
			continue
		}
		fmt.Fprintf(e.Out, "%s: %s asked\n", p.name(), action)
	}
	return code
}
