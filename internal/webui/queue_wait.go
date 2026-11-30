// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"slices"
	"strings"
	"time"
)

// A waiting job's picture (design 2026-11-30): for each of its parts (its
// roles; a job without roles, itself) the machines it may use and what
// they have free — and, for the job the planner is placing, where the
// planner would put each part now, and for a part that does not fit, when
// each of its machines has room. All of it the planner's own view and
// rules.

// waitHolder: what holds a machine now — a running job, a DevPod, a
// reservation; "held" when the viewer may not see whose.
type waitHolder struct {
	What  string     `json:"what"`
	ID    string     `json:"id,omitempty"`
	Owner string     `json:"owner,omitempty"`
	From  *time.Time `json:"from,omitempty"`
	Until *time.Time `json:"until,omitempty"`
}

// waitMachine: a machine a part may use — free now for the job, in all,
// how many of the part's ranks go there (placing), when it has room for
// the part (placing, a part that does not fit), and what holds it.
type waitMachine struct {
	Cluster  string       `json:"cluster,omitempty"`
	Name     string       `json:"name"`
	Model    string       `json:"model,omitempty"`
	GPU      int64        `json:"gpu"`
	GPUTotal int64        `json:"gpuTotal"`
	CPU      float64      `json:"cpu"`
	CPUTotal float64      `json:"cpuTotal"`
	Picks    int32        `json:"picks,omitempty"`
	RoomAt   *time.Time   `json:"roomAt,omitempty"`
	Holders  []waitHolder `json:"holders,omitempty"`
}

// waitPart: one part of a waiting job — a role, or a job without roles
// (Role empty; a fixed one's machines and ranks on each).
type waitPart struct {
	Role     string        `json:"role,omitempty"`
	Replicas int32         `json:"replicas"`
	GPUs     int64         `json:"gpus"`
	CPUs     float64       `json:"cpus"`
	Nodes    int32         `json:"nodes,omitempty"`
	PerNode  int32         `json:"perNode,omitempty"`
	Fits     *bool         `json:"fits,omitempty"`
	Machines []waitMachine `json:"machines"`
}

// waitGroup: the parts in one view the planner tries the job in (its
// clusters), or why that view could not be read.
type waitGroup struct {
	Clusters []string   `json:"clusters"`
	Error    string     `json:"error,omitempty"`
	Parts    []waitPart `json:"parts,omitempty"`
}

// waitGroupOf: the group of view v (err: its error instead).
func waitGroupOf(clusters []string, v queueView, err error, e qEntry, placing bool) waitGroup {
	if err != nil {
		return waitGroup{Clusters: clusters, Error: err.Error()}
	}
	return waitGroup{Clusters: clusters, Parts: v.waitParts(e, placing)}
}

