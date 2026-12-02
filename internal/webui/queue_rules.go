// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/podrules"
	"github.com/mrhaoxx/devpod/internal/render"
	"github.com/mrhaoxx/devpod/internal/schedsim"
)

// The queue asks the cluster's scheduler (design 2026-12-02): wherever it
// decides a machine may take a rank or a DevPod, the kube-scheduler's own
// plugins, run over a snapshot of the cluster with what the plan has
// placed and without what will have ended, must take it there too.

// schedRules is the cluster's scheduler as the planner asks it.
type schedRules interface {
	// judge: of machines, whether rank of e fits there beside runs at at,
	// and its score; a machine missing from the answer does not fit.
	judge(e qEntry, rank int32, machines []string, runs []qRun, at time.Time) map[string]schedsim.Verdict
	// ruled: e's ranks have rules about other Pods or host ports — what
	// one rank of it is judged beside depends on where the others went
	ruled(e qEntry) bool
	// static: e could ever go on machine, by what reads no other Pod
	static(e qEntry, machine string) bool
}

// staticRules judges by static alone (everPossible: on machines as if
// empty).
type staticRules struct{ schedRules }

func (r staticRules) judge(e qEntry, _ int32, machines []string, _ []qRun, _ time.Time) map[string]schedsim.Verdict {
	out := map[string]schedsim.Verdict{}
	for _, m := range machines {
		out[m] = schedsim.Verdict{Node: m, Fits: r.static(e, m)}
	}
	return out
}

func (r staticRules) ruled(qEntry) bool { return false }

// rulesJudge is one cluster's scheduler for one view.
type rulesJudge struct {
	sim     *schedsim.Sim // nil: the cluster cannot be judged now — nothing fits
	why     string        // why sim is nil
	ns      string
	env     []corev1.EnvVar                   // the cluster's environment
	real    map[string]bool                   // runs whose ranks are the cluster's own (in the snapshot)
	uids    map[string][]types.UID            // a real run's ranks' Pods
	devpods map[string]*devpodv1alpha1.DevPod // a DevPod entry's, by its key
	// asWritten: the owner's rules stay as written (an admin's, not bound)
	asWritten func(owner, bound string) bool

	mu   sync.Mutex
	sims map[string]*schedsim.Sim
	pods map[string]*corev1.Pod
}

// rulesFor: cluster's scheduler for a view — none where its Pods and
// Nodes may not be read (placed as before the scheduler was asked).
func (s *Server) rulesFor(ctx context.Context, cluster string, running []qRun, queued []qEntry, dps []devpodv1alpha1.DevPod) schedRules {
	if v := s.schedViewFor(cluster); v != nil && !v.readable(ctx) {
		return nil
	}
	return s.newRulesJudge(ctx, cluster, running, queued, dps)
}

// newRulesJudge is a view's judge: the cluster's Sim (nil, with why, when
// none), its real runs, and the DevPods waiting.
func (s *Server) newRulesJudge(ctx context.Context, cluster string, running []qRun, queued []qEntry, dps []devpodv1alpha1.DevPod) *rulesJudge {
	r := &rulesJudge{ns: s.NS, real: map[string]bool{}, uids: map[string][]types.UID{}, devpods: map[string]*devpodv1alpha1.DevPod{},
		sims: map[string]*schedsim.Sim{}, pods: map[string]*corev1.Pod{}}
	if sim, ok := s.simOf(ctx, cluster); ok {
		r.sim = sim
	} else {
		r.why = "this cluster's machines cannot be judged now (its scheduler's view is not read yet)"
	}
	r.env = s.clusterEnvOf(ctx, cluster)
	for _, run := range running {
		if run.Job != nil {
			r.real[run.Key] = true
		}
	}
	for i := range dps {
		if id := dps[i].Labels[jobLabel]; id != "" {
			r.uids[id] = append(r.uids[id], dps[i].UID)
		}
	}
	for _, e := range queued {
		if e.DevPod != nil {
			r.devpods[e.Key] = e.DevPod
		}
	}
	admin := map[string]bool{}
	r.asWritten = func(owner, bound string) bool {
		k := owner + "\x00" + bound
		r.mu.Lock()
		v, seen := admin[k]
		r.mu.Unlock()
		if !seen {
			v = s.ownerIsAdmin(withBound(ctx, owner, bound), owner)
			r.mu.Lock()
			admin[k] = v
			r.mu.Unlock()
		}
		return v
	}
	return r
}

