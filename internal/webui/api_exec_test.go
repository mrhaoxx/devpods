// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/audit/store"
	"github.com/mrhaoxx/devpod/internal/execline"
	"github.com/mrhaoxx/devpod/internal/webui"
)

// exec from outside a job (design 2026-12-01): a command run in a DevPod
// through the gateway, as the web terminal goes — for who may open a
// terminal there.

type execAsk struct{ user, devpod, line, stdin string }

// fakeExec stands in for the way through the gateway: it notes what was
// asked, writes "out" and "err", and ends with code.
func fakeExec(s *webui.Server, code int) (asked func() []execAsk) {
	var mu sync.Mutex
	var got []execAsk
	s.Exec = func(_ context.Context, user, devpod, _ string, _ func(context.Context) (net.Conn, error), line string, stdin io.Reader, out, errw io.Writer) (int, error) {
		in := ""
		if stdin != nil {
			b, _ := io.ReadAll(stdin)
			in = string(b)
		}
		mu.Lock()
		got = append(got, execAsk{user, devpod, line, in})
		mu.Unlock()
		_, _ = io.WriteString(out, "out")
		_, _ = io.WriteString(errw, "err")
		return code, nil
	}
	return func() []execAsk { mu.Lock(); defer mu.Unlock(); return append([]execAsk(nil), got...) }
}

// execReq posts an exec and reads its frames: the output, the error
// output, the exit code (-1: none said), and the HTTP status with its
// error code when refused.
func execReq(t *testing.T, srv *httptest.Server, path string, c *http.Cookie, body map[string]any) (status int, errCode, out, errOut string, exit int) {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(c)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	exit = -1
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error struct{ Code string } `json:"error"`
			Code  string                `json:"code"`
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = json.Unmarshal(raw, &e)
		if e.Code == "" {
			e.Code = e.Error.Code
		}
		return resp.StatusCode, e.Code, "", string(raw), exit
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var f struct {
			O, E   *string
			Ob, Eb []byte
			X      *int
		}
		if err := json.Unmarshal(sc.Bytes(), &f); err != nil {
			t.Fatalf("frame %q: %v", sc.Text(), err)
		}
		switch {
		case f.O != nil:
			out += *f.O
		case f.E != nil:
			errOut += *f.E
		case f.Ob != nil:
			out += string(f.Ob)
		case f.Eb != nil:
			errOut += string(f.Eb)
		case f.X != nil:
			exit = *f.X
		}
	}
	return resp.StatusCode, "", out, errOut, exit
}

func TestExecInADevPod(t *testing.T) {
	p := newPlaceRig(t, "ex")
	asked := fakeExec(p.s, 3)
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	name := p.create("ex-alice", http.StatusCreated)
	path := "/api/devpods/" + name + "/exec"
	argv := []any{"python", "-c", "print('a b')"}

	// not running yet: said, nothing asked of the gateway
	if st, code, _, _, _ := execReq(t, srv, path, p.as("ex-alice"), map[string]any{"argv": argv}); st != http.StatusConflict || code != "NOT_RUNNING" {
		t.Fatalf("not running: %d %s", st, code)
	}
	setRank(t, name, devpodv1alpha1.DevPodRunning, nil)

	// the owner: the output, the error output apart, the command's exit code
	waitFor(t, func() bool {
		st, _, _, _, _ := execReq(t, srv, path, p.as("ex-alice"), map[string]any{"argv": argv, "stdin": base64.StdEncoding.EncodeToString([]byte("in"))})
		return st == http.StatusOK
	})
	st, _, out, errOut, exit := execReq(t, srv, path, p.as("ex-alice"), map[string]any{"argv": argv, "stdin": base64.StdEncoding.EncodeToString([]byte("in"))})
	if st != http.StatusOK || out != "out" || errOut != "err" || exit != 3 {
		t.Fatalf("exec: %d out %q err %q exit %d", st, out, errOut, exit)
	}
	last := asked()[len(asked())-1]
	if last.user != "ex-alice" || last.devpod != name || last.line != execline.Command([]string{"python", "-c", "print('a b')"}, false) || last.stdin != "in" {
		t.Fatalf("asked of the gateway: %+v", last)
	}

	// detached: the detached line
	if st, _, _, _, exit := execReq(t, srv, path, p.as("ex-alice"), map[string]any{"argv": []any{"sleep 9"}, "detach": true}); st != http.StatusOK || exit != 3 {
		t.Fatalf("detached: %d exit %d", st, exit)
	}
	if last := asked()[len(asked())-1]; last.line != execline.Command([]string{"sleep 9"}, true) {
		t.Fatalf("detached line: %q", last.line)
	}

	// no command
	if st, code, _, _, _ := execReq(t, srv, path, p.as("ex-alice"), map[string]any{"argv": []any{}}); st != http.StatusBadRequest || code != "BAD_REQUEST" {
		t.Fatalf("no command: %d %s", st, code)
	}
	// another's DevPod is not there for one who is not let in; an admin is
	// told to become a collaborator, as for the web terminal
	n := len(asked())
	if st, _, _, _, _ := execReq(t, srv, path, p.as("ex-bob"), map[string]any{"argv": argv}); st != http.StatusNotFound {
		t.Fatalf("another's: %d", st)
	}
	if st, _, _, _, _ := execReq(t, srv, path, forge(p.sm, "ex-root", true), map[string]any{"argv": argv}); st != http.StatusForbidden {
		t.Fatalf("an admin who is no collaborator: %d", st)
	}
	if len(asked()) != n {
		t.Fatal("a refused exec reached the gateway")
	}
}

