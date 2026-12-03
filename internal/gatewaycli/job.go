// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package gatewaycli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The queue (design 2026-11-26): submit a job — so many machines, so many
// cards (and cores) on each, for at most so long, at a priority — and it
// waits for the reservable machines' unreserved capacity and runs as one
// DevPod per rank. Inside a DevPod (dp) a job is made from that DevPod
// and runs where dp was asked, in its cluster.

const jobLong = `job submit [opts] -- command…    submit a job (or --script FILE)
job list [--mine] [--ended]       the queues (ended jobs with --ended)
job show <id>                     one job: its ranks, where they run, how they ended
job cancel <id>…                  cancel jobs (a running one is stopped);
                                  devpod/NAME takes a DevPod out of the line
job priority <id> <p>             change a job's priority, waiting or running
                                  (devpod/NAME: a DevPod's in line); raised
                                  at most to your cap
job hold <id>…                    hold waiting jobs back: out of the queue's
                                  order, holding no machine
job release <id>…                 let held jobs wait in their place again
job resubmit <id>                 submit a job again, as it was
job logs [-f] [--rank N] [--attempt N] <id>
                                  a rank's output (live with -f while it runs;
                                  --attempt: an earlier start's, as kept)
job ssh <id> [--rank N]           the SSH login of a rank while it runs
job peers [<id>]                  a job's replicas: role, index, address, state
                                  (inside a rank: its own job's)
job wait [--running] [ROLE[/I]]… [--timeout D]
                                  inside a rank: wait for replicas to have ended
                                  (its exit code: theirs) or, --running, started —
                                  none named: all the others; --port N: and
                                  accepting connections there
job stop ROLE[/I] | job restart ROLE/I
                                  stop a replica (or a role) that is not the
                                  master's, or start one again — from any
                                  replica, or with --job ID
job exec [-d] ROLE[/I] | --rank N -- command…
                                  run a command in a replica (inside a rank:
                                  straight to it; elsewhere with --job ID,
                                  through the gateway). -d: start it and leave

submit options:
  --from-devpod NAME | --from-config NAME [--var K=V]…
                    what the ranks are made from (inside a DevPod: that DevPod)
  -f FILE           a job of roles: YAML of several documents, each a role (a
                    DevPod manifest named by metadata.name; devpod.io/replicas
                    says how many, devpod.io/master: "true" the role whose end
                    ends the job). Each role runs its own command; -- command
                    replaces the master's, --role-command ROLE=command a
                    role's. Sizes are the YAML's (no -N, -n, --gpus, --cpus).
                    -f - reads standard input; --from-config of a config of
                    roles is the same.
  -N n              machines, one rank on each (1)
  --ntasks-per-node k   k ranks on each machine
  -n t              t ranks in all: with -N, a multiple of it; alone, packed
                    on as few machines as fit (at most --ntasks-per-node)
  --gpus n          cards per rank, or MODEL:n (a100:4, rtx4090:1, s5000:8 —
                    job free lists the models); --cpus n  cores per rank
  -t TIME           time limit: 30 (minutes), 2:00:00, 1-12, 1-00:30, or 4h (24h)
  --priority p      higher runs first (at most your cap: job submit --dry-run says)
  --preemptible     may be stopped (and queued again) for higher jobs or a
                    reservation; starts sooner
  --keep            its ranks outlive their command: each stays up to ssh
                    into, holding its machine, until the job is cancelled or
                    out of time (the commands' exit codes are in the output)
  --no-requeue      stopped for another (preempted, a reservation, its
                    machine closed), it ends instead of waiting again
                    (--requeue, the default, waits again)
  -p NAME           a cluster, or a partition (a set of clusters: it starts in
                    whichever has room first; partitions lists them)
  --allow-cross-cluster   of a partition, with --host-network: when no one
                    cluster has room, its ranks may span the partition's
  --host-network --privileged --cap-add CAP   what of the host the ranks ask
  --env K=V  --workdir DIR  --title T  --dry-run (where it would stand)
  --no-workdir-warning  say nothing of a working directory the machines may
                    not share (or DP_NO_WORKDIR_WARNING=1 in the DevPod's shell)
  --export ALL|NONE take the shell's environment along (inside a DevPod;
                    ALL, as sbatch's): PATH goes in front of the ranks' own
  --no-cluster-env  the ranks do without the cluster's environment (what an
                    admin set for the cluster they run in — where the models
                    are, which network card; under everything the job says)
  -d, --detach      submit and be done (as sbatch). Without it, as srun:
                    wait, print every rank's output as it comes (marked by
                    rank when several), end with the job's exit code (124
                    out of time); Ctrl-C, or the connection lost, cancels
                    the job
Each rank runs the command in a login bash with RANK, WORLD_SIZE, MASTER_ADDR,
MASTER_PORT (and DEVPOD_JOB_PORTS) set; the job ends when every rank has.`

// consoleTZ: how the console says times.
var consoleTZ = time.FixedZone("CST", 8*3600)

func jobCommands() []*command {
	return []*command{{group: "Queue", name: "job", aliases: []string{"jobs"}, origin: true, rank: jobInRank,
		args:  "[submit [opts] -- cmd… | list [--mine] [--ended] | show <id> | cancel <id>… | priority <id> <p> | hold <id>… | release <id>… | resubmit <id> | logs [-f] [--rank N] <id> | ssh <id> [--rank N] | free] [--cluster C]",
		brief: "[submit|list|show|cancel|logs|ssh …]",
		short: "the queue: submit jobs, see the queue, cancel, read a job's output",
		long:  jobLong,
		vals:  []string{"title", "from-devpod", "from-config", "var", "N", "nodes", "n", "ntasks", "ntasks-per-node", "gpus", "gpus-per-task", "cpus", "t", "time", "priority", "cap-add", "env", "workdir", "script", "rank", "attempt", "export", "p", "partition", "file", "role-command", "job", "timeout", "port"},
		bools: []string{"preemptible", "keep", "allow-cross-cluster", "host-network", "privileged", "dry-run", "mine", "ended", "f", "follow", "d", "detach", "requeue", "no-requeue", "no-workdir-warning", "no-cluster-env", "pty", "running", "i", "stdin", "addrs"}, run: runJob}}
}

