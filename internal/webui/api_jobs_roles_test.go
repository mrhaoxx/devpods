// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// jobRole: a document of a job of roles — its name, annotations (under
// metadata), its container's command line and resources.
func jobRole(name, meta, image, command, resources string) string {
	s := "apiVersion: devpod.io/v1alpha1\nkind: DevPod\nmetadata:\n  name: " + name + "\n" + meta +
		"spec:\n  owner: ${OWNER}\n  pod:\n    spec:\n      containers:\n        - name: dev\n          image: " + image + "\n"
	if command != "" {
		s += "          command: " + command + "\n"
	}
	return s + resources
}

const (
	psRole     = "          resources:\n            limits: {cpu: \"2\"}\n"
	fourCards  = "          resources:\n            limits: {nvidia.com/gpu: \"4\", cpu: \"8\"}\n"
	twoWorkers = "  annotations:\n    devpod.io/replicas: \"2\"\n    devpod.io/master: \"true\"\n"
)

func rolesYAML() string {
	return jobRole("ps", "", "my/ps:1", `["python", "ps.py", "--workers", "$(WORKER_ADDRS)"]`, psRole) + "---\n" +
		jobRole("worker", twoWorkers, "my/train:2", `["python", "train.py"]`, fourCards)
}

func envOf(t *testing.T, dp *devpodv1alpha1.DevPod) map[string]string {
	t.Helper()
	m := map[string]string{}
	for _, e := range dp.Spec.Pod.Spec.Containers[0].Env {
		m[e.Name] = e.Value
	}
	return m
}

