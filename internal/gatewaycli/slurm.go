// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package gatewaycli

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Slurm's commands, for those who know them and their scripts: sbatch
// (its common options and #SBATCH lines, -p naming a cluster or a
// partition), squeue, sinfo, scancel — the queue's job submit, list and cancel underneath. What
// Slurm can do and the queue cannot is refused by name.

func slurmCommands() []*command {
	return []*command{
		{group: "Queue", name: "sbatch", raw: true, origin: true, args: "[options] script [args…]",
			short: "submit a batch script, as Slurm's sbatch (-N, --gpus-per-node, -G, -c, -t, -J, -o, -e, -p, #SBATCH lines)",
			long:  sbatchLong, run: runSbatch},
		{name: "srun", raw: true, origin: true, args: "[options] command [args…]",
			short: "run a job and stay attached to it, as Slurm's srun (sbatch's options, and --pty for a terminal)",
			long:  srunLong, run: runSrun},
		{name: "squeue", raw: true, origin: true, args: "[--me | -u USER]", short: "the queue, as Slurm's squeue", run: runSqueue},
		{name: "scancel", raw: true, origin: true, args: "<jobid>…", short: "cancel jobs, as Slurm's scancel", run: runScancel},
		{name: "sinfo", raw: true, origin: true, short: "the partitions and clusters jobs go to (-p), and their free cards, as Slurm's sinfo", run: runPartitions},
		{name: "partitions", origin: true, short: "the partitions and clusters jobs go to (-p), and their free cards", run: runPartitions},
	}
}

const sbatchLong = `sbatch [options] script [args…]   (or the script on standard input)
Options, on the command line or as #SBATCH lines at the script's top (the
command line wins): -N/--nodes, -n/--ntasks (ranks: with -N a multiple of
it, alone packed on as few machines as fit), --ntasks-per-node,
--gpus-per-task, --gpus-per-node (shared by a machine's ranks),
-G/--gpus (in all), --gres gpu[:MODEL]:N — the GPU options take N or
MODEL:N (a100:4, rtx4090:1, s5000:8; job free lists the models) —
-c/--cpus-per-task (cores per rank), -t/--time, -J/--job-name,
-o/--output and -e/--error (default slurm-%j.out in the directory it was
submitted from; %j the job, %x its name), -p/--partition (a cluster, or
a partition — a set of clusters, the job starts in whichever has room;
sinfo lists them), --allow-cross-cluster (with a partition and
--host-network: when no one cluster has room, its ranks may span them),
--export ALL|NONE (the shell's environment, ALL by default),
--requeue / --no-requeue (stopped for another: wait again, or end), and
the queue's own --priority N and --preemptible. Anything else (--array,
--dependency, --mem, …) is refused by name.`

const srunLong = `srun [options] command [args…]
Runs the command as a job and stays attached to it until it ends: what its
ranks write, live (marked by rank when several); your stdin to rank 0;
Ctrl-C (and closing the terminal) cancels it; its exit code is yours.
Options as sbatch's (-N, -n, --ntasks-per-node, --gpus-per-task,
--gpus-per-node, -G, --gres, the GPU options N or MODEL:N, -c, -t, -J,
-p, --allow-cross-cluster, --export, --requeue / --no-requeue, --priority,
--preemptible),
and --pty: rank 0
on a terminal (interactive programs, srun --pty bash) — inside a DevPod,
from an interactive shell.`

// sbatchValue / sbatchFlag: what sbatch takes, by its long names (the
// short ones map onto them).
var sbatchValue = map[string]bool{"nodes": true, "gpus-per-node": true, "gpus": true, "cpus-per-task": true, "time": true,
	"job-name": true, "output": true, "error": true, "partition": true, "priority": true, "ntasks": true, "export": true,
	"ntasks-per-node": true, "gpus-per-task": true, "gres": true}
var sbatchShort = map[string]string{"N": "nodes", "G": "gpus", "c": "cpus-per-task", "t": "time", "J": "job-name", "o": "output",
	"e": "error", "p": "partition", "n": "ntasks"}

// parseSbatch: what sbatch asks — script's #SBATCH lines (up to its first
// command), then argv's options over them; the script (its name) and the
// arguments after it.
func parseSbatch(script string, argv []string) (submitOpts, error) {
	return parseSlurm("sbatch", script, argv)
}