// beside: the cluster with dps placed too (DevPods accepted with the one
// placed, not made yet) — before anything is judged.
func (r *rulesJudge) beside(dps []*devpodv1alpha1.DevPod) {
	if r.sim == nil {
		return
	}
	if add := besidePods(dps, r.version()); len(add) > 0 {
		r.sim = r.sim.With(add, nil)
	}
}

// podOf: rank of the job, or the DevPod waiting under key, as the Pod the
// controller will make for it, not placed.
func (r *rulesJudge) podOf(key string, job *devpodv1alpha1.Job, dp *devpodv1alpha1.DevPod, rank int32) *corev1.Pod {
	ck := fmt.Sprintf("%s/%d", key, rank)
	r.mu.Lock()
	p := r.pods[ck]
	r.mu.Unlock()
	if p != nil {
		return p
	}
	var d *devpodv1alpha1.DevPod
	switch {
	case job != nil:
		d = rankDevPodAt(job, rank, "", r.ns, "", nil, r.env...)
		d.UID = types.UID(fmt.Sprintf("plan/%s/%d", job.Name, rank))
		// its cores are the queue's to count: started, it asks Kubernetes
		// what the others leave it (startJobAt), so it is judged without
		c := &d.Spec.Pod.Spec.Containers[0]
		delete(c.Resources.Requests, corev1.ResourceCPU)
		delete(c.Resources.Limits, corev1.ResourceCPU)
		if r.asWritten(job.Spec.Owner, boundOf(job)) {
			d.Annotations[podrules.AsWrittenAnnotation] = "true"
		}
	case dp != nil:
		d = dp.DeepCopy()
		if d.UID == "" {
			d.UID = types.UID("plan/" + key)
		}
		if d.Spec.Pod == nil {
			return nil
		}
	default:
		return nil
	}
	p = schedPodOf(d)
	delete(p.Spec.NodeSelector, hostnameLabel) // where it goes is what is asked
	p = schedsim.AsSeenBy(p, r.version())
	r.mu.Lock()
	r.pods[ck] = p
	r.mu.Unlock()
	return p
}

func (r *rulesJudge) version() string {
	if r.sim == nil {
		return ""
	}
	return r.sim.Version()
}

func (r *rulesJudge) entryPod(e qEntry, rank int32) *corev1.Pod {
	return r.podOf(e.Key, e.Job, e.DevPod, rank)
}

// at: the cluster as it will be at at beside runs — the runs this plan
// placed there, the cluster's own runs gone that will have ended (or are
// no longer among runs: stopped for another).
func (r *rulesJudge) at(runs []qRun, at time.Time) *schedsim.Sim {
	var add []*corev1.Pod
	var gone []types.UID
	var key strings.Builder
	seen := map[string]bool{}
	for _, run := range runs {
		seen[run.Key] = true
		if r.real[run.Key] {
			if !run.Until.After(at) {
				gone = append(gone, r.uids[run.Key]...)
				fmt.Fprintf(&key, "-%s;", run.Key)
			}
			continue
		}
		if !run.Until.After(at) {
			continue
		}
		for i, m := range run.Machines {
			rank := int32(i)
			if run.Ranks != nil {
				rank = run.Ranks[i]
			}
			p := r.podOf(run.Key, run.Job, r.devpods[run.Key], rank)
			if p == nil {
				continue
			}
			placed := p.DeepCopy()
			placed.Spec.NodeName = m
			placed.UID = types.UID(fmt.Sprintf("%s@%s", p.UID, m))
			add = append(add, placed)
			fmt.Fprintf(&key, "+%s/%d@%s;", run.Key, rank, m)
		}
	}
	for k := range r.real {
		if !seen[k] {
			gone = append(gone, r.uids[k]...) // stopped for another
			fmt.Fprintf(&key, "-%s;", k)
		}
	}
	if len(add) == 0 && len(gone) == 0 {
		return r.sim
	}
	k := key.String()
	r.mu.Lock()
	defer r.mu.Unlock()
	if s := r.sims[k]; s != nil {
		return s
	}
	s := r.sim.With(add, gone)
	r.sims[k] = s
	return s
}