// The right to exec is the web terminal's: the token scope "shell".
func TestExecScope(t *testing.T) {
	for _, route := range []string{"POST /api/devpods/{name}/exec", "POST /api/jobs/{id}/exec"} {
		if got := webui.RouteScopeForTest(route); got != "shell" {
			t.Errorf("%s: scope %q, want shell", route, got)
		}
	}
}

// A job's replica from outside: the rank's DevPod, by the same way.
func TestExecInAJobsReplica(t *testing.T) {
	p, _ := queueRig(t, "xj", "xj-alice")
	asked := fakeExec(p.s, 0)
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	v := submitRoles(t, p, p.as("xj-alice"), map[string]any{"yaml": rolesYAML()}, http.StatusCreated)
	roundUntil(t, p, v.ID, devpodv1alpha1.JobStarting)
	ranksBecome(t, v.ID, 3)
	w1 := "xj-alice-" + v.ID + "-worker-1"
	path := "/api/jobs/" + v.ID + "/exec?rank=2"
	// its replica not running yet
	if st, code, _, _, _ := execReq(t, srv, path, p.as("xj-alice"), map[string]any{"argv": []any{"true"}}); st != http.StatusConflict || code != "NOT_RUNNING" {
		t.Fatalf("a replica not running: %d %s", st, code)
	}
	setRank(t, w1, devpodv1alpha1.DevPodRunning, nil)
	waitFor(t, func() bool {
		st, _, _, _, exit := execReq(t, srv, path, p.as("xj-alice"), map[string]any{"argv": []any{"true"}})
		return st == http.StatusOK && exit == 0
	})
	if last := asked()[len(asked())-1]; last.devpod != w1 || last.user != "xj-alice" {
		t.Fatalf("asked: %+v, want the rank's DevPod %s", last, w1)
	}
	if st, _, _, _, _ := execReq(t, srv, "/api/jobs/"+v.ID+"/exec?rank=3", p.as("xj-alice"), map[string]any{"argv": []any{"true"}}); st != http.StatusBadRequest {
		t.Fatalf("a rank the job has not: %d", st)
	}
	if st, _, _, _, _ := execReq(t, srv, path, p.as("xj-bob"), map[string]any{"argv": []any{"true"}}); st != http.StatusNotFound && st != http.StatusForbidden {
		t.Fatalf("another's job: %d", st)
	}
}

