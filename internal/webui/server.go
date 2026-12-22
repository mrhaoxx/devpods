// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/mrhaoxx/devpod/internal/gwlink"
	"github.com/mrhaoxx/devpod/web"
)

// originGuard rejects mutating cross-origin requests. Browsers send
// Origin on all cross-site and same-site POST/PUT/PATCH/DELETE; a
// missing header means a non-browser client (curl, tests) which the
// cookie requirement already covers.
func (s *Server) originGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			// a bearer request carries no ambient credential to abuse
			if o := r.Header.Get("Origin"); o != "" && s.Origin != "" && o != s.Origin && !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
				s.writeErr(w, http.StatusForbidden, "FORBIDDEN", "cross-origin request rejected", nil)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// Routes assembles the full webui handler.
func (s *Server) Routes() http.Handler {
	inner := s.tracked(s.routes(), true)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// only the console itself marks a request as a topic's (api_ws.go)
		r.Header.Del(topicHeader)
		inner.ServeHTTP(w, r)
	})
}

// slowRequest: a request whose answer takes longer than this to begin is
// logged (slow_request) — one that began in time and goes on, a stream or
// a socket, is not.
var slowRequest = time.Second

// tracked: next, each request carrying what it turns out to be (reqInfo:
// whose it is, the token whose rules bind it) for the judges of the access
// rules — and, record, kept in its token's record when it came with one.
func (s *Server) tracked(next http.Handler, record bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		info := &reqInfo{}
		rec := &recorder{ResponseWriter: w, info: info}
		r = r.WithContext(context.WithValue(r.Context(), reqInfoKey{}, info))
		start := time.Now()
		next.ServeHTTP(rec, r)
		began := rec.began
		if began.IsZero() { // it answered nothing: all its time
			began = time.Now()
		}
		if d := began.Sub(start); d > slowRequest {
			info.mu.Lock()
			user := info.user
			info.mu.Unlock()
			slog.Warn("slow_request", "route", r.Pattern, "path", r.URL.Path, "status", rec.status, "ms", d.Milliseconds(),
				"user", user, "gone", r.Context().Err() != nil)
		}
		if record {
			s.recordTokenRequest(r, rec, info)
		}
	})
}

