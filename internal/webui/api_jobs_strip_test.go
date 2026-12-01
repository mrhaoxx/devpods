// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/mrhaoxx/devpod/internal/webui"
	"github.com/mrhaoxx/devpod/internal/webui/ws"
)

// freeOf: what GET /api/jobs/free says for the viewer — the cards free in
// all, and the most on one machine.
func freeOf(t *testing.T, srv *httptest.Server, auth any) (sum, most int64) {
	t.Helper()
	_, v := getRaw(t, srv, "/api/jobs/free", auth)
	for _, it := range v.(map[string]any)["items"].([]any) {
		f := it.(map[string]any)
		sum += int64(f["gpu"].(float64))
		most = max(most, int64(f["maxGPU"].(float64)))
	}
	return sum, most
}

// What the audit store says is asked at most every 5 s for a topic; a
// request always asks — and only the console can say a request is a topic's.
func TestJobsStoreMemoOnlyForTopics(t *testing.T) {
	p, srv := wsRig(t, "so", "so-alice")
	st := &fakeAuditStore{}
	p.s.Audit = &webui.AuditDeps{Store: st}
	searches := func() int {
		st.mu.Lock()
		defer st.mu.Unlock()
		return st.searches
	}
	alice := p.as("so-alice")
	path := "/api/jobs?mine=1&state=Succeeded&limit=50"
	before := searches()
	getRaw(t, srv, path, alice)
	getRaw(t, srv, path, alice)
	// from outside, saying it is a topic's: asked all the same
	req, _ := http.NewRequest("GET", srv.URL+path, nil)
	req.Header = wsHeader(alice, "")
	req.Header.Set("X-Devpod-Topic", "1")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if got := searches() - before; got != 3 {
		t.Fatalf("three requests asked the store %d times", got)
	}

	var mu sync.Mutex
	answers := 0
	p.s.SeeTopicHeaderForTest(func(v string) {
		mu.Lock()
		defer mu.Unlock()
		if v == "1" {
			answers++
		}
	})
	before = searches()
	s := wsDial(t, srv, alice)
	s.sub("a", "jobs", map[string]any{"mine": true, "states": []string{"Succeeded"}})
	s.until("a", 5*time.Second, func(o ws.Out) bool { return o.Data != nil })
	for range 3 {
		time.Sleep(400 * time.Millisecond)
		p.s.NotifyChangeForTest()
	}
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return answers >= 3 })
	if got := searches() - before; got != 1 {
		t.Fatalf("a topic worked out %d times asked the store %d times", answers, got)
	}
}

// What was kept of the store's answers goes when it is old, and the store
// is asked again — the console goes on (it once died here: the memo was
// overwritten while its lock was held).
func TestJobsStoreMemoExpires(t *testing.T) {
	p, srv := wsRig(t, "sx", "sx-alice")
	st := &fakeAuditStore{}
	p.s.Audit = &webui.AuditDeps{Store: st}
	t.Cleanup(webui.SetStoreMemoForTest(150 * time.Millisecond))
	searches := func() int {
		st.mu.Lock()
		defer st.mu.Unlock()
		return st.searches
	}
	s := wsDial(t, srv, p.as("sx-alice"))
	s.sub("a", "jobs", map[string]any{"mine": true, "states": []string{"Succeeded"}})
	s.until("a", 5*time.Second, func(o ws.Out) bool { return o.Data != nil })
	first := searches()
	for range 4 {
		time.Sleep(200 * time.Millisecond) // past the memo's life each time
		p.s.NotifyChangeForTest()
	}
	waitFor(t, func() bool { return searches() >= first+2 })
	// still there: a new subscription is answered
	s.sub("b", "jobs", map[string]any{"mine": true})
	s.until("b", 5*time.Second, func(o ws.Out) bool { return o.Data != nil })
}
