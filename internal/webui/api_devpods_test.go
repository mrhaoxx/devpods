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
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/render"
	"github.com/mrhaoxx/devpod/internal/webui"
)

// kubeletLike: a node of envtest as a kubelet and the node lifecycle
// controller would have it — labelled with its hostname, Ready, not
// tainted not-ready, taking Pods.
func kubeletLike(n *corev1.Node) *corev1.Node {
	n = n.DeepCopy()
	if n.Labels == nil {
		n.Labels = map[string]string{}
	}
	if _, ok := n.Labels["kubernetes.io/hostname"]; !ok {
		n.Labels["kubernetes.io/hostname"] = n.Name // as the kubelet labels it
	}
	n.Spec.Taints = slices.DeleteFunc(n.Spec.Taints, func(t corev1.Taint) bool {
		return t.Key == corev1.TaintNodeNotReady || t.Key == corev1.TaintNodeUnreachable
	})
	if !slices.ContainsFunc(n.Status.Conditions, func(c corev1.NodeCondition) bool { return c.Type == corev1.NodeReady }) {
		n.Status.Conditions = append(n.Status.Conditions, corev1.NodeCondition{Type: corev1.NodeReady, Status: corev1.ConditionTrue})
	}
	for _, rl := range []*corev1.ResourceList{&n.Status.Allocatable, &n.Status.Capacity} {
		if *rl == nil {
			*rl = corev1.ResourceList{}
		}
		if _, ok := (*rl)[corev1.ResourcePods]; !ok {
			(*rl)[corev1.ResourcePods] = resource.MustParse("110")
		}
		if _, ok := (*rl)[corev1.ResourceMemory]; !ok {
			(*rl)[corev1.ResourceMemory] = resource.MustParse("1Ti")
		}
	}
	return n
}

func newServer(t *testing.T) (*webui.Server, *webui.SessionManager) {
	t.Helper()
	sm := webui.NewSessionManager([]byte("0123456789abcdef0123456789abcdef"), time.Hour)
	s, _ := newServerWith(sm)
	s.SchedNodeFixForTest(kubeletLike)
	return s, sm
}

func newServerWith(sm *webui.SessionManager) (*webui.Server, *webui.SessionManager) {
	return &webui.Server{
		Client: k8sClient,
		Reader: k8sManager.GetAPIReader(),
		Cache:  k8sManager.GetCache(),
		// the cluster as the scheduler's simulation reads it
		LocalConfig: k8sManager.GetConfig(),
		NS:          "devpods",
		Sessions:    sm,
		DefaultQuota: devpodv1alpha1.UserQuota{
			MaxDevPods: ptr.To(int32(5)),
			Compute: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("8"),
				corev1.ResourceMemory: resource.MustParse("16Gi"),
			},
		},
		KoreEnabled:       true,
		PubkeySelfService: true,
		SSHHost:           "gw.example.com",
		SSHPort:           2222,
	}, sm
}

func forge(sm *webui.SessionManager, user string, admin bool) *http.Cookie {
	return &http.Cookie{Name: webui.SessionCookie, Value: sm.Mint(user, admin, time.Now())}
}

