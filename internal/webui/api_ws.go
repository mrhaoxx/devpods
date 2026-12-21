// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/coder/websocket"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/webui/ws"
)

// The socket (design 2026-12-01): one WebSocket a tab, on which a page
// subscribes to topics. A topic is a GET of this API, made again by the
// console itself — as the request that opened the socket, with its
// credentials — whenever something it reads changes, and its answer sent
// when it differs from the last. So who sees what is decided where it is
// decided for a request, and a topic cannot show what its request would
// not.

// topicHeader marks a request as a topic's own. Only the console sets it:
// Routes takes it off every request from outside.
const topicHeader = "X-Devpod-Topic"

// wsTopic: one entry of the catalogue — the request a topic mirrors.
type wsTopic struct {
	// path: the request's path and query, of the sub's params.
	path func(params json.RawMessage) (string, error)
	// every: the least time between two of its answers.
	every time.Duration
	// stream: not an answer sent again as it changes, but the request's
	// own stream of events passed on (a job's output).
	stream bool
}

var topicID = regexp.MustCompile(`^[a-z0-9-]{1,63}$`)

// topicParams decodes a sub's params, which are an object of known fields.
func topicParams(raw json.RawMessage, into any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage(`{}`)
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(into)
}

// byID: the path of a topic about one job.
func byID(suffix string) func(json.RawMessage) (string, error) {
	return func(raw json.RawMessage) (string, error) {
		var p struct {
			ID string `json:"id"`
		}
		if err := topicParams(raw, &p); err != nil {
			return "", err
		}
		// a job's id — not the name of another request under /api/jobs/
		if !topicID.MatchString(p.ID) || p.ID == "free" || p.ID == "limits" {
			return "", errors.New("id: a job's id")
		}
		return "/api/jobs/" + p.ID + suffix, nil
	}
}

// wsTopics: the catalogue. A topic not here does not exist.
var wsTopics = map[string]wsTopic{
	// the first page of the job list, as searchJobs asks it (web/src/data/api.ts)
	"jobs": {every: 300 * time.Millisecond, path: func(raw json.RawMessage) (string, error) {
		var p struct {
			Mine      bool     `json:"mine"`
			States    []string `json:"states"`
			Q         string   `json:"q"`
			Owner     string   `json:"owner"`
			Cluster   string   `json:"cluster"`
			Partition string   `json:"partition"`
		}
		if err := topicParams(raw, &p); err != nil {
			return "", err
		}
		q := url.Values{}
		if p.Mine {
			q.Set("mine", "1")
		}
		for _, s := range p.States {
			q.Add("state", s)
		}
		for k, v := range map[string]string{"owner": p.Owner, "cluster": p.Cluster, "partition": p.Partition, "q": p.Q} {
			if v != "" {
				q.Set(k, v)
			}
		}
		q.Set("limit", "50")
		return "/api/jobs?" + q.Encode(), nil
	}},
	"job":        {every: 300 * time.Millisecond, path: byID("")},
	"job.wait":   {every: 300 * time.Millisecond, path: byID("/wait")},
	"job.output": {stream: true, path: outputPath},
	"cluster": {every: time.Second, path: func(raw json.RawMessage) (string, error) {
		var p struct{}
		return "/api/cluster", topicParams(raw, &p)
	}},
	"reservations.mine": {every: time.Second, path: func(raw json.RawMessage) (string, error) {
		var p struct {
			Mode string `json:"mode"`
		}
		if err := topicParams(raw, &p); err != nil {
			return "", err
		}
		if err := validateReservationMode(p.Mode); err != nil {
			return "", err
		}
		if p.Mode == "" {
			return "/api/reservations/next", nil
		}
		return "/api/reservations/next?mode=" + url.QueryEscape(p.Mode), nil
	}},
	"reservations": {every: time.Second, path: func(raw json.RawMessage) (string, error) {
		var p struct {
			From string `json:"from"`
			To   string `json:"to"`
			Mode string `json:"mode"`
		}
		if err := topicParams(raw, &p); err != nil {
			return "", err
		}
		for _, t := range []string{p.From, p.To} {
			if _, err := time.Parse(time.RFC3339, t); err != nil {
				return "", errors.New("from, to: RFC 3339 times")
			}
		}
		if err := validateReservationMode(p.Mode); err != nil {
			return "", err
		}
		q := url.Values{"from": {p.From}, "to": {p.To}}
		if p.Mode != "" {
			q.Set("mode", p.Mode)
		}
		return "/api/reservations?" + q.Encode(), nil
	}},
}

// consoleKinds, clusterKinds: what the pages' answers are made from — in the console's own
// cluster, and (DevPods, Pods, Nodes) in each cluster it manages.
func consoleKinds() []client.Object {
	return []client.Object{&devpodv1alpha1.Job{}, &devpodv1alpha1.NodeReservation{}, &devpodv1alpha1.User{},
		&devpodv1alpha1.AccessPolicy{}, &devpodv1alpha1.AccessGrant{}}
}

func clusterKinds() []client.Object {
	return []client.Object{&devpodv1alpha1.DevPod{}, &corev1.Pod{}, &corev1.Node{}}
}

