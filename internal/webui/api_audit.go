// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/audit/policy"
	"github.com/mrhaoxx/devpod/internal/audit/rawlog"
	"github.com/mrhaoxx/devpod/internal/audit/store"
	"github.com/mrhaoxx/devpod/internal/render"
)

const defaultAuditRange = 7 * 24 * time.Hour

func (s *Server) registerAuditRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/audit/sessions", s.handleAuditSessions)
	mux.HandleFunc("GET /api/audit/sessions/{id}", s.handleAuditSession)
	mux.HandleFunc("GET /api/audit/sessions/{id}/channels/{ch}/cast", s.handleAuditCast)
	mux.HandleFunc("GET /api/audit/sessions/{id}/channels/{ch}/live", s.handleAuditLive)
	mux.HandleFunc("GET /api/audit/sessions/{id}/channels/{ch}/raw", s.handleAuditRaw)
	mux.HandleFunc("POST /api/audit/sessions/{id}/disconnect", s.handleAuditDisconnect)
	mux.HandleFunc("GET /api/audit/files/{event}/content", s.handleAuditFileContent)
	mux.HandleFunc("GET /api/audit/commands", s.handleAuditCommands)
	mux.HandleFunc("GET /api/audit/files", s.handleAuditFiles)
	mux.HandleFunc("GET /api/audit/http", s.handleAuditHTTP)
	mux.HandleFunc("GET /api/audit/events", s.handleAuditEvents)
	mux.HandleFunc("GET /api/audit/alerts", s.handleAuditAlerts)
	mux.HandleFunc("GET /api/audit/access-log", s.handleAuditAccessLog)
	mux.HandleFunc("GET /api/audit/presence", s.handleAuditPresence)
	mux.HandleFunc("GET /api/admin/users/{name}/audit-policy", s.handleGetAuditPolicy)
	mux.HandleFunc("PUT /api/admin/users/{name}/audit-policy", s.handlePutAuditPolicy)
	mux.HandleFunc("GET /api/admin/audit/policy-default", s.handleGetAuditPolicyDefault)
}

// auditSession gates every audit endpoint: audit on + a fresh session.
func (s *Server) auditSession(w http.ResponseWriter, r *http.Request) (Session, bool) {
	if s.Audit == nil {
		s.writeErr(w, http.StatusNotFound, "AUDIT_DISABLED", "session audit is not enabled", nil)
		return Session{}, false
	}
	return s.freshSession(w, r)
}

func (s *Server) auditAdmin(w http.ResponseWriter, r *http.Request) (Session, bool) {
	sess, ok := s.auditSession(w, r)
	if ok && !sess.Admin {
		s.writeErr(w, http.StatusForbidden, "FORBIDDEN", "admin only", nil)
		return sess, false
	}
	return sess, ok
}

// timeRange parses from/to (RFC 3339), defaulting to the last 7 days.
func timeRange(r *http.Request) (from, to time.Time, err error) {
	to = time.Now().UTC()
	if v := r.URL.Query().Get("to"); v != "" {
		if to, err = time.Parse(time.RFC3339, v); err != nil {
			return from, to, fmt.Errorf("invalid to: %w", err)
		}
	}
	from = to.Add(-defaultAuditRange)
	if v := r.URL.Query().Get("from"); v != "" {
		if from, err = time.Parse(time.RFC3339, v); err != nil {
			return from, to, fmt.Errorf("invalid from: %w", err)
		}
	}
	return from, to, nil
}

func queryLimit(r *http.Request) int {
	n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	return n
}