// What a command writes comes through byte for byte: a character cut in
// two by the way it was read, and bytes that are no text at all.
func TestExecOutputIsExact(t *testing.T) {
	p := newPlaceRig(t, "eb")
	want := "前半" + "\xff\xfe\x00bin" + "后半"
	p.s.Exec = func(_ context.Context, _, _, _ string, _ func(context.Context) (net.Conn, error), _ string, _ io.Reader, out, errw io.Writer) (int, error) {
		b := []byte("中文")
		_, _ = out.Write(b[:4]) // "中" and the first byte of "文"
		_, _ = out.Write(b[4:])
		_, _ = errw.Write([]byte(want[:7]))
		_, _ = errw.Write([]byte(want[7:]))
		_, _ = out.Write([]byte("tail\xe4")) // ends in half a character: all the same, as written
		return 0, nil
	}
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	name := p.create("eb-alice", http.StatusCreated)
	setRank(t, name, devpodv1alpha1.DevPodRunning, nil)
	var out, errOut string
	waitFor(t, func() bool {
		var st, exit int
		st, _, out, errOut, exit = execReq(t, srv, "/api/devpods/"+name+"/exec", p.as("eb-alice"), map[string]any{"argv": []any{"x"}})
		return st == http.StatusOK && exit == 0
	})
	if out != "中文tail\xe4" || errOut != want {
		t.Fatalf("out %q, err %q — want %q, %q", out, errOut, "中文tail\xe4", want)
	}
}

// An exec is recorded when it starts (a long one is in the record while
// it runs) and when it ends, with how; and one person runs only so many
// at once.
func TestExecRecordedAndBounded(t *testing.T) {
	p := newPlaceRig(t, "ea")
	f := &fakeAuditStore{}
	p.s.Audit = &webui.AuditDeps{Store: f}
	p.s.ExecPerUser = 1
	started, release := make(chan struct{}, 4), make(chan struct{})
	p.s.Exec = func(_ context.Context, _, _, _ string, _ func(context.Context) (net.Conn, error), _ string, _ io.Reader, _, _ io.Writer) (int, error) {
		started <- struct{}{}
		<-release
		return 5, nil
	}
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	name := p.create("ea-alice", http.StatusCreated)
	setRank(t, name, devpodv1alpha1.DevPodRunning, nil)
	path := "/api/devpods/" + name + "/exec"
	waitFor(t, func() bool {
		st, code, _, _, _ := execReq(t, srv, path, p.as("ea-alice"), map[string]any{"argv": []any{}})
		return st == http.StatusBadRequest && code == "BAD_REQUEST" // the DevPod is seen running
	})
	done := make(chan int, 1)
	go func() {
		_, _, _, _, exit := execReq(t, srv, path, p.as("ea-alice"), map[string]any{"argv": []any{"make", "all"}})
		done <- exit
	}()
	<-started
	// while it runs: in the record already; a second one is too many
	rows := eventsOfAction(t, f, "exec")
	if !strings.Contains(rows[len(rows)-1].Detail, "make all") {
		t.Fatalf("the start's record: %+v", rows[len(rows)-1])
	}
	if st, code, _, _, _ := execReq(t, srv, path, p.as("ea-alice"), map[string]any{"argv": []any{"true"}}); st != http.StatusTooManyRequests || code != "TOO_MANY_EXECS" {
		t.Fatalf("a second at once: %d %s", st, code)
	}
	close(release)
	if exit := <-done; exit != 5 {
		t.Fatalf("exit %d", exit)
	}
	rows = eventsOfAction(t, f, "exec-end")
	if !strings.Contains(rows[len(rows)-1].Detail, "exit 5") {
		t.Fatalf("the end's record: %+v", rows[len(rows)-1])
	}
	// it ended: another may run
	if st, _, _, _, exit := execReq(t, srv, path, p.as("ea-alice"), map[string]any{"argv": []any{"true"}}); st != http.StatusOK || exit != 5 {
		t.Fatalf("after it ended: %d exit %d", st, exit)
	}
}

// eventsOfAction waits for an event of action and returns those there are.
func eventsOfAction(t *testing.T, f *fakeAuditStore, action string) []store.EventRow {
	t.Helper()
	var rows []store.EventRow
	waitFor(t, func() bool {
		rows = rows[:0]
		for _, e := range f.written() {
			if e.Action == action {
				rows = append(rows, e)
			}
		}
		return len(rows) > 0
	})
	return rows
}
