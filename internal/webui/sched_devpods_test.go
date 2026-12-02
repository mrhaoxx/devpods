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
	"strconv"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/agent"
	"github.com/mrhaoxx/devpod/internal/gpures"
)

// yamlCreate: user creates a running DevPod from YAML (name, its spec's
// extra lines under pod.spec, its container's extra lines); the answer.
func yamlCreate(t *testing.T, p *placeRig, user, name, podExtra, containerExtra string) (int, string) {
	t.Helper()
	y := "apiVersion: devpod.io/v1alpha1\nkind: DevPod\nmetadata:\n  name: " + user + "-" + name + "\nspec:\n  running: true\n  pod:\n    spec:\n" + podExtra +
		"      containers:\n      - name: main\n        image: ubuntu:24.04\n" + containerExtra +
		"        resources:\n          limits: {cpu: \"1\", memory: 1Gi}\n"
	b, _ := json.Marshal(map[string]any{"yaml": y})
	rec := doJSON(t, p.s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, p.as(user), string(b))
	var e struct{ Code, Message string }
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	return rec.Code, e.Code + " " + e.Message
}

const port8099 = "        ports: [{containerPort: 8099, hostPort: 8099}]\n"

func pinTo(node string) string {
	return "      nodeSelector: {kubernetes.io/hostname: " + node + "}\n"
}

func affinityTo(sel string) string {
	return "      affinity:\n        podAffinity:\n          requiredDuringSchedulingIgnoredDuringExecution:\n" +
		"          - labelSelector: {matchLabels: {" + sel + "}}\n            topologyKey: kubernetes.io/hostname\n"
}

func TestHandPinnedJudged(t *testing.T) {
	p := newPlaceRig(t, "hp")
	t.Cleanup(func() { cleanupDevPods(t) })
	p.s.DefaultQuota.MaxDevPods = ptrInt32(50)
	p.s.SetSimTTLForTest(-1)
	if code, why := yamlCreate(t, p, "hp-alice", "a", pinTo(p.n1), port8099); code != http.StatusCreated {
		t.Fatalf("the first on its port: %d %s", code, why)
	}
	waitDevPod(t, "hp-alice-a")
	var code int
	var why string
	try := 0
	waitFor(t, func() bool { // the snapshot has the first a moment later
		try++
		code, why = yamlCreate(t, p, "hp-alice", fmt.Sprintf("b%d", try), pinTo(p.n1), port8099)
		return code != http.StatusCreated
	})
	if code != http.StatusConflict || !strings.HasPrefix(why, "SCHEDULING_RULES") || !strings.Contains(why, "ports") {
		t.Fatalf("the second on the same port and machine: %d %s", code, why)
	}
}

func TestQueuePlacesDevPodBeside(t *testing.T) {
	p := newPlaceRig(t, "qb")
	controllerSays(devpodv1alpha1.FeatureJobs+","+devpodv1alpha1.FeaturePodRules, "/home")
	queueOn(p.s)
	t.Cleanup(func() { cleanupDevPods(t) })
	p.s.SetSimTTLForTest(-1)
	if code, why := yamlCreate(t, p, "qb-alice", "srv", "", ""); code != http.StatusCreated {
		t.Fatalf("srv: %d %s", code, why)
	}
	var srv devpodv1alpha1.DevPod
	waitFor(t, func() bool {
		p.s.QueueRound(t.Context())
		srv = p.get("qb-alice-srv")
		return pinnedOf(&srv) != ""
	})
	if code, why := yamlCreate(t, p, "qb-alice", "side", affinityTo("devpod.io/devpod: qb-alice-srv"), ""); code != http.StatusCreated {
		t.Fatalf("side: %d %s", code, why)
	}
	var side devpodv1alpha1.DevPod
	waitFor(t, func() bool {
		p.s.QueueRound(t.Context())
		side = p.get("qb-alice-side")
		return pinnedOf(&side) != ""
	})
	if pinnedOf(&side) != pinnedOf(&srv) {
		t.Fatalf("side on %s, srv on %s", pinnedOf(&side), pinnedOf(&srv))
	}
}