// parseSlurm: what cmd (sbatch, srun) asks. srun takes no script and no
// output files (its output is the terminal) but --pty; the words after its
// options are the command.
func parseSlurm(cmd, script string, argv []string) (submitOpts, error) {
	o := submitOpts{nodes: 1, vars: map[string]string{}, env: map[string]string{}}
	vals := map[string]string{}
	bools := map[string]bool{}
	var requeue *bool            // the last of --requeue / --no-requeue said
	cmdline := map[string]bool{} // the options argv gave (they win over #SBATCH lines)
	read := func(words []string, takeScript bool) error {
		for i := 0; i < len(words); i++ {
			w := words[i]
			if w == "--" && takeScript && cmd == "srun" {
				o.command = words[i+1:] // "--" ends the options
				return nil
			}
			if !strings.HasPrefix(w, "-") || w == "-" {
				if takeScript && cmd == "srun" {
					o.command = words[i:]
					return nil
				}
				if takeScript {
					o.script, o.args = w, words[i+1:]
					return nil
				}
				return fmt.Errorf(cmd+": %q is not an option", w)
			}
			name, value, hasValue := strings.Cut(strings.TrimLeft(w, "-"), "=")
			if !strings.HasPrefix(w, "--") {
				// short: -N 2, -N2
				short := name[:1]
				long, ok := sbatchShort[short]
				if !ok {
					return fmt.Errorf(cmd+": -%s is not supported here", short)
				}
				if len(name) > 1 && !hasValue {
					value, hasValue = name[1:], true
				}
				name = long
			}
			switch {
			case name == "pty" && cmd == "srun":
				bools[name] = true
				continue
			case cmd == "srun" && (name == "output" || name == "error"):
				return fmt.Errorf("srun: --%s is not supported here: srun's output is your terminal", name)
			case name == "preemptible" || name == "allow-cross-cluster":
				bools[name] = true
				continue
			case name == "requeue" || name == "no-requeue":
				requeue = ptrBool(name == "requeue")
				continue
			case !sbatchValue[name]:
				return fmt.Errorf(cmd+": --%s is not supported here", name)
			}
			if !hasValue {
				if i+1 >= len(words) {
					return fmt.Errorf(cmd+": --%s needs a value", name)
				}
				i++
				value = words[i]
			}
			vals[name] = value
			if takeScript {
				cmdline[name] = true
			}
		}
		return nil
	}
	for _, line := range strings.Split(script, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || (strings.HasPrefix(t, "#") && !strings.HasPrefix(t, "#SBATCH")) {
			continue
		}
		if !strings.HasPrefix(t, "#SBATCH") {
			break // the script has begun: #SBATCH further down is a comment
		}
		words, err := Split(strings.TrimSpace(strings.TrimPrefix(t, "#SBATCH")))
		if err != nil {
			return o, fmt.Errorf(cmd+": %s: %v", t, err)
		}
		if err := read(words, false); err != nil {
			return o, err
		}
	}
	if err := read(argv, true); err != nil {
		return o, err
	}
	num := func(name string) (int, bool, error) {
		v, ok := vals[name]
		if !ok {
			return 0, false, nil
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return 0, true, fmt.Errorf(cmd+": --%s takes a number", name)
		}
		return n, true, nil
	}
	nodes, nodesSet, err := num("nodes")
	if err != nil {
		return o, err
	}
	tasks, tasksSet, err := num("ntasks")
	if err != nil {
		return o, err
	}
	per, perSet, err := num("ntasks-per-node")
	if err != nil {
		return o, err
	}
	if err := slurmShape(cmd, &o, nodes, nodesSet, tasks, tasksSet, per, perSet); err != nil {
		return o, err
	}
	if err := slurmGPUs(cmd, &o, vals, cmdline); err != nil {
		return o, err
	}
	if n, ok, err := num("priority"); err != nil {
		return o, err
	} else if ok {
		o.priority = n
	}
	if v, ok := vals["cpus-per-task"]; ok {
		c, err := strconv.ParseFloat(v, 64)
		if err != nil || !(c > 0) {
			return o, errors.New(cmd + ": --cpus-per-task takes a number of cores")
		}
		o.cpus = &c
	}
	if v, ok := vals["time"]; ok {
		d, err := parseTime(v)
		if err != nil {
			return o, fmt.Errorf(cmd+": %v", err)
		}
		o.limit = d
	}
	o.title = vals["job-name"]
	if o.title == "" && o.script != "" {
		o.title = o.script
	}
	if o.title == "" && len(o.command) > 0 {
		o.title = path.Base(o.command[0])
	}
	o.partition = vals["partition"]
	if o.export = vals["export"]; !validExport(o.export) {
		return o, fmt.Errorf(cmd+": --export takes ALL or NONE here (not %q)", o.export)
	}
	o.preemptible, o.allowCross = bools["preemptible"], bools["allow-cross-cluster"]
	o.requeue = requeue
	if cmd == "srun" {
		o.pty = bools["pty"]
		return o, nil
	}
	out, errFile := vals["output"], vals["error"]
	if out == "" {
		out = "slurm-%j.out"
	}
	o.scriptText = outputWrapper(out, errFile, o.title) + script
	return o, nil
}