func doJSON(t *testing.T, h http.HandlerFunc, method, target string, pathVals map[string]string, cookie *http.Cookie, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	for k, v := range pathVals {
		req.SetPathValue(k, v)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func cleanupDevPods(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	var list devpodv1alpha1.DevPodList
	if err := k8sClient.List(ctx, &list); err != nil {
		t.Fatal(err)
	}
	for i := range list.Items {
		_ = k8sClient.Delete(ctx, &list.Items[i])
	}
	// Wait until the cache reflects the deletions — the next subtest's
	// quota aggregation reads through the same cache. Generous: under the
	// full -race suite several envtest apiservers run at once and informer
	// delivery can lag well past 10 s.
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		var left devpodv1alpha1.DevPodList
		if err := k8sClient.List(ctx, &left); err == nil {
			if len(left.Items) == 0 {
				return
			}
			// one created just before the cleanup reaches the cache
			// after the first pass: delete what shows up, too
			for i := range left.Items {
				_ = k8sClient.Delete(ctx, &left.Items[i])
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("devpods never drained from cache")
}

const createBody = `{"name":"dev1","image":"ubuntu:24.04","cpu":"2","memory":"4Gi"}`

// waitDevPod polls the CACHED client until the informer has seen the
// object — handlers read through the cache, so tests must not act on
// a fresh create until the cache caught up.
func waitDevPod(t *testing.T, name string) devpodv1alpha1.DevPod {
	t.Helper()
	var dp devpodv1alpha1.DevPod
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: name, Namespace: "devpods"}, &dp); err == nil {
			return dp
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("devpod %s never appeared in cache", name)
	return dp
}

// waitRunning polls until the cached object reports the wanted
// running state (post-PATCH visibility for subsequent quota reads).
func waitRunning(t *testing.T, name string, want bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var dp devpodv1alpha1.DevPod
		if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: name, Namespace: "devpods"}, &dp); err == nil && dp.Spec.Running == want {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("devpod %s never reached running=%v in cache", name, want)
}

func TestDevPodAPI(t *testing.T) {
	setupSuite(t)
	s, sm := newServer(t)
	alice := forge(sm, "gl-alice", false)
	bob := forge(sm, "gl-bob", false)

	t.Run("create plain custom", func(t *testing.T) {
		t.Cleanup(func() { cleanupDevPods(t) })
		rec := doJSON(t, s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, alice, createBody)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
		}
		dp := waitDevPod(t, "gl-alice-dev1")
		if dp.Spec.Owner != "gl-alice" || !dp.Spec.Running {
			t.Fatalf("spec = %+v", dp.Spec)
		}
	})

	t.Run("kore annotations rejected for non-admin YAML", func(t *testing.T) {
		yamlBody := fmt.Sprintf(`{"yaml":%q}`, `
apiVersion: devpod.io/v1alpha1
kind: DevPod
metadata:
  name: gl-alice-pinned
spec:
  owner: gl-alice
  running: true
  pod:
    metadata:
      annotations:
        kore.zjusct.io/pin: "true"
    spec:
      containers:
      - name: dev
        image: ubuntu:24.04
        resources:
          limits: {cpu: "2", memory: "4Gi"}
`)
		rec := doJSON(t, s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, alice, yamlBody)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
		}
		if !strings.Contains(rec.Body.String(), "KORE_ANNOTATIONS_FORBIDDEN") {
			t.Fatalf("wrong code: %s", rec.Body)
		}
	})

	t.Run("quota exceeded on create", func(t *testing.T) {
		t.Cleanup(func() { cleanupDevPods(t) })
		big := `{"name":"big","image":"ubuntu:24.04","cpu":"6","memory":"8Gi"}`
		if rec := doJSON(t, s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, alice, big); rec.Code != http.StatusCreated {
			t.Fatalf("first create: %d %s", rec.Code, rec.Body)
		}
		waitDevPod(t, "gl-alice-big")
		big2 := `{"name":"big2","image":"ubuntu:24.04","cpu":"6","memory":"8Gi"}`
		rec := doJSON(t, s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, alice, big2)
		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
		}
		var body struct {
			Code   string                 `json:"code"`
			Detail []webui.QuotaViolation `json:"detail"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Code != "QUOTA_EXCEEDED" || len(body.Detail) == 0 || body.Detail[0].Resource != "cpu" {
			t.Fatalf("body = %+v", body)
		}
	})

	t.Run("hibernate then wake over quota", func(t *testing.T) {
		t.Cleanup(func() { cleanupDevPods(t) })
		mk := func(name, cpu string) {
			b := fmt.Sprintf(`{"name":%q,"image":"ubuntu:24.04","cpu":%q,"memory":"1Gi"}`, name, cpu)
			if rec := doJSON(t, s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, alice, b); rec.Code != http.StatusCreated {
				t.Fatalf("create %s: %d %s", name, rec.Code, rec.Body)
			}
			waitDevPod(t, "gl-alice-"+name)
		}
		mk("a", "6")
		rec := doJSON(t, s.HandlePatchDevPodForTest(), "PATCH", "/api/devpods/gl-alice-a", map[string]string{"name": "gl-alice-a"}, alice, `{"running":false}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("hibernate: %d %s", rec.Code, rec.Body)
		}
		waitRunning(t, "gl-alice-a", false)
		mk("b", "6") // fits because a is hibernated
		rec = doJSON(t, s.HandlePatchDevPodForTest(), "PATCH", "/api/devpods/gl-alice-a", map[string]string{"name": "gl-alice-a"}, alice, `{"running":true}`)
		if rec.Code != http.StatusConflict {
			t.Fatalf("wake should exceed quota: %d %s", rec.Code, rec.Body)
		}
	})

	t.Run("ownership isolation", func(t *testing.T) {
		t.Cleanup(func() { cleanupDevPods(t) })
		if rec := doJSON(t, s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, alice, createBody); rec.Code != http.StatusCreated {
			t.Fatalf("create: %d", rec.Code)
		}
		waitDevPod(t, "gl-alice-dev1")
		rec := doJSON(t, s.HandleGetDevPodForTest(), "GET", "/api/devpods/gl-alice-dev1", map[string]string{"name": "gl-alice-dev1"}, bob, "")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("bob should get 404, got %d", rec.Code)
		}
		rec = doJSON(t, s.HandleDeleteDevPodForTest(), "DELETE", "/api/devpods/gl-alice-dev1", map[string]string{"name": "gl-alice-dev1"}, bob, "")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("bob delete should 404, got %d", rec.Code)
		}
		rec = doJSON(t, s.HandleListDevPodsForTest(), "GET", "/api/devpods", nil, bob, "")
		if strings.Contains(rec.Body.String(), "gl-alice") {
			t.Fatalf("bob sees alice's pods: %s", rec.Body)
		}
	})

	t.Run("cpu and memory limits are optional", func(t *testing.T) {
		t.Cleanup(func() { cleanupDevPods(t) })
		body := `{"name":"nolim","image":"ubuntu:24.04"}`
		rec := doJSON(t, s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, alice, body)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
		}
		if dp := waitDevPod(t, "gl-alice-nolim"); len(dp.Spec.Pod.Spec.Containers[0].Resources.Limits) != 0 {
			t.Fatalf("limits %v", dp.Spec.Pod.Spec.Containers[0].Resources.Limits)
		}
	})

	t.Run("vm rejected for non-admin", func(t *testing.T) {
		yamlBody := fmt.Sprintf(`{"yaml":%q}`, `
apiVersion: devpod.io/v1alpha1
kind: DevPod
metadata:
  name: gl-alice-vm
spec:
  owner: gl-alice
  running: true
  vm:
    template: {}
`)
		rec := doJSON(t, s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, alice, yamlBody)
		if rec.Code != http.StatusBadRequest && rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
		}
	})

	t.Run("delete own devpod", func(t *testing.T) {
		t.Cleanup(func() { cleanupDevPods(t) })
		if rec := doJSON(t, s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, alice, createBody); rec.Code != http.StatusCreated {
			t.Fatalf("create: %d", rec.Code)
		}
		waitDevPod(t, "gl-alice-dev1")
		rec := doJSON(t, s.HandleDeleteDevPodForTest(), "DELETE", "/api/devpods/gl-alice-dev1", map[string]string{"name": "gl-alice-dev1"}, alice, "")
		if rec.Code != http.StatusNoContent {
			t.Fatalf("delete: %d %s", rec.Code, rec.Body)
		}
	})

	t.Run("unauthenticated 401", func(t *testing.T) {
		rec := doJSON(t, s.HandleListDevPodsForTest(), "GET", "/api/devpods", nil, nil, "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d", rec.Code)
		}
	})
}

