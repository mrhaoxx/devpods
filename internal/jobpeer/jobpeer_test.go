// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package jobpeer

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The agent's listener answers where a peer is itself; everything else
// goes on as before.
func TestLocal(t *testing.T) {
	h := Local(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("peer")) }),
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("on")) }))
	for path, want := range map[string]string{Path: "peer", "/dp/v1/cli": "on", "/ingest/v1/batch": "on"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Body.String() != want {
			t.Errorf("%s: %q, want %q", path, w.Body.String(), want)
		}
	}
}