type jobView struct {
	// Roles: a job of roles' roles, each so many replicas of its own ask
	Roles []struct {
		Name     string  `json:"name"`
		Replicas int     `json:"replicas"`
		GPUs     int     `json:"gpus"`
		CPUs     float64 `json:"cpus"`
	} `json:"roles"`
	Cluster          string            `json:"cluster"` // where it runs
	Partition        string            `json:"partition"`
	CrossCluster     bool              `json:"allowCrossCluster"`
	ID               string            `json:"id"`
	Title            string            `json:"title"`
	Owner            string            `json:"owner"`
	Phase            string            `json:"phase"`
	Reason           string            `json:"reason"`
	Detail           map[string]string `json:"detail"`
	Position         int               `json:"position"`
	Nodes            int               `json:"nodes"`
	Tasks            int               `json:"tasks"` // its ranks in all (0: a console of before — Nodes)
	TasksPerNode     int               `json:"tasksPerNode"`
	GPUModel         string            `json:"gpuModel"`
	GPUs             int               `json:"gpus"`
	CPUs             float64           `json:"cpus"`
	TimeLimitSeconds int64             `json:"timeLimitSeconds"`
	Priority         int               `json:"priority"`
	Preemptible      bool              `json:"preemptible"`
	Keep             bool              `json:"keep"`
	Mine             bool              `json:"mine"`
	Submitted        time.Time         `json:"submitted"`
	ExpectedStart    *time.Time        `json:"expectedStart"`
	Attempts         int               `json:"attempts"`
	AttemptAt        *time.Time        `json:"attemptAt"` // its start made: its time counts from it
	StartedAt        *time.Time        `json:"startedAt"`
	FinishedAt       *time.Time        `json:"finishedAt"`
	Ranks            []jobRank         `json:"ranks"`
	Command          string            `json:"command"`
	Workdir          string            `json:"workdir"`
	Warnings         []string          `json:"warnings"`
}

func runJob(e *Env, a *parsed) int {
	c := find("job")
	verb, rest := "list", a.pos
	if len(a.pos) > 0 {
		verb, rest = a.pos[0], a.pos[1:]
	}
	a.pos = rest
	switch verb {
	case "free":
		return jobFree(e)
	case "submit":
		return jobSubmit(e, a, c)
	case "list", "ls":
		return jobList(e, a)
	case "show":
		return jobShow(e, a, c)
	case "cancel", "rm":
		return each(e, a, c, "cancelled", func(ref string) (string, error) {
			if dp, ok := devpodRef(ref); ok {
				_, err := call(e, "PATCH", dpPath(e, dp), map[string]any{"running": false}, nil)
				return "", err
			}
			_, err := call(e, "DELETE", jobPath(ref), nil, nil)
			return "", err
		})
	case "priority":
		return jobPriority(e, a, c)
	case "hold", "release":
		held := verb == "hold"
		done := map[bool]string{true: "held", false: "released"}[held]
		return each(e, a, c, done, func(ref string) (string, error) {
			if _, ok := devpodRef(ref); ok {
				return "", fmt.Errorf("a DevPod in line is not held: `job cancel %s` takes it out", ref)
			}
			_, err := call(e, "PATCH", jobPath(ref), map[string]any{"held": held}, nil)
			return "", err
		})
	case "resubmit":
		return jobResubmit(e, a, c)
	case "logs":
		return jobLogs(e, a, c)
	case "ssh":
		return jobSSH(e, a, c)
	case "peers":
		return runPeers(e, a, c, a.val["job"])
	case "wait":
		return runWait(e, a, c, a.val["job"])
	case "stop", "restart":
		return jobPeerAction(e, a, c, verb)
	case "exec":
		return jobExec(e, a, c)
	}
	return usage(e, c, fmt.Sprintf("unknown job %q: submit, list, show, cancel, priority, hold, release, resubmit, logs, ssh or free", verb))
}

// jobPath: the API path of the job ref names (<cluster>/<id> or <id>).
func jobPath(ref string) string {
	_, id := splitRef(ref)
	return "/api/jobs/" + url.PathEscape(id)
}

// devpodRef: the DevPod a name of the queue list's is of — devpod/NAME,
// or <cluster>/devpod/NAME — as a DevPod ref (NAME, <cluster>/NAME).
func devpodRef(ref string) (string, bool) {
	if name, ok := strings.CutPrefix(ref, "devpod/"); ok {
		return name, name != ""
	}
	if c, name, ok := strings.Cut(ref, "/devpod/"); ok && c != "" && !strings.Contains(c, "/") && name != "" {
		return c + "/" + name, true
	}
	return "", false
}

// jobPriority: job priority <id> <p>.
func jobPriority(e *Env, a *parsed, c *command) int {
	if len(a.pos) != 2 {
		return usage(e, c, "job priority needs a job (or devpod/NAME) and a priority")
	}
	ref := a.pos[0]
	p, err := strconv.Atoi(a.pos[1])
	if err != nil || p < 0 {
		return usage(e, c, fmt.Sprintf("a priority is a whole number, 0 or more: %q", a.pos[1]))
	}
	path := jobPath(ref)
	if dp, ok := devpodRef(ref); ok {
		path = dpPath(e, dp)
	}
	raw, err := call(e, "PATCH", path, map[string]any{"priority": p}, nil)
	if err != nil {
		return fail(e, err)
	}
	if a.json {
		printJSON(e, raw)
		return ExitOK
	}
	fmt.Fprintf(e.Out, "%s: priority %d\n", ref, p)
	return ExitOK
}

// jobResubmit: job resubmit <id> — the same job, anew.
func jobResubmit(e *Env, a *parsed, c *command) int {
	if len(a.pos) != 1 {
		return usage(e, c, "job resubmit needs one job")
	}
	var j jobView
	raw, err := call(e, "POST", jobPath(a.pos[0])+"/resubmit", nil, &j)
	if err != nil {
		return fail(e, err)
	}
	if a.json {
		printJSON(e, raw)
		return ExitOK
	}
	fmt.Fprintf(e.Out, "submitted again as %s\n", joinRef(j.Cluster, j.ID))
	return ExitOK
}

// submitOpts: a job as the command line asks it.
type submitOpts struct {
	title, fromDevPod, fromConfig, workdir, script string
	vars, env                                      map[string]string
	nodes, gpus, priority                          int
	cpus                                           *float64
	limit                                          time.Duration
	preemptible, hostNetwork, privileged, dryRun   bool
	keep                                           bool // its ranks outlive their command
	noWorkdirWarning                               bool
	noClusterEnv                                   bool // decline the cluster's environment
	pty                                            bool // srun --pty: rank 0 on a terminal, attached
	tasks, tasksPerNode                            int  // ranks in all (nodes 0: packed), on each machine
	gpuModel                                       string
	requeue                                        *bool // nil: the console's default (requeued)
	detach                                         bool  // job submit -d: submit and be done (else as srun)
	capAdd                                         []string
	command                                        []string
	scriptText                                     string
	file, yamlText                                 string            // -f: a job of roles' YAML
	roleCommands                                   map[string]string // --role-command ROLE=command
	sized                                          string            // the size flag given first ("": none)
	args                                           []string          // after the script
	partition                                      string            // -p: a cluster, or a partition (no cluster of its name)
	allowCross                                     bool              // --allow-cross-cluster: its ranks may span the partition's clusters
	export                                         string            // ALL ("" too) or NONE
}

