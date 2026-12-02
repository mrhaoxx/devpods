// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

func envValue(c corev1.Container, name string) (string, bool) {
	for i := len(c.Env) - 1; i >= 0; i-- { // the last of a name is the one that stands
		if c.Env[i].Name == name {
			return c.Env[i].Value, true
		}
	}
	return "", false
}

// A DevPod is given its cluster's environment when it is placed — as it
// is then: stopped and started after a change, it has the new one — and
// one that declines it has none.
func TestClusterEnvInDevPods(t *testing.T) {
	p := newPlaceRig(t, "ce")
	t.Cleanup(func() { cleanupDevPods(t) })
	p.s.ClusterEnv = []corev1.EnvVar{{Name: "MODELS", Value: "/models"}, {Name: "NIC", Value: "mlx5_0"}}
	p.create("ce-alice", http.StatusCreated)
	dp := p.get("ce-alice-dev1")
	c := dp.Spec.Pod.Spec.Containers[0]
	if v, _ := envValue(c, "MODELS"); v != "/models" {
		t.Fatalf("MODELS %q in %v", v, c.Env)
	}
	// declined on the form
	rec := doJSON(t, p.s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, p.as("ce-alice"),
		`{"name":"bare","image":"ubuntu:24.04","cpu":"2","memory":"4Gi","clusterEnv":"none"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create declining: %d %s", rec.Code, rec.Body)
	}
	bare := waitDevPod(t, "ce-alice-bare")
	if _, has := envValue(bare.Spec.Pod.Spec.Containers[0], "MODELS"); has || bare.Spec.ClusterEnv != "none" {
		t.Fatalf("declined, it has MODELS (clusterEnv %q): %v", bare.Spec.ClusterEnv, bare.Spec.Pod.Spec.Containers[0].Env)
	}
	// it takes the cluster's environment after all (its YAML edited while it
	// runs): it has it — its Pod is remade with it
	got := doJSON(t, p.s.HandleGetDevPodYAMLForTest(), "GET", "/api/devpods/ce-alice-bare/yaml", map[string]string{"name": "ce-alice-bare"}, p.as("ce-alice"), "")
	var y struct{ YAML string }
	if err := json.Unmarshal(got.Body.Bytes(), &y); err != nil || !strings.Contains(y.YAML, "  clusterEnv: none\n") {
		t.Fatalf("its YAML: %d %s", got.Code, got.Body)
	}
	b, _ := json.Marshal(map[string]string{"yaml": strings.Replace(y.YAML, "  clusterEnv: none\n", "", 1)})
	if rec := doJSON(t, p.s.HandlePutDevPodYAMLForTest(), "PUT", "/api/devpods/ce-alice-bare/yaml", map[string]string{"name": "ce-alice-bare"}, p.as("ce-alice"), string(b)); rec.Code != http.StatusOK {
		t.Fatalf("take the cluster's environment: %d %s", rec.Code, rec.Body)
	}
	waitFor(t, func() bool {
		_, has := envValue(p.get("ce-alice-bare").Spec.Pod.Spec.Containers[0], "MODELS")
		return has
	})
	// the cluster's environment changes: a running DevPod keeps what it has; started again, it has the new
	p.s.ClusterEnv = []corev1.EnvVar{{Name: "MODELS", Value: "/models-v2"}}
	p.patch("ce-alice", "ce-alice-dev1", `{"running":false}`, http.StatusOK)
	waitFor(t, func() bool { d := p.get("ce-alice-dev1"); return !d.Spec.Running })
	if v, _ := envValue(p.get("ce-alice-dev1").Spec.Pod.Spec.Containers[0], "MODELS"); v != "/models" {
		t.Fatalf("stopped only: MODELS %q — want it as it was", v)
	}
	p.patch("ce-alice", "ce-alice-dev1", `{"running":true}`, http.StatusOK)
	waitFor(t, func() bool { d := p.get("ce-alice-dev1"); return d.Spec.Running })
	c = p.get("ce-alice-dev1").Spec.Pod.Spec.Containers[0]
	if v, _ := envValue(c, "MODELS"); v != "/models-v2" {
		t.Fatalf("started again: MODELS %q in %v", v, c.Env)
	}
	if _, has := envValue(c, "NIC"); has {
		t.Fatalf("NIC, no longer the cluster's, is still there: %v", c.Env)
	}
}

// $(NAME) in what a DevPod mounts is its cluster's variable: the console
// says the variables on the DevPod for its controller, and judges the
// mount by the path it comes to — allowed where the rules give that path,
// refused where they do not, and refused as written where the DevPod
// declines the cluster's environment.
func TestClusterEnvInMounts(t *testing.T) {
	p := newPlaceRig(t, "cm")
	t.Cleanup(func() { cleanupDevPods(t) })
	p.s.ClusterEnv = []corev1.EnvVar{{Name: "MODEL_DIR", Value: "/mnt/models"}}
	setRules(t, devpodv1alpha1.AccessRule{Match: "user = cm-alice", Effect: devpodv1alpha1.AccessEffect{Allow: true, HostPaths: []devpodv1alpha1.HostPathGrant{{Path: "/mnt/models"}}}})
	yaml := func(name, extra, path string) string {
		y := fmt.Sprintf("apiVersion: devpod.io/v1alpha1\nkind: DevPod\nmetadata:\n  name: %s\nspec:\n  running: true\n%s  pod:\n    spec:\n      volumes:\n      - name: m\n        hostPath: {path: \"%s\"}\n      containers:\n      - name: main\n        image: ubuntu:24.04\n        volumeMounts:\n        - {name: m, mountPath: \"%s\", readOnly: true}\n        resources:\n          limits: {cpu: \"2\", memory: 4Gi}\n", name, extra, path, path)
		b, _ := json.Marshal(map[string]any{"yaml": y})
		return string(b)
	}
	create := func(body string) (int, string) {
		var rec *httptest.ResponseRecorder
		waitFor(t, func() bool { // the rules reach the cache a moment later
			rec = doJSON(t, p.s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, p.as("cm-alice"), body)
			return rec.Code != http.StatusInternalServerError
		})
		var e struct{ Code string }
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
		return rec.Code, e.Code
	}
	waitFor(t, func() bool {
		code, _ := create(yaml("cm-alice-other", "", "/etc"))
		return code == http.StatusForbidden
	})
	if code, why := create(yaml("cm-alice-models", "", "$(MODEL_DIR)")); code != http.StatusCreated {
		t.Fatalf("mounting $(MODEL_DIR), which the rules give: %d %s", code, why)
	}
	dp := waitDevPod(t, "cm-alice-models")
	if got := dp.Annotations["devpod.io/cluster-vars"]; got != `{"MODEL_DIR":"/mnt/models"}` {
		t.Errorf("the cluster's variables on the DevPod: %q", got)
	}
	if got := dp.Spec.Pod.Spec.Volumes[0].HostPath.Path; got != "$(MODEL_DIR)" {
		t.Errorf("its own spec: host path %q — want it as written", got)
	}
	// declined: nothing fills it in, and as written it is no path the rules give
	if code, why := create(yaml("cm-alice-bare", "  clusterEnv: none\n", "$(MODEL_DIR)")); code != http.StatusForbidden || why != "PRIVILEGE_DENIED" {
		t.Fatalf("declining the cluster's environment and mounting $(MODEL_DIR): %d %s — want 403 PRIVILEGE_DENIED", code, why)
	}
}

// With the queue on a DevPod starts out of the line: it is given its
// cluster's environment there too.
func TestClusterEnvStartedByTheQueue(t *testing.T) {
	p := newPlaceRig(t, "cq")
	t.Cleanup(func() { cleanupDevPods(t) })
	queueOn(p.s)
	p.s.ClusterEnv = []corev1.EnvVar{{Name: "MODELS", Value: "/models"}}
	rec := doJSON(t, p.s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, p.as("cq-alice"), createBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	waitDevPod(t, "cq-alice-dev1")
	waitFor(t, func() bool {
		p.s.QueueRound(context.Background())
		return p.get("cq-alice-dev1").Spec.Running
	})
	c := p.get("cq-alice-dev1").Spec.Pod.Spec.Containers[0]
	if v, _ := envValue(c, "MODELS"); v != "/models" {
		t.Fatalf("started by the queue: MODELS %q in %v", v, c.Env)
	}
}

// A job's ranks are given the environment of the cluster they run in,
// under everything the job says itself; what the DevPod it is made from
// was given of its cluster is not carried along; a job may decline it.
func TestClusterEnvInJobs(t *testing.T) {
	p := newPlaceRig(t, "cj")
	t.Cleanup(func() { cleanupDevPods(t) })
	queueOn(p.s)
	p.s.ClusterEnv = []corev1.EnvVar{{Name: "MODELS", Value: "/old"}, {Name: "NIC", Value: "mlx5_0"}}
	p.create("cj-alice", http.StatusCreated) // made with MODELS=/old in it
	p.s.ClusterEnv = []corev1.EnvVar{{Name: "MODELS", Value: "/new"}, {Name: "NIC", Value: "mlx5_0"}}

	rank0 := func(id string) corev1.Container {
		t.Helper()
		for i := 0; i < 60; i++ {
			p.s.QueueRound(context.Background())
			if jobNow(t, id).Status.Phase == devpodv1alpha1.JobStarting {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if j := jobNow(t, id); j.Status.Phase != devpodv1alpha1.JobStarting {
			t.Fatalf("job %s: %+v", j.Status.Phase, j.Status)
		}
		var ranks []devpodv1alpha1.DevPod
		for i := 0; i < 50 && len(ranks) != 1; i++ {
			time.Sleep(100 * time.Millisecond)
			ranks = rankDevPods(t, id)
		}
		if len(ranks) != 1 {
			j := jobNow(t, id)
			t.Fatalf("ranks %d; job %s %+v", len(ranks), j.Status.Phase, j.Status)
		}
		return ranks[0].Spec.Pod.Spec.Containers[0]
	}
	id := submit(t, p, "cj-alice", 1, 1, map[string]any{"env": map[string]string{"NIC": "eth9"}})
	c := rank0(id)
	if v, _ := envValue(c, "MODELS"); v != "/new" {
		t.Errorf("MODELS %q — want the cluster's as it is now, not what the DevPod was given: %v", v, c.Env)
	}
	if v, _ := envValue(c, "NIC"); v != "eth9" {
		t.Errorf("NIC %q — want the job's own", v)
	}
	if v, _ := envValue(c, "RANK"); v != "0" {
		t.Errorf("RANK %q", v)
	}
	if rec := doJSON(t, p.s.HandleCancelJobForTest(), "DELETE", "/api/jobs/"+id, map[string]string{"id": id}, p.as("cj-alice"), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("cancel: %d %s", rec.Code, rec.Body)
	}
	waitFor(t, func() bool { p.s.QueueRound(context.Background()); return len(rankDevPods(t, id)) == 0 })
	id = submit(t, p, "cj-alice", 1, 1, map[string]any{"clusterEnv": "none"})
	if _, has := envValue(rank0(id), "MODELS"); has {
		t.Errorf("declined, the rank has MODELS")
	}
}

// A role that declines the cluster's environment is judged as its ranks
// will be made: its $(NAME) mounts stay as written (not absolute), so the
// job is refused — not taken for ranks that could never start.
func TestClusterEnvRoleDeclinedJudgedAsWritten(t *testing.T) {
	p, _ := queueRig(t, "cr", "cr-alice")
	p.s.ClusterEnv = []corev1.EnvVar{{Name: "MODEL_DIR", Value: "/mnt/models"}}
	setRules(t, devpodv1alpha1.AccessRule{Match: "user = cr-alice", Effect: devpodv1alpha1.AccessEffect{Allow: true, HostPaths: []devpodv1alpha1.HostPathGrant{{Path: "/mnt/models"}}}})
	role := func(name, meta, extraSpec string) string {
		return "apiVersion: devpod.io/v1alpha1\nkind: DevPod\nmetadata:\n  name: " + name + "\n" + meta + "spec:\n  owner: ${OWNER}\n" + extraSpec +
			"  pod:\n    spec:\n      volumes:\n      - name: m\n        hostPath: {path: \"$(MODEL_DIR)\"}\n      containers:\n        - name: dev\n          image: my/x:1\n" +
			"          command: [\"sleep\", \"1\"]\n          volumeMounts:\n          - {name: m, mountPath: /models, readOnly: true}\n          resources:\n            limits: {cpu: \"2\"}\n"
	}
	master := "  annotations:\n    devpod.io/master: \"true\"\n"
	// both take the cluster's environment: taken
	waitFor(t, func() bool { // the rules reach the cache a moment later
		v := submitRoles(t, p, p.as("cr-alice"), map[string]any{"yaml": role("a", master, "") + "---\n" + role("b", "", "")}, 0)
		return v.status == http.StatusCreated
	})
	// the second declines it: refused, saying the path is not one
	v := submitRoles(t, p, p.as("cr-alice"), map[string]any{"yaml": role("a", master, "") + "---\n" + role("b", "", "  clusterEnv: none\n")}, 0)
	if v.status != http.StatusForbidden || !strings.Contains(v.Message, "$(MODEL_DIR)") {
		t.Fatalf("a role declining the cluster's environment, mounting $(MODEL_DIR): %d %s %s", v.status, v.Code, v.Message)
	}
}
