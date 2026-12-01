// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/mrhaoxx/devpod/internal/audit/store"
)

// A token's record: every request made with it is an event of kind
// "token" about the token (object: its id, owner: whose it is) — "use"
// when it was served, "refused" when it was not, with the endpoint, the
// answer and the reason. So are its making, changing and revoking. Its
// owner reads it (GET /api/me/tokens/{id}/record); so does whoever may
// read their events.
const (
	eventKindToken = "token"
	tokenUse       = "use"
	tokenRefused   = "refused"
)

// tokenReads: a token's reads served are kept once a minute per endpoint
// (a CI job polling does not fill the record); what changes something,
// and whatever is refused, each time.
type tokenReads struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func (t *tokenReads) seen(key string, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == nil {
		t.last = map[string]time.Time{}
	}
	if at, ok := t.last[key]; ok && now.Sub(at) < time.Minute {
		return true
	}
	if len(t.last) > 4096 { // forgotten wholesale: at worst a read is kept twice
		t.last = map[string]time.Time{}
	}
	t.last[key] = now
	return false
}

func (s *Server) recordTokenRequest(r *http.Request, rec *recorder, info *reqInfo) {
	info.mu.Lock()
	user, token, code := info.user, info.token, info.code
	info.mu.Unlock()
	if token == "" {
		return
	}
	status := rec.status
	if status == 0 {
		status = http.StatusOK
	}
	action := tokenUse
	if status >= 400 {
		action = tokenRefused
	} else if (r.Method == http.MethodGet || r.Method == http.MethodHead) && s.tokenReads.seen(token+" "+r.Pattern, time.Now()) {
		return
	}
	ip := r.RemoteAddr
	if host, _, err := net.SplitHostPort(ip); err == nil {
		ip = host
	}
	s.record(r.Context(), store.EventRow{Kind: eventKindToken, Object: token, Owner: user, Actor: user, Via: "token:" + token,
		Action: action, Reason: code, Detail: fmt.Sprintf("%s %s → %d", r.Method, r.URL.Path, status),
		ClientIP: ip, RequestID: r.Header.Get("X-Request-Id")})
}

// recordToken: a token made, changed or revoked by its owner.
func (s *Server) recordToken(r *http.Request, sess Session, id, action, detail string) {
	ev := eventFrom(r, sess)
	ev.Kind, ev.Object, ev.Owner, ev.Action, ev.Detail = eventKindToken, id, sess.User, action, detail
	s.record(r.Context(), ev)
}