// routes: the handler behind Routes, which a topic's own request is
// given to directly.
func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /dp/download/{os}/{arch}", s.handleDPDownload)
	mux.HandleFunc("GET /dp/download/", func(w http.ResponseWriter, _ *http.Request) {
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "the dp program is at /dp/download/<os>/<arch>: "+strings.Join(dpSystems, ", "), nil)
	})

	if s.OIDC != nil {
		s.oidcRoutes(mux)
	}
	// logout works for any login path; password login + config are
	// always registered (they self-gate on s.PasswordAuth).
	mux.HandleFunc("POST /auth/logout", s.handleLogout)
	mux.HandleFunc("GET /api/auth/config", s.handleAuthConfig)
	mux.HandleFunc("POST /api/auth/password", s.handlePasswordLogin)

	mux.HandleFunc("GET /api/me", s.handleMe)
	mux.HandleFunc("PUT /api/me/password", s.handleChangePassword)
	mux.HandleFunc("GET /api/me/pubkeys", s.handleGetPubkeys)
	mux.HandleFunc("PUT /api/me/pubkeys", s.handlePutPubkeys)
	mux.HandleFunc("GET /api/admin/credits", s.handleAdminCredits)
	mux.HandleFunc("GET /api/admin/users/{name}/credit-history", s.handleCreditAudit)
	mux.HandleFunc("GET /api/admin/users", s.handleListUsers)
	mux.HandleFunc("POST /api/admin/users", s.handleCreateUser)
	mux.HandleFunc("PATCH /api/admin/users/{name}", s.handlePatchUser)
	mux.HandleFunc("DELETE /api/admin/users/{name}", s.handleDeleteUser)
	mux.HandleFunc("GET /api/admin/access", s.handleGetAccess)
	mux.HandleFunc("PUT /api/admin/access", s.handlePutAccess)
	mux.HandleFunc("POST /api/admin/access/preview", s.handleAccessPreview)
	mux.HandleFunc("POST /api/admin/access/check", s.handleAccessCheck)
	mux.HandleFunc("GET /api/groups", s.handleShareGroups)
	mux.HandleFunc("GET "+gwlink.CLIPath, s.handleGatewayCLI)
	mux.HandleFunc("GET /api/admin/grants", s.handleListGrants)
	mux.HandleFunc("POST /api/admin/grants", s.handleCreateGrant)
	mux.HandleFunc("PUT /api/admin/grants/{name}", s.handleUpdateGrant)
	mux.HandleFunc("DELETE /api/admin/grants/{name}", s.handleDeleteGrant)
	mux.HandleFunc("GET /api/admin/groups", s.handleListGroups)
	mux.HandleFunc("POST /api/admin/groups", s.handleCreateGroup)
	mux.HandleFunc("PUT /api/admin/groups/{name}", s.handleUpdateGroup)
	mux.HandleFunc("DELETE /api/admin/groups/{name}", s.handleDeleteGroup)
	mux.HandleFunc("POST /api/admin/users:batch", s.handleUsersBatch)
	mux.HandleFunc("POST /api/admin/users:import", s.handleImportUsers)
	mux.HandleFunc("GET /api/admin/devpods", s.handleAdminListDevPods)
	mux.HandleFunc("GET /api/kore/topology", s.handleKoreTopology)
	mux.HandleFunc("GET /api/devpods", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("watch") == "true" {
			// the watch stream is not filtered per DevPod
			if sess, ok := s.sessionFrom(w, r); !ok {
				return
			} else if sess.Token != nil && len(sess.Token.DevPods) > 0 {
				s.writeErr(w, http.StatusForbidden, "SCOPE", "this token is limited to specific DevPods; list without watch", nil)
				return
			}
			s.handleWatchDevPods(w, r)
			return
		}
		s.handleListDevPods(w, r)
	})
	mux.HandleFunc("POST /api/devpods", s.handleCreateDevPod)
	mux.HandleFunc("GET /api/devpods/{name}", s.handleGetDevPod)
	mux.HandleFunc("PATCH /api/devpods/{name}", s.handlePatchDevPod)
	mux.HandleFunc("DELETE /api/devpods/{name}", s.handleDeleteDevPod)
	mux.HandleFunc("POST /api/devpods/{name}/redeploy", s.handleRedeployDevPod)
	mux.HandleFunc("GET /api/devpods/{name}/http", s.handleGetHTTP)
	mux.HandleFunc("PUT /api/devpods/{name}/http", s.handlePutHTTP)
	mux.HandleFunc("POST /api/http/ticket", s.handleHTTPTicket)
	mux.HandleFunc("POST /api/devpods/{name}/snapshots", s.handleCreateSnapshot)
	mux.HandleFunc("GET /api/snapshots", s.handleListSnapshots)
	mux.HandleFunc("GET /api/snapshots/{id}", s.handleGetSnapshot)
	mux.HandleFunc("GET /api/snapshots/{id}/progress", s.handleSnapshotProgress)
	mux.HandleFunc("DELETE /api/snapshots/{id}", s.handleDeleteSnapshot)
	mux.HandleFunc("POST /api/snapshots/{id}/retry", s.handleRetrySnapshot)
	mux.HandleFunc("GET /api/me/tokens", s.handleListTokens)
	mux.HandleFunc("POST /api/me/tokens", s.handleCreateToken)
	mux.HandleFunc("DELETE /api/me/tokens/{id}", s.handleDeleteToken)
	mux.HandleFunc("PATCH /api/me/tokens/{id}", s.handlePatchToken)
	mux.HandleFunc("POST /api/me/tokens:preview", s.handleTokenPreview)
	mux.HandleFunc("GET /api/me/tokens/{id}/record", s.handleTokenRecord)
	mux.HandleFunc("GET /api/openapi.json", s.handleOpenAPI)
	mux.HandleFunc("GET /api/me/registries", s.handleListRegistries)
	mux.HandleFunc("PUT /api/me/registries/{host}", s.handlePutRegistry)
	mux.HandleFunc("DELETE /api/me/registries/{host}", s.handleDeleteRegistry)
	mux.HandleFunc("GET /api/nodes", s.handleNodes)
	mux.HandleFunc("GET /api/configs", s.handleListConfigs)
	mux.HandleFunc("POST /api/configs", s.handleCreateConfig)
	mux.HandleFunc("GET /api/configs/{name}", s.handleGetConfig)
	mux.HandleFunc("PATCH /api/configs/{name}", s.handlePatchConfig)
	mux.HandleFunc("DELETE /api/configs/{name}", s.handleDeleteConfig)
	mux.HandleFunc("POST /api/configs/{name}/launch", s.handleLaunchConfig)
	mux.HandleFunc("POST /api/configs:check", s.handleCheckConfig)
	mux.HandleFunc("POST /api/configs:launch", s.handleLaunchYAML)
	mux.HandleFunc("GET /api/reservations", s.handleListReservations)
	mux.HandleFunc("GET /api/reservations/credits", s.handleCredits)
	mux.HandleFunc("POST /api/reservations/quote", s.handleQuote)
	mux.HandleFunc("POST /api/reservations/book", s.handleBook)
	mux.HandleFunc("GET /api/reservations/rules", s.handleReservationRules)
	mux.HandleFunc("GET /api/reservations/next", s.handleNextReservations)
	mux.HandleFunc("POST /api/reservations", s.handleCreateReservation)
	mux.HandleFunc("PATCH /api/reservations/{id}", s.handlePatchReservation)
	mux.HandleFunc("DELETE /api/reservations/{id}", s.handleDeleteReservation)
	mux.HandleFunc("POST /api/jobs", s.handleSubmitJob)
	mux.HandleFunc("GET /api/jobs", s.handleListJobs)
	mux.HandleFunc("GET /api/jobs/limits", s.handleJobLimits)
	mux.HandleFunc("GET /api/jobs/free", s.handleJobsFree)
	mux.HandleFunc("GET /api/cluster", s.handleCluster)
	mux.HandleFunc("GET /api/ws", s.handleWS)
	mux.HandleFunc("GET /api/jobs/{id}", s.handleGetJob)
	mux.HandleFunc("GET /api/jobs/{id}/history", s.handleJobHistory)
	mux.HandleFunc("DELETE /api/jobs/{id}", s.handleCancelJob)
	mux.HandleFunc("PATCH /api/jobs/{id}", s.handlePatchJob)
	mux.HandleFunc("POST /api/jobs/{id}/resubmit", s.handleResubmitJob)
	mux.HandleFunc("GET /api/jobs/{id}/logs", s.handleJobLogs)
	mux.HandleFunc("GET /api/jobs/{id}/attach", s.handleJobAttach)
	mux.HandleFunc("POST /api/cli", s.handleTokenCLI)
	mux.HandleFunc("GET /api/jobs/{id}/peers", s.handleJobPeers)
	mux.HandleFunc("GET /api/jobs/{id}/wait", s.handleJobWait)
	mux.HandleFunc("POST /api/jobs/{id}/peers/{role}/{index}/{action}", s.handleJobPeerAction)
	mux.HandleFunc("POST /api/jobs/{id}/exec", s.handleJobExec)
	mux.HandleFunc("POST /api/devpods/{name}/exec", s.handleDevPodExec)
	mux.HandleFunc("GET /api/admin/job-priority-rules", s.handleGetPriorityRules)
	mux.HandleFunc("PUT /api/admin/job-priority-rules", s.handlePutPriorityRules)
	mux.HandleFunc("PUT /api/admin/nodes/{name}/reservable", s.handleSetReservable)
	mux.HandleFunc("GET /api/nodes/managed", s.handleManagedNodes)
	mux.HandleFunc("GET /api/devpods/{name}/shell", s.handleDevPodShell)
	mux.HandleFunc("GET /api/devpods/{name}/events", s.handleDevPodEvents)
	mux.HandleFunc("GET /api/devpods/{name}/history", s.handleDevPodHistory)
	// Single SSE connection carrying both DevPod status and its events.
	mux.HandleFunc("GET /api/devpods/{name}/stream", s.handleDevPodStream)
	mux.HandleFunc("GET /api/devpods/{name}/pod", s.handleDevPodPod)
	mux.HandleFunc("GET /api/devpods/{name}/yaml", s.handleGetDevPodYAML)
	mux.HandleFunc("PUT /api/devpods/{name}/yaml", s.handlePutDevPodYAML)
	mux.HandleFunc("POST /api/devpods/{name}/rebuild-from-config", s.handleRebuildFromConfig)
	mux.HandleFunc("GET /api/devpods/{name}/topology", s.handleDevPodTopology)
	s.registerAuditRoutes(mux)
	mux.HandleFunc("GET /api/live/devpods", s.handleLiveDevPods)
	mux.HandleFunc("GET /api/live/devpods/recent", s.handleLiveRecent)
	mux.HandleFunc("GET /api/devpods/{name}/metrics", s.handleDevPodMetrics)
	mux.HandleFunc("GET /api/devpods/{name}/info", s.handleDevPodInfo)
	mux.HandleFunc("GET /api/devpods/{name}/processes", s.handleDevPodProcesses)
	mux.HandleFunc("GET /api/admin/nodes", s.handleAdminNodes)
	mux.HandleFunc("GET /api/admin/nodes/recent", s.handleNodesRecent)
	mux.HandleFunc("GET /api/admin/nodes/{name}", s.handleAdminNode)
	mux.HandleFunc("GET /api/admin/live/overview", s.handleLiveOverview)
	mux.HandleFunc("GET /api/search", s.handleSearch)

	mux.HandleFunc("GET /api/clusters", s.handleClusters)
	mux.HandleFunc("GET /api/admin/clusters", s.handleAdminClusters)
	mux.HandleFunc("POST /api/admin/clusters", s.handleCreateCluster)
	mux.HandleFunc("PATCH /api/admin/clusters/{name}", s.handlePatchCluster)
	mux.HandleFunc("GET /api/partitions", s.handlePartitions)
	mux.HandleFunc("DELETE /api/admin/clusters/{name}", s.handleDeleteCluster)
	mux.HandleFunc("POST /api/admin/clusters/{name}/token", s.handleClusterToken)
	mux.HandleFunc("GET /api/gateways", s.handleGateways)
	mux.HandleFunc("GET /api/admin/gateways", s.handleAdminGateways)
	mux.HandleFunc("POST /api/admin/gateways", s.handleCreateGateway)
	mux.HandleFunc("PATCH /api/admin/gateways/{name}", s.handlePatchGateway)
	mux.HandleFunc("DELETE /api/admin/gateways/{name}", s.handleDeleteGateway)
	mux.HandleFunc("POST /api/admin/gateways/{name}/token", s.handleGatewayToken)
	// gateways of several clusters ask the console (signed, no session)
	mux.HandleFunc("POST /gateway/join", s.handleGatewayJoin)
	mux.HandleFunc("GET /gateway/connect", s.handleGatewayConnect)
	mux.HandleFunc("POST /gateway/v1/lookup", s.handleGatewayLookup)
	mux.HandleFunc("GET /gateway/v1/http", s.handleGatewayHTTP)
	mux.HandleFunc("GET /gateway/v1/keys", s.handleGatewayKeys)
	mux.HandleFunc("GET /gateway/v1/clusters", s.handleGatewayClusters)
	mux.HandleFunc("POST /gateway/v1/report", s.handleGatewayReport)
	// agents of the clusters this console manages (no session)
	mux.HandleFunc("POST /agent/join", s.handleAgentJoin)
	mux.HandleFunc("GET /agent/connect", s.handleAgentConnect)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "no such endpoint", nil)
	})

	dist, err := fs.Sub(web.Dist, "dist")
	if err != nil {
		panic(err) // embed layout is fixed at build time
	}
	files := http.FileServerFS(dist)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Serve real files (assets with extensions); SPA-fallback the rest.
		if strings.Contains(r.URL.Path, ".") {
			files.ServeHTTP(w, r)
			return
		}
		http.ServeFileFS(w, r, dist, "index.html")
	})

	return s.originGuard(s.withCluster(mux))
}