// outputWrapper: the line that sends a script's output where -o and -e
// say (Slurm's %j and %x), its Pod's log keeping it too.
func outputWrapper(out, errFile, title string) string {
	expand := func(p string) string {
		p = strings.ReplaceAll(p, "%j", "${DEVPOD_JOB}")
		return strings.ReplaceAll(p, "%x", title)
	}
	// the first rank writes the files, as the one batch host does; every
	// rank's own output is in its log all the same
	if errFile == "" || errFile == out {
		return fmt.Sprintf("if [ \"${RANK:-0}\" = 0 ]; then exec > >(tee -a \"%s\") 2>&1; fi\n", expand(out))
	}
	return fmt.Sprintf("if [ \"${RANK:-0}\" = 0 ]; then exec > >(tee -a \"%s\") 2> >(tee -a \"%s\" >&2); fi\n", expand(out), expand(errFile))
}

func runSbatch(e *Env, a *parsed) int {
	c := find("sbatch")
	argv := a.pos
	// the options first: one sbatch does not have is refused by name
	// (before its value could be taken for the script)
	pre, err := parseSbatch("", argv)
	if err != nil {
		fmt.Fprintf(e.Err, "%v\n", err)
		return ExitUsage
	}
	// the script, as dp sent it (or on standard input)
	name := pre.script
	script := ""
	switch text, ok := e.Files[name]; {
	case name != "" && ok:
		script = text
	case name != "":
		return usage(e, c, fmt.Sprintf("cannot read %s here; run sbatch inside a DevPod, or give the script on standard input (ssh … sbatch < %s)", name, name))
	default:
		text, err := readAll(e)
		if err != nil || strings.TrimSpace(text) == "" {
			return usage(e, c, "give a script: sbatch [options] script.sh, or the script on standard input")
		}
		script = text
	}
	o, err := parseSbatch(script, argv)
	if err != nil {
		fmt.Fprintf(e.Err, "%v\n", err)
		return ExitUsage
	}
	if o.script == "" {
		o.script = "stdin"
	}
	cluster, body, err := submitBody(e, o)
	if err != nil {
		return usage(e, c, err.Error())
	}
	var v map[string]any
	if _, err := call(e, "POST", scoped(e, cluster, "/api/jobs"), body, &v); err != nil {
		return fail(e, err)
	}
	sayWarnings(e, false, warningsOf(v)) // DP_NO_WORKDIR_WARNING hides them
	fmt.Fprintf(e.Out, "Submitted batch job %v\n", v["id"])
	return ExitOK
}

// slurmState: a phase as squeue says it.
func slurmState(phase string) string {
	switch phase {
	case "Starting":
		return "CF"
	case "Running":
		return "R"
	case "Succeeded":
		return "CD"
	case "Failed":
		return "F"
	case "TimedOut":
		return "TO"
	case "Cancelled":
		return "CA"
	}
	return "PD"
}