// A job of roles is submitted as YAML (or from a config of several
// documents): each role its own image, cards, cores and command; it
// starts as a whole, each replica told of the others.
func TestJobOfRoles(t *testing.T) {
	p, _ := queueRig(t, "jo", "jo-alice")
	alice := p.as("jo-alice")
	submitY := func(body map[string]any, want int) jobRolesV {
		t.Helper()
		return submitRoles(t, p, alice, body, want)
	}
	v := submitY(map[string]any{"yaml": rolesYAML(), "title": "set"}, http.StatusCreated)
	if len(v.Roles) != 2 || v.Tasks != 3 || v.Nodes != 0 || v.GPUs != 4 {
		t.Fatalf("the job: %+v", v)
	}
	ps, worker := v.Roles[0], v.Roles[1]
	if ps.Name != "ps" || ps.Replicas != 1 || ps.GPUs != 0 || ps.CPUs != 2 || ps.Image != "my/ps:1" || ps.Command != "python ps.py --workers $(WORKER_ADDRS)" || ps.Master {
		t.Fatalf("ps: %+v", ps)
	}
	if worker.Name != "worker" || worker.Replicas != 2 || worker.GPUs != 4 || !worker.Master || worker.CPUs != 8 || worker.Command != "python train.py" {
		t.Fatalf("worker: %+v", worker)
	}
	// it starts as a whole: the rig's machine has 8 cards
	roundUntil(t, p, v.ID, devpodv1alpha1.JobStarting)
	ranks := ranksBecome(t, v.ID, 3)
	byName := map[string]*devpodv1alpha1.DevPod{}
	for i := range ranks {
		byName[ranks[i].Name] = &ranks[i]
	}
	names := []string{"jo-alice-" + v.ID + "-ps-0", "jo-alice-" + v.ID + "-worker-0", "jo-alice-" + v.ID + "-worker-1"}
	for _, n := range names {
		if byName[n] == nil {
			t.Fatalf("no rank %s among %v", n, slices.Collect(func(yield func(string) bool) {
				for k := range byName {
					if !yield(k) {
						return
					}
				}
			}))
		}
	}
	psPod, w1 := byName[names[0]], byName[names[2]]
	pc, wc := psPod.Spec.Pod.Spec.Containers[0], w1.Spec.Pod.Spec.Containers[0]
	// each its role's image and command as written; its own cards and cores
	if pc.Image != "my/ps:1" || !slices.Equal(pc.Command, []string{"python", "ps.py", "--workers", "$(WORKER_ADDRS)"}) || wc.Image != "my/train:2" {
		t.Fatalf("ps runs %s %v; worker %s", pc.Image, pc.Command, wc.Image)
	}
	if q := wc.Resources.Limits["nvidia.com/gpu"]; q.Value() != 4 {
		t.Fatalf("worker's cards: %v", wc.Resources.Limits)
	}
	if _, has := pc.Resources.Limits["nvidia.com/gpu"]; has || pc.Resources.Limits.Cpu().MilliValue() != 2000 {
		t.Fatalf("ps's resources: %v", pc.Resources.Limits)
	}
	// what each is told
	we := envOf(t, w1)
	for k, want := range map[string]string{
		"ROLE": "worker", "ROLE_INDEX": "1", "ROLE_SIZE": "2", "ROLES": "ps,worker", "DEVPOD_PREFIX": v.ID,
		"PS_ADDR": names[0], "WORKER_ADDRS": names[1] + "," + names[2], "RANK": "2", "WORLD_SIZE": "3", "DEVPOD_JOB": v.ID,
	} {
		if we[k] != want {
			t.Errorf("worker-1's %s = %q, want %q", k, we[k], want)
		}
	}
	// MASTER_ADDR: the master role's first
	if !strings.HasPrefix(we["MASTER_ADDR"], names[1]+".") {
		t.Errorf("MASTER_ADDR = %q", we["MASTER_ADDR"])
	}
	if w1.Labels["devpod.io/job-role"] != "worker" || w1.Spec.Job == nil || w1.Spec.Job.Rank != 2 {
		t.Fatalf("worker-1: %v %+v", w1.Labels, w1.Spec.Job)
	}
	// its Pod says its role and its number in it: rules about other Pods
	// may name one replica (or pair by it, matchLabelKeys)
	if l := w1.Spec.Pod.Metadata.Labels; l["devpod.io/job-role"] != "worker" || l["devpod.io/role-index"] != "1" {
		t.Fatalf("worker-1's Pod labels: %v", l)
	}
	// the job's ranks say their roles
	j := jobNow(t, v.ID)
	if len(j.Status.Ranks) != 3 || j.Status.Ranks[2].Role != "worker" || j.Status.Ranks[2].RoleIndex != 1 || j.Status.Ranks[0].Role != "ps" {
		t.Fatalf("ranks: %+v", j.Status.Ranks)
	}

	// a command with the submission is the master's; a role's by its name
	o := submitY(map[string]any{"yaml": rolesYAML(), "command": "python other.py", "roleCommands": map[string]string{"ps": "exec ps"}}, http.StatusCreated)
	if o.Roles[1].Command != "python other.py" || o.Roles[0].Command != "exec ps" {
		t.Fatalf("overrides: %+v", o.Roles)
	}
	// one document alone: a job of one role, sized by the YAML
	one := submitY(map[string]any{"yaml": strings.Replace(jobRole("x", "  annotations:\n    devpod.io/replicas: \"2\"\n", "img", `["true"]`, psRole), "name: x", "name: ${NAME}", 1)}, http.StatusCreated)
	if len(one.Roles) != 1 || one.Roles[0].Name != "main" || one.Tasks != 2 {
		t.Fatalf("one document: %+v", one)
	}

	// what is refused
	for name, c := range map[string]struct {
		body map[string]any
		says string
	}{
		"sizes with it":      {map[string]any{"yaml": rolesYAML(), "gpus": 1}, "sizes"},
		"nodes with it":      {map[string]any{"yaml": rolesYAML(), "nodes": 2}, "sizes"},
		"a DevPod too":       {map[string]any{"yaml": rolesYAML(), "from": map[string]any{"devpod": "jo-alice-dev1"}}, "not a DevPod"},
		"no command":         {map[string]any{"yaml": jobRole("a", "", "img", "", psRole) + "---\n" + jobRole("b", "", "img", `["true"]`, psRole)}, `role "a"`},
		"a role not there":   {map[string]any{"yaml": rolesYAML(), "roleCommands": map[string]string{"nope": "x"}}, `"nope"`},
		"a replica's own":    {map[string]any{"yaml": strings.Replace(rolesYAML(), "my/ps:1", "my/ps:${INDEX}", 1)}, "INDEX"},
		"no master, command": {map[string]any{"yaml": strings.Replace(rolesYAML(), "    devpod.io/master: \"true\"\n", "", 1), "command": "x"}, "no master"},
		"more than fit ever": {map[string]any{"yaml": strings.Replace(rolesYAML(), `nvidia.com/gpu: "4"`, `nvidia.com/gpu: "9"`, 1)}, `role "worker"`},
		"crossing clusters":  {map[string]any{"yaml": rolesYAML(), "allowCrossCluster": true}, "one cluster"},
		"a Secret volume":    {map[string]any{"yaml": strings.Replace(rolesYAML(), "      containers:\n        - name: dev\n          image: my/ps:1", "      volumes:\n        - {name: s, secret: {secretName: x}}\n      containers:\n        - name: dev\n          image: my/ps:1", 1)}, `role "ps"`},
	} {
		got := submitY(c.body, 0)
		if got.status < 400 || !strings.Contains(got.Message, c.says) {
			t.Errorf("%s: %d %q", name, got.status, got.Message)
		}
	}
	// a plain job is as it was: no roles
	plain := submit(t, p, "jo-alice", 1, 1, nil)
	if pj := jobNow(t, plain); pj.Spec.HasRoles() || pj.Spec.Command != "python t.py" {
		t.Fatalf("a plain job: %+v", pj.Spec)
	}
	_ = corev1.ResourceCPU
	_ = context.Background
}