// devpodUID resolves a DevPod name filter; found=false means "no such
// DevPod", which callers answer with an empty page. In whichever cluster
// it is — the request's, when it names one; a name in two clusters,
// without one named, is answered 409 AMBIGUOUS_CLUSTER (answered=true).
func (s *Server) devpodUID(w http.ResponseWriter, r *http.Request) (uid string, found, answered bool) {
	name := r.URL.Query().Get("devpod")
	if name == "" {
		return "", true, false
	}
	var cands []Candidate
	for _, cc := range s.ks(r) {
		var dp devpodv1alpha1.DevPod
		if err := cc.Client.Get(r.Context(), types.NamespacedName{Namespace: s.NS, Name: name}, &dp); err == nil {
			uid = string(dp.UID)
			cands = append(cands, Candidate{Cluster: cc.Name, Name: name})
		}
	}
	if len(cands) > 1 {
		s.writeErr(w, http.StatusConflict, "AMBIGUOUS_CLUSTER",
			"several clusters have a DevPod named "+name+": say which with ?cluster=", cands)
		return "", false, true
	}
	return uid, len(cands) == 1, false
}

func (s *Server) auditStoreErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "not found", nil)
	case errors.Is(err, store.ErrRangeRequired):
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", err.Error(), nil)
	default:
		slog.Error("audit store", "err", err)
		s.writeErr(w, http.StatusServiceUnavailable, "INTERNAL", "audit store unavailable", nil)
	}
}

func (s *Server) insertAccess(r *http.Request, viewer, action, sessionID, target string) error {
	err := s.Audit.Store.InsertAccessLog(r.Context(), store.AccessLogRow{
		TS: time.Now().UTC(), Viewer: viewer, Action: action, TargetSession: sessionID, TargetFile: target, ClientIP: r.RemoteAddr,
	})
	if err != nil {
		slog.Error("audit access log", "err", err, "viewer", viewer, "action", action)
	}
	return err
}

// logAccess records a content access before the content is served
// (§9.1: access_log must not miss one). On failure it answers 503 and
// returns false; the caller then serves nothing.
func (s *Server) logAccess(w http.ResponseWriter, r *http.Request, viewer, action, sessionID, target string) bool {
	if err := s.insertAccess(r, viewer, action, sessionID, target); err != nil {
		s.writeErr(w, http.StatusServiceUnavailable, "AUDIT_UNAVAILABLE", "the access could not be recorded; try again later", nil)
		return false
	}
	return true
}

type page[T any] struct {
	Items []T    `json:"items"`
	Next  string `json:"next"`
}

func (s *Server) handleAuditSessions(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.auditSession(w, r)
	if !ok {
		return
	}
	from, to, err := timeRange(r)
	if err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", err.Error(), nil)
		return
	}
	uid, found, answered := s.devpodUID(w, r)
	if answered {
		return
	}
	if !found {
		s.writeJSON(w, http.StatusOK, page[store.SessionSummary]{Items: []store.SessionSummary{}})
		return
	}
	q := r.URL.Query()
	sc, user, ok := s.auditListScope(w, r, sess)
	if !ok {
		return
	}
	items, next, err := s.Audit.Store.ListSessions(r.Context(), store.SessionFilter{
		User: user, Scope: sc, DevPodUID: uid, Cluster: s.namedCluster(r.Context()), From: from, To: to,
		HasFiles: q.Get("hasFiles") == "true", HasAlerts: q.Get("hasAlerts") == "true", Open: q.Get("open") == "true",
		Cursor: q.Get("cursor"), Limit: queryLimit(r),
	})
	if err != nil {
		s.auditStoreErr(w, err)
		return
	}
	if items == nil {
		items = []store.SessionSummary{}
	}
	s.writeJSON(w, http.StatusOK, page[sessionItem]{Items: s.namedSessions(r.Context(), items), Next: next})
}

// visibleSession loads a session the caller may see; non-admins get 404
// for other users' sessions (no existence leak).
func (s *Server) visibleSession(w http.ResponseWriter, r *http.Request, sess Session) (*store.SessionDetail, bool) {
	d, err := s.Audit.Store.GetSession(r.Context(), r.PathValue("id"))
	if err != nil {
		s.auditStoreErr(w, err)
		return nil, false
	}
	// one's own, an admin's, or under a grant of viewAudit on its machine;
	// the others are not said to exist
	if !sess.Admin && d.Session.User != sess.User && !s.mayOnSession(r.Context(), sess, devpodv1alpha1.PermViewAudit, d) {
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "not found", nil)
		return nil, false
	}
	return d, true
}