// submitOptsOf reads job submit's flags.
func submitOptsOf(a *parsed) (submitOpts, error) {
	o := submitOpts{nodes: 1, vars: map[string]string{}, env: map[string]string{}}
	o.title, o.fromDevPod, o.fromConfig, o.workdir, o.script = a.val["title"], a.val["from-devpod"], a.val["from-config"], a.val["workdir"], a.val["script"]
	// -f FILE (-f is also logs' "follow": a switch, its file the word after it)
	pos := a.pos
	if o.file = a.val["file"]; o.file == "" && a.has["f"] {
		if len(pos) == 0 {
			return o, errors.New("-f takes the YAML's file (- for standard input)")
		}
		o.file, pos = pos[0], pos[1:]
	}
	for _, n := range []string{"N", "nodes", "n", "ntasks", "ntasks-per-node", "gpus", "gpus-per-task", "cpus"} {
		if _, ok := a.val[n]; ok && o.sized == "" {
			o.sized = n
		}
	}
	for _, s := range a.all["role-command"] {
		role, cmd, ok := strings.Cut(s, "=")
		if !ok || role == "" || strings.TrimSpace(cmd) == "" {
			return o, errors.New("--role-command takes ROLE=command")
		}
		if o.roleCommands == nil {
			o.roleCommands = map[string]string{}
		}
		o.roleCommands[role] = cmd
	}
	if o.file != "" {
		switch {
		case o.sized != "":
			return o, fmt.Errorf("-f: a job of roles takes its sizes from the YAML, not from --%s", o.sized)
		case o.fromDevPod != "" || o.fromConfig != "":
			return o, errors.New("-f says what runs: not --from-devpod or --from-config too")
		case o.script != "":
			return o, errors.New("-f with --script: give the master's command after --, a role's with --role-command")
		}
	} else if len(o.roleCommands) > 0 && o.fromConfig == "" {
		return o, errors.New("--role-command is for a job of roles (-f FILE, or --from-config of a config of roles)")
	}
	num := func(names []string, dst *int) error {
		for _, n := range names {
			if s, ok := a.val[n]; ok {
				v, err := strconv.Atoi(s)
				if err != nil {
					return fmt.Errorf("--%s takes a number", n)
				}
				*dst = v
			}
		}
		return nil
	}
	nodesSet := a.has["N"] || a.has["nodes"] || a.val["N"] != "" || a.val["nodes"] != ""
	if err := num([]string{"N", "nodes"}, &o.nodes); err != nil {
		return o, err
	}
	// -n/--ntasks and --ntasks-per-node as srun's: -n alone packs
	tasks, per := 0, 0
	if err := num([]string{"n", "ntasks"}, &tasks); err != nil {
		return o, err
	}
	if err := num([]string{"ntasks-per-node"}, &per); err != nil {
		return o, err
	}
	_, tasksSet := a.val["n"]
	if _, ok := a.val["ntasks"]; ok {
		tasksSet = true
	}
	_, perSet := a.val["ntasks-per-node"]
	if err := slurmShape("job submit", &o, o.nodes, nodesSet, tasks, tasksSet, per, perSet); err != nil {
		return o, err
	}
	// each rank's cards: N or MODEL:N (--gpus-per-task is --gpus)
	seen := ""
	for _, name := range []string{"gpus", "gpus-per-task"} {
		if v, ok := a.val[name]; ok {
			model, n, err := parseGPUs(name, v)
			if err != nil {
				return o, err
			}
			if seen != "" && n != o.gpus {
				return o, fmt.Errorf("say each rank's cards one way: --%s and --%s disagree (%d and %d)", seen, name, o.gpus, n)
			}
			if model != "" && o.gpuModel != "" && !strings.EqualFold(model, o.gpuModel) {
				return o, fmt.Errorf("two GPU models asked (%s, %s): one job runs on one model", o.gpuModel, model)
			}
			seen, o.gpus = name, n
			if model != "" {
				o.gpuModel = model
			}
		}
	}
	if err := num([]string{"priority"}, &o.priority); err != nil {
		return o, err
	}
	if s, ok := a.val["cpus"]; ok {
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || !(v > 0) {
			return o, errors.New("--cpus takes a number of cores")
		}
		o.cpus = &v
	}
	for _, n := range []string{"t", "time"} {
		if s, ok := a.val[n]; ok {
			d, err := parseTime(s)
			if err != nil {
				return o, err
			}
			o.limit = d
		}
	}
	kv := func(name string, into map[string]string) error {
		for _, s := range a.all[name] {
			k, v, ok := strings.Cut(s, "=")
			if !ok || k == "" {
				return fmt.Errorf("--%s takes K=V", name)
			}
			into[k] = v
		}
		return nil
	}
	if err := kv("var", o.vars); err != nil {
		return o, err
	}
	if err := kv("env", o.env); err != nil {
		return o, err
	}
	o.capAdd = a.all["cap-add"]
	if o.export = a.val["export"]; !validExport(o.export) {
		return o, errors.New("--export takes ALL or NONE")
	}
	o.preemptible, o.hostNetwork, o.privileged, o.dryRun = a.has["preemptible"], a.has["host-network"], a.has["privileged"], a.has["dry-run"]
	o.keep = a.has["keep"]
	o.partition, o.allowCross = a.val["partition"], a.has["allow-cross-cluster"]
	if v := a.val["p"]; v != "" {
		o.partition = v
	}
	o.noWorkdirWarning, o.pty = a.has["no-workdir-warning"], a.has["pty"]
	o.noClusterEnv = a.has["no-cluster-env"]
	switch {
	case a.has["requeue"] && a.has["no-requeue"]:
		return o, errors.New("--requeue and --no-requeue say opposite things")
	case a.has["requeue"]:
		o.requeue = ptrBool(true)
	case a.has["no-requeue"]:
		o.requeue = ptrBool(false)
	}
	o.detach = a.has["d"] || a.has["detach"]
	o.command = pos
	return o, nil
}

