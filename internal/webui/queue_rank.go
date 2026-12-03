// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"hash/fnv"
	"slices"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/clusterenv"
	"github.com/mrhaoxx/devpod/internal/gpures"
	"github.com/mrhaoxx/devpod/internal/jobpeer/peers"
	"github.com/mrhaoxx/devpod/internal/roles"
)

// A job runs as one DevPod per rank (stage 2's job ranks): its owner's,
// pinned to the machine the scheduler chose, running the job's command
// once in a login bash (the supervisor's bash: there in every image),
// with what a rank needs to find the others.

// jobBash: the shell a rank's command runs in.
const jobBash = "/opt/devpod/bin/bash"

// submitPathEnv: the variable a job's submitting shell's PATH travels in.
const submitPathEnv = "DEVPOD_SUBMIT_PATH"

// jobDeadlineSlack: seconds a rank's Pod may run past its job's time
// limit before Kubernetes ends it (activeDeadlineSeconds) — the console
// ends it at the limit; this is for when the console cannot.
const jobDeadlineSlack = 600

// jobLabel / rankLabel: the labels the queue's DevPods carry — the
// queue's alone (users may not set them, nor spec.job).
const (
	jobLabel  = peers.JobLabel
	rankLabel = "devpod.io/rank"
)

// attemptAnnotation: on a rank DevPod, which start of its job it is of
// (a former start's ranks may still be going when the job starts again).
const attemptAnnotation = "devpod.io/attempt"

// attemptOf: the start of its job d is of (0: not said).
func attemptOf(d *devpodv1alpha1.DevPod) int32 {
	n, _ := strconv.ParseInt(d.Annotations[attemptAnnotation], 10, 32)
	return int32(n)
}

// isRankOf: d is one of j's ranks, as the queue made it — its name, its
// owner and its rank all j's. Anything else naming j is not.
func isRankOf(d *devpodv1alpha1.DevPod, j *devpodv1alpha1.Job) bool {
	return d.Spec.Job != nil && d.Spec.Job.Name == j.Name && d.Spec.Job.Rank >= 0 && d.Spec.Job.Rank < j.Spec.Ranks() &&
		d.Spec.Owner == j.Spec.Owner && d.Name == rankNameOf(j, d.Spec.Job.Rank)
}

// rankShaped: d is named as the rank its spec.job says, of its owner —
// what a rank made by the queue always is (whose job it is aside).
func rankShaped(d *devpodv1alpha1.DevPod) bool {
	if d.Spec.Job == nil {
		return false
	}
	if d.Name == rankName(d.Spec.Owner, d.Spec.Job.Name, d.Spec.Job.Rank) {
		return true
	}
	// a rank of a job of roles: <owner>-<job>-<role>-<i>, its role on it
	role, i := d.Labels[jobRoleLabel], d.Annotations[jobRoleIndexAnnotation]
	return role != "" && d.Name == d.Spec.Owner+"-"+d.Spec.Job.Name+"-"+role+"-"+i
}

const (
	// on a rank of a job of roles: its role, and its number in it (and on
	// its Pod, roleIndexLabel: rules about other Pods name one replica, or
	// pair by it)
	jobRoleLabel           = "devpod.io/job-role"
	jobRoleIndexAnnotation = "devpod.io/job-role-index"
	roleIndexLabel         = "devpod.io/role-index"
)

// rankNameOf: the name of job's rank — <owner>-<job>-<rank>, or, of a job
// of roles, <owner>-<job>-<role>-<i>.
func rankNameOf(job *devpodv1alpha1.Job, rank int32) string {
	if role, i := job.Spec.RoleOf(rank); role != nil {
		return job.Spec.Owner + "-" + job.Name + "-" + role.Name + "-" + itoa(i)
	}
	return rankName(job.Spec.Owner, job.Name, rank)
}

// rankAsk: what job's rank takes of a machine (a job of roles: its role's).
func rankAsk(job *devpodv1alpha1.Job, rank int32) amount {
	if role, _ := job.Spec.RoleOf(rank); role != nil {
		return amount{GPU: int64(role.GPUs), CPU: role.CPUs.MilliValue()}
	}
	return jobAsk(job)
}