func (r *rulesJudge) judge(e qEntry, rank int32, machines []string, runs []qRun, at time.Time) map[string]schedsim.Verdict {
	out := map[string]schedsim.Verdict{}
	refuse := func(why string) map[string]schedsim.Verdict {
		for _, m := range machines {
			out[m] = schedsim.Verdict{Node: m, Reasons: []string{why}}
		}
		return out
	}
	if r.sim == nil {
		return refuse(r.why)
	}
	pod := r.entryPod(e, rank)
	if pod == nil {
		return refuse("nothing to judge")
	}
	if blind := r.sim.Blind(pod); len(blind) > 0 {
		kinds := make([]string, len(blind))
		for i, k := range blind {
			kinds[i] = string(k)
		}
		return refuse("this cluster's agent cannot read " + strings.Join(kinds, ", ") + " yet: update it to judge this")
	}
	for _, v := range r.at(runs, at).Judge(pod, machines) {
		out[v.Node] = v
	}
	return out
}

func (r *rulesJudge) ruled(e qEntry) bool {
	p := r.entryPod(e, e.rankList()[0])
	return p != nil && (podrules.HasInterPodRules(&p.Spec) || hostPorts(p))
}

func (r *rulesJudge) static(e qEntry, machine string) bool {
	if r.sim == nil {
		return false
	}
	p := r.entryPod(e, e.rankList()[0])
	return p != nil && r.sim.Static(p, machine)
}

// hostPorts: a container of p takes a port of its machine.
func hostPorts(p *corev1.Pod) bool {
	for _, cs := range [][]corev1.Container{p.Spec.InitContainers, p.Spec.Containers} {
		for _, c := range cs {
			for _, port := range c.Ports {
				if port.HostPort > 0 || (p.Spec.HostNetwork && port.ContainerPort > 0) {
					return true
				}
			}
		}
	}
	return false
}

// chooseOneByOne is choose for an entry whose ranks' rules see one
// another: rank by rank, each where the scheduler takes it beside the
// ones placed before it — a machine with room for one more, taken by the
// rules, preferred by them, then the snuggest; fixed, Nodes machines of
// PerMachine each. Nil: they do not all fit.
func (v queueView) chooseOneByOne(e qEntry, runs []qRun, at time.Time, exclude []string) []string {
	ranks := e.rankList()
	per := e.perMachine()
	used := map[string]int64{}
	var out []string
	for k, rank := range ranks {
		rs := runs
		if k > 0 {
			rs = append(slices.Clone(runs), qRun{Key: e.Key, Job: e.Job, Machines: slices.Clone(out), Ranks: ranks[:k], Ask: e.Ask,
				Until: e.until(at), Started: at})
		}
		type cand struct {
			name string
			left amount
		}
		var cs []cand
		for _, m := range v.Machines {
			if !v.mayHave(e, m) || slices.Contains(exclude, m.Name) {
				continue
			}
			if per > 0 && used[m.Name] >= per {
				continue
			}
			if e.Nodes > 0 && used[m.Name] == 0 && int32(len(used)) >= e.Nodes {
				continue // as many machines as it has, already
			}
			f := freeFor(m, rs, at, v.window(e))
			if slots(f, e.Ask) < 1 {
				continue
			}
			cs = append(cs, cand{m.Name, f.sub(e.Ask)})
		}
		if len(cs) == 0 {
			return nil
		}
		names := make([]string, len(cs))
		for i, c := range cs {
			names[i] = c.name
		}
		verdict := v.Rules.judge(e, rank, names, rs, at)
		cs = slices.DeleteFunc(cs, func(c cand) bool { return !verdict[c.name].Fits })
		if len(cs) == 0 {
			return nil
		}
		sort.SliceStable(cs, func(a, b int) bool {
			x, y := cs[a], cs[b]
			// a machine begun on is filled first (fixed: its share)
			if (used[x.name] > 0) != (used[y.name] > 0) {
				return used[x.name] > 0
			}
			if sx, sy := verdict[x.name].Score, verdict[y.name].Score; sx != sy {
				return sx > sy
			}
			if x.left.GPU != y.left.GPU {
				return x.left.GPU < y.left.GPU
			}
			if x.left.CPU != y.left.CPU {
				return x.left.CPU < y.left.CPU
			}
			return x.name < y.name
		})
		out = append(out, cs[0].name)
		used[cs[0].name]++
	}
	if e.Nodes > 0 && per > 0 {
		for _, n := range used {
			if n != per {
				return nil // a machine without its whole share
			}
		}
	}
	return out
}