// submitBody: the cluster a job goes to and what is posted (inside a
// DevPod its source, working directory and cluster default to it).
func submitBody(e *Env, o submitOpts) (string, map[string]any, error) {
	cluster, partition := e.Cluster, ""
	if o.partition != "" {
		var err error
		if partition, err = partitionNamed(e, o.partition); err != nil {
			return "", nil, err
		}
		if partition == "" {
			cluster = o.partition
		}
	}
	from := map[string]any{}
	switch {
	case o.yamlText != "":
		if len(o.vars) > 0 {
			from["vars"] = o.vars
		}
	case o.fromDevPod != "" && o.fromConfig != "":
		return "", nil, errors.New("--from-devpod or --from-config, not both")
	case o.fromDevPod != "":
		from["devpod"] = o.fromDevPod
	case o.fromConfig != "":
		from["config"] = o.fromConfig
		if len(o.vars) > 0 {
			from["vars"] = o.vars
		}
	case e.Origin != nil && cluster != "" && e.Origin.Cluster != "" && cluster != e.Origin.Cluster:
		return "", nil, fmt.Errorf("this DevPod is in %s, the job would run in %s: say what it is made from there (--from-config NAME, or --from-devpod NAME of a DevPod there)", e.Origin.Cluster, cluster)
	case e.Origin != nil:
		from["devpod"] = e.Origin.DevPod
	default:
		return "", nil, errors.New("say what the job is made from: --from-devpod NAME or --from-config NAME (inside a DevPod: that DevPod)")
	}
	body := map[string]any{"from": from, "nodes": o.nodes, "gpus": o.gpus, "priority": o.priority}
	if o.yamlText != "" {
		// a job of roles: the YAML says its sizes
		body = map[string]any{"from": from, "yaml": o.yamlText, "priority": o.priority}
		if o.title == "" && o.file != "-" {
			o.title = path.Base(o.file)
		}
	}
	if len(o.roleCommands) > 0 {
		body["roleCommands"] = o.roleCommands
	}
	if o.tasks > 0 {
		body["tasks"] = o.tasks
	}
	if o.tasksPerNode > 0 {
		body["tasksPerNode"] = o.tasksPerNode
	}
	if o.gpuModel != "" {
		body["gpuModel"] = o.gpuModel
	}
	switch {
	case o.script != "" && len(o.command) > 0:
		return "", nil, errors.New("a command or --script, not both")
	case o.script != "":
		body["script"] = o.scriptText
		if o.title == "" {
			o.title = o.script
		}
	case len(o.command) > 0:
		body["command"] = shellJoin(o.command)
	case o.yamlText != "" || o.fromConfig != "":
		// a job of roles runs what its YAML says (a config of one document
		// without a command: the console says so)
	default:
		return "", nil, errors.New("say what to run: job submit [opts] -- command… (or --script FILE)")
	}
	if o.cpus != nil {
		body["cpus"] = *o.cpus
	}
	if o.limit > 0 {
		body["timeLimitSeconds"] = int64(o.limit / time.Second)
	}
	if o.requeue != nil {
		body["requeue"] = *o.requeue
	}
	if o.preemptible {
		body["preemptible"] = true
	}
	if o.keep {
		body["keep"] = true
	}
	if o.noClusterEnv {
		body["clusterEnv"] = "none"
	}
	priv := map[string]any{}
	if o.hostNetwork {
		priv["hostNetwork"] = true
	}
	if o.privileged {
		priv["privileged"] = true
	}
	if len(o.capAdd) > 0 {
		priv["capAdd"] = o.capAdd
	}
	if len(priv) > 0 {
		body["privileges"] = priv
	}
	// the shell's environment, as dp sent it (sbatch's --export=ALL); PATH
	// as DEVPOD_SUBMIT_PATH: the ranks' login shell sets PATH anew, and
	// puts this in front; --env over it all
	env := map[string]string{}
	if e.Origin != nil && !strings.EqualFold(o.export, "NONE") {
		for k, v := range e.Origin.Env {
			if k == "PATH" {
				k = "DEVPOD_SUBMIT_PATH"
			}
			env[k] = v
		}
	}
	for k, v := range o.env {
		env[k] = v
	}
	if len(env) > 0 {
		body["env"] = env
	}
	workdir := o.workdir
	if workdir == "" && e.Origin != nil {
		workdir = e.Origin.Cwd
	}
	if workdir != "" {
		body["workdir"] = workdir
	}
	if o.title != "" {
		body["title"] = o.title
	}
	if len(o.args) > 0 {
		body["args"] = o.args
	}
	if o.dryRun {
		body["dryRun"] = true
	}
	if partition != "" {
		body["partition"] = partition
	}
	if o.allowCross {
		body["allowCrossCluster"] = true
	}
	return cluster, body, nil
}

// partitionNamed: what -p name names — a partition (its name), or a
// cluster (""): a cluster when one has that name (a partition never
// does), else a partition, else neither (an error; a console that cannot
// say: the cluster, as before partitions).
func partitionNamed(e *Env, name string) (string, error) {
	type named struct {
		Name string `json:"name"`
	}
	is := func(n named) bool { return n.Name == name }
	var ps, cs struct {
		Items []named `json:"items"`
	}
	if _, err := call(e, "GET", "/api/partitions", nil, &ps); err != nil {
		return "", nil
	}
	if slices.ContainsFunc(ps.Items, is) {
		return name, nil
	}
	if _, err := call(e, "GET", "/api/clusters", nil, &cs); err == nil && len(cs.Items) > 0 && !slices.ContainsFunc(cs.Items, is) {
		return "", fmt.Errorf("no cluster or partition named %q (sinfo lists them)", name)
	}
	return "", nil
}

// jobRank: one of a job's ranks, as the console shows it.
type jobRank struct {
	Rank     int    `json:"rank"`
	Cluster  string `json:"cluster"` // a job across clusters: its own
	Node     string `json:"node"`
	DevPod   string `json:"devpod"`
	Phase    string `json:"phase"`
	ExitCode *int   `json:"exitCode"`
}

func jobSubmit(e *Env, a *parsed, c *command) int {
	o, err := submitOptsOf(a)
	if err != nil {
		return usage(e, c, err.Error())
	}
	if o.script != "" {
		text, ok := e.Files[o.script]
		if !ok {
			if o.script != "-" {
				return usage(e, c, fmt.Sprintf("cannot read %s here; over SSH give --script - and the script on standard input", o.script))
			}
			if text, err = readAll(e); err != nil {
				return fail(e, err)
			}
		}
		o.scriptText = text
	}
	if o.file != "" {
		text, ok := e.Files[o.file]
		if !ok {
			if o.file != "-" {
				return usage(e, c, fmt.Sprintf("cannot read %s here; over SSH give -f - and the YAML on standard input", o.file))
			}
			if text, err = readAll(e); err != nil {
				return fail(e, err)
			}
		}
		if strings.TrimSpace(text) == "" {
			return usage(e, c, "-f: the YAML is empty")
		}
		o.yamlText = text
	}
	return submitJob(e, a, c, o)
}