// masterRank: the rank the others find at MASTER_ADDR — rank 0, or, of a
// job of roles with a master, that role's first.
func masterRank(job *devpodv1alpha1.Job) int32 {
	if m := job.Spec.MasterRole(); m != nil {
		first, _ := job.Spec.RoleRanks(m.Name)
		return first
	}
	return 0
}

// jobReplicas: a job of roles' ranks as replicas, each reached at
// addrs[rank] (nil: its DevPod's name).
func jobReplicas(job *devpodv1alpha1.Job, addrs []string) []roles.Replica {
	rs := make([]roles.Role, len(job.Spec.Roles))
	for i, r := range job.Spec.Roles {
		rs[i] = roles.Role{Name: r.Name, Replicas: int(r.Replicas), Master: r.Master}
	}
	rank := int32(-1)
	return roles.Replicas(rs, func(string, int, int) string {
		rank++
		if int(rank) < len(addrs) && addrs[rank] != "" {
			return addrs[rank]
		}
		return rankNameOf(job, rank)
	})
}

// rankHostNet: rank r of job is on the host's network — its role's
// template says (a job without roles: the job's).
func rankHostNet(job *devpodv1alpha1.Job, r int32) bool {
	if role, _ := job.Spec.RoleOf(r); role != nil {
		return role.Template.Spec.HostNetwork
	}
	return job.Spec.Template.Spec.HostNetwork
}

// jobPortBlock: how many ports a job has on each machine (MASTER_PORT is
// the first): jobs of the host's network on one machine do not clash.
const jobPortBlock = 16

func itoa(n int32) string { return strconv.Itoa(int(n)) }

// rankName: rank's DevPod's name — <owner>-<job>-<rank>, as the console
// names what it makes (an SSH login <owner>+<job>-<rank> reaches it).
func rankName(owner, id string, rank int32) string {
	return owner + "-" + id + "-" + itoa(rank)
}

// jobPortBlocks: how many blocks there are, from port 20000 — below the
// NodePort range (30000-32767), where a host-network rank's port would
// meet a Service's.
const jobPortBlocks = 625

// jobPorts: the block a job named id takes unless it is taken.
func jobPorts(id string) (lo, hi int32) {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	lo = 20000 + jobPortBlock*int32(h.Sum32()%jobPortBlocks)
	return lo, lo + jobPortBlock - 1
}

// jobPortsOf: job's block — the one chosen when it started, else its own.
func jobPortsOf(job *devpodv1alpha1.Job) (lo, hi int32) {
	if b := job.Status.PortBase; b >= 20000 {
		return b, b + jobPortBlock - 1
	}
	return jobPorts(job.Name)
}

// pickPorts: the block job takes on machines — its own if no job there
// has it (used: by machine), else the next free one.
func pickPorts(job *devpodv1alpha1.Job, machines []string, used map[string]map[int32]bool) int32 {
	home, _ := jobPorts(job.Name)
	start := (home - 20000) / jobPortBlock
	for i := int32(0); i < jobPortBlocks; i++ {
		b := 20000 + jobPortBlock*((start+i)%jobPortBlocks)
		if !slices.ContainsFunc(machines, func(m string) bool { return used[m][b] }) {
			return b
		}
	}
	return home // every block taken: as it was
}

// masterAddr: where the ranks find rank 0 — on the host's network its
// machine's address; else its DevPod's (headless) Service.
func masterAddr(_ *devpodv1alpha1.Job, rank0, ns string, hostNet bool, rank0IP string) string {
	if hostNet {
		return rank0IP
	}
	return rank0 + "." + ns + ".svc"
}

// jobAsk: what each rank takes of a machine.
func jobAsk(job *devpodv1alpha1.Job) amount {
	return amount{GPU: int64(job.Spec.GPUsPerNode), CPU: job.Spec.CPUsPerNode.MilliValue()}
}

// rankDevPod: rank of job, on node, in ns, finding rank 0 at master.
func rankDevPod(job *devpodv1alpha1.Job, rank int32, node, ns, master string) *devpodv1alpha1.DevPod {
	return rankDevPodAt(job, rank, node, ns, master, nil)
}