// A job of roles starts as a whole or not at all, and while it runs each
// replica counts for what its own role asks.
func TestJobOfRolesPlanned(t *testing.T) {
	p, _ := queueRig(t, "jq", "jq-alice")
	alice := p.as("jq-alice")
	// three workers of 4 cards: the machine has 8 — nothing of it starts
	three := strings.Replace(rolesYAML(), `devpod.io/replicas: "2"`, `devpod.io/replicas: "3"`, 1)
	if got := submitRoles(t, p, alice, map[string]any{"yaml": three}, 0); got.status != http.StatusConflict || !strings.Contains(got.Message, `role "worker"`) {
		t.Fatalf("three workers could never fit: %d %q", got.status, got.Message)
	}
	// one that fits, running: its 8 cards are taken, its cores only its own
	v := submitRoles(t, p, alice, map[string]any{"yaml": rolesYAML()}, http.StatusCreated)
	roundUntil(t, p, v.ID, devpodv1alpha1.JobStarting)
	ranksBecome(t, v.ID, 3)
	// a card more: waits behind it, none free
	card := submit(t, p, "jq-alice", 1, 1, nil)
	// cores alone: beside it at once (192 less 2 + 2×8)
	cores := submit(t, p, "jq-alice", 1, 0, map[string]any{"cpus": 100})
	roundUntil(t, p, cores, devpodv1alpha1.JobStarting)
	if j := jobNow(t, card); j.Status.Phase != devpodv1alpha1.JobQueued || j.Status.Reason != "capacity" {
		t.Fatalf("a card beside the roles job: %+v", j.Status)
	}
	// another of the same roles waits whole: no rank of it is made
	again := submitRoles(t, p, alice, map[string]any{"yaml": rolesYAML()}, http.StatusCreated)
	for i := 0; i < 3; i++ {
		p.s.QueueRound(context.Background())
	}
	if j := jobNow(t, again.ID); j.Status.Phase != devpodv1alpha1.JobQueued || len(rankDevPods(t, again.ID)) != 0 {
		t.Fatalf("the second: %+v, %d ranks", j.Status, len(rankDevPods(t, again.ID)))
	}
}

type peerV struct {
	Rank, Index, Restarts int32
	Role, Addr, State     string
	Master                bool
	ExitCode              *int32
	Want                  string
}

func peers(t *testing.T, p *placeRig, user, id string) []peerV {
	t.Helper()
	rec := doJSON(t, p.s.HandleJobPeersForTest(), "GET", "/api/jobs/"+id+"/peers", map[string]string{"id": id}, p.as(user), "")
	var out struct{ Items []peerV }
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("peers: %d %s", rec.Code, rec.Body)
	}
	return out.Items
}