func TestNamespaceRulesRefused(t *testing.T) {
	p, _ := queueRig(t, "nr", "nr-alice")
	t.Cleanup(func() { cleanupDevPods(t) })
	other := "      affinity:\n        podAffinity:\n          requiredDuringSchedulingIgnoredDuringExecution:\n" +
		"          - labelSelector: {matchLabels: {a: b}}\n            topologyKey: kubernetes.io/hostname\n            namespaces: [kube-system]\n"
	if code, why := yamlCreate(t, p, "nr-alice", "x", other, ""); code != http.StatusBadRequest || !strings.HasPrefix(why, "NAMESPACE_RULES") {
		t.Fatalf("create naming kube-system: %d %s", code, why)
	}
	doc := "apiVersion: devpod.io/v1alpha1\nkind: DevPod\nmetadata:\n  name: x\n  annotations:\n    devpod.io/master: \"true\"\nspec:\n  owner: ${OWNER}\n  pod:\n    spec:\n" + other +
		"      containers:\n        - name: dev\n          image: my/x:1\n          command: [\"sleep\", \"1\"]\n          resources:\n            limits: {cpu: \"2\"}\n"
	v := submitRoles(t, p, p.as("nr-alice"), map[string]any{"yaml": doc}, http.StatusBadRequest)
	if v.Code != "NAMESPACE_RULES" {
		t.Fatalf("job naming kube-system: %+v", v)
	}
	p.s.Admins = map[string]bool{"nr-root": true}
	b, _ := json.Marshal(map[string]any{"yaml": "apiVersion: devpod.io/v1alpha1\nkind: DevPod\nmetadata:\n  name: nr-root-x\nspec:\n  running: false\n  pod:\n    spec:\n" + other +
		"      containers:\n      - name: main\n        image: ubuntu:24.04\n"})
	rec := doJSON(t, p.s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, forge(p.sm, "nr-root", true), string(b))
	if rec.Code != http.StatusCreated {
		t.Fatalf("an admin's: %d %s", rec.Code, rec.Body)
	}
}

func TestControllerTooOld(t *testing.T) {
	p := newPlaceRig(t, "ct")
	t.Cleanup(func() {
		controllerSays(devpodv1alpha1.FeatureJobs+","+devpodv1alpha1.FeaturePodRules, "/home")
		cleanupDevPods(t)
	})
	controllerSays(devpodv1alpha1.FeatureJobs, "/home")
	var code int
	var why string
	waitFor(t, func() bool {
		code, why = yamlCreate(t, p, "ct-alice", "x", affinityTo("a: b"), "")
		return code == http.StatusConflict
	})
	if !strings.HasPrefix(why, "CONTROLLER_TOO_OLD") {
		t.Fatalf("pod affinity on a cluster whose controller lacks podrules: %d %s", code, why)
	}
	if code, why := yamlCreate(t, p, "ct-alice", "plain", "", ""); code != http.StatusCreated {
		t.Fatalf("a plain one: %d %s", code, why)
	}
}

func TestGroupLaunchOrder(t *testing.T) {
	p := newPlaceRig(t, "gl")
	controllerSays(devpodv1alpha1.FeatureJobs+","+devpodv1alpha1.FeaturePodRules, "/home")
	t.Cleanup(func() { cleanupDevPods(t) })
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	// a config of two documents (roles), the one naming the other first
	store := launchYAML("store", "1", affinityTo("app: gl-server"))
	server := strings.Replace(launchYAML("server", "1", ""), "  pod:\n    spec:\n", "  pod:\n    metadata:\n      labels: {app: gl-server}\n    spec:\n", 1)
	body := map[string]any{"content": store + "---\n" + server, "prefix": "g"}
	items := launchItems(t, apiCall(t, srv, "POST", "/api/configs:launch", p.as("gl-alice"), jsonBody(body), http.StatusOK))
	if len(items) != 2 || !items[0].OK || !items[1].OK {
		t.Fatalf("launch %+v", items)
	}
	rv := func(name string) int {
		dp := waitDevPod(t, name)
		n, _ := strconv.Atoi(dp.ResourceVersion)
		return n
	}
	if s, v := rv("gl-alice-g-store"), rv("gl-alice-g-server"); s < v {
		t.Fatalf("store made at %d, before the server it names (%d)", s, v)
	}
}

