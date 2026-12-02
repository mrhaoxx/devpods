// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// ruledRole: a document of a job of roles — replicas, cards, and what more
// its Pod's spec says (indented under spec:, e.g. an affinity).
func ruledRole(name string, replicas, cards int, master bool, spec string) string {
	meta := fmt.Sprintf("  annotations:\n    devpod.io/replicas: %q\n", fmt.Sprint(replicas))
	if master {
		meta += "    devpod.io/master: \"true\"\n"
	}
	res := "          resources:\n            limits: {cpu: \"2\"}\n"
	if cards > 0 {
		res = fmt.Sprintf("          resources:\n            limits: {nvidia.com/gpu: %q, cpu: \"8\"}\n", fmt.Sprint(cards))
	}
	return jobRole(name, meta, "my/x:1", `["sleep", "1"]`, res) + spec
}

// besideRole: required pod affinity (and, anti, anti-affinity) to the
// Pods of role, this job's (matchLabelKeys), on the same machine.
func besideRole(role string, antiTo string) string {
	s := "      affinity:\n        podAffinity:\n          requiredDuringSchedulingIgnoredDuringExecution:\n" +
		"          - labelSelector: {matchLabels: {devpod.io/job-role: " + role + "}}\n" +
		"            topologyKey: kubernetes.io/hostname\n            matchLabelKeys: [devpod.io/job]\n"
	if antiTo != "" {
		s += "        podAntiAffinity:\n          requiredDuringSchedulingIgnoredDuringExecution:\n" +
			"          - labelSelector: {matchLabels: {devpod.io/job-role: " + antiTo + "}}\n" +
			"            topologyKey: kubernetes.io/hostname\n            matchLabelKeys: [devpod.io/job]\n"
	}
	return s
}

// rulesRig: two reservable machines of 8 cards (n1, n2), the queue on.
func rulesRig(t *testing.T, prefix, user string) *placeRig {
	p, _ := queueRig(t, prefix, user)
	gpuMachine(t, p.n2)
	p.s.SetSimTTLForTest(-1)
	return p
}

// nodesOf: where each rank of job id is pinned, by role.
func nodesOf(t *testing.T, id string, n int) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, d := range ranksBecome(t, id, n) {
		out[d.Labels["devpod.io/job-role"]] = append(out[d.Labels["devpod.io/job-role"]], d.Spec.Pod.Spec.NodeSelector["kubernetes.io/hostname"])
	}
	return out
}

func TestRulesStoreBesidePrefill(t *testing.T) {
	p := rulesRig(t, "rb", "rb-alice")
	y := ruledRole("prefill", 1, 8, true, "") + "---\n" + ruledRole("store", 1, 0, false, besideRole("prefill", ""))
	v := submitRoles(t, p, p.as("rb-alice"), map[string]any{"yaml": y}, http.StatusCreated)
	roundUntil(t, p, v.ID, devpodv1alpha1.JobStarting)
	at := nodesOf(t, v.ID, 2)
	if at["store"][0] != at["prefill"][0] {
		t.Fatalf("store on %v, prefill on %v — want the same machine", at["store"], at["prefill"])
	}
}

func TestRulesOneStorePerMachine(t *testing.T) {
	p := rulesRig(t, "rs", "rs-alice")
	y := ruledRole("prefill", 2, 8, true, "") + "---\n" + ruledRole("store", 2, 0, false, besideRole("prefill", "store"))
	v := submitRoles(t, p, p.as("rs-alice"), map[string]any{"yaml": y}, http.StatusCreated)
	roundUntil(t, p, v.ID, devpodv1alpha1.JobStarting)
	at := nodesOf(t, v.ID, 4)
	if len(at["store"]) != 2 || at["store"][0] == at["store"][1] {
		t.Fatalf("stores on %v — want one on each machine (prefills on %v)", at["store"], at["prefill"])
	}
}

func TestRulesOnlyOwnPods(t *testing.T) {
	p := rulesRig(t, "ro", "ro-bob")
	p.create("ro-alice", http.StatusCreated)
	bob := submitRoles(t, p, p.as("ro-bob"), map[string]any{"yaml": ruledRole("prefill", 1, 8, true, "")}, http.StatusCreated)
	roundUntil(t, p, bob.ID, devpodv1alpha1.JobStarting)
	ranksBecome(t, bob.ID, 1)
	// alice's store names role prefill, not her job: bob's is not hers
	y := ruledRole("store", 1, 0, true, "      affinity:\n        podAffinity:\n          requiredDuringSchedulingIgnoredDuringExecution:\n"+
		"          - labelSelector: {matchLabels: {devpod.io/job-role: prefill}}\n            topologyKey: kubernetes.io/hostname\n")
	alice := submitRoles(t, p, p.as("ro-alice"), map[string]any{"yaml": y}, http.StatusCreated)
	var j devpodv1alpha1.Job
	waitFor(t, func() bool {
		p.s.QueueRound(t.Context())
		j = jobNow(t, alice.ID)
		return j.Status.Reason == "rules"
	})
	if j.Status.Phase != devpodv1alpha1.JobQueued || !strings.Contains(j.Status.Detail["scheduler"], "didn't match pod affinity rules") {
		t.Fatalf("alice's store: %s %q %v", j.Status.Phase, j.Status.Reason, j.Status.Detail)
	}
}

