// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/webui/ws"
)

// events reads the events of subscription id until it ends, and how.
func (s *sock) events(id string, d time.Duration) (events []ws.Out, behind bool, end *ws.Error) {
	s.t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		out, ok := s.read(time.Until(deadline))
		if !ok || out.ID != id {
			continue
		}
		switch {
		case out.Error != nil:
			return events, behind, out.Error
		case out.Behind:
			behind = true
		case out.Event != "":
			events = append(events, out)
		}
	}
	s.t.Fatalf("subscription %s did not end within %s (%d events)", id, d, len(events))
	return nil, false, nil
}

// A rank's output over the socket is what its log stream says, event for
// event, and ends when that does.
func TestWSOutputMirrorsSSE(t *testing.T) {
	p, srv := wsRig(t, "oa", "oa-alice")
	p.s.PodLogs = func(context.Context, string, string, string, string, bool) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("one\ntwo\rthree\n")), nil
	}
	id := submit(t, p, "oa-alice", 1, 1, nil)
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	s := wsDial(t, srv, p.as("oa-alice"))
	s.sub("o", "job.output", map[string]any{"id": id, "ranks": 0})
	events, _, end := s.events("o", 5*time.Second)
	var got []string
	for _, e := range events {
		got = append(got, e.Event+"="+e.Text)
	}
	if want := "line=one cr=two line=three"; strings.Join(got, " ") != want {
		t.Fatalf("events %q, want %q", got, want)
	}
	if end.Code != ws.Ended {
		t.Fatalf("ended with %+v", end)
	}
}

func TestWSOutputAllRanks(t *testing.T) {
	p, srv := wsRig(t, "or", "or-alice")
	p.s.PodLogs = func(_ context.Context, _, _, pod, _ string, _ bool) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("from " + pod[len(pod)-1:] + "\n")), nil
	}
	id := submit(t, p, "or-alice", 1, 1, map[string]any{"tasksPerNode": 2})
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	s := wsDial(t, srv, p.as("or-alice"))
	s.sub("o", "job.output", map[string]any{"id": id, "ranks": "all", "tailLines": 500})
	events, _, _ := s.events("o", 5*time.Second)
	got := map[string]bool{}
	for _, e := range events {
		got[e.Event+"="+e.Text] = true
	}
	if !got["line.0=from 0"] || !got["line.1=from 1"] || len(got) != 2 {
		t.Fatalf("events %v", got)
	}
}

// Whoever the request refuses, the topic refuses the same.
func TestWSOutputNotOwner(t *testing.T) {
	p, srv := wsRig(t, "on", "on-alice")
	p.s.PodLogs = fakeLogs
	id := submit(t, p, "on-alice", 1, 1, nil)
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	bob := p.as("on-bob")
	status, _ := getRaw(t, srv, "/api/jobs/"+id+"/logs?rank=0&follow=1&cr=1", bob)
	s := wsDial(t, srv, bob)
	s.sub("o", "job.output", map[string]any{"id": id, "ranks": 0})
	events, _, end := s.events("o", 5*time.Second)
	if len(events) != 0 || end.Status != status || status != http.StatusForbidden {
		t.Fatalf("the request says %d; the topic %d events and %+v", status, len(events), end)
	}
	for _, bad := range []map[string]any{{"id": id}, {"id": id, "ranks": "some"}, {"id": id, "ranks": -1}, {"id": id, "ranks": 0, "tailLines": -5}} {
		s.sub("x", "job.output", bad)
		if out := s.until("x", 5*time.Second, func(ws.Out) bool { return true }); out.Error == nil || out.Error.Code != "BAD_PARAMS" {
			t.Fatalf("%v: %+v", bad, out)
		}
	}
}

// A job that prints faster than its page reads: what is kept for the page
// is bounded, the page is told it fell behind, and the socket's other
// subscriptions are not held up behind the output.
func TestWSOutputSlowReader(t *testing.T) {
	p, srv := wsRig(t, "os", "os-alice")
	const lines, width = 2000, 16 << 10
	pad := strings.Repeat("x", width)
	printed := make(chan struct{}) // closed when the job has printed it all
	var once sync.Once
	p.s.PodLogs = func(context.Context, string, string, string, string, bool) (io.ReadCloser, error) {
		pr, pw := io.Pipe()
		go func() {
			for i := range lines {
				if _, err := fmt.Fprintf(pw, "%d %s\n", i, pad); err != nil {
					return
				}
			}
			_ = pw.Close()
			once.Do(func() { close(printed) })
		}()
		return pr, nil
	}
	var high atomic.Int64
	p.s.SocketOptionsForTest(func(o *ws.Options) {
		o.StreamBuffer = 8
		o.StreamHigh = func(n int) {
			for {
				if cur := high.Load(); int64(n) <= cur || high.CompareAndSwap(cur, int64(n)) {
					return
				}
			}
		}
	})
	id := submit(t, p, "os-alice", 1, 1, nil)
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	s := wsDial(t, srv, p.as("os-alice"))
	s.sub("o", "job.output", map[string]any{"id": id, "ranks": 0})
	// it prints all of it — far more than a socket holds — while the page
	// reads nothing: no pace of either side decides whether it falls behind
	select {
	case <-printed:
	case <-time.After(30 * time.Second):
		t.Fatal("the job never finished printing")
	}
	s.sub("j", "job", map[string]any{"id": id})
	var behind, job, ended bool
	last := ""
	deadline := time.Now().Add(20 * time.Second)
	for !(ended && job) && time.Now().Before(deadline) {
		out, ok := s.read(time.Until(deadline))
		if !ok {
			break
		}
		switch {
		case out.ID == "j" && out.Data != nil:
			job = true
		case out.ID == "o" && out.Behind:
			behind = true
		case out.ID == "o" && out.Event != "":
			last, _, _ = strings.Cut(out.Text, " ")
		case out.ID == "o" && out.Error != nil:
			ended = true
		}
	}
	if !ended || last != fmt.Sprint(lines-1) {
		t.Fatalf("ended %v, the last line read is %q", ended, last)
	}
	if !behind {
		t.Fatal("it was not told it fell behind")
	}
	if !job {
		t.Fatal("the job's own answer never came")
	}
	if high.Load() > 8 {
		t.Fatalf("%d events were kept for it at once", high.Load())
	}
}

// Letting go of the output stops the console reading it.
func TestWSOutputUnsubStopsReading(t *testing.T) {
	p, srv := wsRig(t, "ou", "ou-alice")
	stopped := make(chan struct{})
	p.s.PodLogs = func(ctx context.Context, _, _, _, _ string, _ bool) (io.ReadCloser, error) {
		pr, pw := io.Pipe()
		_, _ = io.WriteString(io.Discard, "")
		go func() {
			_, _ = pw.Write([]byte("first\n"))
			<-ctx.Done()
			close(stopped)
			_ = pw.Close()
		}()
		return pr, nil
	}
	id := submit(t, p, "ou-alice", 1, 1, nil)
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	s := wsDial(t, srv, p.as("ou-alice"))
	s.sub("o", "job.output", map[string]any{"id": id, "ranks": 0})
	s.until("o", 5*time.Second, func(o ws.Out) bool { return o.Event == "line" && o.Text == "first" })
	b := []byte(`{"op":"unsub","id":"o"}`)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.c.Write(ctx, 1, b); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the rank's log is still being read")
	}
}
