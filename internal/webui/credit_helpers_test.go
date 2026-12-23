// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mrhaoxx/devpod/internal/webui"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode/credit"
)

// creditOn enables the credit mode on s (once), the default mode of a
// console of one cluster. Handlers are to be built after it (Routes).
func creditOn(t *testing.T, s *webui.Server) *credit.Mode {
	t.Helper()
	if m, ok := s.Modes.Get(credit.Name); ok {
		s.DefaultMode = credit.Name
		return m.(*credit.Mode)
	}
	return creditOnWith(t, s, credit.CreditRules{})
}

// creditOnWith is creditOn with these rules (replacing a credit mode
// enabled before).
func creditOnWith(t *testing.T, s *webui.Server, rules credit.CreditRules) *credit.Mode {
	t.Helper()
	m := credit.New(rules)
	reg, err := reservemode.NewRegistry(m)
	if err != nil {
		t.Fatal(err)
	}
	s.Modes = reg
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := s.StartModes(ctx, nil); err != nil {
		t.Fatal(err)
	}
	s.DefaultMode = credit.Name
	return m
}

// creditOff: a console of one cluster back to the console's own
// reservations (the mode stays enabled).
func creditOff(s *webui.Server) { s.DefaultMode = "" }

// creditBook: c books node for [start, end) in credit, one target — extra
// gives resourceType, purpose and requestId.
func creditBook(t *testing.T, s *webui.Server, c *http.Cookie, node string, start, end time.Time, extra map[string]any) (int, rsvView) {
	t.Helper()
	body := map[string]any{"targets": []map[string]string{{"node": node}}, "start": start.UTC().Format(time.RFC3339), "end": end.UTC().Format(time.RFC3339)}
	for k, v := range extra {
		body[k] = v
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/api/reservations/credit/book", strings.NewReader(string(raw)))
	req.AddCookie(c)
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	var out struct {
		Items []rsvView `json:"items"`
	}
	var v rsvView
	if rec.Code == http.StatusCreated && json.Unmarshal(rec.Body.Bytes(), &out) == nil && len(out.Items) > 0 {
		v = out.Items[0]
	} else {
		_ = json.Unmarshal(rec.Body.Bytes(), &v)
	}
	return rec.Code, v
}

// creditCall: c's request to s's routes; the status and the decoded body.
func creditCall(t *testing.T, s *webui.Server, c *http.Cookie, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.AddCookie(c)
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// enforceKeepingAccounts: one round whose archive does not run (its scan
// fails), so that the accounts still hold what the round ended — credit's
// Round archives right after the ends.
func enforceKeepingAccounts(ctx context.Context, s *webui.Server) {
	c := s.Client
	s.Client = noArchiveScan{c}
	s.EnforceReservations(ctx)
	s.Client = c
}