// rankDevPodAt is rankDevPod for a job whose ranks are reached at addrs
// (by rank; nil or "": a rank's DevPod's name) — what a job of roles
// tells each replica of the others.
func rankDevPodAt(job *devpodv1alpha1.Job, rank int32, node, ns, master string, addrs []string, clusterEnv ...corev1.EnvVar) *devpodv1alpha1.DevPod {
	role, roleIndex := job.Spec.RoleOf(rank)
	pod := job.Spec.Template.DeepCopy()
	if role != nil {
		pod = role.Template.DeepCopy()
	}
	spec := &pod.Spec
	if spec.NodeSelector == nil {
		spec.NodeSelector = map[string]string{}
	}
	spec.NodeSelector[hostnameLabel] = node
	dropHostnameAffinity(spec)
	// Kubernetes ends it too if nobody else does (the console away at the
	// time limit): its time limit and some more — the console's end, from
	// its start being made (jobSince), comes first
	deadline := int64(job.Spec.TimeLimit.Duration/time.Second) + jobDeadlineSlack
	spec.ActiveDeadlineSeconds = &deadline

	c := &spec.Containers[0]
	script := job.Spec.Command
	if role != nil {
		script = role.Command
	}
	// a role with no command of the job's runs its template's own, as written
	if role == nil || script != "" {
		if slices.ContainsFunc(job.Spec.Env, func(e corev1.EnvVar) bool { return e.Name == submitPathEnv }) {
			// the PATH of the shell it was submitted from, in front of the one
			// the ranks' login shell sets
			script = `export PATH="$` + submitPathEnv + `:$PATH"` + "\n" + script
		}
		c.Command = append([]string{jobBash, "-lc", script, jobArg0(job)}, job.Spec.Args...)
		c.Args = nil
	}
	if job.Spec.Workdir != "" {
		c.WorkingDir = job.Spec.Workdir
	}
	lo, hi := jobPortsOf(job)
	var env []corev1.EnvVar
	told := map[string]bool{} // what a replica is told of the set: not the submitting shell's to say
	if role != nil {
		// what it is told of itself and the other replicas: before its own
		// (a $(VAR) there is filled in from what stands earlier), but for
		// what it says itself
		all := jobReplicas(job, addrs)
		for _, e := range roles.Env(all, all[rank], job.Name) {
			told[e.Name] = true
			if !slices.ContainsFunc(c.Env, func(x corev1.EnvVar) bool { return x.Name == e.Name }) {
				env = append(env, e)
			}
		}
	}
	env = append(env, c.Env...)
	for _, e := range job.Spec.Env {
		// (a job submitted from inside another set carries that one's ROLE,
		// PS_ADDR, …: they are not this job's)
		if !told[e.Name] {
			env = append(env, e)
		}
	}
	for _, kv := range [][2]string{
		{"RANK", itoa(rank)}, {"NODE_RANK", itoa(rank)}, {"LOCAL_RANK", "0"}, {"WORLD_SIZE", itoa(job.Spec.Ranks())},
		{"MASTER_ADDR", master}, {"MASTER_PORT", itoa(lo)}, {"DEVPOD_JOB", job.Name}, {"DEVPOD_JOB_PORTS", itoa(lo) + "-" + itoa(hi)},
	} {
		env = append(env, corev1.EnvVar{Name: kv[0], Value: kv[1]})
	}
	// its submitter attached (srun's way): the rank waits for them, its
	// stdin open once — each rank, or rank 0 alone, on a terminal
	switch {
	case job.Spec.Attach == "stdin":
		c.Stdin, c.StdinOnce, c.TTY = true, true, false
		env = append(env, corev1.EnvVar{Name: "SUPERVISOR_ATTACH", Value: "stdin"})
	case job.Spec.Attach == "tty" && rank == 0:
		c.Stdin, c.StdinOnce, c.TTY = true, true, true
		env = append(env, corev1.EnvVar{Name: "SUPERVISOR_ATTACH", Value: "tty"})
	}
	// its cluster's environment in front, the lowest of all: each variable
	// nothing above sets (a name stands once in a container's environment)
	// — unless the job, or its role, declines it
	takesClusterEnv := job.Spec.ClusterEnv != devpodv1alpha1.ClusterEnvNone && (role == nil || role.ClusterEnv != devpodv1alpha1.ClusterEnvNone)
	if takesClusterEnv {
		var of []corev1.EnvVar
		for _, v := range clusterEnv {
			if !slices.ContainsFunc(env, func(e corev1.EnvVar) bool { return e.Name == v.Name }) {
				of = append(of, v)
			}
		}
		env = append(of, env...)
	}
	c.Env = env
	ask := rankAsk(job, rank)
	setRankResources(c, ask.GPU, *resource.NewMilliQuantity(ask.CPU, resource.DecimalSI))

	// the shared home declined (spec.home none), as what it is made from does
	home := job.Spec.Home
	if role != nil {
		home = role.Home
	}
	labels := map[string]string{jobLabel: job.Name}
	annotations := map[string]string{attemptAnnotation: itoa(job.Status.Attempts + 1)}
	if job.UID != "" {
		// its job's SSH key is of this job, not of an id used again (jobkey)
		annotations[devpodv1alpha1.JobUIDAnnotation] = string(job.UID)
	}
	if role != nil {
		labels[jobRoleLabel], annotations[jobRoleIndexAnnotation] = role.Name, itoa(roleIndex)
		// its Pod says its role too: rules about other Pods name it so
		if pod.Metadata.Labels == nil {
			pod.Metadata.Labels = map[string]string{}
		}
		pod.Metadata.Labels[jobRoleLabel], pod.Metadata.Labels[roleIndexLabel] = role.Name, itoa(roleIndex)
	}
	if b := boundOf(job); b != "" {
		annotations[devpodv1alpha1.BoundTokenAnnotation] = b // its job's token binds it too
	}
	if v := clusterenv.Annotation(clusterEnv); takesClusterEnv && v != "" {
		annotations[clusterenv.VarsAnnotation] = v // its controller fills $(NAME) in what it mounts
	}
	return &devpodv1alpha1.DevPod{
		ObjectMeta: metav1.ObjectMeta{Name: rankNameOf(job, rank), Namespace: ns, Labels: labels, Annotations: annotations},
		Spec: devpodv1alpha1.DevPodSpec{
			Owner:   job.Spec.Owner,
			Running: true,
			Shell:   job.Spec.Shell,
			Home:    home,
			// said by the job: what its ranks have of the cluster is put in
			// here, and never again by a placing of the DevPod
			ClusterEnv: devpodv1alpha1.ClusterEnvNone,
			Job:        &devpodv1alpha1.DevPodJob{Name: job.Name, Rank: rank, Keep: job.Spec.Keep},
			Pod:        pod,
		},
	}
}