// A batch is checked as a whole: the DevPods already accepted in it
// count toward the quota of the next one.
func TestPrepareDevPod_PendingCountsTowardQuota(t *testing.T) {
	setupSuite(t)
	s, _ := newServer(t)
	r := httptest.NewRequest("POST", "/api/devpods", nil)
	big := func(name string) webui.CreateRequest {
		return webui.CreateRequest{Name: name, Image: "ubuntu:24.04", CPU: "6", Memory: "8Gi"}
	}
	first, code := s.PrepareDevPodForTest(r, "pq-alice", big("a"), nil)
	if code != "" || first == nil || first.Name != "pq-alice-a" {
		t.Fatalf("first: %q %+v", code, first)
	}
	if _, code := s.PrepareDevPodForTest(r, "pq-alice", big("b"), nil); code != "" {
		t.Fatalf("alone, the second fits: %q", code)
	}
	if _, code := s.PrepareDevPodForTest(r, "pq-alice", big("b"), []*devpodv1alpha1.DevPod{first}); code != "QUOTA_EXCEEDED" {
		t.Fatalf("with the first pending: %q, want QUOTA_EXCEEDED", code)
	}
}

// DevPods made with kubectl, or before owner-scoped names, are named
// freely: the cluster accepts them and the console starts, stops and
// edits them like any other. (The console itself still names what it
// creates <owner>-<name>.)
func TestLegacyNamedDevPod(t *testing.T) {
	setupSuite(t)
	s, sm := newServer(t)
	t.Cleanup(func() { cleanupDevPods(t) })
	ctx := context.Background()
	dp := &devpodv1alpha1.DevPod{
		ObjectMeta: metav1.ObjectMeta{Name: "lk-1102-1", Namespace: "devpods"},
		Spec: devpodv1alpha1.DevPodSpec{Owner: "lg-kuoli", Running: false, Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "dev", Image: "ubuntu:24.04"}},
		}}},
	}
	if err := k8sClient.Create(ctx, dp); err != nil {
		t.Fatalf("a DevPod without the owner prefix was refused: %v", err)
	}
	waitDevPod(t, "lk-1102-1")
	owner := forge(sm, "lg-kuoli", false)
	path := map[string]string{"name": "lk-1102-1"}
	if rec := doJSON(t, s.HandlePatchDevPodForTest(), "PATCH", "/api/devpods/lk-1102-1", path, owner, `{"running":true}`); rec.Code != http.StatusOK {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	waitRunning(t, "lk-1102-1", true)
	if rec := doJSON(t, s.HandlePatchDevPodForTest(), "PATCH", "/api/devpods/lk-1102-1", path, owner, `{"image":"ubuntu:25.04"}`); rec.Code != http.StatusOK {
		t.Fatalf("edit: %d %s", rec.Code, rec.Body)
	}
	// it is its owner's, not someone's whose name it happens to start with
	if rec := doJSON(t, s.HandleGetDevPodForTest(), "GET", "/api/devpods/lk-1102-1", path, forge(sm, "lk", false), ""); rec.Code != http.StatusNotFound {
		t.Fatalf("user lk sees it: %d", rec.Code)
	}
	// the console's own creations keep the prefix
	yamlBody := fmt.Sprintf(`{"yaml":%q}`, "apiVersion: devpod.io/v1alpha1\nkind: DevPod\nmetadata: {name: free-name}\nspec:\n  owner: lg-kuoli\n  running: true\n  pod: {spec: {containers: [{name: dev, image: 'ubuntu:24.04'}]}}\n")
	if rec := doJSON(t, s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, owner, yamlBody); rec.Code != http.StatusBadRequest {
		t.Fatalf("console create without the prefix: %d %s", rec.Code, rec.Body)
	}
}

