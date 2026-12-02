// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/audit/store"
	"github.com/mrhaoxx/devpod/internal/webui/clusters"
)

// A job's ranks write to their Pods' logs. While a rank runs its log is
// read live (through its cluster's agent); when the job ends each rank's
// is kept in the audit object store (as long as session recordings),
// before the ranks are deleted.

// maxRankLog bounds one rank's kept output.
const maxRankLog = 256 << 20

// rankContainer: the container a job's ranks run their command in.
func rankContainer(j *devpodv1alpha1.Job, rank int32) string {
	tmpl := &j.Spec.Template
	if role, _ := j.Spec.RoleOf(rank); role != nil {
		tmpl = &role.Template // a job of roles: its role's
	}
	if len(tmpl.Spec.Containers) == 0 {
		return ""
	}
	return tmpl.Spec.Containers[0].Name
}

// keepAndStop deletes j's ranks, keeping their output to its end under
// key(rank): each rank's log is opened, followed, before the ranks are
// told to stop, and read until its container is gone — what a rank says
// while shutting down (a checkpoint saved) is kept too. Best effort: a
// log that cannot be opened or kept is left out; ctx bounds it all.
// Without kept output it only deletes them.
func (s *Server) keepAndStop(ctx context.Context, cc *clusters.ClusterClients, j *devpodv1alpha1.Job, key func(rank int32) string) {
	streams := make([]io.ReadCloser, j.Spec.Ranks())
	// what it keeps with and where, as they are now (this runs on)
	podLogs, objects := s.PodLogs, store.ObjectStore(nil)
	if s.keepsRankLogs() {
		objects = s.Audit.Objects
		// each is given a while to open, no more: a cluster's link may have
		// no connection to spare (after the console was rolled, say), and
		// the ranks — still running, of a job stopped for another — are not
		// to hold their machines for it
		wait := 15 * time.Second
		if s.Queue != nil && s.Queue.LogOpenTimeout > 0 {
			wait = s.Queue.LogOpenTimeout
		}
		var wg sync.WaitGroup
		for r := int32(0); r < j.Spec.Ranks(); r++ {
			wg.Add(1)
			go func() { // opened together: stopping waits for the slowest only
				defer wg.Done()
				octx, cancel := context.WithCancel(ctx) // the stream's, while it is read
				type opened struct {
					rc  io.ReadCloser
					err error
				}
				done := make(chan opened, 1)
				go func() {
					rc, err := podLogs(octx, rankCluster(j, r), s.NS, rankNameOf(j, r), rankContainer(j, r), true)
					done <- opened{rc, err}
				}()
				select {
				case o := <-done:
					if o.err != nil {
						cancel()
						slog.Info("queue_logs", "job", j.Name, "rank", r, "err", o.err)
						return
					}
					streams[r] = cancelOnClose{o.rc, cancel}
				case <-time.After(wait):
					cancel()
					slog.Warn("queue_logs", "job", j.Name, "rank", r, "err", "its log did not open in "+wait.String()+": left out")
					go func() { // opened after all: closed
						if o := <-done; o.rc != nil {
							_ = o.rc.Close()
						}
					}()
				}
			}()
		}
		wg.Wait()
	}
	s.deleteRanks(ctx, cc, j)
	var wg sync.WaitGroup
	for r, rc := range streams {
		if rc == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { _ = rc.Close() }()
			if err := objects.Put(ctx, key(int32(r)), io.LimitReader(rc, maxRankLog), -1); err != nil {
				slog.Warn("queue_logs", "job", j.Name, "rank", r, "err", err)
			}
		}()
	}
	wg.Wait()
}