// submitJob submits what o asks and, unless -d, waits for it as srun does:
// attached to its ranks when dp can attach (on rank 0's terminal with
// --pty), else following their output.
func submitJob(e *Env, a *parsed, c *command, o submitOpts) int {
	attach := ""
	switch canAttach := e.Origin != nil && e.Origin.Attach != nil; {
	case o.pty && (o.detach || o.dryRun):
		return usage(e, c, "--pty is for a job you stay attached to (not with -d or --dry-run)")
	case o.pty && !canAttach:
		return usage(e, c, "--pty needs dp inside a DevPod, to attach to the job's terminal")
	case o.pty && !e.Origin.TTY:
		return usage(e, c, "--pty needs a terminal: run it in an interactive shell")
	case o.pty:
		attach = "tty"
	case canAttach && !o.detach && !o.dryRun:
		attach = "stdin"
	}
	cluster, body, err := submitBody(e, o)
	if err != nil {
		return usage(e, c, err.Error())
	}
	if attach != "" {
		body["attach"] = attach
	}
	if attach == "tty" && e.Origin.Term != "" {
		// the job's terminal is the caller's kind (unless --env says)
		env, _ := body["env"].(map[string]string)
		if env == nil {
			env = map[string]string{}
		}
		if _, set := o.env["TERM"]; !set {
			env["TERM"] = e.Origin.Term
		}
		body["env"] = env
	}
	if !o.detach && !o.dryRun {
		var v jobView
		if _, err := call(e, "POST", scoped(e, cluster, "/api/jobs"), body, &v); err != nil {
			return fail(e, err)
		}
		if len(v.Roles) > 0 {
			attach = "" // a job of roles: its output is followed, nobody attaches
		}
		sayWarnings(e, o.noWorkdirWarning, v.Warnings)
		ref := joinRef(v.Cluster, v.ID)
		fmt.Fprintf(e.Err, "submitted job %s\n", ref)
		return waitJob(e, ref, v.ID, v.ranks(), attach)
	}
	return postJob(e, a, scoped(e, cluster, "/api/jobs"), body, o.noWorkdirWarning)
}

// sayWarnings: the console's warnings of a submission, on standard error
// — none when asked not to (quiet: --no-workdir-warning; or
// DP_NO_WORKDIR_WARNING in the DevPod's shell, for dp).
func sayWarnings(e *Env, quiet bool, warnings []string) {
	if quiet || quietWorkdir(e) {
		return
	}
	for _, w := range warnings {
		fmt.Fprintf(e.Err, "warning: %s (hide this: --no-workdir-warning, or DP_NO_WORKDIR_WARNING=1)\n", w)
	}
}

// quietWorkdir: dp's shell says DP_NO_WORKDIR_WARNING (1, true, yes…).
func quietWorkdir(e *Env) bool {
	if e.Origin == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(e.Origin.Env["DP_NO_WORKDIR_WARNING"])) {
	case "", "0", "false", "no", "off":
		return false
	}
	return true
}

