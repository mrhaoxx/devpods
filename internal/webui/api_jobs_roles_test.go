// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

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