// handleJobLogs serves GET /api/jobs/{id}/logs?rank=N[&follow=1]: a
// rank's output — live from its Pod while there (follow: as server-sent
// events, a line each), else what was kept. Its owner's and admins'.
func (s *Server) handleJobLogs(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	j, ok := s.jobFor(w, r, sess, true)
	if !ok {
		return
	}
	// ?rank=all&follow=1: every rank still there, in one stream
	if r.URL.Query().Get("rank") == "all" && r.URL.Query().Get("follow") == "1" {
		s.followRanks(w, r, j)
		return
	}
	rank, err := strconv.Atoi(r.URL.Query().Get("rank"))
	if err != nil || rank < 0 || rank >= int(j.Spec.Ranks()) {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", fmt.Sprintf("rank is 0 to %d", j.Spec.Ranks()-1), nil)
		return
	}
	if !s.reaches(r.Context(), rankCluster(j, int32(rank))) {
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "no such rank", nil)
		return
	}
	// ?attempt=N: the output of an earlier start (one that did not end
	// the job: preempted, queued again), as kept
	if v := r.URL.Query().Get("attempt"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > int(j.Status.Attempts) {
			s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", fmt.Sprintf("attempt is 1 to %d", j.Status.Attempts), nil)
			return
		}
		if n < int(j.Status.Attempts) || (n == int(j.Status.Attempts) && j.Status.Phase == devpodv1alpha1.JobQueued) {
			s.keptLog(w, r, store.JobAttemptLogKey(logCluster(j), j.Name, int32(n), int32(rank)))
			return
		}
	}
	q := r.URL.Query()
	follow, grep := q.Get("follow") == "1" && !q.Has("grep"), q.Get("grep")
	if !jobEnded(j.Status.Phase) && s.PodLogs != nil {
		ctx := r.Context()
		// ?tailLines=N: its last lines only (the page opens at the end)
		if n, err := strconv.ParseInt(q.Get("tailLines"), 10, 64); err == nil && n > 0 && grep == "" {
			ctx = WithTailLines(ctx, n)
		}
		rc, err := s.PodLogs(ctx, rankCluster(j, int32(rank)), s.NS, rankNameOf(j, int32(rank)), rankContainer(j, int32(rank)), follow)
		if err == nil {
			defer func() { _ = rc.Close() }()
			if grep != "" {
				s.grepLog(w, rc, grep, true)
				return
			}
			if follow {
				sseLines(w, rc, q.Get("cr") == "1")
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = io.Copy(w, rc)
			return
		}
	}
	key := ""
	for _, rk := range j.Status.Ranks {
		if int(rk.Rank) == rank {
			key = rk.Log
		}
	}
	s.keptLog(w, r, key)
}

// keptOut answers with the kept output at key as the request asks it: a
// piece, a search, or whole.
func (s *Server) keptOut(w http.ResponseWriter, r *http.Request, key string) {
	switch grep := r.URL.Query().Get("grep"); {
	case grep != "" && key != "" && s.Audit != nil && s.Audit.Objects != nil:
		rc, err := s.Audit.Objects.Get(r.Context(), key)
		if err != nil {
			s.writeErr(w, http.StatusNotFound, "NO_LOGS", "this rank's kept output cannot be read: "+err.Error(), nil)
			return
		}
		defer func() { _ = rc.Close() }()
		s.grepLog(w, rc, grep, false)
	case logPieceAsked(r):
		s.keptLogPiece(w, r, key)
	default:
		s.keptLogWhole(w, r, key)
	}
}

// keptLog answers with the kept output at key ("": none was kept).
func (s *Server) keptLog(w http.ResponseWriter, r *http.Request, key string) { s.keptOut(w, r, key) }

// keptLogWhole answers with all of the kept output at key.
func (s *Server) keptLogWhole(w http.ResponseWriter, r *http.Request, key string) {
	if key == "" || s.Audit == nil || s.Audit.Objects == nil {
		s.writeErr(w, http.StatusNotFound, "NO_LOGS", "this rank's output is not there (not running, and none was kept)", nil)
		return
	}
	rc, err := s.Audit.Objects.Get(r.Context(), key)
	if err != nil {
		s.writeErr(w, http.StatusNotFound, "NO_LOGS", "this rank's kept output cannot be read: "+err.Error(), nil)
		return
	}
	defer func() { _ = rc.Close() }()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.Copy(w, rc)
}

// maxEventLine: a line of output longer than this goes as several events.
const maxEventLine = 64 << 10

