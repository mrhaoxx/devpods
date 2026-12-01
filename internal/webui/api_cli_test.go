// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/gatewaycli"
	"github.com/mrhaoxx/devpod/internal/webui"
)

// cliFrames posts argv to POST /api/cli with auth (a bearer token, or a
// cookie) and reads the answer's frames.
func cliFrames(t *testing.T, ctx context.Context, base string, auth any, argv ...string) (int, []map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"argv": argv})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/cli", strings.NewReader(string(body)))
	switch a := auth.(type) {
	case string:
		req.Header.Set("Authorization", "Bearer "+a)
	case *http.Cookie:
		req.AddCookie(a)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil
		}
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var frames []map[string]any
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		var f map[string]any
		if json.Unmarshal(sc.Bytes(), &f) == nil {
			frames = append(frames, f)
		}
	}
	return resp.StatusCode, frames
}

// The CLI from outside, with a personal access token: what it runs is held
// to the token — its owner, its scopes — and a waiting submit whose caller
// goes away cancels its job.
func TestTokenCLI(t *testing.T) {
	p, _ := queueRig(t, "tc", "tc-alice")
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	p.s.CLI = &gatewaycli.Server{API: gatewaycli.NewAPI(srv.URL, "loopback")}
	alice := p.as("tc-alice")
	n := 0
	mint := func(scopes string) string {
		t.Helper()
		n++
		out := apiCall(t, srv, "POST", "/api/me/tokens", alice, `{"name":"ci-`+strconv.Itoa(n)+`","scopes":[`+scopes+`]}`, http.StatusCreated)
		return out["token"].(string)
	}
	full, readOnly := mint(`"jobs:write","jobs:read"`), mint(`"jobs:read"`)
	ctx := context.Background()

	// its owner
	code, frames := cliFrames(t, ctx, srv.URL, full, "whoami")
	if code != http.StatusOK || !strings.Contains(said(frames, "o"), "tc-alice") || exitOf(frames) != 0 {
		t.Fatalf("whoami: %d %q %q", code, said(frames, "o"), said(frames, "e"))
	}
	// a job submitted and its id said
	code, frames = cliFrames(t, ctx, srv.URL, full, "job", "submit", "-d", "--from-devpod", "tc-alice-dev1", "--gpus", "1", "--", "true")
	if code != http.StatusOK || exitOf(frames) != 0 || !strings.Contains(said(frames, "o"), "submitted job") {
		t.Fatalf("submit: %d %q %q", code, said(frames, "o"), said(frames, "e"))
	}
	jobs := func() int {
		var l devpodv1alpha1.JobList
		if err := k8sManager.GetAPIReader().List(ctx, &l); err != nil {
			t.Fatal(err)
		}
		return len(l.Items)
	}
	before := jobs()
	// a token without jobs:write submits nothing
	code, frames = cliFrames(t, ctx, srv.URL, readOnly, "job", "submit", "-d", "--from-devpod", "tc-alice-dev1", "--gpus", "1", "--", "true")
	if code != http.StatusOK || exitOf(frames) == 0 || !strings.Contains(said(frames, "e"), "jobs:write") || jobs() != before {
		t.Fatalf("read-only token submits: %d exit %v %q", code, exitOf(frames), said(frames, "e"))
	}
	// only a personal access token
	if code, _ := cliFrames(t, ctx, srv.URL, alice); code != http.StatusUnauthorized {
		t.Fatalf("a cookie session: %d", code)
	}
	if code, _ := cliFrames(t, ctx, srv.URL, "gwk_loopback", "whoami"); code != http.StatusUnauthorized {
		t.Fatalf("the gateway key: %d", code)
	}

	// waiting, and the caller goes away: the job is cancelled
	wctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, f := cliFrames(t, wctx, srv.URL, full, "job", "submit", "--from-devpod", "tc-alice-dev1", "--gpus", "8", "--title", "waited", "--", "sleep", "1000")
		_ = f
	}()
	var id string
	waitFor(t, func() bool {
		var l devpodv1alpha1.JobList
		_ = k8sManager.GetAPIReader().List(ctx, &l)
		for _, j := range l.Items {
			if j.Spec.Title == "waited" {
				id = j.Name
			}
		}
		return id != ""
	})
	time.Sleep(300 * time.Millisecond) // it is waiting
	cancel()
	<-done
	// (a waiting job is cancelled by its phase; a running one by spec.cancelled)
	waitFor(t, func() bool {
		j := jobNow(t, id)
		return j.Status.Phase == devpodv1alpha1.JobCancelled || j.Spec.Cancelled != nil
	})
	_ = io.Discard
}

// While a command waits and says nothing, the stream carries a blank line
// now and then: a proxy between a CI runner and the console does not cut
// it as idle (and with it cancel the job); nor does nginx hold it back.
func TestTokenCLIKeepalive(t *testing.T) {
	p, _ := queueRig(t, "tk2", "tk2-alice")
	srv := httptest.NewServer(p.s.Routes())
	t.Cleanup(srv.Close)
	p.s.CLI = &gatewaycli.Server{API: gatewaycli.NewAPI(srv.URL, "loopback")}
	restore := webui.SetCLIKeepaliveForTest(50 * time.Millisecond)
	t.Cleanup(restore)
	tok := apiCall(t, srv, "POST", "/api/me/tokens", p.as("tk2-alice"), `{"name":"ka","scopes":["jobs:write","jobs:read"]}`, http.StatusCreated)["token"].(string)
	// the token is known to the console once its caches have it (a moment
	// after it is made): the stream is asked for then — before, the answer
	// is a refusal, which carries no stream's headers
	waitFor(t, func() bool {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/me", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	body, _ := json.Marshal(map[string]any{"argv": []string{"job", "submit", "--from-devpod", "tk2-alice-dev1", "--gpus", "8", "--", "sleep", "100"}})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/cli", strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("X-Accel-Buffering") != "no" {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		t.Fatalf("X-Accel-Buffering %q (status %d: %s)", resp.Header.Get("X-Accel-Buffering"), resp.StatusCode, raw)
	}
	blank := 0
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() && blank < 3 {
		if strings.TrimSpace(sc.Text()) == "" {
			blank++
		}
	}
	if blank < 3 {
		t.Fatalf("%d blank lines before the stream ended", blank)
	}
}
