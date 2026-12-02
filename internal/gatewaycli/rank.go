// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package gatewaycli

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// In a job's rank dp does only its own job's business (design
// 2026-12-01): what runs there is the job's code — in CI a repository's —
// and through dp it reaches its job's replicas and nothing else of its
// owner's: no other job, no submitting, no reservation, no DevPod. Each
// command says of itself whether a rank may run it (command.rank). A job
// that needs more is given a token on purpose (DEVPOD_URL, DEVPOD_TOKEN:
// dp then acts as the token, and none of this is asked).
//
// (Running a command in a peer is not here: in a rank dp does `job exec`
// itself, straight to the peer — dpclient — and the console's way, through
// the gateway, is not a second door from the same place.)

var errNotTheJobs = errors.New("dp in a job's rank does only its own job's business (job peers, wait, stop, restart, exec, show, logs; snapshot of its replicas) — give the job a token (DEVPOD_URL, DEVPOD_TOKEN) for more")

// rankGate: the arguments to run c with from the rank e.Origin is, or why
// not (errNotTheJobs: not its job's business).
func rankGate(e *Env, c *command, args []string) ([]string, error) {
	if c == nil || c.rank == nil {
		return nil, errNotTheJobs
	}
	// (a command line that does not parse is the command's to refuse)
	a, err := parse(c, args)
	if err != nil {
		a = &parsed{val: map[string]string{}}
	}
	if j := a.val["job"]; j != "" && !ownJob(e, j) {
		return nil, errNotTheJobs
	}
	return c.rank(e, a, args)
}

// anyArgs: a command a rank may run as it is given (--job, where it takes
// one, is its own: rankGate).
func anyArgs(_ *Env, _ *parsed, args []string) ([]string, error) { return args, nil }

// ownJob: ref names the job the rank is of.
func ownJob(e *Env, ref string) bool {
	_, id := splitRef(ref)
	return id == e.Origin.Job
}

// jobInRank: of `job`, what is the rank's own job's — its replicas (peers,
// wait, stop, restart) and itself (show, logs: its own when none is named).
func jobInRank(e *Env, a *parsed, args []string) ([]string, error) {
	if len(a.pos) == 0 || !slices.Contains([]string{"peers", "wait", "stop", "restart", "show", "logs"}, a.pos[0]) {
		return nil, errNotTheJobs
	}
	if a.pos[0] == "show" || a.pos[0] == "logs" || a.pos[0] == "peers" {
		for _, id := range a.pos[1:] {
			if !ownJob(e, id) {
				return nil, errNotTheJobs
			}
		}
		if len(a.pos) == 1 && a.pos[0] != "peers" { // (peers says its own job without being told)
			return append(slices.Clone(args), e.Origin.Job), nil
		}
	}
	return args, nil
}

// peersInRank: peers of the rank's own job only (a job named is its own).
func peersInRank(e *Env, a *parsed, args []string) ([]string, error) {
	for _, id := range a.pos {
		if !ownJob(e, id) {
			return nil, errNotTheJobs
		}
	}
	return args, nil
}

// snapshotInRank: a snapshot of a replica of the rank's job — named by its
// DevPod, or the job's way (ROLE, ROLE/I, a rank's number), which becomes
// its DevPod's name — and looking at, following or cancelling such a one.
func snapshotInRank(e *Env, a *parsed, args []string) ([]string, error) {
	if len(a.pos) == 0 {
		return args, nil // its usage
	}
	at := 0 // where the DevPod stands among the words
	switch a.pos[0] {
	case "retry", "rm":
		return nil, errNotTheJobs
	case "show", "follow", "cancel":
		if len(a.pos) != 2 {
			return args, nil // its usage
		}
		var v snapView
		if _, err := call(e, "GET", snapPath(e, a.pos[1]), nil, &v); err != nil {
			return nil, err
		}
		if !isReplica(e, v.DevPod) {
			return nil, errNotTheJobs
		}
		return args, nil
	case "create":
		at = 1
	}
	if at >= len(a.pos) || isReplica(e, a.pos[at]) {
		return args, nil
	}
	p, err := onePeer(e, e.Origin.Job, a.pos[at])
	if err != nil {
		if strings.Contains(err.Error(), "replicas: say which") {
			return nil, err
		}
		return nil, errNotTheJobs
	}
	out := slices.Clone(args)
	out[a.posAt[at]] = p.Addr // a replica's address among its peers is its DevPod's name
	return out, nil
}

// isReplica: ref is a DevPod of the rank's own job (<owner>-<job>-…), in
// its own cluster.
func isReplica(e *Env, ref string) bool {
	c, n := splitRef(ref)
	return (c == "" || c == e.Origin.Cluster) && strings.HasPrefix(n, e.User+"-"+e.Origin.Job+"-")
}

// onePeer: the one replica target names in job (ROLE, ROLE/I, a rank's
// number), as the job's peers have it.
func onePeer(e *Env, job, target string) (peer, error) {
	list, _, err := setOf(e, job)
	if err != nil {
		return peer{}, err
	}
	ps, _, err := list()
	if err != nil {
		return peer{}, err
	}
	got, err := pick(e, ps, []string{target})
	if err != nil {
		return peer{}, err
	}
	if len(got) != 1 {
		return peer{}, fmt.Errorf("%s has %d replicas: say which (%s to %s)", target, len(got), got[0].name(), got[len(got)-1].name())
	}
	return got[0], nil
}