// sseLines streams rc as server-sent events, one line each, until it or
// the caller ends. A line ends at \n, \r\n or a lone \r (a progress bar
// drawn again); one longer than maxEventLine goes in pieces — neither
// ends the stream.
//
// marked (the page's ?cr=1): how a line ended is said, so a line drawn
// again can be drawn in place — a message is a line ended by \n; event cr
// one ended by \r (what comes next overwrites it); event nl the \n after
// such a \r (it ends that line as it stands); event part what a line
// holds so far, sent when nothing more has come (a prompt, a progress bar
// written without its \r yet) and again as it grows.
func sseLines(w http.ResponseWriter, rc io.Reader, marked bool) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	fl, _ := w.(http.Flusher)
	br := bufio.NewReaderSize(rc, 64<<10)
	line := make([]byte, 0, 256)
	dirty := false // written, not flushed
	send := func(event string, data []byte) bool {
		var err error
		if event != "" {
			_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
		} else {
			_, err = fmt.Fprintf(w, "data: %s\n\n", data)
		}
		dirty = true
		return err == nil
	}
	emit := func(event string) bool {
		ok := send(event, line)
		line = line[:0]
		return ok
	}
	afterCR := false
	split := false // the line so far went out in pieces: its end sends nothing more
	parted := -1   // marked: how much of the open line went out as a part
	for {
		if br.Buffered() == 0 {
			// nothing more has come: an open line is shown as far as it goes
			if marked && len(line) > 0 && len(line) != parted {
				if !send("part", line) {
					return
				}
				parted = len(line)
			}
			if dirty && fl != nil {
				fl.Flush() // what has come is out before waiting for more
				dirty = false
			}
		}
		b, err := br.ReadByte()
		if err != nil {
			if len(line) > 0 && !(marked && len(line) == parted) {
				if marked {
					emit("part")
				} else {
					emit("")
				}
			}
			if fl != nil {
				fl.Flush()
			}
			return
		}
		switch {
		case b == '\n' && afterCR: // the \n of a \r\n: the line went at the \r
			if marked && !send("nl", nil) {
				return
			}
		case b == '\n' || b == '\r':
			event := ""
			if marked && b == '\r' {
				event = "cr"
			}
			if (len(line) > 0 || !split || marked) && !emit(event) {
				return
			}
			split, parted = false, -1
		default:
			line = append(line, b)
			if len(line) >= maxEventLine {
				// a line that never ends: out in pieces (marked: each a line
				// of its own — it is not held, nor sent again as it grows)
				if !emit("") {
					return
				}
				split, parted = !marked, -1
			}
		}
		afterCR = b == '\r'
	}
}

// followRanks streams the output of all of a job's ranks that are there
// as one stream of server-sent events, each event named <kind>.<rank>
// (line, and — with ?cr=1 — cr, nl, part: sseLines), until the ranks'
// logs or the caller end. ?tailLines=N: from each rank's last lines.
func (s *Server) followRanks(w http.ResponseWriter, r *http.Request, j *devpodv1alpha1.Job) {
	q, ctx := r.URL.Query(), r.Context()
	if n, err := strconv.ParseInt(q.Get("tailLines"), 10, 64); err == nil && n > 0 {
		ctx = WithTailLines(ctx, n)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if jobEnded(j.Status.Phase) || s.PodLogs == nil {
		return
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for rank := int32(0); rank < j.Spec.Ranks(); rank++ {
		if !s.reaches(ctx, rankCluster(j, rank)) {
			continue // in a cluster the token does not name
		}
		rc, err := s.PodLogs(ctx, rankCluster(j, rank), s.NS, rankNameOf(j, rank), rankContainer(j, rank), true)
		if err != nil {
			continue // not there (yet, or any more)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { _ = rc.Close() }()
			sseLines(&rankEvents{w: w, mu: &mu, rank: strconv.Itoa(int(rank))}, rc, q.Get("cr") == "1")
		}()
	}
	wg.Wait()
}

// rankEvents: one rank's share of a stream several ranks write — each of
// its events named with its rank, written whole.
type rankEvents struct {
	w    http.ResponseWriter
	mu   *sync.Mutex
	rank string
}

func (e *rankEvents) Header() http.Header { return http.Header{} } // the stream's are said already
func (e *rankEvents) WriteHeader(int)     {}

// Write takes one event as sseLines writes it ("event: kind\ndata: …" or
// "data: …") and names it kind.rank (line.rank).
func (e *rankEvents) Write(p []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var err error
	if rest, ok := bytes.CutPrefix(p, []byte("event: ")); ok {
		kind, data, _ := bytes.Cut(rest, []byte("\n"))
		_, err = fmt.Fprintf(e.w, "event: %s.%s\n%s", kind, e.rank, data)
	} else {
		_, err = fmt.Fprintf(e.w, "event: line.%s\n%s", e.rank, p)
	}
	return len(p), err
}

func (e *rankEvents) Flush() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if fl, ok := e.w.(http.Flusher); ok {
		fl.Flush()
	}
}

// cancelOnClose: a stream whose context ends when it is closed.
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}