// What the cluster refuses is said with its reason, in the message: a
// bare "update rejected" tells the person nothing.
func TestRejectionsCarryTheReason(t *testing.T) {
	setupSuite(t)
	s, sm := newServer(t)
	t.Cleanup(func() { cleanupDevPods(t) })
	root := forge(sm, "rj-root", true)
	message := func(rec *httptest.ResponseRecorder) string {
		t.Helper()
		var body struct{ Code, Message string }
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.Message
	}
	// a name past the cluster's 40 characters (an admin's YAML is not held to the console's own check)
	long := fmt.Sprintf(`{"yaml":%q}`, "apiVersion: devpod.io/v1alpha1\nkind: DevPod\nmetadata: {name: rj-root-a-name-that-is-far-too-long-for-a-devpod}\nspec:\n  owner: rj-root\n  running: false\n  pod: {spec: {containers: [{name: dev, image: 'ubuntu:24.04'}]}}\n")
	rec := doJSON(t, s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, root, long)
	if msg := message(rec); rec.Code != http.StatusBadRequest || !strings.Contains(msg, "create rejected: ") || !strings.Contains(msg, "at most 40 characters") {
		t.Fatalf("create: %d %q", rec.Code, msg)
	} else if strings.Contains(msg, `"object"`) || strings.Contains(msg, "<nil>") {
		t.Fatalf("the reason carries the API server's packaging: %q", msg)
	}
	// an edit the cluster refuses
	if rec := doJSON(t, s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, root, `{"name":"ok","image":"ubuntu:24.04"}`); rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	waitDevPod(t, "rj-root-ok")
	// (a shell is a login command of one line: two lines are refused)
	rec = doJSON(t, s.HandlePatchDevPodForTest(), "PATCH", "/api/devpods/rj-root-ok", map[string]string{"name": "rj-root-ok"}, root, `{"shell":"zsh\nexit"}`)
	if msg := message(rec); rec.Code != http.StatusBadRequest || !strings.Contains(msg, "update rejected: ") || !strings.Contains(msg, "shell") {
		t.Fatalf("update: %d %q", rec.Code, msg)
	}
}

