// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// A config of roles is launched under a prefix: one DevPod for each
// replica of each role, named <user>-<prefix>-<role>[-<i>], from its
// role's document, each told of itself and its peers — all checked
// before any is made.
func TestLaunchRoles(t *testing.T) {
	setupSuite(t)
	s, sm := newServer(t)
	ctx := context.Background()
	user := &devpodv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: "lr-bob"}}
	if err := k8sClient.Create(ctx, user); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(ctx, user); cleanupDevPods(t); cleanupConfigs(t) })
	bob := forge(sm, "lr-bob", false)
	srv := httptest.NewServer(s.Routes())
	t.Cleanup(srv.Close)
	call := func(method, path, body string, want int) map[string]any {
		t.Helper()
		return apiCall(t, srv, method, path, bob, body, want)
	}
	save := func(id, content string) {
		t.Helper()
		call("POST", "/api/configs", jsonBody(map[string]any{"id": id, "title": id, "content": content}), http.StatusCreated)
	}
	launch := func(id string, req map[string]any, want int) (map[string]any, []launchItem) {
		t.Helper()
		out := call("POST", "/api/configs/lr-bob-"+id+"/launch", jsonBody(req), want)
		return out, launchItems(t, out)
	}
	get := func(name string) *devpodv1alpha1.DevPod {
		t.Helper()
		var dp devpodv1alpha1.DevPod
		if err := k8sManager.GetAPIReader().Get(ctx, types.NamespacedName{Name: name, Namespace: "devpods"}, &dp); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return &dp
	}
	env := func(dp *devpodv1alpha1.DevPod) map[string]string {
		m := map[string]string{}
		for _, e := range dp.Spec.Pod.Spec.Containers[0].Env {
			if _, twice := m[e.Name]; twice {
				t.Fatalf("%s: %s is there twice", dp.Name, e.Name)
			}
			m[e.Name] = e.Value
		}
		return m
	}
	small := "          resources:\n            limits: {cpu: \"1\", memory: 1Gi}\n"
	two := roleDoc("ps", "my/ps:1", "", small+"          env:\n            - {name: ROLE, value: mine}\n            - {name: PS_URL, value: \"grpc://$(PS_ADDR):2222\"}\n            - {name: WHO, value: \"${ROLE}/${INDEX}/${COUNT} of ${PREFIX} led by ${LEADER} as ${NAME}\"}\n") +
		"---\n" + roleDoc("worker", "my/train:${TAG:-2}", "  annotations:\n    devpod.io/replicas: \"2\"\n    devpod.io/master: \"true\"\n", small)
	save("set", two)

	t.Run("what a request may not say", func(t *testing.T) {
		for name, req := range map[string]map[string]any{
			"no prefix":      {},
			"a count":        {"prefix": "exp", "count": 2},
			"nodes":          {"prefix": "exp", "nodes": []string{"n1"}},
			"a bad prefix":   {"prefix": "Exp_1"},
			"NAME given":     {"prefix": "exp", "vars": map[string]string{"NAME": "x"}},
			"ROLE given":     {"prefix": "exp", "vars": map[string]string{"ROLE": "x"}},
			"PREFIX given":   {"prefix": "exp", "vars": map[string]string{"PREFIX": "x"}},
			"INDEX given":    {"prefix": "exp", "vars": map[string]string{"INDEX": "1"}},
			"not a variable": {"prefix": "exp", "vars": map[string]string{"NOPE": "1"}},
		} {
			if out, _ := launch("set", req, http.StatusBadRequest); out["message"] == "" {
				t.Errorf("%s: %+v", name, out)
			}
		}
		if out, _ := launch("set", map[string]any{}, http.StatusBadRequest); out["code"] != "BAD_VARIABLES" || !strings.Contains(out["message"].(string), "PREFIX") {
			t.Fatalf("no prefix: %+v", out)
		}
	})

	t.Run("a dry run shows each one's YAML and creates nothing", func(t *testing.T) {
		out, items := launch("set", map[string]any{"prefix": "exp", "dryRun": true}, http.StatusOK)
		if len(items) != 3 || out["group"] != "lr-bob-exp" {
			t.Fatalf("%+v", out)
		}
		for i, want := range []string{"lr-bob-exp-ps", "lr-bob-exp-worker-0", "lr-bob-exp-worker-1"} {
			if items[i].Name != want || !items[i].OK || !strings.Contains(items[i].YAML, "name: "+want) || devpodExists(t, want) {
				t.Fatalf("item %d: %+v", i, items[i])
			}
		}
		if !strings.Contains(items[1].YAML, "my/train:2") || !strings.Contains(items[0].YAML, "my/ps:1") {
			t.Fatalf("each from its own document: %q", items[1].YAML)
		}
	})

	t.Run("launched: names, group, documents, and what each is told", func(t *testing.T) {
		_, items := launch("set", map[string]any{"prefix": "exp", "vars": map[string]string{"TAG": "9"}}, http.StatusOK)
		if len(items) != 3 {
			t.Fatalf("%+v", items)
		}
		for _, it := range items {
			if !it.OK {
				t.Fatalf("%+v", it)
			}
			waitDevPod(t, it.Name)
		}
		ps, w1 := get("lr-bob-exp-ps"), get("lr-bob-exp-worker-1")
		if ps.Spec.Pod.Spec.Containers[0].Image != "my/ps:1" || w1.Spec.Pod.Spec.Containers[0].Image != "my/train:9" || w1.Spec.Owner != "lr-bob" {
			t.Fatalf("images: %s %s", ps.Spec.Pod.Spec.Containers[0].Image, w1.Spec.Pod.Spec.Containers[0].Image)
		}
		for _, dp := range []*devpodv1alpha1.DevPod{ps, w1} {
			if dp.Labels["devpod.io/group"] != "lr-bob-exp" || dp.Labels["devpod.io/config"] != "lr-bob-set" || dp.Annotations["devpod.io/config-prefix"] != "exp" {
				t.Fatalf("%s: %v %v", dp.Name, dp.Labels, dp.Annotations)
			}
		}
		if ps.Annotations["devpod.io/config-role"] != "ps" || w1.Annotations["devpod.io/config-role"] != "worker" {
			t.Fatalf("roles: %v %v", ps.Annotations, w1.Annotations)
		}
		want := map[string]string{
			"ROLE": "worker", "ROLE_INDEX": "1", "ROLE_SIZE": "2", "ROLES": "ps,worker", "DEVPOD_PREFIX": "exp",
			"PS_ADDR": "lr-bob-exp-ps", "PS_ADDRS": "lr-bob-exp-ps", "PS_SIZE": "1",
			"WORKER_ADDR": "lr-bob-exp-worker-0", "WORKER_ADDRS": "lr-bob-exp-worker-0,lr-bob-exp-worker-1", "WORKER_SIZE": "2",
		}
		got := env(w1)
		for k, v := range want {
			if got[k] != v {
				t.Errorf("worker-1's %s = %q, want %q", k, got[k], v)
			}
		}
		// what it is told comes before what its document says: $(PS_ADDR) there is filled in by Kubernetes
		at := map[string]int{}
		for i, e := range ps.Spec.Pod.Spec.Containers[0].Env {
			at[e.Name] = i
		}
		if at["PS_ADDR"] > at["PS_URL"] {
			t.Fatalf("PS_ADDR comes after the PS_URL that uses it: %v", ps.Spec.Pod.Spec.Containers[0].Env)
		}
		// what the document says itself stands, once; its variables are the replica's
		pe := env(ps)
		if pe["ROLE"] != "mine" || pe["ROLE_INDEX"] != "0" || pe["WHO"] != "ps/0/1 of exp led by lr-bob-exp-ps as lr-bob-exp-ps" {
			t.Fatalf("ps: %v", pe)
		}

		// the group is taken now
		if _, items := launch("set", map[string]any{"prefix": "exp"}, http.StatusUnprocessableEntity); len(items) != 3 || items[0].Code != "GROUP_TAKEN" {
			t.Fatalf("again: %+v", items)
		}

		// rebuilt from its own role's document, with the prefix and peers it had
		call("PATCH", "/api/configs/lr-bob-set", jsonBody(map[string]any{"content": strings.Replace(two, "my/train:${TAG:-2}", "my/train:${TAG:-2}-new", 1)}), http.StatusOK)
		call("POST", "/api/devpods/lr-bob-exp-worker-1/rebuild-from-config", "{}", http.StatusOK)
		waitFor(t, func() bool { return get("lr-bob-exp-worker-1").Spec.Pod.Spec.Containers[0].Image == "my/train:9-new" })
		again := env(get("lr-bob-exp-worker-1"))
		for k, v := range want {
			if again[k] != v {
				t.Errorf("after the rebuild, %s = %q, want %q", k, again[k], v)
			}
		}
		// a role that is gone from the config cannot be rebuilt
		call("PATCH", "/api/configs/lr-bob-set", jsonBody(map[string]any{"content": roleDoc("worker", "x", "", small) + "---\n" + roleDoc("other", "x", "", small)}), http.StatusOK)
		if out := call("POST", "/api/devpods/lr-bob-exp-ps/rebuild-from-config", "{}", http.StatusConflict); !strings.Contains(out["message"].(string), `"ps"`) {
			t.Fatalf("a role gone: %+v", out)
		}
	})

	cleanupDevPods(t) // the quota is 5 DevPods: those launched above are let go

	t.Run("none is made when one cannot be", func(t *testing.T) {
		// the default quota is 8 CPUs: 2 + 3×3 do not fit
		big := "          resources:\n            limits: {cpu: \"3\", memory: 1Gi}\n"
		save("big", roleDoc("a", "x", "", small)+"---\n"+roleDoc("b", "x", "  annotations:\n    devpod.io/replicas: \"3\"\n", big))
		_, items := launch("big", map[string]any{"prefix": "q"}, http.StatusUnprocessableEntity)
		if len(items) != 4 || items[3].OK || items[3].Code != "QUOTA_EXCEEDED" {
			t.Fatalf("%+v", items)
		}
		for _, it := range items {
			if devpodExists(t, it.Name) {
				t.Fatalf("%s was created", it.Name)
			}
		}
	})

	t.Run("too many, and names too long", func(t *testing.T) {
		save("many", roleDoc("a", "x", "  annotations:\n    devpod.io/replicas: \"20\"\n", small)+"---\n"+roleDoc("b", "x", "  annotations:\n    devpod.io/replicas: \"13\"\n", small))
		if out, _ := launch("many", map[string]any{"prefix": "q"}, http.StatusBadRequest); !strings.Contains(out["message"].(string), "32") {
			t.Fatalf("33 of them: %+v", out)
		}
		// lr-bob- (7) + prefix + -twelve-chars (13) + -0 (2): the prefix may have 18
		save("long", roleDoc("a", "x", "", small)+"---\n"+roleDoc("twelve-chars", "x", "  annotations:\n    devpod.io/replicas: \"2\"\n", small))
		out, _ := launch("long", map[string]any{"prefix": strings.Repeat("p", 19)}, http.StatusBadRequest)
		if msg := out["message"].(string); !strings.Contains(msg, `"twelve-chars"`) || !strings.Contains(msg, "18") {
			t.Fatalf("a long prefix: %+v", out)
		}
		if _, items := launch("long", map[string]any{"prefix": strings.Repeat("p", 18), "dryRun": true}, http.StatusOK); len(items) != 3 || len(items[2].Name) != 40 {
			t.Fatalf("the longest that fits: %+v", items)
		}
	})

	t.Run("one document is launched as before", func(t *testing.T) {
		save("one", launchYAML("${NAME}", "1", ""))
		if _, items := launch("one", map[string]any{"vars": map[string]string{"NAME": "solo"}, "dryRun": true}, http.StatusOK); len(items) != 1 || items[0].Name != "lr-bob-solo" {
			t.Fatalf("%+v", items)
		}
		if out, _ := launch("one", map[string]any{"prefix": "p", "vars": map[string]string{"NAME": "solo"}}, http.StatusBadRequest); !strings.Contains(out["message"].(string), "prefix") {
			t.Fatalf("a prefix for one document: %+v", out)
		}
	})
}
