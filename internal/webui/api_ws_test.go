// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/webui/ws"
)

// sock: a page's socket to the console under test.
type sock struct {
	t *testing.T
	c *websocket.Conn
}

func wsHeader(auth any, origin string) http.Header {
	h := http.Header{}
	switch a := auth.(type) {
	case *http.Cookie:
		h.Set("Cookie", a.String())
	case string:
		h.Set("Authorization", "Bearer "+a)
	}
	if origin != "" {
		h.Set("Origin", origin)
	}
	return h
}

// wsTry dials /api/ws; the response says how it was refused.
func wsTry(t *testing.T, srv *httptest.Server, auth any, origin string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/ws", &websocket.DialOptions{HTTPHeader: wsHeader(auth, origin)})
}

func wsDial(t *testing.T, srv *httptest.Server, auth any) *sock {
	t.Helper()
	c, _, err := wsTry(t, srv, auth, "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	c.SetReadLimit(8 << 20)
	t.Cleanup(func() { _ = c.CloseNow() })
	s := &sock{t: t, c: c}
	if out := s.next(5 * time.Second); out.Op != "hello" || out.Now == nil {
		t.Fatalf("no hello: %+v", out)
	}
	return s
}

func (s *sock) sub(id, topic string, params any) {
	s.t.Helper()
	raw, _ := json.Marshal(params)
	b, _ := json.Marshal(ws.In{Op: "sub", ID: id, Topic: topic, Params: raw})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.c.Write(ctx, websocket.MessageText, b); err != nil {
		s.t.Fatal(err)
	}
}

func (s *sock) read(d time.Duration) (ws.Out, bool) {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	_, b, err := s.c.Read(ctx)
	if err != nil {
		return ws.Out{}, false
	}
	var out ws.Out
	if err := json.Unmarshal(b, &out); err != nil {
		s.t.Fatalf("bad message %s", b)
	}
	return out, true
}

func (s *sock) next(d time.Duration) ws.Out {
	s.t.Helper()
	out, ok := s.read(d)
	if !ok {
		s.t.Fatal("no message")
	}
	return out
}

// until reads until ok says so of a message of id (others pass by).
func (s *sock) until(id string, d time.Duration, ok func(ws.Out) bool) ws.Out {
	s.t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		out, got := s.read(time.Until(deadline))
		if got && out.ID == id && ok(out) {
			return out
		}
	}
	s.t.Fatalf("no such message of %s within %s", id, d)
	return ws.Out{}
}

// getRaw is the request a topic mirrors, as the same viewer makes it.
func getRaw(t *testing.T, srv *httptest.Server, path string, auth any) (int, any) {
	t.Helper()
	req, _ := http.NewRequest("GET", srv.URL+path, nil)
	req.Header = wsHeader(auth, "")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var v any
	_ = json.NewDecoder(resp.Body).Decode(&v)
	return resp.StatusCode, v
}

func decoded(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("answer %s: %v", raw, err)
	}
	return v
}

func wsRig(t *testing.T, prefix, user string) (*placeRig, *httptest.Server) {
	t.Helper()
	p, _ := queueRig(t, prefix, user)
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	return p, srv
}

func TestWSUnauthenticated(t *testing.T) {
	_, srv := wsRig(t, "wu", "wu-alice")
	c, resp, err := wsTry(t, srv, nil, "")
	if err == nil {
		_ = c.CloseNow()
		t.Fatal("a socket without a session")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("refused with %+v", resp)
	}
}

func TestWSCrossOrigin(t *testing.T) {
	p, srv := wsRig(t, "wo", "wo-alice")
	p.s.Origin = "https://console.example"
	c, resp, err := wsTry(t, srv, p.as("wo-alice"), "https://evil.example")
	if err == nil {
		_ = c.CloseNow()
		t.Fatal("a socket from another origin")
	}
	if resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("refused with %+v", resp)
	}
	c, _, err = wsTry(t, srv, p.as("wo-alice"), "https://console.example")
	if err != nil {
		t.Fatalf("the console's own origin: %v", err)
	}
	_ = c.CloseNow()
}

