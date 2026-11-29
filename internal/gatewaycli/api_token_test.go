// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package gatewaycli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// With a personal access token the API is called as the token: its own
// bearer, no user named (the console knows whose it is); with the shared
// key, as before.
func TestAPITokenMode(t *testing.T) {
	var mu sync.Mutex
	var got []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Header.Clone())
		mu.Unlock()
		if r.Header.Get("Accept") == "text/event-stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: x\n\n"))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	ctx := context.Background()
	tok := NewTokenAPI(srv.URL+"/", "dpt_abc_secret")
	if _, err := tok.Do(ctx, "ignored", http.MethodGet, "/api/me", nil); err != nil {
		t.Fatal(err)
	}
	if err := tok.Stream(ctx, "ignored", "/api/x", time.Second, func([]byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := NewAPI(srv.URL, "shared").Do(ctx, "alice", http.MethodGet, "/api/me", nil); err != nil {
		t.Fatal(err)
	}
	for i, want := range []struct{ auth, user string }{{"Bearer dpt_abc_secret", ""}, {"Bearer dpt_abc_secret", ""}, {"Bearer gwk_shared", "alice"}} {
		if got[i].Get("Authorization") != want.auth || got[i].Get(UserHeader) != want.user {
			t.Errorf("call %d: Authorization %q, %s %q", i, got[i].Get("Authorization"), UserHeader, got[i].Get(UserHeader))
		}
	}
}
