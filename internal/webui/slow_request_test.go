// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mrhaoxx/devpod/internal/webui"
)

// A request whose answer does not begin within the limit leaves a line:
// what it was and how long it took. One that began in time and went on (a
// stream) leaves none.
func TestSlowRequestIsLogged(t *testing.T) {
	var mu sync.Mutex
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(lockedWriter{&mu, &buf}, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	t.Cleanup(webui.SetSlowRequestForTest(50 * time.Millisecond))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/jobs/{id}/peers", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(120 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /api/stream", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("first"))
		time.Sleep(120 * time.Millisecond)
	})
	mux.HandleFunc("GET /api/quick", func(w http.ResponseWriter, _ *http.Request) {})
	h := (&webui.Server{}).TrackedForTest(mux)
	for _, p := range []string{"/api/jobs/ngspf/peers", "/api/stream", "/api/quick"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, p, nil))
	}

	mu.Lock()
	out := buf.String()
	mu.Unlock()
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "slow_request") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("slow_request lines = %d, want 1:\n%s", len(lines), out)
	}
	for _, want := range []string{`route="GET /api/jobs/{id}/peers"`, "path=/api/jobs/ngspf/peers", "status=200", "ms="} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("line lacks %s: %s", want, lines[0])
		}
	}
}