// jobArg0: the command's $0 — its title, else its id.
func jobArg0(job *devpodv1alpha1.Job) string {
	if job.Spec.Title != "" {
		return job.Spec.Title
	}
	return job.Name
}

// setRankResources gives c gpus cards (of the type it had, NVIDIA's by
// default) and cpus cores, limits and requests alike.
func setRankResources(c *corev1.Container, gpus int64, cpus resource.Quantity) {
	if c.Resources.Limits == nil {
		c.Resources.Limits = corev1.ResourceList{}
	}
	if c.Resources.Requests == nil {
		c.Resources.Requests = corev1.ResourceList{}
	}
	gpu := gpuKindOf(c)
	for _, t := range gpures.Types() {
		delete(c.Resources.Limits, t.Resource)
		delete(c.Resources.Requests, t.Resource)
	}
	if gpus > 0 {
		n := *resource.NewQuantity(gpus, resource.DecimalSI)
		c.Resources.Limits[gpu], c.Resources.Requests[gpu] = n, n
	}
	if !cpus.IsZero() {
		c.Resources.Limits[corev1.ResourceCPU] = cpus
		c.Resources.Requests[corev1.ResourceCPU] = cpus
	}
}

// dropHostnameAffinity takes the machine requirements by name out of a
// rank's required node affinity (an allow-list it was copied with): the
// scheduler pins it.
func dropHostnameAffinity(spec *corev1.PodSpec) {
	a := spec.Affinity
	if a == nil || a.NodeAffinity == nil || a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		return
	}
	sel := a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution
	var kept []corev1.NodeSelectorTerm
	for _, t := range sel.NodeSelectorTerms {
		t.MatchExpressions = slices.DeleteFunc(slices.Clone(t.MatchExpressions), func(r corev1.NodeSelectorRequirement) bool { return r.Key == hostnameLabel })
		if len(t.MatchExpressions) > 0 || len(t.MatchFields) > 0 {
			kept = append(kept, t)
		}
	}
	sel.NodeSelectorTerms = kept
	if len(kept) == 0 {
		a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution = nil
	}
	if a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil && a.NodeAffinity.PreferredDuringSchedulingIgnoredDuringExecution == nil {
		a.NodeAffinity = nil
	}
	if a.NodeAffinity == nil && a.PodAffinity == nil && a.PodAntiAffinity == nil {
		spec.Affinity = nil
	}
}