// Templates are gone: configs take their place.
func TestCreateRejectsTemplateRef(t *testing.T) {
	setupSuite(t)
	s, sm := newServer(t)
	alice := forge(sm, "nt-alice", false)
	srv := httptest.NewServer(s.Routes())
	t.Cleanup(srv.Close)
	apiCall(t, srv, "POST", "/api/devpods", alice, jsonBody(map[string]any{"name": "x", "image": "i", "cpu": "1", "memory": "1Gi", "templateRef": "t"}), http.StatusBadRequest)
	apiCall(t, srv, "GET", "/api/templates", alice, "", http.StatusNotFound)
}

// A DevPod's name may be 40 characters: one that long is created, and
// what the controller derives from its name is made too.
func TestDevPodNameOfFortyCharacters(t *testing.T) {
	setupSuite(t)
	ctx := context.Background()
	name := "nl-alice-" + strings.Repeat("a", 31) // 40
	dp := &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "devpods"}, Spec: devpodv1alpha1.DevPodSpec{Owner: "nl-alice", Running: true,
		Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Image: "ubuntu:24.04"}}}}}}
	if err := k8sClient.Create(ctx, dp); err != nil {
		t.Fatalf("a name of %d characters: %v", len(name), err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(ctx, dp) })
	longer := dp.DeepCopy()
	longer.ObjectMeta = metav1.ObjectMeta{Name: name + "b", Namespace: "devpods"}
	if err := k8sClient.Create(ctx, longer); err == nil || !strings.Contains(err.Error(), "at most 40 characters") {
		_ = k8sClient.Delete(ctx, longer)
		t.Fatalf("a name of 41 characters: %v", err)
	}
	if got := webui.MaxDevPodNameLen; got != 40 {
		t.Fatalf("the console's limit: %d", got)
	}
	// what is named after it stays a valid name
	for _, derived := range []string{render.PodName(dp), render.ServiceName(dp), render.HostKeySecretName(dp), render.HomePVCName(dp)} {
		if len(derived) > 63 {
			t.Fatalf("%q is %d characters", derived, len(derived))
		}
	}
}

// A DevPod's owner names a user — and a directory on the machines (its
// home: <prefix>/<owner>): the API takes only a user's name there, never a
// path, whoever writes the DevPod (kubectl as much as the console).
func TestDevPodOwnerIsAName(t *testing.T) {
	setupSuite(t)
	ctx := context.Background()
	for i, owner := range []string{"../../etc", "a/b", "Alice", "a.b", "-a", strings.Repeat("a", 64)} {
		dp := &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: "on-bad-" + strconv.Itoa(i), Namespace: "devpods"}, Spec: devpodv1alpha1.DevPodSpec{Owner: owner, Running: true,
			Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Image: "ubuntu:24.04"}}}}}}
		if err := k8sClient.Create(ctx, dp); err == nil {
			_ = k8sClient.Delete(ctx, dp)
			t.Errorf("owner %q was taken", owner)
		}
	}
	ok := &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: "on-alice-1", Namespace: "devpods"}, Spec: devpodv1alpha1.DevPodSpec{Owner: "on-alice", Running: true,
		Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Image: "ubuntu:24.04"}}}}}}
	if err := k8sClient.Create(ctx, ok); err != nil {
		t.Fatalf("a user's name: %v", err)
	}
	_ = k8sClient.Delete(ctx, ok)
}
