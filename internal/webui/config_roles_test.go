// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// roleDoc: a document of a config of roles — role name, its image, and
// what stands under metadata (annotations) and under the container.
func roleDoc(name, image, meta, container string) string {
	return "apiVersion: devpod.io/v1alpha1\nkind: DevPod\nmetadata:\n  name: " + name + "\n" + meta +
		"spec:\n  owner: ${OWNER}\n  running: true\n  pod:\n    spec:\n      containers:\n        - name: dev\n          image: " + image + "\n" + container
}

const (
	fourReplicasMaster = "  annotations:\n    devpod.io/replicas: \"4\"\n    devpod.io/master: \"true\"\n"
	twoCards           = "          resources:\n            limits:\n              nvidia.com/gpu: \"2\"\n"
)

// A config of several documents is a config of roles: saved only if its
// roles hold, shown with them, and checked a document at a time.
func TestConfigOfRoles(t *testing.T) {
	setupSuite(t)
	s, sm := newServer(t)
	alice := forge(sm, "cr-alice", false)
	srv := httptest.NewServer(s.Routes())
	t.Cleanup(srv.Close)
	t.Cleanup(func() { cleanupConfigs(t) })
	save := func(id, content string, vars []map[string]any, want int) map[string]any {
		t.Helper()
		return apiCall(t, srv, "POST", "/api/configs", alice, jsonBody(map[string]any{"id": id, "title": id, "content": content, "variables": vars}), want)
	}
	two := roleDoc("ps", "my/ps:1", "", "") + "---\n" + roleDoc("worker", "my/train:2", fourReplicasMaster, twoCards)
	save("set", two, nil, http.StatusCreated)
	got := apiCall(t, srv, "GET", "/api/configs/cr-alice-set", alice, "", http.StatusOK)
	rs, _ := got["roles"].([]any)
	if len(rs) != 2 {
		t.Fatalf("roles: %+v", got["roles"])
	}
	ps, worker := rs[0].(map[string]any), rs[1].(map[string]any)
	if ps["name"] != "ps" || ps["replicas"] != float64(1) || ps["image"] != "my/ps:1" || ps["master"] != nil || ps["gpus"] != nil {
		t.Fatalf("ps: %+v", ps)
	}
	if worker["name"] != "worker" || worker["replicas"] != float64(4) || worker["master"] != true || worker["image"] != "my/train:2" || worker["gpus"] != float64(2) {
		t.Fatalf("worker: %+v", worker)
	}
	// the list says them too (without the text)
	list := apiCall(t, srv, "GET", "/api/configs", alice, "", http.StatusOK)
	if items := list["items"].([]any); len(items) != 1 || len(items[0].(map[string]any)["roles"].([]any)) != 2 {
		t.Fatalf("list: %+v", list)
	}
	// what does not hold is refused, naming the role
	for name, c := range map[string]struct{ content, says string }{
		"two masters": {roleDoc("a", "x", "  annotations:\n    devpod.io/master: \"true\"\n", "") + "---\n" + roleDoc("b", "x", "  annotations:\n    devpod.io/master: \"true\"\n", ""), `role "b"`},
		"twice":       {roleDoc("a", "x", "", "") + "---\n" + roleDoc("a", "x", "", ""), `named "a"`},
		"a long name": {roleDoc("a", "x", "", "") + "---\n" + roleDoc("thirteenchars", "x", "", ""), `"thirteenchars"`},
		"replicas":    {roleDoc("a", "x", "  annotations:\n    devpod.io/replicas: \"0\"\n", "") + "---\n" + roleDoc("b", "x", "", ""), `role "a"`},
	} {
		if msg, _ := save("bad", c.content, nil, http.StatusBadRequest)["message"].(string); !strings.Contains(msg, c.says) {
			t.Errorf("%s: %q", name, msg)
		}
	}
	// a role's name is written, not a variable the launch fills; nor is a config of roles pinned with NODE
	named := strings.Replace(roleDoc("a", "x", "", ""), "name: a", "name: ${NAME}", 1) + "---\n" + roleDoc("b", "x", "", "")
	if msg, _ := save("bad", named, nil, http.StatusBadRequest)["message"].(string); !strings.Contains(msg, "NAME") || !strings.Contains(msg, "document 1") {
		t.Errorf("a role named by a variable: %q", msg)
	}
	pinned := roleDoc("a", "x", "", "") + "---\n" + strings.Replace(roleDoc("b", "x", "", ""), "    spec:\n", "    spec:\n      nodeSelector: {kubernetes.io/hostname: \"${NODE}\"}\n", 1)
	if msg, _ := save("bad", pinned, nil, http.StatusBadRequest)["message"].(string); !strings.Contains(msg, "NODE") {
		t.Errorf("a config of roles with NODE: %q", msg)
	}
	// a variable where the replicas stand: read with an example of its type
	withVar := roleDoc("a", "x", "  annotations:\n    devpod.io/replicas: \"${N}\"\n", "") + "---\n" + roleDoc("b", "x", "", "")
	save("var", withVar, []map[string]any{{"name": "N", "type": "int"}}, http.StatusCreated)
	// changing a saved one's text is held to the same
	if msg, _ := apiCall(t, srv, "PATCH", "/api/configs/cr-alice-set", alice, jsonBody(map[string]any{"content": roleDoc("a", "x", "", "") + "---\n" + roleDoc("a", "x", "", "")}), http.StatusBadRequest)["message"].(string); !strings.Contains(msg, `named "a"`) {
		t.Fatalf("patch: %q", msg)
	}
	// one document: no roles, as before
	save("one", strings.Replace(roleDoc("x", "x", "", ""), "name: x", "name: ${NAME}", 1), nil, http.StatusCreated)
	if one := apiCall(t, srv, "GET", "/api/configs/cr-alice-one", alice, "", http.StatusOK); one["roles"] != nil {
		t.Fatalf("one document has roles: %+v", one["roles"])
	}

	// checked a document at a time: a problem says its role
	check := func(content string) []map[string]any {
		t.Helper()
		return problems(t, apiCall(t, srv, "POST", "/api/configs:check", alice, jsonBody(map[string]any{"content": content}), http.StatusOK))
	}
	if ps := check(two); len(ps) != 0 {
		t.Fatalf("a good one: %+v", ps)
	}
	bad := roleDoc("ps", "my/ps:1", "", "") + "---\n" + roleDoc("worker", "x", "", "          nonsense: true\n")
	if ps := check(bad); len(ps) != 1 || ps[0]["code"] != "BAD_YAML" || ps[0]["role"] != "worker" {
		t.Fatalf("a bad second document: %+v", ps)
	}
	if ps := check(roleDoc("a", "x", "", "") + "---\n" + roleDoc("a", "x", "", "")); len(ps) != 1 || ps[0]["code"] != "DUP_ROLE" {
		t.Fatalf("roles that do not hold: %+v", ps)
	}
	// the variables a launch fills are known to the check
	uses := roleDoc("ps", "x", "", "          env:\n            - {name: P, value: \"${PREFIX}-${ROLE}-${INDEX}-${COUNT}-${LEADER}-${NAME}\"}\n") + "---\n" + roleDoc("b", "x", "", "")
	if ps := check(uses); len(ps) != 0 {
		t.Fatalf("the launch's variables: %+v", ps)
	}
}
