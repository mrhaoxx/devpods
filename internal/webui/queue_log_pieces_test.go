// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/audit/store"
	"github.com/mrhaoxx/devpod/internal/webui"
)

func (o *memObjects) GetRange(_ context.Context, key string, start, end int64) (io.ReadCloser, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	b, ok := o.m[key]
	if !ok {
		return nil, errors.New("no such key")
	}
	o.ranged++
	return io.NopCloser(bytes.NewReader(b[start:min(end, int64(len(b)))])), nil
}

func (o *memObjects) Size(_ context.Context, key string) (int64, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	b, ok := o.m[key]
	if !ok {
		return 0, errors.New("no such key")
	}
	return int64(len(b)), nil
}

// keptWithLog: an ended job of owner kept in st, its rank 0's output at key.
func keptWithLog(t *testing.T, st *fakeAuditStore, id, owner, key string) {
	t.Helper()
	r := keptJob(id, owner, "kept", "Succeeded", 5)
	var status devpodv1alpha1.JobStatus
	_ = json.Unmarshal([]byte(r.Status), &status)
	status.Ranks = []devpodv1alpha1.JobRank{{Rank: 0, Node: "n1", Log: key}}
	status.Attempts = 1
	b, _ := json.Marshal(status)
	r.Status = string(b)
	if err := st.InsertJob(context.Background(), r, "log-"+id); err != nil {
		t.Fatal(err)
	}
}

func getLogs(t *testing.T, p *placeRig, user, id, query string) *httptest.ResponseRecorder {
	t.Helper()
	return doJSON(t, p.s.HandleJobLogsForTest(), "GET", "/api/jobs/"+id+"/logs?rank=0"+query, map[string]string{"id": id}, p.as(user), "")
}

// A kept log is read a piece at a time: its end, or the piece before an
// offset — cut at a line's start, saying where it is in the log — and
// searched on the server; without those, whole, as before.
func TestKeptLogInPieces(t *testing.T) {
	p, _ := queueRig(t, "lp", "lp-alice")
	st, objs := &fakeAuditStore{}, &memObjects{m: map[string][]byte{}}
	p.s.Audit = &webui.AuditDeps{Store: st, Objects: objs}
	var lines strings.Builder
	for i := range 10 {
		fmt.Fprintf(&lines, "line-%02d\n", i) // 8 bytes each
	}
	objs.m["k/ten"] = []byte(lines.String())
	objs.m["k/empty"] = nil
	objs.m["k/long"] = bytes.Repeat([]byte("x"), 100) // one line, never ended
	keptWithLog(t, st, "lpten", "lp-alice", "k/ten")
	keptWithLog(t, st, "lpemp", "lp-alice", "k/empty")
	keptWithLog(t, st, "lplng", "lp-alice", "k/long")
	// a progress bar's worth of one line, then a short last line
	objs.m["k/bar"] = append(append(bytes.Repeat([]byte("x"), 100), '\n'), []byte("Done\n")...)
	keptWithLog(t, st, "lpbar", "lp-alice", "k/bar")
	for name, c := range map[string]struct {
		id, query        string
		body             string
		size, start, end string
	}{
		"its end, cut at a line":       {"lpten", "&tail=20", "line-08\nline-09\n", "80", "64", "80"},
		"the piece before, cut":        {"lpten", "&before=64&bytes=20", "line-06\nline-07\n", "80", "48", "64"},
		"down to its start":            {"lpten", "&before=8&bytes=100", "line-00\n", "80", "0", "8"},
		"nothing before its start":     {"lpten", "&before=0&bytes=100", "", "80", "0", "0"},
		"smaller than the piece asked": {"lpten", "&tail=1000", lines.String(), "80", "0", "80"},
		"empty":                        {"lpemp", "&tail=10", "", "0", "0", "0"},
		"a line never ended, as it is": {"lplng", "&tail=10", "xxxxxxxxxx", "100", "90", "100"},
		// cutting at the line's start would drop most of the piece: it is given as it is
		"mostly one long line": {"lpbar", "&tail=50", strings.Repeat("x", 44) + "\nDone\n", "106", "56", "106"},
		// the piece before a line's start ends in that line's newline: never empty, never the same place again
		"the long line before": {"lpbar", "&before=101&bytes=50", strings.Repeat("x", 49) + "\n", "106", "51", "101"},
	} {
		rec := getLogs(t, p, "lp-alice", c.id, c.query)
		h := rec.Header()
		if rec.Code != http.StatusOK || rec.Body.String() != c.body || h.Get("X-Log-Size") != c.size || h.Get("X-Log-Start") != c.start || h.Get("X-Log-End") != c.end {
			t.Errorf("%s: %d %q size %s [%s,%s)", name, rec.Code, rec.Body.String(), h.Get("X-Log-Size"), h.Get("X-Log-Start"), h.Get("X-Log-End"))
		}
	}
	if objs.ranged == 0 {
		t.Fatal("the pieces were not read by range")
	}
	// whole, as before
	if rec := getLogs(t, p, "lp-alice", "lpten", ""); rec.Code != http.StatusOK || rec.Body.String() != lines.String() {
		t.Fatalf("whole: %d %q", rec.Code, rec.Body.String())
	}
	// searched on the server: where each matching line starts
	var found struct {
		Matches []struct {
			At   int64
			Line string
		}
		More bool
	}
	rec := getLogs(t, p, "lp-alice", "lpten", "&grep=LINE-07")
	if json.Unmarshal(rec.Body.Bytes(), &found) != nil || len(found.Matches) != 1 || found.Matches[0].At != 56 || found.Matches[0].Line != "line-07" || found.More {
		t.Fatalf("grep: %d %s", rec.Code, rec.Body)
	}
	// a log drawn with carriage returns only: searched a redraw at a time, not as one line held whole
	objs.m["k/cr"] = []byte(strings.Repeat("step 1/9\r", 20000) + "final needle\r")
	keptWithLog(t, st, "lpcr", "lp-alice", "k/cr")
	rec = getLogs(t, p, "lp-alice", "lpcr", "&grep=needle")
	if json.Unmarshal(rec.Body.Bytes(), &found) != nil || len(found.Matches) != 1 || found.Matches[0].Line != "final needle" || found.Matches[0].At != 180000 {
		t.Fatalf("grep over carriage returns: %d %s", rec.Code, rec.Body)
	}
	// another's job: not its output
	if rec := getLogs(t, p, "lp-bob", "lpten", "&tail=20"); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Fatalf("bob reads alice's log: %d", rec.Code)
	}
}