func TestRulesDependencyOrder(t *testing.T) {
	p := rulesRig(t, "rd", "rd-alice")
	y := ruledRole("gpu", 1, 8, true, besideRole("cpu", "")) + "---\n" + ruledRole("cpu", 1, 0, false, "")
	v := submitRoles(t, p, p.as("rd-alice"), map[string]any{"yaml": y}, http.StatusCreated)
	roundUntil(t, p, v.ID, devpodv1alpha1.JobStarting)
	at := nodesOf(t, v.ID, 2)
	if at["gpu"][0] != at["cpu"][0] {
		t.Fatalf("gpu on %v, cpu on %v — want the same machine", at["gpu"], at["cpu"])
	}
}

// Each store beside the prefill of its own number: paired by
// matchLabelKeys [devpod.io/job, devpod.io/role-index].
func TestRulesPairByRoleIndex(t *testing.T) {
	p := rulesRig(t, "ri", "ri-alice")
	pair := "      affinity:\n        podAffinity:\n          requiredDuringSchedulingIgnoredDuringExecution:\n" +
		"          - labelSelector: {matchLabels: {devpod.io/job-role: prefill}}\n" +
		"            topologyKey: kubernetes.io/hostname\n            matchLabelKeys: [devpod.io/job, devpod.io/role-index]\n"
	y := ruledRole("prefill", 2, 8, true, "") + "---\n" + ruledRole("store", 2, 0, false, pair)
	v := submitRoles(t, p, p.as("ri-alice"), map[string]any{"yaml": y}, http.StatusCreated)
	roundUntil(t, p, v.ID, devpodv1alpha1.JobStarting)
	at := map[string]string{}
	for _, d := range ranksBecome(t, v.ID, 4) {
		at[d.Labels["devpod.io/job-role"]+"-"+d.Annotations["devpod.io/job-role-index"]] = d.Spec.Pod.Spec.NodeSelector["kubernetes.io/hostname"]
	}
	if at["store-0"] != at["prefill-0"] || at["store-1"] != at["prefill-1"] || at["prefill-0"] == at["prefill-1"] {
		t.Fatalf("placed %v — want each store beside the prefill of its number", at)
	}
}

// A role naming one replica of another (devpod.io/role-index) is placed
// after it.
func TestRulesDependencyOrderOneReplica(t *testing.T) {
	p := rulesRig(t, "rr", "rr-alice")
	one := "      affinity:\n        podAffinity:\n          requiredDuringSchedulingIgnoredDuringExecution:\n" +
		"          - labelSelector: {matchLabels: {devpod.io/job-role: cpu, devpod.io/role-index: \"1\"}}\n" +
		"            topologyKey: kubernetes.io/hostname\n            matchLabelKeys: [devpod.io/job]\n"
	y := ruledRole("gpu", 1, 8, true, one) + "---\n" + ruledRole("cpu", 2, 0, false, "")
	v := submitRoles(t, p, p.as("rr-alice"), map[string]any{"yaml": y}, http.StatusCreated)
	roundUntil(t, p, v.ID, devpodv1alpha1.JobStarting)
	at := map[string]string{}
	for _, d := range ranksBecome(t, v.ID, 3) {
		at[d.Labels["devpod.io/job-role"]+"-"+d.Annotations["devpod.io/job-role-index"]] = d.Spec.Pod.Spec.NodeSelector["kubernetes.io/hostname"]
	}
	if at["gpu-0"] != at["cpu-1"] {
		t.Fatalf("placed %v — want gpu beside cpu-1", at)
	}
}

// A full machine's job at the cores the console gives by default (the
// machine's share for its cards) starts where a DaemonSet takes some
// cores: a rank asks Kubernetes what the others leave it.
func TestRulesDaemonSetCores(t *testing.T) {
	p := rulesRig(t, "rc", "rc-alice")
	for _, n := range []string{p.n1, p.n2} {
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "rc-ds-" + n, Namespace: "default"}, Spec: corev1.PodSpec{NodeName: n,
			Containers: []corev1.Container{{Name: "c", Image: "x", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")}}}}}}
		if err := k8sClient.Create(t.Context(), pod); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), pod) })
	}
	id := submit(t, p, "rc-alice", 1, 8, map[string]any{"cpus": nil})
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
}