func TestUnjudgeableRefused(t *testing.T) {
	p, _ := queueRig(t, "uj", "uj-alice")
	t.Cleanup(func() { cleanupDevPods(t) })
	for name, extra := range map[string]string{
		"sched":  "      schedulerName: other\n",
		"claims": "      resourceClaims: [{name: gpu, resourceClaimName: c}]\n",
	} {
		if code, why := yamlCreate(t, p, "uj-alice", name, extra, ""); code != http.StatusBadRequest || !strings.HasPrefix(why, "UNJUDGEABLE") {
			t.Errorf("%s: %d %s", name, code, why)
		}
	}
	doc := "apiVersion: devpod.io/v1alpha1\nkind: DevPod\nmetadata:\n  name: x\n  annotations:\n    devpod.io/master: \"true\"\nspec:\n  owner: ${OWNER}\n  pod:\n    spec:\n      schedulerName: other\n" +
		"      containers:\n        - name: dev\n          image: my/x:1\n          command: [\"sleep\", \"1\"]\n          resources:\n            limits: {cpu: \"2\"}\n"
	if v := submitRoles(t, p, p.as("uj-alice"), map[string]any{"yaml": doc}, http.StatusBadRequest); v.Code != "UNJUDGEABLE" {
		t.Fatalf("a job with another scheduler: %+v", v)
	}
}

func ptrInt32(n int32) *int32 { return &n }

// A job of a partition with rules about other Pods starts only in a
// cluster whose controller narrows them (podrules): elsewhere they would
// see everyone's Pods.
func TestPartitionJobRulesWhereNarrowed(t *testing.T) {
	w := setupWorldWith(t, func(c string) agent.Info {
		caps := []string{agent.CapJobs}
		if c == "b" {
			caps = append(caps, agent.CapPodRules)
		}
		return agent.Info{Cluster: c, Capabilities: caps}
	})
	queueOn(w.s)
	w.s.SetSimTTLForTest(-1)
	w.s.DefaultQuota = devpodv1alpha1.UserQuota{MaxDevPods: ptr.To(int32(100)), Compute: corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse("1000"), corev1.ResourceMemory: resource.MustParse("4Ti")}}
	ctx := context.Background()
	// a machine of 8 cards in each cluster, both empty
	for _, m := range []struct {
		c    client.Client
		name string
	}{{w.a, "pr-a1"}, {w.b, "pr-b1"}} {
		n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: m.name, Labels: map[string]string{devpodv1alpha1.ReservableNodeLabel: "true"}}}
		if err := m.c.Create(ctx, n); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.c.Delete(context.Background(), n) })
		n.Status.Allocatable = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("192"), corev1.ResourceMemory: resource.MustParse("1Ti"),
			corev1.ResourcePods: resource.MustParse("110"), gpures.NVIDIA: resource.MustParse("8")}
		n.Status.Capacity = n.Status.Allocatable
		if err := m.c.Status().Update(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"a", "b"} {
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			var c devpodv1alpha1.Cluster
			if err := w.a.Get(ctx, types.NamespacedName{Name: name}, &c); err != nil {
				return err
			}
			c.Spec.Partitions = []string{"pr"}
			return w.a.Update(ctx, &c)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// a rule nothing can break: anti-affinity to Pods no one has
	anti := &corev1.Affinity{PodAntiAffinity: &corev1.PodAntiAffinity{RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{
		LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"nothing": "here"}}, TopologyKey: "kubernetes.io/hostname"}}}}
	src := &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: "pr-alice-dev1", Namespace: "devpods"}, Spec: devpodv1alpha1.DevPodSpec{Owner: "pr-alice",
		Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Affinity: anti, Containers: []corev1.Container{{Name: "dev", Image: "x"}}}}}}
	if err := w.a.Create(ctx, src); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.a.Delete(context.Background(), src) })
	var id string
	w.until("the job is had", func() bool {
		code, out, _ := w.call("pr-alice", "POST", "/api/clusters/a/jobs",
			`{"from":{"devpod":"pr-alice-dev1"},"partition":"pr","nodes":1,"gpus":4,"cpus":4,"command":"true"}`)
		if code == http.StatusCreated {
			id, _ = out["id"].(string)
		}
		return id != ""
	})
	var j devpodv1alpha1.Job
	w.until("it starts", func() bool {
		w.s.QueueRound(ctx)
		return w.a.Get(ctx, types.NamespacedName{Name: id}, &j) == nil && j.Status.Phase == devpodv1alpha1.JobStarting
	})
	if j.Status.Cluster != "b" {
		t.Fatalf("started in %q — want b, the cluster whose controller narrows its rules", j.Status.Cluster)
	}
}