func TestWSJobsMirrorsRequest(t *testing.T) {
	p, srv := wsRig(t, "wj", "wj-alice")
	startedJob(t, p, "wj-alice", 4, false)
	submit(t, p, "wj-alice", 1, 8, nil)
	alice := p.as("wj-alice")
	s := wsDial(t, srv, alice)
	s.sub("a", "jobs", map[string]any{"mine": true, "states": []string{"active"}})
	out := s.until("a", 5*time.Second, func(o ws.Out) bool { return o.Data != nil })
	status, want := getRaw(t, srv, "/api/jobs?mine=1&state=active&limit=50", alice)
	if status != http.StatusOK || !reflect.DeepEqual(decoded(t, out.Data), want) {
		t.Fatalf("the topic's answer is not the request's:\n%s\n%v", out.Data, want)
	}
	if items := want.(map[string]any)["items"].([]any); len(items) != 2 {
		t.Fatalf("the request itself: %v", want)
	}
}

func TestWSJobChangePushed(t *testing.T) {
	p, srv := wsRig(t, "wc", "wc-alice")
	id := submit(t, p, "wc-alice", 1, 1, nil)
	s := wsDial(t, srv, p.as("wc-alice"))
	s.sub("j", "job", map[string]any{"id": id})
	phase := func(o ws.Out) string {
		var j struct{ Phase string }
		_ = json.Unmarshal(o.Data, &j)
		return j.Phase
	}
	s.until("j", 5*time.Second, func(o ws.Out) bool { return phase(o) == "Queued" })
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	// the page asked nothing more: it is told
	s.until("j", 3*time.Second, func(o ws.Out) bool { return phase(o) == "Starting" })
}

func TestWSJobNotFound(t *testing.T) {
	p, srv := wsRig(t, "wn", "wn-alice")
	s := wsDial(t, srv, p.as("wn-alice"))
	s.sub("j", "job", map[string]any{"id": "nope"})
	out := s.until("j", 5*time.Second, func(ws.Out) bool { return true })
	if out.Error == nil || out.Error.Status != http.StatusNotFound {
		t.Fatalf("%+v", out)
	}
}

// What a request would not show a viewer, a topic does not either: a
// machine the rules keep them off, a job that is not theirs to read.
func TestWSNoLeak(t *testing.T) {
	p, srv := wsRig(t, "wl", "wl-alice")
	id := startedJob(t, p, "wl-alice", 4, false)
	setRules(t, devpodv1alpha1.AccessRule{Machines: []string{p.n1}, Subject: &devpodv1alpha1.AccessSubject{Kind: "some", Users: []string{"wl-carol"}}})
	carol := p.as("wl-carol")
	s := wsDial(t, srv, carol)
	s.sub("c", "cluster", map[string]any{})
	out := s.until("c", 5*time.Second, func(o ws.Out) bool { return o.Data != nil })
	if strings.Contains(string(out.Data), p.n1) || strings.Contains(string(out.Data), "wl-alice") {
		t.Fatalf("carol, kept off %s, is told of it: %s", p.n1, out.Data)
	}
	_, want := getRaw(t, srv, "/api/cluster", carol)
	if !reflect.DeepEqual(decoded(t, out.Data), want) {
		t.Fatalf("not the request's answer: %s", out.Data)
	}
	// a job, to one the request refuses, is refused the same
	status, _ := getRaw(t, srv, "/api/jobs/"+id+"/wait", carol)
	s.sub("w", "job.wait", map[string]any{"id": id})
	if out := s.until("w", 5*time.Second, func(ws.Out) bool { return true }); out.Error == nil || out.Error.Status != status || out.Data != nil {
		t.Fatalf("the request says %d, the topic %+v", status, out)
	}
}

// A session that ends, ends its subscriptions: nothing more of the viewer
// it was is sent.
func TestWSSessionEnds(t *testing.T) {
	p, srv := wsRig(t, "we", "we-alice")
	submit(t, p, "we-alice", 1, 1, nil)
	alice := p.as("we-alice")
	tok := apiCall(t, srv, "POST", "/api/me/tokens", alice, `{"name":"w","scopes":["jobs:read"]}`, http.StatusCreated)["token"].(string)
	apiCall(t, srv, "GET", "/api/jobs?mine=1", tok, "", http.StatusOK) // once the console has read the new token
	s := wsDial(t, srv, tok)
	s.sub("a", "jobs", map[string]any{"mine": true})
	s.until("a", 5*time.Second, func(o ws.Out) bool { return o.Data != nil })
	apiCall(t, srv, "DELETE", "/api/me/tokens/"+strings.Split(tok, "_")[1], alice, "", http.StatusNoContent)
	submit(t, p, "we-alice", 1, 1, nil) // something to tell, were it still told
	out := s.until("a", 5*time.Second, func(ws.Out) bool { return true })
	if out.Error == nil || out.Error.Status != http.StatusUnauthorized || out.Data != nil {
		t.Fatalf("after the token went: %+v", out)
	}
	p.s.NotifyChangeForTest()
	if out, ok := s.read(300 * time.Millisecond); ok {
		t.Fatalf("it went on: %+v", out)
	}
}