// helps: stopping victims gives j a place the scheduler takes (always so
// without its rules: victimsFor makes room).
func (v queueView) helps(j qEntry, runs, victims []qRun, exclude []string) bool {
	if v.Rules == nil {
		return true
	}
	left := slices.DeleteFunc(slices.Clone(runs), func(r qRun) bool {
		return slices.ContainsFunc(victims, func(x qRun) bool { return x.Key == r.Key })
	})
	return v.choose(j, left, v.Now, exclude) != nil
}

// rulesKeepOut: with no job running, some view of cands would have room
// for j, and the scheduler takes it in none — its rules, not room, keep
// it out.
func rulesKeepOut(cands []queueView, j qEntry, now time.Time) bool {
	room := false
	for _, cv := range cands {
		if cv.choose(j, nil, now, nil) != nil {
			return false
		}
		bare := cv
		bare.Rules = nil
		room = room || bare.choose(j, nil, now, nil) != nil
	}
	return room
}

// roomWithoutRules: some view of cands would place j now but for the
// scheduler's rules.
func roomWithoutRules(cands []queueView, j qEntry, runs []qRun, now time.Time, exclude []string) bool {
	for _, cv := range cands {
		bare := cv
		bare.Rules = nil
		if bare.choose(j, runs, now, exclude) != nil {
			return true
		}
	}
	return false
}

// rulesDetail: why the scheduler takes j nowhere beside runs now, as the
// scheduler says it — "0/5 nodes are available: 2 node(s) didn't match
// pod affinity rules, …"; a job of roles, of its first role (in the order
// they are placed, each beside those before) taken nowhere: "store: 0/5 …".
func (v queueView) rulesDetail(j qEntry, runs []qRun) map[string]string {
	if len(j.Parts) == 0 {
		return map[string]string{"scheduler": v.whyNowhere(j, runs)}
	}
	runs = slices.Clone(runs)
	order := j.partOrder()
	for _, i := range order {
		pe := j.partEntry(j.Parts[i])
		ms := v.choose(pe, runs, v.Now, nil)
		if ms == nil {
			return map[string]string{"scheduler": pe.Role.Name + ": " + v.whyNowhere(pe, runs)}
		}
		runs = append(runs, qRun{Key: j.Key, Job: j.Job, Machines: ms, Ranks: pe.rankList(), Ask: pe.Ask, Until: j.until(v.Now), Started: v.Now})
	}
	return map[string]string{"scheduler": j.Parts[order[0]].Role.Name + ": " + v.whyNowhere(j.partEntry(j.Parts[order[0]]), runs)}
}

// whyNowhere: the scheduler's words for e's first rank on the machines e
// may have, beside runs now.
func (v queueView) whyNowhere(e qEntry, runs []qRun) string {
	var names []string
	for _, m := range v.Machines {
		if v.mayHave(e, m) {
			names = append(names, m.Name)
		}
	}
	count := map[string]int{}
	for _, vd := range v.Rules.judge(e, e.rankList()[0], names, runs, v.Now) {
		if vd.Fits {
			continue
		}
		for _, why := range vd.Reasons {
			count[why]++
		}
	}
	whys := make([]string, 0, len(count))
	for w := range count {
		whys = append(whys, w)
	}
	sort.Slice(whys, func(a, b int) bool {
		if count[whys[a]] != count[whys[b]] {
			return count[whys[a]] > count[whys[b]]
		}
		return whys[a] < whys[b]
	})
	parts := make([]string, len(whys))
	for i, w := range whys {
		parts[i] = fmt.Sprintf("%d %s", count[w], w)
	}
	return fmt.Sprintf("0/%d nodes are available: %s", len(names), strings.Join(parts, ", "))
}

