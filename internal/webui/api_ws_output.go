// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/mrhaoxx/devpod/internal/webui/ws"
)

// A job's output on the socket (the topic job.output): the log stream's
// own request (GET /api/jobs/{id}/logs?…&follow=1&cr=1), made by the
// console as the socket's viewer, each of its server-sent events passed
// on under the name it has there — line, cr, nl, part; of all ranks at
// once, line.<rank> and so on. It ends when that stream does.

// outputPath: the log stream's request, of the sub's params — id, ranks
// ("all" or one rank's number), tailLines (from each rank's last lines).
func outputPath(raw json.RawMessage) (string, error) {
	var p struct {
		ID        string          `json:"id"`
		Ranks     json.RawMessage `json:"ranks"`
		TailLines *int64          `json:"tailLines"`
	}
	if err := topicParams(raw, &p); err != nil {
		return "", err
	}
	if !topicID.MatchString(p.ID) || p.ID == "free" || p.ID == "limits" {
		return "", errors.New("id: a job's id")
	}
	q := url.Values{"follow": {"1"}, "cr": {"1"}}
	var all string
	var rank int
	switch {
	case json.Unmarshal(p.Ranks, &all) == nil && all == "all":
		q.Set("rank", "all")
	case json.Unmarshal(p.Ranks, &rank) == nil && rank >= 0 && len(p.Ranks) > 0:
		q.Set("rank", strconv.Itoa(rank))
	default:
		return "", errors.New(`ranks: "all" or a rank's number`)
	}
	if p.TailLines != nil {
		if *p.TailLines <= 0 {
			return "", errors.New("tailLines: more than 0")
		}
		q.Set("tailLines", strconv.FormatInt(*p.TailLines, 10))
	}
	return "/api/jobs/" + p.ID + "/logs?" + q.Encode(), nil
}

// outputStream: the stream of the log request at path, as upgrade's viewer.
func (s *Server) outputStream(upgrade *http.Request, path string) ws.Stream {
	return func(ctx context.Context, emit func(event, text string)) *ws.Error {
		req, err := topicRequest(ctx, upgrade, path)
		if err != nil {
			return &ws.Error{Status: http.StatusBadRequest, Code: "BAD_PARAMS", Message: err.Error()}
		}
		w := &eventsResponse{header: http.Header{}, status: http.StatusOK, emit: emit}
		s.innerRoutes().ServeHTTP(w, req)
		switch {
		case w.status != http.StatusOK:
			return topicError(w.status, w.other.Bytes())
		case !w.events:
			// answered, but not as a stream: the job has ended and what was
			// kept of its output is read by its request
			return &ws.Error{Status: http.StatusConflict, Code: "NOT_LIVE", Message: "its output is not live any more: read what was kept"}
		}
		return nil // it had no more to say: ended
	}
}

// eventsResponse takes a response that is server-sent events and passes
// each event on; one that is not is kept (an error's body).
type eventsResponse struct {
	header http.Header
	status int
	emit   func(event, text string)

	started bool
	events  bool         // it is text/event-stream
	buf     []byte       // an event not yet whole
	other   bytes.Buffer // what was written, of a response that is not events
}

func (e *eventsResponse) Header() http.Header { return e.header }
func (e *eventsResponse) Flush()              {}

func (e *eventsResponse) WriteHeader(status int) {
	if !e.started {
		e.started, e.status = true, status
		e.events = status == http.StatusOK && strings.HasPrefix(e.header.Get("Content-Type"), "text/event-stream")
	}
}

func (e *eventsResponse) Write(p []byte) (int, error) {
	if !e.started {
		e.WriteHeader(http.StatusOK)
	}
	if !e.events {
		if e.other.Len() < 64<<10 {
			e.other.Write(p)
		}
		return len(p), nil
	}
	e.buf = append(e.buf, p...)
	for {
		i := bytes.Index(e.buf, []byte("\n\n"))
		if i < 0 {
			return len(p), nil
		}
		e.event(e.buf[:i])
		e.buf = e.buf[i+2:]
	}
}

// event passes one server-sent event on: its name (none: line), its data.
func (e *eventsResponse) event(block []byte) {
	name, data, has := "line", []string(nil), false
	for _, l := range bytes.Split(block, []byte("\n")) {
		switch {
		case bytes.HasPrefix(l, []byte("event:")):
			name = strings.TrimSpace(string(l[len("event:"):]))
		case bytes.HasPrefix(l, []byte("data:")):
			has = true
			data = append(data, strings.TrimPrefix(string(l[len("data:"):]), " "))
		}
	}
	if has {
		e.emit(name, strings.Join(data, "\n"))
	}
}