// waitParts: e's parts in v (its roles; a job without roles, itself). A
// part no machine may take does not fit, whoever is placed. placing: e is
// the one the planner is placing — then each part is placed as chooseParts
// places them (partOrder, each by choose on what the parts before it took;
// one that does not fit takes nothing and the next is still tried), and a
// part that does not fit says when each of its machines has room for it,
// beside what runs and the parts placed before it.
func (v queueView) waitParts(e qEntry, placing bool) []waitPart {
	type part struct {
		sub  qEntry
		unit amount // what a machine must have room for: a rank, a fixed job's share
		ms   []qMachine
		out  waitPart
	}
	var parts []*part
	order := e.partOrder()
	if len(e.Parts) > 0 {
		for _, p := range e.Parts {
			parts = append(parts, &part{sub: e.partEntry(p), unit: p.Ask,
				out: waitPart{Role: p.Role.Name, Replicas: p.Tasks, GPUs: p.Ask.GPU, CPUs: float64(p.Ask.CPU) / 1000}})
		}
	} else {
		pp := &part{sub: e, unit: e.Ask, out: waitPart{Replicas: e.ranks(), GPUs: e.Ask.GPU, CPUs: float64(e.Ask.CPU) / 1000}}
		if e.Nodes > 0 {
			per := e.perMachine()
			pp.unit, pp.out.Nodes, pp.out.PerNode = e.Ask.times(per), e.Nodes, int32(per)
		}
		parts, order = append(parts, pp), []int{0}
	}
	window := v.window(e)
	free := map[string]amount{} // each machine's, once for all the parts
	holders := v.holders()
	for _, p := range parts {
		p.out.Machines = []waitMachine{}
		for _, m := range v.Machines {
			if !v.mayHave(p.sub, m) {
				continue
			}
			f, ok := free[m.Name]
			if !ok {
				f = freeFor(m, v.Running, v.Now, window).clamped()
				free[m.Name] = f
			}
			p.ms = append(p.ms, m)
			p.out.Machines = append(p.out.Machines, waitMachine{Cluster: m.Cluster, Name: m.Name, Model: strings.Join(m.Models, " / "),
				GPU: f.GPU, GPUTotal: m.Cap.GPU, CPU: float64(f.CPU) / 1000, CPUTotal: float64(m.Cap.CPU) / 1000, Holders: holders[m.Name]})
		}
		if len(p.ms) == 0 {
			no := false
			p.out.Fits = &no
		}
	}
	if placing {
		placed := slices.Clone(v.Running)
		for _, i := range order {
			p := parts[i]
			ms := v.choose(p.sub, placed, v.Now, nil)
			fits := ms != nil
			p.out.Fits = &fits
			if !fits {
				for k, m := range p.ms {
					p.out.Machines[k].RoomAt = roomAt(m, placed, v.Now, window, v.Horizon, p.unit)
				}
				continue
			}
			placed = append(placed, qRun{Key: e.Key, Machines: ms, Ask: p.sub.Ask, Until: v.Now.Add(window), Started: v.Now})
			at := make(map[string]int, len(p.ms))
			for k, m := range p.ms {
				at[m.Name] = k
			}
			for _, name := range ms {
				p.out.Machines[at[name]].Picks++
			}
		}
	}
	out := make([]waitPart, len(parts))
	for i, p := range parts {
		out[i] = p.out
	}
	return out
}

// holders: what holds each machine now — the jobs running on it (until
// their limit's end), the DevPods outside them, its reservations not over
// within the horizon — by machine.
func (v queueView) holders() map[string][]waitHolder {
	out := map[string][]waitHolder{}
	for _, r := range v.Running {
		if r.Job == nil || !r.Until.After(v.Now) {
			continue
		}
		until := r.Until
		seen := map[string]bool{}
		for _, m := range r.Machines {
			if !seen[m] {
				seen[m] = true
				out[m] = append(out[m], waitHolder{What: "job", ID: r.Key, Owner: r.Job.Spec.Owner, Until: &until})
			}
		}
	}
	for _, m := range v.Machines {
		var owners []string // one holder for each owner's DevPods
		for _, d := range m.DevPods {
			if !slices.Contains(owners, d.Owner) {
				owners = append(owners, d.Owner)
				out[m.Name] = append(out[m.Name], waitHolder{What: "devpod", Owner: d.Owner})
			}
		}
		for _, nr := range m.Rs {
			if !reservationLive(nr, v.Now, v.Horizon) {
				continue
			}
			from, until := nr.Spec.Start.Time, nr.Spec.End.Time
			out[m.Name] = append(out[m.Name], waitHolder{What: "reservation", Owner: nr.Spec.User, From: &from, Until: &until})
		}
	}
	return out
}

// roomAt: the first moment from now, within the horizon, at which m has
// room for unit — now, or a running job's end on it, or a reservation's
// start or end on it; nil: none (what holds it has no end, or it never
// has so much).
func roomAt(m qMachine, running []qRun, now time.Time, window, horizon time.Duration, unit amount) *time.Time {
	times := []time.Time{now}
	for _, r := range running {
		if u := r.on(m.Name); (u.GPU > 0 || u.CPU > 0) && r.Until.After(now) {
			times = append(times, r.Until)
		}
	}
	for _, nr := range m.Rs {
		for _, t := range []time.Time{nr.Spec.Start.Time, nr.Spec.End.Time} {
			if t.After(now) {
				times = append(times, t)
			}
		}
	}
	slices.SortFunc(times, func(a, b time.Time) int { return a.Compare(b) })
	for _, t := range times {
		if horizon > 0 && t.After(now.Add(horizon)) {
			break
		}
		if unit.fits(freeFor(m, running, t, window)) {
			at := t
			return &at
		}
	}
	return nil
}