// watchForTopics has the caches say their changes to the bus (once each;
// asked at every socket, as clusters come and go). A kind that cannot be
// watched is left to the topics' own regular look.
func (s *Server) watchForTopics(ctx context.Context) {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	kinds := append(consoleKinds(), clusterKinds()...)
	if s.Reservations != nil {
		kinds = append(kinds, &devpodv1alpha1.UserCredit{})
	}
	if s.Clusters != nil {
		kinds = append(kinds, &devpodv1alpha1.Cluster{})
	}
	for _, obj := range kinds {
		if err := s.bus().watch(wctx, s.Cache, obj); err != nil {
			slog.Warn("ws_watch", "cluster", "", "kind", typeName(obj), "err", err)
		}
	}
	for _, cc := range s.ksc(ctx) {
		if cc.Cache == nil || cc.Cache == s.Cache {
			continue
		}
		for _, obj := range clusterKinds() {
			if err := s.bus().watch(wctx, cc.Cache, obj); err != nil {
				slog.Warn("ws_watch", "cluster", cc.Name, "kind", typeName(obj), "err", err)
			}
		}
	}
}

// handleWS serves GET /api/ws: the socket.
func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.sessionFrom(w, r); !ok {
		return
	}
	// a page of another origin may not open it with this one's cookie (a
	// bearer request carries no ambient credential to abuse)
	opts := &websocket.AcceptOptions{}
	if s.Origin != "" {
		if o := r.Header.Get("Origin"); o != "" && o != s.Origin {
			s.writeErr(w, http.StatusForbidden, "FORBIDDEN", "cross-origin request rejected", nil)
			return
		}
		if u, err := url.Parse(s.Origin); err == nil && u.Host != "" {
			opts.OriginPatterns = []string{u.Host}
		}
	}
	s.watchForTopics(r.Context())
	c, err := websocket.Accept(w, r, opts)
	if err != nil {
		return // Accept has answered
	}
	o := ws.Options{
		Changes: s.bus().Subscribe,
		Open: func(topic string, params json.RawMessage) (ws.Topic, *ws.Error) {
			return s.openTopic(r, topic, params)
		},
	}
	if s.wsOptions != nil {
		s.wsOptions(&o)
	}
	_ = ws.Serve(r.Context(), c, o)
}

// openTopic resolves a sub on the socket upgrade opened.
func (s *Server) openTopic(upgrade *http.Request, topic string, params json.RawMessage) (ws.Topic, *ws.Error) {
	t, ok := wsTopics[topic]
	if !ok {
		return ws.Topic{}, &ws.Error{Status: http.StatusNotFound, Code: "NO_TOPIC", Message: "no topic " + topic}
	}
	path, err := t.path(params)
	if err != nil {
		return ws.Topic{}, &ws.Error{Status: http.StatusBadRequest, Code: "BAD_PARAMS", Message: topic + ": " + err.Error()}
	}
	if t.stream {
		return ws.Topic{Stream: s.outputStream(upgrade, path)}, nil
	}
	return ws.Topic{Every: t.every, Answer: func(ctx context.Context) (json.RawMessage, *ws.Error) {
		status, body := s.inProcess(ctx, upgrade, path)
		if status == http.StatusOK {
			return json.RawMessage(bytes.TrimSpace(body)), nil
		}
		return nil, topicError(status, body)
	}}, nil
}

// topicError: what a request that did not answer 200 said, as a topic's end.
func topicError(status int, body []byte) *ws.Error {
	var b apiBody
	_ = json.Unmarshal(body, &b)
	if b.Code == "" {
		b.Code, b.Message = "FAILED", http.StatusText(status)
	}
	return &ws.Error{Status: status, Code: b.Code, Message: b.Message}
}

// topicRequest: GET path as the request that opened the socket — its
// credentials, where it came from — marked as a topic's own.
func topicRequest(ctx context.Context, upgrade *http.Request, path string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	req.RemoteAddr, req.Host = upgrade.RemoteAddr, upgrade.Host
	for _, h := range []string{"Cookie", "Authorization", "X-Devpod-User"} {
		if v := upgrade.Header.Values(h); len(v) > 0 {
			req.Header[http.CanonicalHeaderKey(h)] = v
		}
	}
	req.Header.Set(topicHeader, "1")
	return req, nil
}

// innerRoutes: the console's routes, as a topic's own request is given them.
func (s *Server) innerRoutes() http.Handler {
	s.innerOnce.Do(func() { s.inner = s.tracked(s.routes(), false) })
	return s.inner
}

// inProcess runs GET path through the console's own routes as the request
// that opened the socket, and returns the status and body.
func (s *Server) inProcess(ctx context.Context, upgrade *http.Request, path string) (int, []byte) {
	req, err := topicRequest(ctx, upgrade, path)
	if err != nil {
		return http.StatusBadRequest, nil
	}
	rec := &memResponse{header: http.Header{}, status: http.StatusOK}
	s.innerRoutes().ServeHTTP(rec, req)
	return rec.status, rec.body.Bytes()
}

// memResponse keeps a response in memory.
type memResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (m *memResponse) Header() http.Header         { return m.header }
func (m *memResponse) WriteHeader(status int)      { m.status = status }
func (m *memResponse) Write(b []byte) (int, error) { return m.body.Write(b) }