// gpuKindOf: the cards c asks for — of the type its limits name,
// NVIDIA's when none.
func gpuKindOf(c *corev1.Container) corev1.ResourceName {
	for _, t := range gpures.Types() {
		if _, ok := c.Resources.Limits[t.Resource]; ok {
			return t.Resource
		}
	}
	return corev1.ResourceName(gpures.NVIDIA)
}

// jobGPUKind: the cards job's ranks ask for.
func jobGPUKind(job *devpodv1alpha1.Job) corev1.ResourceName {
	if len(job.Spec.Template.Spec.Containers) == 0 {
		return corev1.ResourceName(gpures.NVIDIA)
	}
	return gpuKindOf(&job.Spec.Template.Spec.Containers[0])
}

// machineFits: n could take one of job's ranks at all — it is not
// cordoned, its source's placement admits it, its taints are tolerated
// (taintsTolerated), and it has the job's kind of card, enough of them.
func machineFits(job *devpodv1alpha1.Job, n *corev1.Node) bool {
	return machineFitsRole(job, nil, n)
}

// machineFitsRole is machineFits for the ranks of one role of job (nil:
// the job's own template and cards).
func machineFitsRole(job *devpodv1alpha1.Job, role *devpodv1alpha1.JobRole, n *corev1.Node) bool {
	tmpl, gpus, kind := &job.Spec.Template.Spec, int64(job.Spec.GPUsPerNode), jobGPUKind(job)
	if role != nil {
		tmpl, gpus = &role.Template.Spec, int64(role.GPUs)
		if len(tmpl.Containers) > 0 {
			kind = gpuKindOf(&tmpl.Containers[0])
		}
	}
	if n.Spec.Unschedulable || !placementAdmits(tmpl, n) {
		return false
	}
	if !taintsTolerated(tmpl, gpus > 0, n) {
		return false
	}
	if gpus > 0 {
		q := n.Status.Allocatable[kind]
		if q.Value() < gpus {
			return false
		}
	}
	// its cards' model, when it says one
	return job.Spec.GPUModel == "" || gpures.ModelMatches(job.Spec.GPUModel, gpures.Models(n))
}

// podFits: n could take a Pod of spec at all — not cordoned, spec's own
// placement admits it (but for the machine it names), its taints are
// tolerated, and it has spec's kind of card, enough of them.
func podFits(spec *corev1.PodSpec, n *corev1.Node) bool {
	if n.Spec.Unschedulable || !placementAdmits(spec, n) {
		return false
	}
	gpus := askOfPod(spec).GPU
	if !taintsTolerated(spec, gpus > 0, n) {
		return false
	}
	if gpus > 0 && len(spec.Containers) > 0 {
		q := n.Status.Allocatable[gpuKindOf(&spec.Containers[0])]
		if q.Value() < gpus {
			return false
		}
	}
	return true
}

// placementAdmits: spec's own placement lets it on n — its nodeSelector
// and its required node affinity, but for the machine they name (each
// rank is given its own: its hostname is not the source's to say).
func placementAdmits(spec *corev1.PodSpec, n *corev1.Node) bool {
	for k, v := range spec.NodeSelector {
		if k != hostnameLabel && n.Labels[k] != v {
			return false
		}
	}
	a := spec.Affinity
	if a == nil || a.NodeAffinity == nil || a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		return true
	}
	terms := a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms
	if len(terms) == 0 {
		return true
	}
	return slices.ContainsFunc(terms, func(t corev1.NodeSelectorTerm) bool { // or'ed
		return !slices.ContainsFunc(t.MatchExpressions, func(r corev1.NodeSelectorRequirement) bool { // and'ed
			return r.Key != hostnameLabel && !requirementHolds(r, n.Labels)
		})
	})
}