func (s *Server) handleAuditSession(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.auditSession(w, r)
	if !ok {
		return
	}
	d, ok := s.visibleSession(w, r, sess)
	if !ok {
		return
	}
	if d.Session.User != sess.User && !s.logAccess(w, r, sess.User, "view_session", d.Session.SessionID, "") {
		return
	}
	s.writeJSON(w, http.StatusOK, s.detailView(r.Context(), d))
}

// segmentIterator walks a session's raw segments in order.
func (s *Server) segmentIterator(r *http.Request, d *store.SessionDetail) rawlog.Iterator {
	segs := append([]store.RawSegmentRow(nil), d.Segments...)
	sort.Slice(segs, func(i, j int) bool { return segs[i].Seq < segs[j].Seq })
	return rawlog.Concat(len(segs), func(i int) (io.ReadCloser, error) {
		return s.Audit.Objects.Get(r.Context(), segs[i].S3Key)
	})
}

func channelParam(r *http.Request) (uint32, error) {
	n, err := strconv.ParseUint(r.PathValue("ch"), 10, 32)
	return uint32(n), err
}

func (s *Server) handleAuditCast(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.auditSession(w, r)
	if !ok {
		return
	}
	d, ok := s.visibleSession(w, r, sess)
	if !ok {
		return
	}
	ch, err := channelParam(r)
	if err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "invalid channel", nil)
		return
	}
	if !s.logAccess(w, r, sess.User, "replay", d.Session.SessionID, fmt.Sprintf("channel/%d", ch)) {
		return
	}
	w.Header().Set("Content-Type", "application/x-asciicast")
	if err := rawlog.WriteCast(w, s.segmentIterator(r, d), ch); err != nil {
		slog.Error("audit cast", "session", d.Session.SessionID, "err", err)
	}
}

func (s *Server) handleAuditRaw(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.auditSession(w, r)
	if !ok {
		return
	}
	d, ok := s.visibleSession(w, r, sess)
	if !ok {
		return
	}
	// an admin's, or by a grant on its machine — not for being one's own
	if !s.mayOnSession(r.Context(), sess, devpodv1alpha1.PermViewAudit, d) {
		s.writeErr(w, http.StatusForbidden, "FORBIDDEN", "raw records need a grant of the audit on this machine", nil)
		return
	}
	ch, err := channelParam(r)
	if err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "invalid channel", nil)
		return
	}
	kind := map[string]rawlog.Kind{"in": rawlog.KindDataIn, "out": rawlog.KindDataOut, "err": rawlog.KindDataErr}[r.URL.Query().Get("stream")]
	if kind == 0 {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "stream must be in, out or err", nil)
		return
	}
	if !s.logAccess(w, r, sess.User, "download_raw", d.Session.SessionID, fmt.Sprintf("channel/%d/%s", ch, r.URL.Query().Get("stream"))) {
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-ch%d-%s.bin"`, d.Session.SessionID, ch, r.URL.Query().Get("stream")))
	it := s.segmentIterator(r, d)
	for {
		rec, err := it.Next()
		if err != nil {
			if err != io.EOF {
				slog.Error("audit raw", "session", d.Session.SessionID, "err", err)
			}
			return
		}
		if rec.Channel == ch && rec.Kind == kind {
			if _, err := w.Write(rec.Payload); err != nil {
				return
			}
		}
	}
}