// afterWhatTheyName: order with each part whose required pod affinity
// names another part's Pods (any of its replicas) after that part (the
// rest as order has them).
func afterWhatTheyName(e qEntry, order []int) []int {
	if len(e.Parts) < 2 || e.Job == nil {
		return order
	}
	return afterNamed(order, func(i int) *corev1.PodSpec { return &e.Parts[i].Role.Template.Spec }, func(i int) []labels.Set {
		p := e.Parts[i]
		var out []labels.Set
		for k := range p.Role.Replicas {
			l := labels.Set{jobRoleLabel: p.Role.Name, roleIndexLabel: itoa(k), render.JobLabel: e.Job.Name, podrules.OwnerLabel: e.Job.Spec.Owner}
			for key, v := range p.Role.Template.Metadata.Labels {
				if _, taken := l[key]; !taken {
					l[key] = v
				}
			}
			out = append(out, l)
		}
		return out
	})
}

// afterNamed: order, with each i whose required pod affinity (spec(i); nil
// none) selects one of j's Pods (podLabels(j): each one's labels) after j;
// a circle as order has it.
func afterNamed(order []int, spec func(int) *corev1.PodSpec, podLabels func(int) []labels.Set) []int {
	names := func(i, j int) bool { // i's required affinity selects one of j's Pods
		sp := spec(i)
		if sp == nil || sp.Affinity == nil || sp.Affinity.PodAffinity == nil {
			return false
		}
		for _, t := range sp.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution {
			sel, err := metav1.LabelSelectorAsSelector(t.LabelSelector)
			if err != nil || t.LabelSelector == nil {
				continue
			}
			for _, l := range podLabels(j) {
				if sel.Matches(l) {
					return true
				}
			}
		}
		return false
	}
	var out []int
	done := map[int]bool{}
	var visit func(i int, path map[int]bool)
	visit = func(i int, path map[int]bool) {
		if done[i] || path[i] {
			return // placed, or a circle (each then where order has it)
		}
		path[i] = true
		for _, j := range order {
			if j != i && names(i, j) {
				visit(j, path)
			}
		}
		delete(path, i)
		if !done[i] {
			done[i] = true
			out = append(out, i)
		}
	}
	for _, i := range order {
		visit(i, map[int]bool{})
	}
	return out
}

// rulesAcross is the scheduler of each cluster of a view of several.
type rulesAcross struct {
	parts map[string]schedRules
	split func(string) (string, string)
	key   func(c, n string) string
}

func (r rulesAcross) judge(e qEntry, rank int32, machines []string, runs []qRun, at time.Time) map[string]schedsim.Verdict {
	out := map[string]schedsim.Verdict{}
	byCluster := map[string][]string{}
	for _, m := range machines {
		c, n := r.split(m)
		byCluster[c] = append(byCluster[c], n)
	}
	for c, ns := range byCluster {
		p := r.parts[c]
		if p == nil {
			continue
		}
		// the runs as that cluster has them: its machines, its keys
		var local []qRun
		for _, run := range runs {
			lr := run
			lr.Key = strings.TrimPrefix(run.Key, c+"/")
			lr.Machines, lr.Ranks = nil, nil
			for i, m := range run.Machines {
				if mc, n := r.split(m); mc == c {
					lr.Machines = append(lr.Machines, n)
					rk := int32(i)
					if run.Ranks != nil {
						rk = run.Ranks[i]
					}
					lr.Ranks = append(lr.Ranks, rk)
				}
			}
			local = append(local, lr)
		}
		le := e
		le.Key = strings.TrimPrefix(e.Key, c+"/")
		for n, v := range p.judge(le, rank, ns, local, at) {
			v.Node = r.key(c, n)
			out[r.key(c, n)] = v
		}
	}
	return out
}

func (r rulesAcross) ruled(e qEntry) bool {
	for _, c := range e.Clusters {
		if p := r.parts[c]; p != nil {
			return p.ruled(e)
		}
	}
	for _, p := range r.parts {
		return p.ruled(e)
	}
	return false
}

func (r rulesAcross) static(e qEntry, machine string) bool {
	c, n := r.split(machine)
	p := r.parts[c]
	return p != nil && p.static(e, n)
}