// A job of roles whose later role the rules keep off every machine says
// which, in the scheduler's words.
func TestRulesDetailNamesTheRole(t *testing.T) {
	p := rulesRig(t, "rn", "rn-alice")
	nobody := "      affinity:\n        podAffinity:\n          requiredDuringSchedulingIgnoredDuringExecution:\n" +
		"          - labelSelector: {matchLabels: {nothing: here}}\n            topologyKey: kubernetes.io/hostname\n"
	y := ruledRole("gpu", 1, 8, true, "") + "---\n" + ruledRole("store", 1, 0, false, nobody)
	v := submitRoles(t, p, p.as("rn-alice"), map[string]any{"yaml": y}, http.StatusCreated)
	var j devpodv1alpha1.Job
	waitFor(t, func() bool {
		p.s.QueueRound(t.Context())
		j = jobNow(t, v.ID)
		return j.Status.Reason == "rules"
	})
	if d := j.Status.Detail["scheduler"]; !strings.HasPrefix(d, "store: ") || !strings.Contains(d, "didn't match pod affinity rules") {
		t.Fatalf("detail %q", d)
	}
}

func TestRulesWaitHoldsNoOne(t *testing.T) {
	p := rulesRig(t, "rw", "rw-alice")
	nobody := ruledRole("x", 1, 8, true, "      affinity:\n        podAffinity:\n          requiredDuringSchedulingIgnoredDuringExecution:\n"+
		"          - labelSelector: {matchLabels: {nothing: here}}\n            topologyKey: kubernetes.io/hostname\n")
	a := submitRoles(t, p, p.as("rw-alice"), map[string]any{"yaml": nobody}, http.StatusCreated)
	time.Sleep(10 * time.Millisecond)
	b := submit(t, p, "rw-alice", 1, 8, nil)
	roundUntil(t, p, b, devpodv1alpha1.JobStarting)
	if j := jobNow(t, a.ID); j.Status.Phase != devpodv1alpha1.JobQueued || j.Status.Reason != "rules" {
		t.Fatalf("the job whose rule nothing meets: %s %q", j.Status.Phase, j.Status.Reason)
	}
}

func TestRulesHostPortsOnTheHostNetwork(t *testing.T) {
	p := rulesRig(t, "rh", "rh-alice")
	port := "      hostNetwork: true\n      containers:\n        - name: dev\n          image: my/x:1\n          command: [\"sleep\", \"1\"]\n" +
		"          ports: [{containerPort: 8099}]\n          resources:\n            limits: {nvidia.com/gpu: \"2\", cpu: \"8\"}\n"
	doc := func(name string) string {
		return "apiVersion: devpod.io/v1alpha1\nkind: DevPod\nmetadata:\n  name: " + name + "\n  annotations:\n    devpod.io/master: \"true\"\nspec:\n  owner: ${OWNER}\n  pod:\n    spec:\n" + port
	}
	a := submitRoles(t, p, p.as("rh-alice"), map[string]any{"yaml": doc("a")}, http.StatusCreated)
	b := submitRoles(t, p, p.as("rh-alice"), map[string]any{"yaml": doc("b")}, http.StatusCreated)
	roundUntil(t, p, a.ID, devpodv1alpha1.JobStarting)
	roundUntil(t, p, b.ID, devpodv1alpha1.JobStarting)
	x, y := nodesOf(t, a.ID, 1)["a"], nodesOf(t, b.ID, 1)["b"]
	if x[0] == y[0] {
		t.Fatalf("both on %s — want different machines for the same host port", x[0])
	}
}

func TestRulesPreferred(t *testing.T) {
	p := rulesRig(t, "rp", "rp-alice")
	pref := "      affinity:\n        podAffinity:\n          preferredDuringSchedulingIgnoredDuringExecution:\n" +
		"          - weight: 100\n            podAffinityTerm:\n              labelSelector: {matchLabels: {devpod.io/job-role: prefill}}\n" +
		"              topologyKey: kubernetes.io/hostname\n              matchLabelKeys: [devpod.io/job]\n"
	// prefill takes 4 cards (both machines have room for the helper either way)
	y := ruledRole("prefill", 1, 4, true, "") + "---\n" + ruledRole("helper", 1, 0, false, pref)
	v := submitRoles(t, p, p.as("rp-alice"), map[string]any{"yaml": y}, http.StatusCreated)
	roundUntil(t, p, v.ID, devpodv1alpha1.JobStarting)
	at := nodesOf(t, v.ID, 2)
	if at["helper"][0] != at["prefill"][0] {
		t.Fatalf("helper on %v, prefill on %v — want it beside", at["helper"], at["prefill"])
	}
}