func (s *Server) handleAuditFileContent(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.auditSession(w, r)
	if !ok {
		return
	}
	fe, err := s.Audit.Store.GetFileEvent(r.Context(), r.PathValue("event"))
	if err != nil {
		s.auditStoreErr(w, err)
		return
	}
	if fe.S3Key == "" || !sess.Admin && fe.User != sess.User && !s.mayOnFile(r.Context(), sess, fe) {
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "not found", nil)
		return
	}
	body, err := s.Audit.Objects.Get(r.Context(), fe.S3Key)
	if err != nil {
		s.auditStoreErr(w, err)
		return
	}
	defer body.Close()
	if !s.logAccess(w, r, sess.User, "download_file", fe.SessionID, fe.EventID) {
		return
	}
	name := strings.NewReplacer(`"`, "", `\`, "", "\r", "", "\n", "").Replace(path.Base(fe.Path))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	_, _ = io.Copy(w, body)
}

func (s *Server) handleAuditCommands(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.auditSession(w, r)
	if !ok {
		return
	}
	from, to, err := timeRange(r)
	if err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", err.Error(), nil)
		return
	}
	uid, found, answered := s.devpodUID(w, r)
	if answered {
		return
	}
	if !found {
		s.writeJSON(w, http.StatusOK, page[store.CommandRow]{Items: []store.CommandRow{}})
		return
	}
	q := r.URL.Query()
	sc, user, ok := s.auditListScope(w, r, sess)
	if !ok {
		return
	}
	items, next, err := s.Audit.Store.SearchCommands(r.Context(), store.CommandFilter{
		User: user, Scope: sc, DevPodUID: uid, Cluster: s.namedCluster(r.Context()), Q: q.Get("q"), From: from, To: to, Cursor: q.Get("cursor"), Limit: queryLimit(r),
	})
	if err != nil {
		s.auditStoreErr(w, err)
		return
	}
	if items == nil {
		items = []store.CommandRow{}
	}
	s.writeJSON(w, http.StatusOK, page[store.CommandRow]{Items: items, Next: next})
}

// handleAuditHTTP: GET /api/audit/http — requests to DevPod ports through
// a gateway's HTTP proxy, by user, DevPod, cluster, port, status, method.
func (s *Server) handleAuditHTTP(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.auditSession(w, r)
	if !ok {
		return
	}
	from, to, err := timeRange(r)
	if err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", err.Error(), nil)
		return
	}
	q := r.URL.Query()
	num := map[string]int{}
	for _, k := range []string{"port", "status"} {
		if v := q.Get(k); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 || n > 65535 {
				s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "invalid "+k, nil)
				return
			}
			num[k] = n
		}
	}
	uid, found, answered := s.devpodUID(w, r)
	if answered {
		return
	}
	if !found {
		s.writeJSON(w, http.StatusOK, page[store.HTTPRequestRow]{Items: []store.HTTPRequestRow{}})
		return
	}
	sc, user, ok := s.auditListScope(w, r, sess)
	if !ok {
		return
	}
	items, next, err := s.Audit.Store.SearchHTTP(r.Context(), store.HTTPFilter{
		User: user, Scope: sc, DevPodUID: uid, Cluster: s.namedCluster(r.Context()), Method: q.Get("method"),
		Port: num["port"], Status: num["status"], From: from, To: to, Cursor: q.Get("cursor"), Limit: queryLimit(r),
	})
	if err != nil {
		s.auditStoreErr(w, err)
		return
	}
	if items == nil {
		items = []store.HTTPRequestRow{}
	}
	s.writeJSON(w, http.StatusOK, page[store.HTTPRequestRow]{Items: items, Next: next})
}

func (s *Server) handleAuditFiles(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.auditSession(w, r)
	if !ok {
		return
	}
	from, to, err := timeRange(r)
	if err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", err.Error(), nil)
		return
	}
	uid, found, answered := s.devpodUID(w, r)
	if answered {
		return
	}
	if !found {
		s.writeJSON(w, http.StatusOK, page[store.FileEventRow]{Items: []store.FileEventRow{}})
		return
	}
	q := r.URL.Query()
	sc, user, ok := s.auditListScope(w, r, sess)
	if !ok {
		return
	}
	items, next, err := s.Audit.Store.SearchFiles(r.Context(), store.FileFilter{
		User: user, Scope: sc, DevPodUID: uid, Cluster: s.namedCluster(r.Context()), Path: q.Get("path"), SHA256: q.Get("sha256"),
		From: from, To: to, Cursor: q.Get("cursor"), Limit: queryLimit(r),
	})
	if err != nil {
		s.auditStoreErr(w, err)
		return
	}
	if items == nil {
		items = []store.FileEventRow{}
	}
	s.writeJSON(w, http.StatusOK, page[store.FileEventRow]{Items: items, Next: next})
}

func (s *Server) handleAuditAlerts(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.auditSession(w, r)
	if !ok {
		return
	}
	// an admin's, or within grants of viewAudit — never one's own as such
	sc, err := s.auditScope(r.Context(), sess, false)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	if sc != nil && len(sc.Clusters) == 0 && len(sc.Machines) == 0 {
		gs, groups, err := s.grantsFor(r.Context(), sess.User)
		if err != nil || !gs.Possible(devpodv1alpha1.PermViewAudit, sess.User, groups) {
			s.writeErr(w, http.StatusForbidden, "FORBIDDEN", "admin only", nil)
			return
		}
	}
	from, to, err := timeRange(r)
	if err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", err.Error(), nil)
		return
	}
	// asked through a cluster: that cluster's (each row says its DevPod's cluster)
	items, next, err := s.Audit.Store.ListAlerts(r.Context(), store.TimeFilter{From: from, To: to, Cluster: s.namedCluster(r.Context()), Scope: sc, Cursor: r.URL.Query().Get("cursor"), Limit: queryLimit(r)})
	if err != nil {
		s.auditStoreErr(w, err)
		return
	}
	if items == nil {
		items = []store.AlertRow{}
	}
	s.writeJSON(w, http.StatusOK, page[store.AlertRow]{Items: items, Next: next})
}

func (s *Server) handleAuditAccessLog(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auditAdmin(w, r); !ok {
		return
	}
	from, to, err := timeRange(r)
	if err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", err.Error(), nil)
		return
	}
	items, next, err := s.Audit.Store.ListAccessLog(r.Context(), store.TimeFilter{From: from, To: to, Cursor: r.URL.Query().Get("cursor"), Limit: queryLimit(r)})
	if err != nil {
		s.auditStoreErr(w, err)
		return
	}
	if items == nil {
		items = []store.AccessLogRow{}
	}
	s.writeJSON(w, http.StatusOK, page[store.AccessLogRow]{Items: items, Next: next})
}

type presence struct {
	Count int      `json:"count"`
	Users []string `json:"users"`
}

// handleAuditPresence reports who is connected to the caller's DevPods
// (admins: every DevPod with ?scope=all) — the equivalent of `who`.
func (s *Server) handleAuditPresence(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.auditSession(w, r)
	if !ok {
		return
	}
	owner := sess.User
	if sess.Admin && r.URL.Query().Get("scope") == "all" {
		owner = ""
	}
	dps, err := s.devPods(r, owner)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	// keyed <cluster>/<name> in a console of several clusters
	byUID := map[string]string{}
	uids := make([]string, 0, len(dps))
	for _, dp := range dps {
		byUID[string(dp.UID)] = dp.key(s)
		uids = append(uids, string(dp.UID))
	}
	got, err := s.Audit.Store.Presence(r.Context(), uids)
	if err != nil {
		s.auditStoreErr(w, err)
		return
	}
	items := map[string]presence{}
	for uid, users := range got {
		if name, ok := byUID[uid]; ok {
			items[name] = presence{Count: len(users), Users: users}
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) defaultAuditPolicy(r *http.Request) devpodv1alpha1.AuditPolicy {
	var gc devpodv1alpha1.GatewayConfig
	name := s.GatewayConfigName
	if name == "" {
		name = "default"
	}
	if err := s.Client.Get(r.Context(), types.NamespacedName{Name: name}, &gc); err != nil || gc.Spec.Audit == nil {
		return devpodv1alpha1.AuditPolicy{}
	}
	return gc.Spec.Audit.Policy
}

func (s *Server) handleGetAuditPolicyDefault(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auditAdmin(w, r); !ok {
		return
	}
	s.writeJSON(w, http.StatusOK, s.defaultAuditPolicy(r))
}

func (s *Server) handleGetAuditPolicy(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auditAdmin(w, r); !ok {
		return
	}
	var u devpodv1alpha1.User
	if err := s.Client.Get(r.Context(), types.NamespacedName{Name: r.PathValue("name")}, &u); err != nil {
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "user not found", nil)
		return
	}
	def := s.defaultAuditPolicy(r)
	eff := policy.Resolve(&def, u.Spec.AuditPolicy)
	warnings := eff.Warnings()
	if warnings == nil {
		warnings = []string{}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"default": def, "user": u.Spec.AuditPolicy, "effective": eff, "warnings": warnings})
}

func (s *Server) handlePutAuditPolicy(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.auditAdmin(w, r)
	if !ok {
		return
	}
	var pol *devpodv1alpha1.AuditPolicy
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&pol); err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "malformed policy: "+err.Error(), nil)
		return
	}
	name := r.PathValue("name")
	if err := s.setAuditPolicy(r.Context(), name, pol); err != nil {
		if apierrors.IsNotFound(err) {
			s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "user not found (LDAP-only users follow the cluster default)", nil)
			return
		}
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", rejected("update", err), err.Error())
		return
	}
	_ = s.insertAccess(r, sess.User, "edit_policy", "", "user/"+name) // the edit already happened
	s.writeJSON(w, http.StatusOK, pol)
}

// setAuditPolicy sets (nil: clears) a user's policy override.
func (s *Server) setAuditPolicy(ctx context.Context, name string, pol *devpodv1alpha1.AuditPolicy) error {
	return s.updateUser(ctx, name, func(u *devpodv1alpha1.User) error {
		u.Spec.AuditPolicy = pol
		return nil
	})
}

// handleAuditEvents serves GET /api/audit/events: what was done to
// DevPods, jobs and machines, in the viewer's scope (one's own: what one
// owns or did), narrowed by kind, cluster, owner, actor, object, action.
func (s *Server) handleAuditEvents(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.auditSession(w, r)
	if !ok {
		return
	}
	from, to, err := timeRange(r)
	if err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", err.Error(), nil)
		return
	}
	sc, err := s.auditScope(r.Context(), sess, true)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	q := r.URL.Query()
	s.answerEvents(w, r, sess, auditor(sc), store.EventFilter{Scope: sc, Kind: q.Get("kind"), Cluster: q.Get("cluster"), Owner: q.Get("owner"),
		Actor: q.Get("actor"), Object: q.Get("object"), Action: q.Get("action"), From: from, To: to})
}

// auditor: a viewer of scope sc may see where others acted from (client
// IPs) — an admin, or one an audit grant gives a cluster or a machine.
func auditor(sc *store.Scope) bool {
	return sc == nil || len(sc.Clusters) > 0 || len(sc.Machines) > 0
}

// answerEvents answers sess with a page of the events f asks; the client
// IPs of what others did only to an auditor (an owner or a collaborator
// sees their own).
func (s *Server) answerEvents(w http.ResponseWriter, r *http.Request, sess Session, auditor bool, f store.EventFilter) {
	f.Cursor, f.Limit = r.URL.Query().Get("cursor"), queryLimit(r)
	items, next, err := s.Audit.Store.SearchEvents(r.Context(), f)
	if err != nil {
		s.auditStoreErr(w, err)
		return
	}
	if items == nil {
		items = []store.EventRow{}
	}
	sees, hidden := s.nodeSight(r.Context(), sess), s.nodeHidden(r.Context(), sess)
	for i := range items {
		if !auditor && items[i].Actor != sess.User {
			items[i].ClientIP = ""
		}
		// one who reads another's history (a collaborator) is not told of a machine they may not use
		if it := &items[i]; !auditor && it.Owner != sess.User {
			if it.Node != "" && !sees(it.Cluster, it.Node) {
				it.Node = ""
			}
			it.Detail = redactNodes(it.Detail, func(w string) bool { return hidden(it.Cluster, w) })
		}
	}
	s.writeJSON(w, http.StatusOK, page[store.EventRow]{Items: items, Next: next})
}

// historySince: the span of an object's history — from/to when asked,
// else from since (a minute before, for clocks apart) until now.
func historySince(r *http.Request, since time.Time) (time.Time, time.Time, error) {
	if r.URL.Query().Get("from") != "" || r.URL.Query().Get("to") != "" {
		return timeRange(r)
	}
	return since.Add(-time.Minute), time.Now().Add(time.Minute), nil
}

// mayReadHistory: sess may read the history of what owner (with
// collaborators) has in cluster on nodes — theirs, a collaborator's, an
// admin's, or one whose audit scope takes in the cluster or a node — and
// whether as an auditor (who sees where others acted from).
func (s *Server) mayReadHistory(ctx context.Context, sess Session, cluster, owner string, collaborators, nodes []string) (may, asAuditor bool) {
	if sess.Admin {
		return true, true
	}
	sc, err := s.auditScope(ctx, sess, false)
	if err != nil {
		sc = &store.Scope{}
	}
	asAuditor = slices.Contains(sc.Clusters, cluster)
	for _, m := range sc.Machines {
		asAuditor = asAuditor || (m.Cluster == cluster && slices.Contains(nodes, m.Node))
	}
	return asAuditor || sess.User == owner || slices.Contains(collaborators, sess.User), asAuditor
}

// handleDevPodHistory serves GET /api/devpods/{name}/history: what was
// done to the DevPod (this one, by its UID), since it was made.
func (s *Server) handleDevPodHistory(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.auditSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	var dp devpodv1alpha1.DevPod
	err := s.k(r).Client.Get(ctx, types.NamespacedName{Name: r.PathValue("name"), Namespace: s.NS}, &dp)
	nodes := []string{pinnedNode(&dp)}
	var pod corev1.Pod
	if err == nil && s.k(r).Client.Get(ctx, types.NamespacedName{Name: render.PodName(&dp), Namespace: s.NS}, &pod) == nil {
		nodes = append(nodes, pod.Spec.NodeName)
	}
	cluster := s.clusterLabel(s.k(r))
	may, asAuditor := false, false
	if err == nil {
		may, asAuditor = s.mayReadHistory(ctx, sess, cluster, dp.Spec.Owner, dp.Spec.Collaborators, nodes)
	}
	if !may {
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "no such DevPod", nil)
		return
	}
	from, to, err := historySince(r, dp.CreationTimestamp.Time)
	if err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", err.Error(), nil)
		return
	}
	// by its cluster and name too: the store's order key
	s.answerEvents(w, r, sess, asAuditor, store.EventFilter{Kind: "devpod", Cluster: cluster, Object: dp.Name, ObjectUID: string(dp.UID), From: from, To: to})
}

// handleJobHistory serves GET /api/jobs/{id}/history: what was done to
// the job, since it was submitted.
func (s *Server) handleJobHistory(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.auditSession(w, r)
	if !ok {
		return
	}
	may, asAuditor := false, false
	j, err := s.jobByID(r.Context(), r.PathValue("id")) // in the cluster, or kept
	if err == nil {
		may, asAuditor = s.mayReadHistory(r.Context(), sess, jobCluster(j), j.Spec.Owner, nil, ranksMachines(j.Status.Ranks))
	}
	if !may {
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "no such job", nil)
		return
	}
	from, to, err := historySince(r, j.CreationTimestamp.Time)
	if err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", err.Error(), nil)
		return
	}
	s.answerEvents(w, r, sess, asAuditor, store.EventFilter{Kind: "job", Object: j.Name, Cluster: jobCluster(j), From: from, To: to})
}
