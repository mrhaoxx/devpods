// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/access"
	"github.com/mrhaoxx/devpod/internal/webui"
)

// tokRig: a placeRig served whole (as a client reaches it), its users
// with User objects (a token is kept in its owner's), and a way to ask
// with a cookie or a token.
type tokRig struct {
	*placeRig
	srv *httptest.Server
}

func newTokRig(t *testing.T, prefix string, users ...string) *tokRig {
	p := newPlaceRig(t, prefix)
	ctx := context.Background()
	for _, name := range users {
		u := &devpodv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: name}}
		if err := k8sClient.Create(ctx, u); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = k8sClient.Delete(ctx, u) })
	}
	t.Cleanup(func() { cleanupDevPods(t) })
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	return &tokRig{p, srv}
}

// ask sends one request — auth a cookie, a token, or headers to set —
// and gives the status and the answer.
func (k *tokRig) ask(method, path string, auth any, body string) (int, map[string]any) {
	k.t.Helper()
	req, _ := http.NewRequest(method, k.srv.URL+path, strings.NewReader(body))
	switch a := auth.(type) {
	case *http.Cookie:
		req.AddCookie(a)
	case string:
		req.Header.Set("Authorization", "Bearer "+a)
	case map[string]string:
		for h, v := range a {
			req.Header.Set(h, v)
		}
	}
	resp, err := k.srv.Client().Do(req)
	if err != nil {
		k.t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	if out == nil {
		out = map[string]any{"raw": string(b)}
	}
	return resp.StatusCode, out
}

// want asks until the answer is status (the cache hears of a write a
// moment later) and gives it; the answer's code must be code when given.
func (k *tokRig) want(status int, code, method, path string, auth any, body string) map[string]any {
	k.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got, out := k.ask(method, path, auth, body)
		if got == status && (code == "" || out["code"] == code) {
			return out
		}
		if time.Now().After(deadline) {
			k.t.Fatalf("%s %s: %d %v — want %d %s", method, path, got, out, status, code)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// mint makes a token of user's with scopes and rules.
func (k *tokRig) mint(user string, scopes []string, rules ...devpodv1alpha1.AccessRule) (token, id string) {
	k.t.Helper()
	b, _ := json.Marshal(map[string]any{"name": "ci", "scopes": scopes, "rules": rules})
	out := k.want(http.StatusCreated, "", "POST", "/api/me/tokens", k.as(user), string(b))
	return out["token"].(string), out["info"].(map[string]any)["id"].(string)
}

func allowOn(match string, e devpodv1alpha1.AccessEffect) devpodv1alpha1.AccessRule {
	e.Allow = true
	return devpodv1alpha1.AccessRule{Match: match, Effect: e}
}

var devpodScopes = []string{"devpods:read", "devpods:create", "devpods:power", "devpods:update", "devpods:delete", "shell"}

func pinned(name, node string) string {
	return fmt.Sprintf(`{"name":%q,"image":"ubuntu:24.04","cpu":"2","memory":"4Gi","node":%q}`, name, node)
}

// A token with rules changes, saves, reaches the ports of and runs
// commands in only what it made itself: what its owner made without it —
// a DevPod, its ports, a job, a config — is out of its reach (each would
// do for it what its rules keep it from); what it made, it may.
func TestTokenRulesOnlyWhatItMade(t *testing.T) {
	k := newTokRig(t, "tw", "tw-alice")
	queueOn(k.s)
	hp, err := webui.NewHTTPProxy("{id}-{port}-devpod.apps.test", "", []byte("k3y"))
	if err != nil {
		t.Fatal(err)
	}
	k.s.HTTPProxy = hp
	sn, err := webui.NewSnapshots("reg.test/{user}/{name}:{tag}", "", 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	k.s.Snapshots = sn
	alice := k.as("tw-alice")
	k.want(http.StatusCreated, "", "POST", "/api/devpods", alice, `{"name":"mine","image":"ubuntu:24.04","cpu":"2","memory":"4Gi"}`)
	waitDevPod(t, "tw-alice-mine")
	id := k.want(http.StatusOK, "", "GET", "/api/devpods/tw-alice-mine/http", alice, "")["id"].(string)
	job := k.want(http.StatusCreated, "", "POST", "/api/jobs", alice, `{"from":{"devpod":"tw-alice-mine"},"nodes":1,"gpus":0,"cpus":1,"command":"true"}`)["id"].(string)
	k.want(http.StatusCreated, "", "POST", "/api/configs", alice, jsonBody(map[string]any{"id": "cfg", "title": "c", "content": configYAML}))
	tok, _ := k.mint("tw-alice", []string{"devpods:read", "devpods:create", "devpods:update", "snapshots:write", "http:write", "http:connect", "jobs:read", "jobs:write", "configs:read", "configs:write"},
		allowOn("", devpodv1alpha1.AccessEffect{}))
	ticket := func(port string) string {
		return jsonBody(map[string]string{"host": id + "-" + port + "-devpod.apps.test", "rd": "/"})
	}
	k.want(http.StatusOK, "", "GET", "/api/jobs/"+job, tok, "") // the token is known (the cache has it)
	for _, c := range []struct{ method, path, body string }{
		{"PUT", "/api/devpods/tw-alice-mine/http", `{"publicPorts":[8080]}`},
		{"POST", "/api/http/ticket", ticket("8080")},
		{"POST", "/api/devpods/tw-alice-mine/snapshots", `{"name":"env","tag":"v1"}`},
		{"POST", "/api/devpods/tw-alice-mine/rebuild-from-config", `{}`},
		{"DELETE", "/api/jobs/" + job, ""},
		{"POST", "/api/jobs/" + job + "/resubmit", `{}`},
		{"POST", "/api/jobs/" + job + "/peers/x/0/stop", ""},
		{"PATCH", "/api/configs/tw-alice-cfg", `{"title":"x"}`},
		{"DELETE", "/api/configs/tw-alice-cfg", ""},
	} {
		if got, out := k.ask(c.method, c.path, tok, c.body); got != http.StatusForbidden || out["code"] != "TOKEN_RULES" {
			t.Errorf("%s %s with the token: %d %v — want 403 TOKEN_RULES", c.method, c.path, got, out)
		}
	}
	// what it made itself, it may
	k.want(http.StatusCreated, "", "POST", "/api/configs", tok, jsonBody(map[string]any{"id": "own", "title": "o", "content": configYAML}))
	k.want(http.StatusOK, "", "PATCH", "/api/configs/tw-alice-own", tok, `{"title":"y"}`)
	k.want(http.StatusCreated, "", "POST", "/api/devpods", tok, `{"name":"made","image":"ubuntu:24.04","cpu":"2","memory":"4Gi"}`)
	waitDevPod(t, "tw-alice-made")
	k.want(http.StatusOK, "", "PUT", "/api/devpods/tw-alice-made/http", tok, `{"publicPorts":[8080]}`)
	// its owner, signed in: all of it, as ever
	k.want(http.StatusOK, "", "PUT", "/api/devpods/tw-alice-mine/http", alice, `{"publicPorts":[8080]}`)
}

// A token's rules say which machines what is made with it may be on: a
// DevPod pinned elsewhere is refused, one not pinned may go only there —
// and its owner, signed in, is not narrowed.
func TestTokenRulesMachines(t *testing.T) {
	k := newTokRig(t, "tr", "tr-alice")
	tok, id := k.mint("tr-alice", devpodScopes, allowOn("machine = "+k.n2, devpodv1alpha1.AccessEffect{}))

	// a machine its rules keep it off is not there for it, as one the
	// access rules keep its owner off is not for them
	k.want(http.StatusBadRequest, "BAD_REQUEST", "POST", "/api/devpods", tok, pinned("on1", k.n1))
	k.want(http.StatusCreated, "", "POST", "/api/devpods", tok, pinned("on2", k.n2))
	if dp := waitDevPod(t, "tr-alice-on2"); dp.Annotations[devpodv1alpha1.BoundTokenAnnotation] != id {
		t.Fatalf("what the token made does not say so: %v", dp.Annotations)
	}
	k.want(http.StatusCreated, "", "POST", "/api/devpods", tok, `{"name":"free","image":"ubuntu:24.04","cpu":"2","memory":"4Gi"}`)
	free := waitDevPod(t, "tr-alice-free")
	// placed by the console (pinned for this run) or left to the scheduler
	// with the machines it may have: n2 either way, never n1
	at := free.Spec.Pod.Spec.NodeSelector["kubernetes.io/hostname"]
	if in := free.Annotations[access.AnnAllowed]; at != k.n2 && in != k.n2 {
		t.Fatalf("not pinned, it is on %q and may run on %q — want only %s", at, in, k.n2)
	}
	// the owner themselves: anywhere
	k.want(http.StatusCreated, "", "POST", "/api/devpods", k.as("tr-alice"), pinned("mine", k.n1))
	if dp := waitDevPod(t, "tr-alice-mine"); dp.Annotations[devpodv1alpha1.BoundTokenAnnotation] != "" {
		t.Fatalf("the owner's own is bound: %v", dp.Annotations)
	}
}

// What a token made stays inside its rules whoever touches it later, for
// as long as the token is there; the token gone, it is its owner's.
func TestTokenRulesStay(t *testing.T) {
	k := newTokRig(t, "ts", "ts-alice")
	tok, id := k.mint("ts-alice", devpodScopes, allowOn("machine = "+k.n2, devpodv1alpha1.AccessEffect{}))
	k.want(http.StatusCreated, "", "POST", "/api/devpods", tok, pinned("ci", k.n2))
	waitDevPod(t, "ts-alice-ci")
	alice := k.as("ts-alice")
	move := fmt.Sprintf(`{"node":%q}`, k.n1)
	k.want(http.StatusForbidden, "ACL_DENIED", "PATCH", "/api/devpods/ts-alice-ci", alice, move)
	// its rules changed: at once what it made may go there
	b, _ := json.Marshal(map[string]any{"rules": []devpodv1alpha1.AccessRule{allowOn("", devpodv1alpha1.AccessEffect{})}})
	k.want(http.StatusOK, "", "PATCH", "/api/me/tokens/"+id, alice, string(b))
	k.want(http.StatusOK, "", "PATCH", "/api/devpods/ts-alice-ci", alice, move)
	// narrowed again, then revoked: released
	b, _ = json.Marshal(map[string]any{"rules": []devpodv1alpha1.AccessRule{allowOn("machine = "+k.n1, devpodv1alpha1.AccessEffect{})}})
	k.want(http.StatusOK, "", "PATCH", "/api/me/tokens/"+id, alice, string(b))
	back := fmt.Sprintf(`{"node":%q}`, k.n2)
	k.want(http.StatusForbidden, "ACL_DENIED", "PATCH", "/api/devpods/ts-alice-ci", alice, back)
	k.want(http.StatusNoContent, "", "DELETE", "/api/me/tokens/"+id, alice, "")
	k.want(http.StatusOK, "", "PATCH", "/api/devpods/ts-alice-ci", alice, back)
}

// The home and the privileges a token's rules leave out are refused.
func TestTokenRulesHomeAndPrivileges(t *testing.T) {
	k := newTokRig(t, "th", "th-alice")
	tok, _ := k.mint("th-alice", devpodScopes, allowOn("", devpodv1alpha1.AccessEffect{NoHome: true}))
	yaml := func(name, extra, sec string) string {
		y := fmt.Sprintf("apiVersion: devpod.io/v1alpha1\nkind: DevPod\nmetadata:\n  name: %s\nspec:\n  running: true\n%s  pod:\n    spec:\n      containers:\n      - name: main\n        image: ubuntu:24.04\n%s        resources:\n          limits: {cpu: \"2\", memory: 4Gi}\n", name, extra, sec)
		b, _ := json.Marshal(map[string]any{"yaml": y})
		return string(b)
	}
	k.want(http.StatusForbidden, "HOME_DENIED", "POST", "/api/devpods", tok, yaml("th-alice-home", "", ""))
	k.want(http.StatusForbidden, "PRIVILEGE_DENIED", "POST", "/api/devpods", tok, yaml("th-alice-priv", "  home: none\n", "        securityContext: {privileged: true}\n"))
	// what the baseline forbids beside: a host port, /proc unmasked, AppArmor unconfined by annotation
	k.want(http.StatusForbidden, "PRIVILEGE_DENIED", "POST", "/api/devpods", tok, yaml("th-alice-port", "  home: none\n", "        ports: [{containerPort: 80, hostPort: 18080}]\n"))
	k.want(http.StatusForbidden, "PRIVILEGE_DENIED", "POST", "/api/devpods", tok, yaml("th-alice-proc", "  home: none\n", "        securityContext: {procMount: Unmasked}\n"))
	aa, _ := json.Marshal(map[string]any{"yaml": "apiVersion: devpod.io/v1alpha1\nkind: DevPod\nmetadata:\n  name: th-alice-aa\nspec:\n  running: true\n  home: none\n  pod:\n    metadata:\n      annotations:\n        container.apparmor.security.beta.kubernetes.io/main: unconfined\n    spec:\n      containers:\n      - name: main\n        image: ubuntu:24.04\n        resources:\n          limits: {cpu: \"2\", memory: 4Gi}\n"})
	k.want(http.StatusForbidden, "PRIVILEGE_DENIED", "POST", "/api/devpods", tok, string(aa))
	k.want(http.StatusCreated, "", "POST", "/api/devpods", tok, yaml("th-alice-ok", "  home: none\n", ""))
	// nor by an edit of its YAML that asks for the home again, while it runs
	// (the Pod is remade with it, though its pod spec is as it was)
	waitDevPod(t, "th-alice-ok")
	text := k.want(http.StatusOK, "", "GET", "/api/devpods/th-alice-ok/yaml", tok, "")["yaml"].(string)
	if !strings.Contains(text, "  home: none\n") {
		t.Fatalf("its YAML says no home: %s", text)
	}
	b, _ := json.Marshal(map[string]string{"yaml": strings.Replace(text, "  home: none\n", "", 1)})
	k.want(http.StatusForbidden, "HOME_DENIED", "PUT", "/api/devpods/th-alice-ok/yaml", tok, string(b))
	if dp := waitDevPod(t, "th-alice-ok"); dp.Spec.Home != devpodv1alpha1.HomeNone {
		t.Fatalf("refused, and yet its home is %q", dp.Spec.Home)
	}
	// the owner, signed in: the home and privileges as their own rules say
	k.want(http.StatusCreated, "", "POST", "/api/devpods", k.as("th-alice"), yaml("th-alice-mine", "", "        securityContext: {privileged: true}\n"))
}

// A token with rules has no way round them: it changes and runs commands
// in only what it made, does not reach its owner's account, and dp inside
// what it made is bound as it is.
func TestTokenRulesNoWayRound(t *testing.T) {
	k := newTokRig(t, "tw", "tw-alice")
	alice := k.as("tw-alice")
	rule := allowOn("machine = "+k.n2, devpodv1alpha1.AccessEffect{})
	tok, id := k.mint("tw-alice", append([]string{"keys:read"}, devpodScopes...), rule)
	k.want(http.StatusCreated, "", "POST", "/api/devpods", alice, pinned("mine", k.n2))
	waitDevPod(t, "tw-alice-mine")
	k.want(http.StatusCreated, "", "POST", "/api/devpods", tok, pinned("ci", k.n2))
	waitDevPod(t, "tw-alice-ci")

	// the owner's own DevPod: stopped and started, not changed nor entered
	k.want(http.StatusOK, "", "PATCH", "/api/devpods/tw-alice-mine", tok, `{"running":false}`)
	k.want(http.StatusForbidden, "TOKEN_RULES", "PATCH", "/api/devpods/tw-alice-mine", tok, `{"image":"evil:1"}`)
	k.want(http.StatusForbidden, "TOKEN_RULES", "POST", "/api/devpods/tw-alice-mine/exec", tok, `{"argv":["true"]}`)
	// its own: changed
	k.want(http.StatusOK, "", "PATCH", "/api/devpods/tw-alice-ci", tok, `{"image":"ubuntu:22.04"}`)
	// the account
	k.want(http.StatusForbidden, "", "GET", "/api/me/tokens", tok, "")
	b, _ := json.Marshal(map[string]any{"name": "wide", "scopes": []string{"keys:write"}, "rules": []devpodv1alpha1.AccessRule{rule}})
	k.want(http.StatusBadRequest, "BAD_REQUEST", "POST", "/api/me/tokens", alice, string(b))

	// dp inside what it made: bound by the same rules (the console's CLI
	// says which token made the DevPod it was asked from)
	k.s.CLIKey = []byte("gateway-key")
	dp := map[string]string{"Authorization": "Bearer " + "gwk_gateway-key", "X-DevPod-User": "tw-alice",
		"X-DevPod-Origin": "/tw-alice-ci", "X-DevPod-Bound": id}
	k.want(http.StatusBadRequest, "BAD_REQUEST", "POST", "/api/devpods", dp, pinned("esc", k.n1))
	k.want(http.StatusForbidden, "TOKEN_RULES", "PUT", "/api/me/pubkeys", dp, `{"keys":[]}`)
	delete(dp, "X-DevPod-Bound") // from a DevPod no token made: the owner's
	k.want(http.StatusCreated, "", "POST", "/api/devpods", dp, pinned("own", k.n1))
}

// An admin's token with rules is bound by them.
func TestTokenRulesBindAdmin(t *testing.T) {
	k := newTokRig(t, "ta", "ta-root")
	k.s.Admins = map[string]bool{"ta-root": true}
	tok, _ := k.mint("ta-root", devpodScopes, allowOn("machine = "+k.n2, devpodv1alpha1.AccessEffect{}))
	k.want(http.StatusBadRequest, "BAD_REQUEST", "POST", "/api/devpods", tok, pinned("on1", k.n1))
	k.want(http.StatusCreated, "", "POST", "/api/devpods", tok, pinned("on2", k.n2))
}

// A job submitted with a token is the token's: its ranks go only where
// the rules let them, now and when the queue places them later.
// A token that may use machines only without the shared home submits a
// job of roles whose every role declines it: taken (the job is judged with
// its first role's home, as each role is with its own).
func TestTokenRulesNoHomeJobOfRoles(t *testing.T) {
	k := newTokRig(t, "tn", "tn-alice")
	queueOn(k.s)
	tok, _ := k.mint("tn-alice", []string{"jobs:read", "jobs:write"}, allowOn("", devpodv1alpha1.AccessEffect{NoHome: true}))
	noHome := func(doc string) string { return strings.Replace(doc, "spec:\n", "spec:\n  home: none\n", 1) }
	y := noHome(jobRole("ps", "  annotations:\n    devpod.io/master: \"true\"\n", "my/ps:1", `["sleep", "1"]`, psRole)) + "---\n" +
		noHome(jobRole("worker", "", "my/train:2", `["sleep", "1"]`, psRole))
	b, _ := json.Marshal(map[string]any{"yaml": y})
	k.want(http.StatusCreated, "", "POST", "/api/jobs", tok, string(b))
	// one that would mount the home is still refused, saying so
	b, _ = json.Marshal(map[string]any{"yaml": strings.Replace(y, "  home: none\n", "", 1)})
	if out := k.want(http.StatusForbidden, "HOME_DENIED", "POST", "/api/jobs", tok, string(b)); !strings.Contains(out["message"].(string), "spec.home") {
		t.Fatalf("refused saying %v", out["message"])
	}
}

func TestTokenRulesJobs(t *testing.T) {
	k := newTokRig(t, "tj", "tj-alice")
	queueOn(k.s)
	alice := k.as("tj-alice")
	k.want(http.StatusCreated, "", "POST", "/api/devpods", alice, createBody)
	waitDevPod(t, "tj-alice-dev1")
	body := `{"from":{"devpod":"tj-alice-dev1"},"nodes":1,"gpus":1,"cpus":4,"command":"python t.py"}`
	scopes := []string{"jobs:read", "jobs:write", "devpods:read"}
	// a token that may use only a machine no job runs on: it could never run
	no, _ := k.mint("tj-alice", scopes, allowOn("machine = "+k.n2, devpodv1alpha1.AccessEffect{}))
	if got, out := k.ask("POST", "/api/jobs", no, body); got < 400 {
		t.Fatalf("a job no machine of the token's could hold was taken: %d %v", got, out)
	}
	tok, id := k.mint("tj-alice", scopes, allowOn("machine = "+k.n1, devpodv1alpha1.AccessEffect{}))
	out := k.want(http.StatusCreated, "", "POST", "/api/jobs", tok, body)
	job := out["id"].(string)
	if j := jobNow(t, job); j.Annotations[devpodv1alpha1.BoundTokenAnnotation] != id {
		t.Fatalf("the job does not say which token made it: %v", j.Annotations)
	}
	// its rules narrowed before the queue places it: it is not placed
	b, _ := json.Marshal(map[string]any{"rules": []devpodv1alpha1.AccessRule{allowOn("machine = "+k.n2, devpodv1alpha1.AccessEffect{})}})
	k.want(http.StatusOK, "", "PATCH", "/api/me/tokens/"+id, alice, string(b))
	waitFor(t, func() bool { // the cache has the rules
		_, o := k.ask("POST", "/api/me/tokens:preview", alice, string(b))
		return o["clusters"] != nil
	})
	time.Sleep(300 * time.Millisecond)
	k.s.QueueRound(context.Background())
	if j := jobNow(t, job); j.Status.Phase != devpodv1alpha1.JobQueued && j.Status.Phase != "" {
		t.Fatalf("placed outside its token's rules: %s %+v", j.Status.Phase, j.Status.Ranks)
	}
	// widened again: placed, its rank bound as it is
	b, _ = json.Marshal(map[string]any{"rules": []devpodv1alpha1.AccessRule{allowOn("", devpodv1alpha1.AccessEffect{})}})
	k.want(http.StatusOK, "", "PATCH", "/api/me/tokens/"+id, alice, string(b))
	roundUntil(t, k.placeRig, job, devpodv1alpha1.JobStarting)
	ranks := rankDevPods(t, job)
	if len(ranks) != 1 || ranks[0].Annotations[devpodv1alpha1.BoundTokenAnnotation] != id {
		t.Fatalf("ranks %d, annotations %v — want one, bound by the token", len(ranks), ranks)
	}
}

// What rules would leave a token is shown machine by machine.
func TestTokenPreview(t *testing.T) {
	k := newTokRig(t, "tp", "tp-alice")
	b, _ := json.Marshal(map[string]any{"rules": []devpodv1alpha1.AccessRule{
		{Match: "machine = " + k.n1, Effect: devpodv1alpha1.AccessEffect{Allow: true, ReadOnly: true}},
		allowOn("machine = tp-*", devpodv1alpha1.AccessEffect{}),
	}})
	out := k.want(http.StatusOK, "", "POST", "/api/me/tokens:preview", k.as("tp-alice"), string(b))
	use := map[string]string{}
	for _, c := range out["clusters"].([]any) {
		for _, m := range c.(map[string]any)["machines"].([]any) {
			mm := m.(map[string]any)
			use[mm["name"].(string)] = mm["use"].(string)
		}
	}
	if use[k.n1] != "view" || use[k.n2] != "ok" {
		t.Fatalf("n1 %q n2 %q — want view, ok (all: %v)", use[k.n1], use[k.n2], use)
	}
	for name, u := range use {
		if !strings.HasPrefix(name, "tp-") && u != "no" {
			t.Errorf("%s: %q — want no (no rule holds)", name, u)
		}
	}
	// a rule naming a group the user is in: previewed as the token would
	// be judged (with the groups there are), not as naming no group
	ctx := context.Background()
	g := &devpodv1alpha1.UserGroup{ObjectMeta: metav1.ObjectMeta{Name: "tp-team"}, Spec: devpodv1alpha1.UserGroupSpec{Members: []string{"tp-alice"}}}
	if err := k8sClient.Create(ctx, g); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(ctx, g) })
	b, _ = json.Marshal(map[string]any{"rules": []devpodv1alpha1.AccessRule{allowOn("group = tp-team and machine = "+k.n2, devpodv1alpha1.AccessEffect{})}})
	waitFor(t, func() bool {
		out := k.want(http.StatusOK, "", "POST", "/api/me/tokens:preview", k.as("tp-alice"), string(b))
		for _, c := range out["clusters"].([]any) {
			for _, m := range c.(map[string]any)["machines"].([]any) {
				if mm := m.(map[string]any); mm["name"] == k.n2 && mm["use"] == "ok" {
					return true
				}
			}
		}
		return false
	})
	// a rule that cannot be read is said, by its place
	out = k.want(http.StatusOK, "", "POST", "/api/me/tokens:preview", k.as("tp-alice"), `{"rules":[{"match":"machine = a","effect":{"allow":true}},{"match":"where = x","effect":{"allow":true}}]}`)
	ps := out["problems"].([]any)
	if len(ps) != 1 || ps[0].(map[string]any)["rule"].(float64) != 1 {
		t.Fatalf("problems %v — want one, of the second rule", ps)
	}
	k.want(http.StatusBadRequest, "BAD_RULES", "POST", "/api/me/tokens", k.as("tp-alice"), `{"name":"x","scopes":["devpods:read"],"rules":[{"match":"where = x","effect":{"allow":true}}]}`)
}

// What is asked with a token is in its record — refused or not, with why
// — and its owner reads it.
func TestTokenRecord(t *testing.T) {
	k := newTokRig(t, "tc", "tc-alice", "tc-bob")
	st := &fakeAuditStore{}
	k.s.Audit = &webui.AuditDeps{Store: st, Objects: fakeObjects{}}
	alice := k.as("tc-alice")
	tok, id := k.mint("tc-alice", []string{"devpods:read", "devpods:create"}, allowOn("machine = "+k.n2, devpodv1alpha1.AccessEffect{}))
	k.want(http.StatusOK, "", "GET", "/api/devpods", tok, "")
	k.want(http.StatusOK, "", "GET", "/api/devpods", tok, "") // the same read within the minute: kept once
	k.want(http.StatusBadRequest, "BAD_REQUEST", "POST", "/api/devpods", tok, pinned("on1", k.n1))
	k.want(http.StatusForbidden, "SCOPE", "DELETE", "/api/devpods/tc-alice-x", tok, "")

	type row struct{ Action, Reason, Detail, Owner, Via string }
	var rows []row
	record := func(q string) []row {
		out := k.want(http.StatusOK, "", "GET", "/api/me/tokens/"+id+"/record"+q, alice, "")
		b, _ := json.Marshal(out["items"])
		var r []struct {
			Action, Reason, Detail, Owner, Via string
		}
		_ = json.Unmarshal(b, &r)
		rows = rows[:0]
		for _, x := range r {
			rows = append(rows, row(x))
		}
		return rows
	}
	waitFor(t, func() bool { return len(record("")) >= 4 })
	got := map[string]int{}
	for _, r := range record("") {
		got[r.Action+" "+r.Reason]++
		if r.Owner != "tc-alice" || (r.Action != "create" && r.Via != "token:"+id) {
			t.Errorf("row %+v: owner or via", r)
		}
	}
	want := map[string]int{"create ": 1, "use ": 1, "refused BAD_REQUEST": 1, "refused SCOPE": 1}
	for key, n := range want {
		if got[key] != n {
			t.Errorf("%q: %d rows, want %d (all: %v)", key, got[key], n, got)
		}
	}
	if r := record("?refused=1"); len(r) != 2 {
		t.Errorf("refused only: %d rows, want 2: %+v", len(r), r)
	}
	// the list says when it was last used and how often refused
	out := k.want(http.StatusOK, "", "GET", "/api/me/tokens", alice, "")
	item := out["items"].([]any)[0].(map[string]any)
	if item["lastUsed"] == nil || item["refused"].(float64) != 2 || len(item["rules"].([]any)) != 1 {
		t.Errorf("list item %v — want lastUsed, refused 2, its rule", item)
	}
	// another's token: nothing of it
	if out := k.want(http.StatusOK, "", "GET", "/api/me/tokens/"+id+"/record", k.as("tc-bob"), ""); len(out["items"].([]any)) != 0 {
		t.Errorf("bob reads alice's token's record: %v", out["items"])
	}
}