func peerAct(t *testing.T, p *placeRig, user, id, role, index, action string) (int, string) {
	t.Helper()
	rec := doJSON(t, p.s.HandleJobPeerActionForTest(), "POST", "/api/jobs/"+id+"/peers/"+role+"/"+index+"/"+action,
		map[string]string{"id": id, "role": role, "index": index, "action": action}, p.as(user), "")
	return rec.Code, rec.Body.String()
}

// roundsUntil runs rounds of the queue until ok.
func roundsUntil(t *testing.T, p *placeRig, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 100; i++ {
		p.s.QueueRound(context.Background())
		if ok() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("never: %s", what)
}

// A job of roles ends with its master: another role's replica failing or
// lost is its own end; a replica of such a role is stopped and started
// again from inside; when the master's replicas have ended the job has,
// and the others are stopped.
func TestJobOfRolesEndsWithItsMaster(t *testing.T) {
	p, _ := queueRig(t, "je", "je-alice")
	v := submitRoles(t, p, p.as("je-alice"), map[string]any{"yaml": rolesYAML()}, http.StatusCreated)
	roundUntil(t, p, v.ID, devpodv1alpha1.JobStarting)
	ps, w0, w1 := "je-alice-"+v.ID+"-ps-0", "je-alice-"+v.ID+"-worker-0", "je-alice-"+v.ID+"-worker-1"
	ranksBecome(t, v.ID, 3)
	one, zero := int32(1), int32(0)
	// the ps fails before the workers run: the job starts all the same
	setRank(t, ps, devpodv1alpha1.DevPodFailed, &one)
	setRank(t, w0, devpodv1alpha1.DevPodRunning, nil)
	setRank(t, w1, devpodv1alpha1.DevPodRunning, nil)
	roundUntil(t, p, v.ID, devpodv1alpha1.JobRunning)
	got := peers(t, p, "je-alice", v.ID)
	if len(got) != 3 || got[0].Role != "ps" || got[0].State != "ended" || got[0].ExitCode == nil || *got[0].ExitCode != 1 || got[0].Addr != ps ||
		got[2].Role != "worker" || got[2].Index != 1 || !got[2].Master || got[2].State != "running" {
		t.Fatalf("peers: %+v", got)
	}

	// what may not be asked
	for name, c := range map[string]struct{ role, index, action, says string }{
		"the master":          {"worker", "0", "stop", "job's own"},
		"the master, restart": {"worker", "1", "restart", "job's own"},
		"no such role":        {"nope", "0", "stop", "no role"},
		"no such replica":     {"ps", "3", "stop", "replicas 0 to 0"},
		"no such action":      {"ps", "0", "pause", "stopped or restarted"},
	} {
		if code, body := peerAct(t, p, "je-alice", v.ID, c.role, c.index, c.action); code < 400 || !strings.Contains(body, c.says) {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	// another user: not theirs
	if code, _ := peerAct(t, p, "je-bob", v.ID, "ps", "0", "restart"); code < 400 {
		t.Fatalf("bob restarts alice's ps: %d", code)
	}

	// the ps, ended, is started again where it was
	if code, body := peerAct(t, p, "je-alice", v.ID, "ps", "0", "restart"); code != http.StatusOK {
		t.Fatalf("restart: %d %s", code, body)
	}
	// asked again before it is done: once is what is done
	if code, body := peerAct(t, p, "je-alice", v.ID, "ps", "0", "restart"); code != http.StatusOK {
		t.Fatalf("restart asked twice: %d %s", code, body)
	}
	roundsUntil(t, p, "the ps is made again", func() bool {
		pe := peers(t, p, "je-alice", v.ID)
		return pe[0].Restarts == 1 && pe[0].Want == "" && len(rankDevPods(t, v.ID)) == 3
	})
	// and again once it is made, not running yet: the new one is not taken down for it
	if code, _ := peerAct(t, p, "je-alice", v.ID, "ps", "0", "restart"); code != http.StatusOK {
		t.Fatalf("restart of one being started: %d", code)
	}
	for i := 0; i < 3; i++ {
		p.s.QueueRound(context.Background())
	}
	if pe := peers(t, p, "je-alice", v.ID); pe[0].Restarts != 1 || len(rankDevPods(t, v.ID)) != 3 {
		t.Fatalf("a second restart was done: %+v", pe[0])
	}
	setRank(t, ps, devpodv1alpha1.DevPodRunning, nil)
	roundsUntil(t, p, "the ps runs again", func() bool { return peers(t, p, "je-alice", v.ID)[0].State == "running" })
	if jobNow(t, v.ID).Status.Phase != devpodv1alpha1.JobRunning {
		t.Fatal("the job did not go on")
	}
	// running, it is not restarted — stopped first
	if code, body := peerAct(t, p, "je-alice", v.ID, "ps", "0", "restart"); code != http.StatusConflict || !strings.Contains(body, "running") {
		t.Fatalf("restart of a running one: %d %s", code, body)
	}
	if code, body := peerAct(t, p, "je-alice", v.ID, "ps", "0", "stop"); code != http.StatusOK {
		t.Fatalf("stop: %d %s", code, body)
	}
	roundsUntil(t, p, "the ps is stopped", func() bool {
		return peers(t, p, "je-alice", v.ID)[0].State == "stopped" && len(rankDevPods(t, v.ID)) == 2
	})
	if code, _ := peerAct(t, p, "je-alice", v.ID, "ps", "0", "stop"); code != http.StatusOK { // again: as asked already
		t.Fatalf("stop again: %d", code)
	}
	if jobNow(t, v.ID).Status.Phase != devpodv1alpha1.JobRunning {
		t.Fatal("stopping the ps ended the job")
	}
	// and started again
	if code, body := peerAct(t, p, "je-alice", v.ID, "ps", "0", "restart"); code != http.StatusOK {
		t.Fatalf("restart after stop: %d %s", code, body)
	}
	roundsUntil(t, p, "the ps is made a third time", func() bool { return peers(t, p, "je-alice", v.ID)[0].Restarts == 2 && len(rankDevPods(t, v.ID)) == 3 })
	setRank(t, ps, devpodv1alpha1.DevPodRunning, nil)

	// the master's replicas end: the job has, the ps is stopped with it
	setRank(t, w0, devpodv1alpha1.DevPodSucceeded, &zero)
	p.s.QueueRound(context.Background())
	if jobNow(t, v.ID).Status.Phase != devpodv1alpha1.JobRunning {
		t.Fatal("one of two master replicas ended the job")
	}
	setRank(t, w1, devpodv1alpha1.DevPodSucceeded, &zero)
	roundUntil(t, p, v.ID, devpodv1alpha1.JobSucceeded)
	ranksBecome(t, v.ID, 0)
	if code, _ := peerAct(t, p, "je-alice", v.ID, "ps", "0", "restart"); code != http.StatusConflict {
		t.Fatalf("restart after the job ended: %d", code)
	}

	// a master's replica failing fails the job, whatever the others do
	f := submitRoles(t, p, p.as("je-alice"), map[string]any{"yaml": rolesYAML()}, http.StatusCreated)
	roundUntil(t, p, f.ID, devpodv1alpha1.JobStarting)
	ranksBecome(t, f.ID, 3)
	setRank(t, "je-alice-"+f.ID+"-worker-1", devpodv1alpha1.DevPodFailed, &one)
	fj := roundUntil(t, p, f.ID, devpodv1alpha1.JobFailed)
	if fj.Status.Reason != "rank-failed" || fj.Status.Detail["rank"] != "2" {
		t.Fatalf("failed: %+v", fj.Status)
	}
}

// What a replica is told of its set is the job's to say: not the
// submitting shell's (one submitted from inside another set), nor is a
// client that asks to attach refused; each rank's output is read from its
// own role's container; roles that fit one at a time but never together
// are said to.
func TestJobOfRolesDetails(t *testing.T) {
	p, _ := queueRig(t, "jd2", "jd2-alice")
	alice := p.as("jd2-alice")
	yaml := strings.Replace(rolesYAML(), "        - name: dev\n          image: my/ps:1", "        - name: server\n          image: my/ps:1", 1)
	v := submitRoles(t, p, alice, map[string]any{"yaml": yaml, "attach": "stdin",
		"env": map[string]string{"ROLE": "theirs", "ROLE_INDEX": "9", "PS_ADDR": "elsewhere", "WORKER_ADDRS": "x", "MINE": "1"}}, http.StatusCreated)
	if j := jobNow(t, v.ID); j.Spec.Attach != "" {
		t.Fatalf("attached to: %q", j.Spec.Attach)
	}
	var asked []string // pod/container of each log opened
	var mu sync.Mutex
	p.s.PodLogs = func(_ context.Context, _, _, pod, container string, _ bool) (io.ReadCloser, error) {
		mu.Lock()
		asked = append(asked, pod+"/"+container)
		mu.Unlock()
		return io.NopCloser(strings.NewReader("out\n")), nil
	}
	roundUntil(t, p, v.ID, devpodv1alpha1.JobStarting)
	ranks := ranksBecome(t, v.ID, 3)
	for i := range ranks {
		d := &ranks[i]
		seen := map[string]int{}
		for _, e := range d.Spec.Pod.Spec.Containers[0].Env {
			seen[e.Name]++
		}
		e := envOf(t, d)
		wantRole := "worker"
		if strings.Contains(d.Name, "-ps-") {
			wantRole = "ps"
		}
		if e["ROLE"] != wantRole || seen["ROLE"] != 1 || e["PS_ADDR"] != "jd2-alice-"+v.ID+"-ps-0" || seen["PS_ADDR"] != 1 || e["ROLE_INDEX"] == "9" || e["MINE"] != "1" {
			t.Fatalf("%s is told %v (ROLE ×%d, PS_ADDR ×%d)", d.Name, e, seen["ROLE"], seen["PS_ADDR"])
		}
	}
	for r, want := range map[string]string{"0": "jd2-alice-" + v.ID + "-ps-0/server", "2": "jd2-alice-" + v.ID + "-worker-1/dev"} {
		rec := doJSON(t, p.s.HandleJobLogsForTest(), "GET", "/api/jobs/"+v.ID+"/logs?rank="+r, map[string]string{"id": v.ID}, alice, "")
		mu.Lock()
		got := slices.Contains(asked, want)
		mu.Unlock()
		if rec.Code != http.StatusOK || !got {
			t.Fatalf("rank %s's log: %d, opened %v, want %s", r, rec.Code, asked, want)
		}
	}
	// two roles of 8 cards on the one machine of 8: each alone, never both
	both := jobRole("a", "", "img", `["true"]`, "          resources:\n            limits: {nvidia.com/gpu: \"8\", cpu: \"1\"}\n") + "---\n" +
		jobRole("b", "", "img", `["true"]`, "          resources:\n            limits: {nvidia.com/gpu: \"8\", cpu: \"1\"}\n")
	n := submitRoles(t, p, alice, map[string]any{"yaml": both}, http.StatusCreated)
	roundsUntil(t, p, "the job is said never to fit", func() bool { return jobNow(t, n.ID).Status.Reason == "never" })
}

// A role that declines the shared home (spec.home: none) has ranks that
// decline it; the others' ranks do not.
func TestJobOfRolesHomeNone(t *testing.T) {
	p, _ := queueRig(t, "jh", "jh-alice")
	build := strings.Replace(jobRole("build", "", "my/base:1", `["sleep", "infinity"]`, psRole), "spec:\n", "spec:\n  home: none\n", 1)
	ci := jobRole("ci", "  annotations:\n    devpod.io/master: \"true\"\n", "my/ci:1", `["sh", "ci.sh"]`, psRole)
	v := submitRoles(t, p, p.as("jh-alice"), map[string]any{"yaml": build + "---\n" + ci}, http.StatusCreated)
	roundUntil(t, p, v.ID, devpodv1alpha1.JobStarting)
	ranksBecome(t, v.ID, 2)
	if got := p.get("jh-alice-" + v.ID + "-build-0").Spec.Home; got != devpodv1alpha1.HomeNone {
		t.Fatalf("the build rank's home %q, want none", got)
	}
	if got := p.get("jh-alice-" + v.ID + "-ci-0").Spec.Home; got != "" {
		t.Fatalf("the ci rank's home %q, want the cluster's", got)
	}
}