// A running rank's output: its last lines when asked (Kubernetes' own
// option), searched from its start, and — followed with cr=1 — a line
// redrawn in place told from a line ended.
func TestRunningLogTailAndRedrawnLines(t *testing.T) {
	p, _ := queueRig(t, "lr", "lr-alice")
	var tail int64
	out := "a\rb\rc\nd\r\ne"
	p.s.PodLogs = func(ctx context.Context, _, _, _, _ string, _ bool) (io.ReadCloser, error) {
		tail = webui.TailLines(ctx)
		return io.NopCloser(strings.NewReader(out)), nil
	}
	id := submit(t, p, "lr-alice", 1, 1, nil)
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	if rec := getLogs(t, p, "lr-alice", id, "&tailLines=5000"); rec.Code != http.StatusOK || tail != 5000 {
		t.Fatalf("tailLines: %d, asked %d", rec.Code, tail)
	}
	if getLogs(t, p, "lr-alice", id, ""); tail != 0 {
		t.Fatalf("without it: %d", tail)
	}
	// as before: a line each, however it ended
	if got := getLogs(t, p, "lr-alice", id, "&follow=1").Body.String(); got != "data: a\n\ndata: b\n\ndata: c\n\ndata: d\n\ndata: e\n\n" {
		t.Fatalf("follow: %q", got)
	}
	// cr=1: a carriage return redraws the line, a newline ends it, what is
	// left open at the end is a part
	want := "event: cr\ndata: a\n\nevent: cr\ndata: b\n\ndata: c\n\nevent: cr\ndata: d\n\nevent: nl\ndata: \n\nevent: part\ndata: e\n\n"
	if got := getLogs(t, p, "lr-alice", id, "&follow=1&cr=1").Body.String(); got != want {
		t.Fatalf("follow, cr=1:\n%q\nwant\n%q", got, want)
	}
	// a line that never ends is bounded there too: it goes in pieces
	out = strings.Repeat("x", 70000)
	if got := getLogs(t, p, "lr-alice", id, "&follow=1&cr=1").Body.String(); !strings.HasPrefix(got, "data: "+strings.Repeat("x", 64<<10)+"\n\n") || strings.Count(got, "x") != 70000 {
		t.Fatalf("a long open line, cr=1: %d bytes, begins %q", len(got), got[:40])
	}
	out = "one\ntwo needle\nthree\nNeedle four\n"
	var found struct {
		Matches []struct {
			At   int64
			Line string
		}
	}
	rec := getLogs(t, p, "lr-alice", id, "&grep=needle")
	if json.Unmarshal(rec.Body.Bytes(), &found) != nil || len(found.Matches) != 2 || found.Matches[0].At != 1 || found.Matches[1].At != 3 {
		t.Fatalf("grep a running rank: %d %s", rec.Code, rec.Body)
	}
	_ = store.JobLogKey
}

// All of a running job's ranks are followed in one stream, each event
// saying its rank (a page of many ranks holds one connection, not one each).
func TestFollowAllRanksInOneStream(t *testing.T) {
	p, _ := queueRig(t, "lm", "lm-alice")
	p.s.PodLogs = func(_ context.Context, _, _, pod, _ string, follow bool) (io.ReadCloser, error) {
		if !follow {
			return nil, errors.New("asked without follow")
		}
		return io.NopCloser(strings.NewReader("from " + pod[len(pod)-1:] + "\nbar\rdone")), nil
	}
	id := submit(t, p, "lm-alice", 1, 1, map[string]any{"tasksPerNode": 2}) // two ranks on the rig's one machine
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	rec := doJSON(t, p.s.HandleJobLogsForTest(), "GET", "/api/jobs/"+id+"/logs?rank=all&follow=1&cr=1", map[string]string{"id": id}, p.as("lm-alice"), "")
	got := rec.Body.String()
	for _, want := range []string{
		"event: line.0\ndata: from 0\n\n", "event: line.1\ndata: from 1\n\n",
		"event: cr.0\ndata: bar\n\n", "event: cr.1\ndata: bar\n\n",
		"event: part.0\ndata: done\n\n", "event: part.1\ndata: done\n\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("no %q in\n%s", want, got)
		}
	}
	if rec.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("content type %q", rec.Header().Get("Content-Type"))
	}
}