func runSqueue(e *Env, a *parsed) int {
	c := find("squeue")
	user, mine := "", false
	for i := 0; i < len(a.pos); i++ {
		switch w := a.pos[i]; {
		case w == "--me":
			mine = true
		case w == "-u" || w == "--user":
			if i+1 >= len(a.pos) {
				return usage(e, c, "-u needs a user")
			}
			i++
			user = a.pos[i]
		case strings.HasPrefix(w, "--user="):
			user = strings.TrimPrefix(w, "--user=")
		default:
			return usage(e, c, fmt.Sprintf("squeue: %s is not supported here", w))
		}
	}
	path := "/api/jobs"
	if mine {
		path += "?" + url.Values{"mine": {"1"}}.Encode()
	}
	var list struct {
		Items []jobView `json:"items"`
	}
	if _, err := call(e, "GET", path, nil, &list); err != nil {
		return fail(e, err)
	}
	now := e.Now()
	table(e, "JOBID\tPARTITION\tNAME\tUSER\tST\tTIME\tNODES\tNODELIST(REASON)", func(w io.Writer) {
		for _, j := range list.Items {
			if user != "" && j.Owner != user {
				continue
			}
			ran := "0:00"
			if since := j.since(); since != nil && (j.Phase == "Running" || j.Phase == "Starting") {
				d := now.Sub(*since).Round(time.Second)
				ran = fmt.Sprintf("%d:%02d:%02d", int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60)
			}
			where := ""
			if j.Phase == "Running" || j.Phase == "Starting" {
				var nodes []string
				for _, r := range j.Ranks {
					n := r.Node
					if r.Cluster != "" { // across clusters: each machine with its own
						n = r.Cluster + "/" + n
					}
					if r.Node != "" && !slices.Contains(nodes, n) {
						nodes = append(nodes, n)
					}
				}
				where = strings.Join(nodes, ",")
			} else {
				where = squeueReason(j.Reason)
			}
			part := j.Cluster
			if j.Partition != "" {
				part = j.Partition
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\n", j.ID, dash(part), dash(j.Title), j.Owner, slurmState(j.Phase), ran, j.Nodes, where)
		}
	})
	return ExitOK
}

func runScancel(e *Env, a *parsed) int {
	c := find("scancel")
	if len(a.pos) == 0 {
		return usage(e, c, "scancel takes job ids")
	}
	status := ExitOK
	for _, ref := range a.pos {
		_, id := splitRef(ref) // st/abc12, as job list says it
		if _, err := call(e, "DELETE", "/api/jobs/"+url.PathEscape(id), nil, nil); err != nil {
			fmt.Fprintf(e.Err, "scancel: %s: %v\n", ref, err)
			status = ExitAPI
		}
	}
	return status
}

// squeueReason: why a job waits, as squeue says it.
func squeueReason(reason string) string {
	r := map[string]string{"capacity": "Resources", "behind": "Priority", "quota": "QOSMaxResources", "preempting": "Resources",
		"preempted": "Priority", "gang-timeout": "Resources", "reserved": "Reservation"}[reason]
	if r == "" {
		r = "None"
	}
	return "(" + r + ")"
}

// runSrun is Slurm's srun: a job you stay attached to (submitJob).
func runSrun(e *Env, a *parsed) int {
	c := find("srun")
	o, err := parseSlurm("srun", "", a.pos)
	if err != nil {
		fmt.Fprintf(e.Err, "%v\n", err)
		return ExitUsage
	}
	if len(o.command) == 0 {
		return usage(e, c, "say what to run: srun [options] command [args…]")
	}
	return submitJob(e, a, c, o)
}

// slurmShape: the job's rank shape from -N, -n and --ntasks-per-node as
// Slurm reads them — machines × ranks on each (-N, with -n a multiple of
// it or --ntasks-per-node), or ranks packed on as few machines as fit (-n
// without -N, at most --ntasks-per-node on one).
func slurmShape(cmd string, o *submitOpts, nodes int, nodesSet bool, tasks int, tasksSet bool, per int, perSet bool) error {
	if nodesSet {
		o.nodes = nodes
	}
	switch {
	case tasksSet && !nodesSet:
		o.nodes, o.tasks = 0, tasks
	case tasksSet:
		if o.nodes <= 0 || tasks%o.nodes != 0 {
			return fmt.Errorf(cmd+": %d ranks (-n) do not split over %d machines (-N): the ranks must be a multiple of the machines", tasks, o.nodes)
		}
		o.tasks = tasks
	}
	if perSet {
		o.tasksPerNode = per
	}
	return nil
}

// ranksPerMachine: the ranks on each machine of o's fixed shape (0:
// packed, no number).
func (o submitOpts) ranksPerMachine() int {
	switch {
	case o.nodes == 0:
		return 0
	case o.tasks > 0:
		return o.tasks / o.nodes
	case o.tasksPerNode > 0:
		return o.tasksPerNode
	}
	return 1
}

// allRanks: how many ranks o asks for.
func (o submitOpts) allRanks() int {
	if o.nodes == 0 {
		return o.tasks
	}
	return o.nodes * o.ranksPerMachine()
}

// slurmGPUs: each rank's cards, and their model, from Slurm's options —
// --gpus-per-task (each rank's), --gpus-per-node and --gres gpu:… (each
// machine's, shared by its ranks), -G/--gpus (in all, shared by all) —
// each N or MODEL:N. Those of the command line (cmdline) win over the
// script's; two on one side that come to different cards, or name two
// models, are refused.
func slurmGPUs(cmd string, o *submitOpts, vals map[string]string, cmdline map[string]bool) error {
	var given []string
	for _, name := range []string{"gpus-per-task", "gpus-per-node", "gres", "gpus"} {
		if _, ok := vals[name]; ok {
			given = append(given, name)
		}
	}
	if slices.ContainsFunc(given, func(n string) bool { return cmdline[n] }) {
		given = slices.DeleteFunc(given, func(n string) bool { return !cmdline[n] })
	}
	first := ""
	for _, name := range given {
		model, n, err := parseGPUs(name, vals[name])
		if err != nil {
			return fmt.Errorf(cmd+": %v", err)
		}
		each := n
		switch name {
		case "gpus-per-node", "gres":
			k := o.ranksPerMachine()
			if k == 0 {
				return fmt.Errorf(cmd+": --%s with -n and no -N: the ranks' machines are not known — say each rank's cards with --gpus-per-task", name)
			}
			if n%k != 0 {
				return fmt.Errorf(cmd+": %d cards a machine do not split over its %d ranks", n, k)
			}
			each = n / k
		case "gpus":
			r := o.allRanks()
			if r <= 0 || n%r != 0 {
				return fmt.Errorf(cmd+": --gpus %d does not split over %d ranks", n, r)
			}
			each = n / r
		}
		if model != "" {
			if o.gpuModel != "" && !strings.EqualFold(o.gpuModel, model) {
				return fmt.Errorf(cmd+": two GPU models asked (%s, %s): one job runs on one model", o.gpuModel, model)
			}
			o.gpuModel = model
		}
		if first != "" && each != o.gpus {
			return fmt.Errorf(cmd+": say each rank's cards one way: --%s and --%s disagree (%d and %d a rank)", first, name, o.gpus, each)
		}
		if first == "" {
			first = name
		}
		o.gpus = each
	}
	return nil
}

// parseGPUs reads a GPU option's value: N or MODEL:N; flag gres takes
// gpu, gpu:N or gpu:MODEL:N (Slurm's --gres, of GPUs only).
func parseGPUs(flag, v string) (model string, n int, err error) {
	parts := strings.Split(v, ":")
	if flag == "gres" {
		if parts[0] != "gpu" {
			return "", 0, fmt.Errorf("--gres %s: only gpu resources are taken here (gpu:N or gpu:MODEL:N)", v)
		}
		parts = parts[1:]
		if len(parts) == 0 {
			return "", 1, nil
		}
	}
	switch len(parts) {
	case 1:
	case 2:
		model = strings.TrimSpace(parts[0])
	default:
		return "", 0, fmt.Errorf("--%s %s: say N or MODEL:N", flag, v)
	}
	n, err = strconv.Atoi(parts[len(parts)-1])
	if err != nil || n < 0 || (model == "" && len(parts) == 2) {
		return "", 0, fmt.Errorf("--%s %s: say N or MODEL:N (a number of cards)", flag, v)
	}
	return model, n, nil
}