// requirementHolds: r holds for a machine labelled labels.
func requirementHolds(r corev1.NodeSelectorRequirement, labels map[string]string) bool {
	v, has := labels[r.Key]
	switch r.Operator {
	case corev1.NodeSelectorOpIn:
		return has && slices.Contains(r.Values, v)
	case corev1.NodeSelectorOpNotIn:
		return !has || !slices.Contains(r.Values, v)
	case corev1.NodeSelectorOpExists:
		return has
	case corev1.NodeSelectorOpDoesNotExist:
		return !has
	case corev1.NodeSelectorOpGt, corev1.NodeSelectorOpLt:
		if !has || len(r.Values) != 1 {
			return false
		}
		got, err1 := strconv.ParseInt(v, 10, 64)
		want, err2 := strconv.ParseInt(r.Values[0], 10, 64)
		if err1 != nil || err2 != nil {
			return false
		}
		if r.Operator == corev1.NodeSelectorOpGt {
			return got > want
		}
		return got < want
	}
	return false
}

// taintsTolerated: spec tolerates n's taints that keep Pods off — those
// of its conditions too (disk, memory or PID pressure keep a rank Pending
// as they keep any Pod), but for not-ready and unreachable on a machine
// that says nothing of its readiness (readiness is judged apart, and
// unknown counts as ready), and, for a Pod asking cards, the one named
// for them (extended resource tolerations).
func taintsTolerated(spec *corev1.PodSpec, cards bool, n *corev1.Node) bool {
	saysReady := slices.ContainsFunc(n.Status.Conditions, func(c corev1.NodeCondition) bool { return c.Type == corev1.NodeReady })
	kind := corev1.ResourceName(gpures.NVIDIA)
	if len(spec.Containers) > 0 {
		kind = gpuKindOf(&spec.Containers[0])
	}
	for i := range n.Spec.Taints {
		t := &n.Spec.Taints[i]
		if t.Effect != corev1.TaintEffectNoSchedule && t.Effect != corev1.TaintEffectNoExecute {
			continue
		}
		if (!saysReady && (t.Key == corev1.TaintNodeNotReady || t.Key == corev1.TaintNodeUnreachable)) || (cards && t.Key == string(kind)) {
			continue
		}
		if !slices.ContainsFunc(spec.Tolerations, func(tol corev1.Toleration) bool { return tol.ToleratesTaint(klog.Background(), t, true) }) {
			return false
		}
	}
	return true
}

// jobCluster: where j runs — its start's cluster (a job of a partition),
// else the one it was submitted to.
func jobCluster(j *devpodv1alpha1.Job) string {
	if j.Status.Cluster != "" {
		return j.Status.Cluster
	}
	return j.Spec.Cluster
}

// rankCluster: where rank r of j runs — its own cluster, of a job
// spanning clusters; else the job's.
func rankCluster(j *devpodv1alpha1.Job, r int32) string {
	for _, rk := range j.Status.Ranks {
		if rk.Rank == r && rk.Cluster != "" {
			return rk.Cluster
		}
	}
	return jobCluster(j)
}

// logCluster: the name j's kept output goes under — its cluster, or (of
// a partition, whose starts may each run elsewhere) its partition.
func logCluster(j *devpodv1alpha1.Job) string {
	if j.Spec.Cluster == "" && j.Spec.Partition != "" {
		return "partition:" + j.Spec.Partition
	}
	return j.Spec.Cluster
}

// jobIn: some rank of j runs in cluster (one not started: j is of it).
func jobIn(j *devpodv1alpha1.Job, cluster string) bool {
	if len(j.Status.Ranks) == 0 {
		return jobCluster(j) == cluster
	}
	for _, r := range j.Status.Ranks {
		if rankCluster(j, r.Rank) == cluster {
			return true
		}
	}
	return false
}

// jobClustersOf: the clusters j is of — where it runs, or, a partition's
// not started, the partition's (partitions: each and its clusters).
func jobClustersOf(j *devpodv1alpha1.Job, partitions map[string][]string) []string {
	if c := jobCluster(j); c != "" || j.Spec.Partition == "" {
		return []string{c}
	}
	return partitions[j.Spec.Partition]
}
