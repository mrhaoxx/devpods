// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"net/http"
	"strings"

	"github.com/mrhaoxx/devpod/internal/gatewaycli"
)

// handleTokenCLI serves POST /api/cli: the DevPod CLI for a personal access
// token — a CI pipeline's dp (design 2026-11-29). The command runs as it
// does over SSH (no DevPod it is from), and every call it makes to the API
// is made with the caller's own token: held to its scopes and DevPods, it
// reaches nothing the token could not reach by itself. Body and answer as
// /dp/v1/cli's ({argv, cwd, files, env} in; frames {"o"}, {"e"}, {"x"} out).
func (s *Server) handleTokenCLI(w http.ResponseWriter, r *http.Request) {
	bearer, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !strings.HasPrefix(bearer, tokenPrefix) {
		s.writeErr(w, http.StatusUnauthorized, "UNAUTHORIZED", "a personal access token is needed (Authorization: Bearer dpt_…)", nil)
		return
	}
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	if s.CLI == nil || s.CLI.API == nil {
		s.writeErr(w, http.StatusServiceUnavailable, "CLI_OFF", "the CLI is not available on this console", nil)
		return
	}
	var req dpRequest
	if err := decodeDPRequest(w, r, &req); err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "malformed request body: "+err.Error(), nil)
		return
	}
	if len(req.Argv) == 0 {
		req.Argv = []string{"help"}
	}
	// the console's own CLI, its calls made as this token
	cli := &gatewaycli.Server{API: gatewaycli.NewTokenAPI(s.CLI.API.BaseURL, bearer), CommandTimeout: s.CLI.CommandTimeout,
		FollowBudget: s.CLI.FollowBudget, FollowIdle: s.CLI.FollowIdle, Log: s.CLI.Log}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	fw := &frameWriter{w: w}
	fl, _ := w.(http.Flusher)
	fw.flush = func() {
		if fl != nil {
			fl.Flush()
		}
	}
	code := cli.Exec(r.Context(), gatewaycli.Meta{User: sess.User, Remote: r.RemoteAddr, AuthKind: "token"}, req.Argv, nil, req.Files, fw.stream("o"), fw.stream("e"))
	fw.frame(map[string]any{"x": code})
}