func TestWSBadParams(t *testing.T) {
	p, srv := wsRig(t, "wb", "wb-alice")
	s := wsDial(t, srv, p.as("wb-alice"))
	for _, c := range []struct {
		topic  string
		params any
		status int
		code   string
	}{
		{"job", map[string]any{"id": "../me"}, 400, "BAD_PARAMS"},
		{"job", map[string]any{}, 400, "BAD_PARAMS"},
		{"job.wait", map[string]any{"id": "a/b"}, 400, "BAD_PARAMS"},
		{"job", map[string]any{"id": "free"}, 400, "BAD_PARAMS"},   // other requests under /api/jobs/
		{"job", map[string]any{"id": "limits"}, 400, "BAD_PARAMS"}, // are not this topic's
		{"reservations", map[string]any{"from": "yesterday", "to": "2026-12-02T00:00:00Z"}, 400, "BAD_PARAMS"},
		{"jobs", "not an object", 400, "BAD_PARAMS"},
		{"me", map[string]any{}, 404, "NO_TOPIC"},
	} {
		s.sub("x", c.topic, c.params)
		out := s.until("x", 5*time.Second, func(ws.Out) bool { return true })
		if out.Error == nil || out.Error.Status != c.status || out.Error.Code != c.code {
			t.Fatalf("%s %v: %+v", c.topic, c.params, out)
		}
	}
}

// Who the viewer is, is asked each time: an admin who is one no longer
// gets what their request now gives them.
func TestWSAdminLosesAdmin(t *testing.T) {
	p, srv := wsRig(t, "wa", "wa-alice")
	submit(t, p, "wa-alice", 1, 1, nil)
	root := forge(p.sm, "wa-root", true) // no User object: the sign-in's word stands
	s := wsDial(t, srv, root)
	s.sub("a", "jobs", map[string]any{"states": []string{"active"}})
	manages := func(raw []byte) bool { return strings.Contains(string(raw), `"canManage":true`) }
	first := s.until("a", 5*time.Second, func(o ws.Out) bool { return o.Data != nil })
	if !manages(first.Data) {
		t.Fatalf("an admin may manage everyone's: %s", first.Data)
	}
	u := &devpodv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: "wa-root"}}
	if err := k8sClient.Create(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), u) })
	// the topic comes to say what the request now says: another's job,
	// no longer theirs to manage
	out := s.until("a", 5*time.Second, func(o ws.Out) bool { return o.Error != nil || !manages(o.Data) })
	status, want := getRaw(t, srv, "/api/jobs?state=active&limit=50", root)
	if status != http.StatusOK || out.Data == nil || !reflect.DeepEqual(decoded(t, out.Data), want) {
		t.Fatalf("the request says %d %v, the topic %s %+v", status, want, out.Data, out.Error)
	}
}

// Only the console itself may mark a request as a topic's.
func TestTopicHeaderStripped(t *testing.T) {
	p, srv := wsRig(t, "wh", "wh-alice")
	var seen []string
	p.s.SeeTopicHeaderForTest(func(v string) { seen = append(seen, v) })
	req, _ := http.NewRequest("GET", srv.URL+"/api/jobs?mine=1&limit=50", nil)
	req.Header = wsHeader(p.as("wh-alice"), "")
	req.Header.Set("X-Devpod-Topic", "1")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	s := wsDial(t, srv, p.as("wh-alice"))
	s.sub("a", "jobs", map[string]any{"mine": true})
	s.until("a", 5*time.Second, func(o ws.Out) bool { return o.Data != nil })
	if len(seen) < 2 || seen[0] != "" || seen[len(seen)-1] != "1" {
		t.Fatalf("from outside, then from a topic: %q", seen)
	}
}