// warningsOf: the warnings a JSON answer carries.
func warningsOf(v map[string]any) []string {
	var out []string
	if ws, ok := v["warnings"].([]any); ok {
		for _, w := range ws {
			if s, ok := w.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

// waitPoll: how often a waiting job submit looks at its job.
var waitPoll = 2 * time.Second

// waitJob is job submit without -d (srun's way): it says on standard error
// where the job is, prints every rank's output on standard output as it
// comes (each line marked "<rank>: " when there are several; a rank's
// log is followed from its start, so nothing is missed), and returns the
// job's exit code once it has ended. Interrupted — Ctrl-C, or dp's caller
// gone — it cancels the job.
func waitJob(e *Env, ref, id string, nodes int, attach string) int {
	ctx := e.Session
	if ctx == nil {
		ctx = e.Ctx
	}
	// the ranks' streams end with it (a job's end ends them anyway)
	sctx, stopStreams := context.WithCancel(ctx)
	defer stopStreams()
	var mu sync.Mutex // the ranks' lines, one at a time
	print := func(rank int, line string) {
		mu.Lock()
		defer mu.Unlock()
		if nodes > 1 {
			fmt.Fprintf(e.Out, "%d: %s\n", rank, line)
		} else {
			fmt.Fprintln(e.Out, line)
		}
	}
	logs := "/api/jobs/" + url.PathEscape(id) + "/logs?rank="
	var streams sync.WaitGroup
	follow := func(j jobView) { // live, from each rank's start, until its log ends
		// no keepalives come: a rank quiet all its run is still followed
		idle := time.Duration(j.TimeLimitSeconds)*time.Second + 15*time.Minute
		if j.TimeLimitSeconds <= 0 {
			idle = 7 * 24 * time.Hour
		}
		for r := 0; r < nodes; r++ {
			streams.Add(1)
			go func() {
				defer streams.Done()
				for try := 0; try < 5; try++ { // not there yet: again, while nothing came
					got := false
					err := e.API.Stream(sctx, e.User, logs+strconv.Itoa(r)+"&follow=1", idle, func(data []byte) error {
						got = true
						print(r, string(data))
						return nil
					})
					if err == nil || got || sctx.Err() != nil {
						return
					}
					select {
					case <-sctx.Done():
						return
					case <-time.After(waitPoll):
					}
				}
			}()
		}
	}
	kept := func(j jobView) { // ended before it was followed: what was kept
		if len(j.Ranks) == 0 {
			return // it never ran
		}
		for r := 0; r < nodes; r++ {
			for try := 0; try < 10; try++ { // kept a moment after the end
				raw, err := e.API.Do(ctx, e.User, "GET", logs+strconv.Itoa(r), nil)
				if err == nil {
					for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
						print(r, line)
					}
					break
				}
				time.Sleep(time.Second)
			}
		}
	}
	tick := time.NewTicker(waitPoll)
	defer tick.Stop()
	said, following := "", false
	for {
		var j jobView
		raw, err := e.API.Do(ctx, e.User, "GET", "/api/jobs/"+url.PathEscape(id), nil)
		if apiErr := (*APIError)(nil); errors.As(err, &apiErr) {
			switch apiErr.Status {
			case http.StatusNotFound:
				fmt.Fprintf(e.Err, "job %s: gone\n", ref)
				return 1
			case http.StatusUnauthorized, http.StatusForbidden:
				// it will not be readable on the next look either (a token
				// without jobs:read, one revoked or expired meanwhile)
				fmt.Fprintf(e.Err, "job %s: cannot follow it: %v\n", ref, apiErr)
				return ExitAPI
			}
		}
		if err == nil {
			if json.Unmarshal(raw, &j) == nil {
				ended := j.Phase == "Succeeded" || j.Phase == "Failed" || j.Phase == "TimedOut" || j.Phase == "Cancelled"
				if ended && !following {
					// ended before it was seen running: what it wrote first,
					// then how it ended — as when it is followed
					kept(j)
				}
				if s := waitState(j, e.Now()); s != said {
					fmt.Fprintf(e.Err, "job %s: %s\n", ref, s)
					said = s
				}
				switch {
				case ended && !following:
					return jobExit(j)
				case ended:
					done := make(chan struct{})
					go func() { streams.Wait(); close(done) }()
					select { // the ranks' logs end as they are stopped
					case <-done:
					case <-time.After(30 * time.Second):
					}
					return jobExit(j)
				case j.Phase == "Running" && !following && attach != "":
					// dp attaches to the ranks (they wait for it): what they
					// write, live; their stdin, rank 0's terminal
					following = true
					e.Origin.Attach(AttachTo{Job: id, Cluster: j.Cluster, Nodes: nodes, TTY: attach == "tty", Attempt: j.Attempts})
				case j.Phase == "Running" && !following:
					following = true
					follow(j)
				case (j.Phase == "Queued" || j.Phase == "Starting") && following:
					// requeued: this attempt's logs end as its ranks go;
					// the next one's are followed when it runs
					following = false
				}
			}
		}
		select {
		case <-e.Interrupt:
			return cancelWaited(e, ref, id)
		case <-ctx.Done():
			return cancelWaited(e, ref, id)
		case <-tick.C:
		}
	}
}

// waitState: where a waited job is, for standard error.
func waitState(j jobView, now time.Time) string {
	var on []string
	for _, r := range j.Ranks {
		if r.Node != "" && !slices.Contains(on, r.Node) {
			on = append(on, r.Node)
		}
	}
	switch j.Phase {
	case "Starting":
		return "starting on " + strings.Join(on, ", ")
	case "Running":
		return "running on " + strings.Join(on, ", ")
	}
	return jobState(j, now)
}

// jobExit: a job's end as an exit code — 0 done, a failed rank's code (1
// when it has none), 124 out of time (timeout's), 1 cancelled.
func jobExit(j jobView) int {
	switch j.Phase {
	case "Succeeded":
		return 0
	case "TimedOut":
		return 124
	case "Failed":
		if n, err := strconv.Atoi(j.Detail["exit"]); err == nil && n > 0 && n < 256 {
			return n
		}
	}
	return 1
}

// cancelWaited cancels the job a submit waited for (its caller interrupted
// or gone), as srun does, and returns 130 (a Ctrl-C's).
func cancelWaited(e *Env, ref, id string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := e.API.Do(ctx, e.User, "DELETE", "/api/jobs/"+url.PathEscape(id), nil); err != nil {
		fmt.Fprintf(e.Err, "job %s: could not cancel it: %v\n", ref, err)
	} else {
		fmt.Fprintf(e.Err, "job %s: cancelled\n", ref)
	}
	return 130
}

// postJob submits body to path and says how it went (and what the console
// warns of, unless quiet).
func postJob(e *Env, a *parsed, path string, body map[string]any, quiet bool) int {
	var v map[string]any
	raw, err := call(e, "POST", path, body, &v)
	if err != nil {
		return fail(e, err)
	}
	sayWarnings(e, quiet, warningsOf(v))
	if a.json {
		printJSON(e, raw)
		return ExitOK
	}
	if body["dryRun"] == true {
		switch {
		case v["startsNow"] == true:
			fmt.Fprintln(e.Out, "it would start now")
		default:
			line := fmt.Sprintf("it would wait: #%v", v["position"])
			if t, ok := v["expectedStart"].(string); ok {
				if ts, err := time.Parse(time.RFC3339, t); err == nil {
					line += " · expected " + ts.In(consoleTZ).Format("01-02 15:04")
				}
			}
			fmt.Fprintln(e.Out, line)
		}
		return ExitOK
	}
	fmt.Fprintf(e.Out, "submitted job %s\n", joinRef(fmt.Sprint(v["cluster"]), fmt.Sprint(v["id"])))
	return ExitOK
}

func jobList(e *Env, a *parsed) int {
	q := url.Values{}
	if a.has["mine"] {
		q.Set("mine", "1")
	}
	if a.has["ended"] {
		q.Set("ended", "1")
	}
	path := "/api/jobs"
	if e.Cluster != "" {
		path = scoped(e, e.Cluster, path)
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var list struct {
		Items   []jobView `json:"items"`
		DevPods []struct {
			Name, Cluster, Owner, Reason string
			Priority, Position           int32
			GPUs                         int64
			CPUs                         float64
			Detail                       map[string]string
		} `json:"devpods"`
	}
	raw, err := call(e, "GET", path, nil, &list)
	if err != nil {
		return fail(e, err)
	}
	if a.json {
		printJSON(e, raw)
		return ExitOK
	}
	// the DevPods waiting in line stand in it as one-machine entries
	for _, d := range list.DevPods {
		name := "devpod/" + d.Name
		if d.Name == "" {
			name = "devpod"
		}
		list.Items = append(list.Items, jobView{Cluster: d.Cluster, ID: name, Owner: d.Owner, Phase: "Queued", Reason: d.Reason, Detail: d.Detail,
			Position: int(d.Position), Nodes: 1, GPUs: int(d.GPUs), CPUs: d.CPUs, Priority: int(d.Priority)})
	}
	if len(list.Items) == 0 {
		fmt.Fprintln(e.Out, "the queue is empty; submit a job with `job submit -- command`")
		return ExitOK
	}
	sort.SliceStable(list.Items, func(i, j int) bool {
		pi, pj := list.Items[i].Position, list.Items[j].Position
		if (pi == 0) != (pj == 0) {
			return pi == 0 // running first, then the queue in order
		}
		return pi < pj
	})
	now := e.Now()
	table(e, "ID\tUSER\tSIZE\tPRIORITY\tLIMIT\tSTATE", func(w io.Writer) {
		for _, j := range list.Items {
			where := j.Cluster
			if where == "" { // of a partition, not started
				where = j.Partition
			}
			id := joinRef(where, j.ID)
			if j.Preemptible {
				id += "⚡"
			}
			limit := "—" // a DevPod's: it has none
			if j.TimeLimitSeconds > 0 {
				limit = fmtDur(time.Duration(j.TimeLimitSeconds) * time.Second)
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\t%s\n", id, j.Owner, jobSize(j), j.Priority, limit, jobState(j, now))
		}
	})
	return ExitOK
}

func jobSize(j jobView) string {
	if len(j.Roles) > 0 {
		// its roles' own asks (its own fields: the largest, for all its ranks)
		parts := make([]string, len(j.Roles))
		for i, r := range j.Roles {
			each := strconv.FormatFloat(r.CPUs, 'f', -1, 64) + " CPU"
			if r.GPUs > 0 {
				each = fmt.Sprintf("%d GPU", r.GPUs)
			}
			if r.Replicas > 1 {
				each = fmt.Sprintf("%d×%s", r.Replicas, each)
			}
			parts[i] = r.Name + " " + each
		}
		return strings.Join(parts, " + ")
	}
	each := strconv.FormatFloat(j.CPUs, 'f', -1, 64) + " CPU"
	if j.GPUs > 0 {
		each = fmt.Sprintf("%d GPU", j.GPUs)
		if j.GPUModel != "" {
			each += " (" + j.GPUModel + ")"
		}
	}
	ranks := j.ranks()
	switch {
	case ranks == j.Nodes: // one rank on each machine
		return fmt.Sprintf("%d×%s", j.Nodes, each)
	case j.Nodes > 0:
		per := ranks / j.Nodes
		return fmt.Sprintf("%d %s × %d %s × %s", j.Nodes, plural(strconv.Itoa(j.Nodes), "machine", "machines"), per, plural(strconv.Itoa(per), "rank", "ranks"), each)
	}
	return fmt.Sprintf("%d %s × %s", ranks, plural(strconv.Itoa(ranks), "rank", "ranks"), each)
}

// since: when j's time began — its start being made (starting counts), or
// for a console of before attempts were said, when it ran; nil: not yet.
func (j jobView) since() *time.Time {
	if j.AttemptAt == nil && j.Phase == "Running" {
		return j.StartedAt
	}
	return j.AttemptAt
}

// ranks: how many ranks j has.
func (j jobView) ranks() int {
	if j.Tasks > 0 {
		return j.Tasks
	}
	return j.Nodes
}

// fmtDur: 3h, 1h30m, 40m.
func fmtDur(d time.Duration) string {
	d = d.Round(time.Minute)
	h, m := int(d/time.Hour), int(d%time.Hour/time.Minute)
	switch {
	case h > 0 && m > 0:
		return fmt.Sprintf("%dh%dm", h, m)
	case h > 0:
		return fmt.Sprintf("%dh", h)
	default:
		return fmt.Sprintf("%dm", m)
	}
}

// jobState: where a job is, in a few words.
func jobState(j jobView, now time.Time) string {
	limit := time.Duration(j.TimeLimitSeconds) * time.Second
	switch j.Phase {
	case "Running", "Starting":
		word := strings.ToLower(j.Phase)
		if since := j.since(); since != nil {
			ran := now.Sub(*since)
			return fmt.Sprintf("%s %s (≤%s)", word, fmtDur(ran), fmtDur(limit-ran))
		}
		return word
	case "Succeeded":
		return "done"
	case "Failed":
		if x := j.Detail["exit"]; x != "" {
			return "failed (exit " + x + ")"
		}
		if j.Reason == "rank-stopped" {
			return "failed (a rank was stopped)"
		}
		if j.Reason == "gang-timeout" {
			if why := j.Detail["why"]; why != "" {
				return "failed (its ranks never all got their machines: " + why + ")"
			}
			return "failed (its ranks never all got their machines)"
		}
		if j.Reason == "image-pull" {
			return "failed (its image cannot be pulled: " + j.Detail["why"] + ")"
		}
		return "failed"
	case "TimedOut":
		return "out of time"
	case "Cancelled":
		return "cancelled"
	}
	if j.Reason == "held" {
		return "held (job release " + joinRef(j.Cluster, j.ID) + " lets it wait again)"
	}
	s := fmt.Sprintf("#%d ", j.Position)
	switch j.Reason {
	case "capacity":
		switch fit := j.Detail["fit"]; {
		case j.Detail["free"] == "" && j.Detail["freeCPU"] == "": // another's: what is free for it is its owner's to know
			s += "capacity: " + jobSize(j) + " waits for room"
		case fit == "":
			s += fmt.Sprintf("capacity: needs %s, %s free", j.Detail["need"], j.Detail["free"])
		case j.Nodes == 0 && j.Tasks > 0: // packed: the ranks that fit
			free := j.Detail["free"]
			if j.GPUs == 0 {
				free = j.Detail["freeCPU"] + " cores"
			}
			s += fmt.Sprintf("capacity: %s, %s %s fit (%s free)", jobSize(j), fit, plural(fit, "rank", "ranks"), free)
		case j.GPUs > 0:
			s += fmt.Sprintf("capacity: %s, %s %s room (%s free)", jobSize(j), fit, plural(fit, "machine has", "machines have"), j.Detail["free"])
		default:
			s += fmt.Sprintf("capacity: %s, %s %s room (%s cores free)", jobSize(j), fit, plural(fit, "machine has", "machines have"), j.Detail["freeCPU"])
		}
	case "behind":
		s += "behind " + j.Detail["head"]
	case "quota":
		s += "over your quota"
	case "preempting":
		s += "making room"
	case "preempted":
		s += "preempted, waiting again"
	case "gang-timeout":
		s += "its ranks did not all get their machines; waiting again"
	case "reserved":
		s += "a reservation took its place; waiting again"
	default:
		s += "waiting"
	}
	if j.ExpectedStart != nil {
		s += " · ~" + j.ExpectedStart.In(consoleTZ).Format("15:04")
	}
	return s
}

func jobShow(e *Env, a *parsed, c *command) int {
	if len(a.pos) != 1 {
		return usage(e, c, "job show takes one job id")
	}
	_, id := splitRef(a.pos[0])
	var j jobView
	raw, err := call(e, "GET", "/api/jobs/"+url.PathEscape(id), nil, &j)
	if err != nil {
		return fail(e, err)
	}
	if a.json {
		printJSON(e, raw)
		return ExitOK
	}
	fmt.Fprintf(e.Out, "job:       %s %s\nuser:      %s\nsize:      %s\npriority:  %d%s\nlimit:     %s\nstate:     %s\n",
		joinRef(j.Cluster, j.ID), j.Title, j.Owner, jobSize(j), j.Priority, map[bool]string{true: " (preemptible)"}[j.Preemptible],
		fmtDur(time.Duration(j.TimeLimitSeconds)*time.Second), jobState(j, e.Now()))
	if j.Partition != "" {
		fmt.Fprintf(e.Out, "partition: %s%s\n", j.Partition, map[bool]string{true: " (across clusters)"}[j.CrossCluster])
	}
	if j.Keep {
		fmt.Fprintf(e.Out, "keep:      its ranks outlive their command (cancel the job to end them)\n")
	}
	if j.Command != "" {
		fmt.Fprintf(e.Out, "command:   %s\n", j.Command)
	}
	if j.Workdir != "" {
		fmt.Fprintf(e.Out, "workdir:   %s\n", j.Workdir)
	}
	if len(j.Ranks) > 0 {
		fmt.Fprintln(e.Out)
		spans := slices.ContainsFunc(j.Ranks, func(r jobRank) bool { return r.Cluster != "" })
		head := "RANK\tMACHINE\tDEVPOD\tSTATE\tEXIT"
		if spans {
			head = "RANK\tCLUSTER\tMACHINE\tDEVPOD\tSTATE\tEXIT"
		}
		table(e, head, func(w io.Writer) {
			for _, r := range j.Ranks {
				x := "-"
				if r.ExitCode != nil {
					x = strconv.Itoa(*r.ExitCode)
				}
				if spans {
					fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\n", r.Rank, dash(r.Cluster), dash(r.Node), dash(r.DevPod), dash(r.Phase), x)
					continue
				}
				fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\n", r.Rank, dash(r.Node), dash(r.DevPod), dash(r.Phase), x)
			}
		})
	}
	return ExitOK
}

func jobLogs(e *Env, a *parsed, c *command) int {
	if len(a.pos) != 1 {
		return usage(e, c, "job logs takes one job id")
	}
	_, id := splitRef(a.pos[0])
	rank := "0"
	if r, ok := a.val["rank"]; ok {
		if _, err := strconv.Atoi(r); err != nil {
			return usage(e, c, "--rank takes a number")
		}
		rank = r
	}
	path := "/api/jobs/" + url.PathEscape(id) + "/logs?rank=" + rank
	if n, ok := a.val["attempt"]; ok {
		if _, err := strconv.Atoi(n); err != nil {
			return usage(e, c, "--attempt takes a number")
		}
		if a.has["f"] || a.has["follow"] {
			return usage(e, c, "an earlier start's output is kept, not live: drop -f")
		}
		path += "&attempt=" + n
	}
	if a.has["f"] || a.has["follow"] {
		ctx := e.Session
		if ctx == nil {
			ctx = e.Ctx
		}
		// a rank may say nothing for long: only an hour of quiet ends it
		idle := e.FollowIdle
		if idle <= 0 {
			idle = time.Hour
		}
		err := e.API.Stream(ctx, e.User, path+"&follow=1", idle, func(data []byte) error {
			_, err := fmt.Fprintf(e.Out, "%s\n", data)
			return err
		})
		if err != nil {
			return fail(e, err)
		}
		return ExitOK
	}
	raw, err := call(e, "GET", path, nil, nil)
	if err != nil {
		return fail(e, err)
	}
	_, _ = e.Out.Write(raw)
	return ExitOK
}

func jobSSH(e *Env, a *parsed, c *command) int {
	if len(a.pos) != 1 {
		return usage(e, c, "job ssh takes one job id")
	}
	_, id := splitRef(a.pos[0])
	var j jobView
	if _, err := call(e, "GET", "/api/jobs/"+url.PathEscape(id), nil, &j); err != nil {
		return fail(e, err)
	}
	rank := 0
	if r, ok := a.val["rank"]; ok {
		n, err := strconv.Atoi(r)
		if err != nil {
			return usage(e, c, "--rank takes a number")
		}
		rank = n
	}
	if j.Phase != "Running" && j.Phase != "Starting" {
		fmt.Fprintf(e.Err, "error: job %s is not running (%s)\n", id, strings.ToLower(j.Phase))
		return ExitAPI
	}
	var me meView
	if _, err := call(e, "GET", "/api/me", nil, &me); err != nil {
		return fail(e, err)
	}
	ssh := me.sshOf(j.Cluster)
	login := j.Owner + "+" + j.ID + "-" + strconv.Itoa(rank)
	if ssh.LoginSuffix != "" {
		login += "+" + ssh.LoginSuffix
	}
	host, port := ssh.Host, ""
	if host == "" {
		host = "<gateway>"
	} else if ssh.Port != 0 && ssh.Port != 22 {
		port = fmt.Sprintf("-p %d ", ssh.Port)
	}
	fmt.Fprintf(e.Out, "ssh %s%s@%s\n", port, login, host)
	return ExitOK
}

// parseTime reads a time limit as Slurm writes one — minutes, M:S, H:M:S,
// D-H, D-H:M, D-H:M:S — or as a Go duration (4h, 90m).
func parseTime(s string) (time.Duration, error) {
	bad := fmt.Errorf("a time limit is minutes, H:M:S, D-H, D-H:M:S or like 4h; not %q", s)
	if s == "" {
		return 0, bad
	}
	if strings.ContainsAny(s, "hms") {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return 0, bad
		}
		return d, nil
	}
	nums := func(parts []string) ([]int, bool) {
		out := make([]int, len(parts))
		for i, p := range parts {
			n, err := strconv.Atoi(p)
			if err != nil || n < 0 {
				return nil, false
			}
			out[i] = n
		}
		return out, true
	}
	var d time.Duration
	days, rest, hasDays := strings.Cut(s, "-")
	if hasDays {
		n, ok := nums([]string{days})
		if !ok || rest == "" {
			return 0, bad
		}
		d = time.Duration(n[0]) * 24 * time.Hour
		p, ok := nums(strings.Split(rest, ":"))
		if !ok || len(p) > 3 {
			return 0, bad
		}
		units := []time.Duration{time.Hour, time.Minute, time.Second}
		for i, v := range p {
			d += time.Duration(v) * units[i]
		}
	} else {
		p, ok := nums(strings.Split(s, ":"))
		if !ok || len(p) > 3 {
			return 0, bad
		}
		switch len(p) {
		case 1:
			d = time.Duration(p[0]) * time.Minute
		case 2:
			d = time.Duration(p[0])*time.Minute + time.Duration(p[1])*time.Second
		case 3:
			d = time.Duration(p[0])*time.Hour + time.Duration(p[1])*time.Minute + time.Duration(p[2])*time.Second
		}
	}
	if d <= 0 {
		return 0, bad
	}
	return d, nil
}

// shellJoin quotes words for a shell, as few as need it.
func shellJoin(words []string) string {
	out := make([]string, len(words))
	for i, w := range words {
		if w != "" && strings.IndexFunc(w, func(r rune) bool {
			return !(r == '-' || r == '_' || r == '.' || r == '/' || r == '=' || r == ':' || r == ',' || r == '+' || r == '@' || r == '%' ||
				(r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'))
		}) < 0 {
			out[i] = w
			continue
		}
		out[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
	}
	return strings.Join(out, " ")
}

// plural: one when n is "1", else many.
func plural(n, one, many string) string {
	if n == "1" {
		return one
	}
	return many
}

// validExport: an --export the queue takes — ALL (the default) or NONE.
func validExport(v string) bool {
	return v == "" || strings.EqualFold(v, "ALL") || strings.EqualFold(v, "NONE")
}

func ptrBool(v bool) *bool { return &v }

// jobFree is job free: each cluster's cards free for the queue now, and
// by model — what --gpus MODEL:N can name.
func jobFree(e *Env) int {
	var v struct {
		Items []struct {
			Cluster  string  `json:"cluster"`
			GPU      int     `json:"gpu"`
			CPU      float64 `json:"cpu"`
			MaxGPU   int     `json:"maxGPU"`
			Machines int     `json:"machines"`
			Models   []struct {
				Model    string `json:"model"`
				GPU      int    `json:"gpu"`
				Total    int    `json:"total"`
				Machines int    `json:"machines"`
			} `json:"models"`
		} `json:"items"`
	}
	if _, err := call(e, "GET", "/api/jobs/free", nil, &v); err != nil {
		return fail(e, err)
	}
	if len(v.Items) == 0 {
		fmt.Fprintln(e.Out, "no cluster here takes jobs")
		return 0
	}
	for _, f := range v.Items {
		fmt.Fprintf(e.Out, "%s: %d GPU free on %d %s (at most %d on one), %s cores\n", f.Cluster, f.GPU, f.Machines,
			plural(strconv.Itoa(f.Machines), "machine", "machines"), f.MaxGPU, strconv.FormatFloat(f.CPU, 'f', -1, 64))
		width := 0
		for _, m := range f.Models {
			width = max(width, len(m.Model))
		}
		for _, m := range f.Models {
			fmt.Fprintf(e.Out, "  %-*s  %d free of %d (%d %s)\n", width, m.Model, m.GPU, m.Total, m.Machines, plural(strconv.Itoa(m.Machines), "machine", "machines"))
		}
	}
	return 0
}
