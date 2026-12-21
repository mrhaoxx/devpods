// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"k8s.io/client-go/util/retry"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/access"
	"github.com/mrhaoxx/devpod/internal/audit/store"
)

const maxTokenRules = 20

// ruleProblem: why a token's rule cannot be kept, by its place.
type ruleProblem struct {
	Rule    int    `json:"rule"` // from 0
	Message string `json:"message"`
}

// tokenRules reads a token's rules as asked: each condition must read,
// each effect is written in the new form. A reservation is the owner's
// rules' to ask, not a token's: it is dropped.
func tokenRules(in []devpodv1alpha1.AccessRule) ([]devpodv1alpha1.AccessRule, []ruleProblem) {
	var problems []ruleProblem
	out := make([]devpodv1alpha1.AccessRule, 0, len(in))
	for i, r := range in {
		match := strings.TrimSpace(access.MatchOf(r))
		e, err := access.Parse(match)
		switch {
		case err != nil:
			problems = append(problems, ruleProblem{i, err.Error()})
		default:
			for _, f := range []access.Field{access.FieldCluster, access.FieldPartition, access.FieldMachine, access.FieldUser, access.FieldGroup} {
				for _, it := range e.Items(f) {
					if p := access.ItemProblem(f, it); p != "" {
						problems = append(problems, ruleProblem{i, p})
					}
				}
			}
		}
		eff := r.Effect
		eff.NeedsReservation = false
		eff = access.NormalizeEffect(eff)
		for _, h := range eff.HostPaths {
			if !strings.HasPrefix(h.Path, "/") {
				problems = append(problems, ruleProblem{i, fmt.Sprintf("主机路径 %q 不是绝对路径", h.Path)})
			}
		}
		out = append(out, devpodv1alpha1.AccessRule{Match: match, Effect: eff})
	}
	return out, problems
}

// rulesScopesErr: the scopes a token with rules cannot carry — each
// would hand it its owner's whole account, past its rules.
func rulesScopesErr(scopes []string) *serverErr {
	for _, sc := range scopes {
		if strings.HasPrefix(sc, "admin:") || sc == "keys:write" {
			return badRequest("a token with rules cannot carry the scope %s", sc)
		}
	}
	return nil
}

// checkedRules: the rules of a create or a change, or why not.
func checkedRules(in []devpodv1alpha1.AccessRule, scopes []string) ([]devpodv1alpha1.AccessRule, *serverErr) {
	if len(in) == 0 {
		return nil, nil
	}
	if len(in) > maxTokenRules {
		return nil, badRequest("a token has at most %d rules", maxTokenRules)
	}
	rules, problems := tokenRules(in)
	if len(problems) > 0 {
		return nil, &serverErr{http.StatusBadRequest, "BAD_RULES", fmt.Sprintf("rule %d: %s", problems[0].Rule+1, problems[0].Message), problems}
	}
	if e := rulesScopesErr(scopes); e != nil {
		return nil, e
	}
	return rules, nil
}

// handlePatchToken serves PATCH /api/me/tokens/{id}: its name, its rules
// (rules given, even empty, replace them: none leaves it not narrowed).
func (s *Server) handlePatchToken(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.browserSession(w, r)
	if !ok {
		return
	}
	var req struct {
		Name  *string                      `json:"name"`
		Rules *[]devpodv1alpha1.AccessRule `json:"rules"`
	}
	if apiErr := decodeStrict(r, &req); apiErr != nil {
		s.writeServerErr(w, apiErr)
		return
	}
	if req.Name != nil {
		*req.Name = strings.TrimSpace(*req.Name)
		if *req.Name == "" || len(*req.Name) > 64 {
			s.writeServerErr(w, badRequest("a token needs a name of at most 64 characters"))
			return
		}
	}
	id := r.PathValue("id")
	var out *devpodv1alpha1.APIToken
	var apiErr *serverErr
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		out, apiErr = nil, nil
		var u devpodv1alpha1.User
		if err := s.ownUser(r.Context(), sess.User, false, &u); err != nil {
			return err
		}
		i := slices.IndexFunc(u.Spec.APITokens, func(t devpodv1alpha1.APIToken) bool { return t.ID == id })
		if i < 0 {
			return nil
		}
		t := &u.Spec.APITokens[i]
		if req.Name != nil {
			t.Name = *req.Name
		}
		if req.Rules != nil {
			if t.Rules, apiErr = checkedRules(*req.Rules, t.Scopes); apiErr != nil {
				return nil
			}
		}
		out = t
		return s.Client.Update(r.Context(), &u)
	})
	switch {
	case err != nil:
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
	case apiErr != nil:
		s.writeServerErr(w, apiErr)
	case out == nil:
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "no such token", nil)
	default:
		what := "name"
		if req.Rules != nil {
			what = fmt.Sprintf("rules: %d", len(out.Rules))
		}
		s.recordToken(r, sess, id, "change", what)
		s.writeJSON(w, http.StatusOK, viewToken(*out, time.Now()))
	}
}

// tokenMachine: a machine as a token's rules leave it.
type tokenMachine struct {
	Name     string `json:"name"`
	GPUModel string `json:"gpuModel,omitempty"`
	GPUTotal int    `json:"gpuTotal"`
	// Use: what the token may do there — "ok", "view" (see, not use) or
	// "no"; Rule: which of its rules says so (-1: none holds).
	Use  string `json:"use"`
	Rule int    `json:"rule"`
}

type tokenCluster struct {
	Name       string         `json:"name"` // "" in a console of one cluster
	Partitions []string       `json:"partitions"`
	Machines   []tokenMachine `json:"machines"`
}

// handleTokenPreview serves POST /api/me/tokens:preview: what the rules
// asked would leave a token of the caller's — of the machines the caller
// may use themselves, which it may use, which only see, which not at all
// — and what is wrong with them. Asked with no rules it lists the
// machines (all "ok"): what there is to pick from.
func (s *Server) handleTokenPreview(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.browserSession(w, r)
	if !ok {
		return
	}
	var req struct {
		Rules []devpodv1alpha1.AccessRule `json:"rules"`
	}
	if apiErr := decodeStrict(r, &req); apiErr != nil {
		s.writeServerErr(w, apiErr)
		return
	}
	if len(req.Rules) > maxTokenRules {
		s.writeServerErr(w, badRequest("a token has at most %d rules", maxTokenRules))
		return
	}
	rules, problems := tokenRules(req.Rules)
	if problems == nil {
		problems = []ruleProblem{}
	}
	ctx := r.Context()
	// judged as the token would be: against the groups there are
	all, groups, err := s.userGroups(ctx, sess.User)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	parts := s.clusterPartitions(ctx)
	var q *access.Policy
	if len(rules) > 0 {
		q = access.Compile(&devpodv1alpha1.AccessPolicySpec{Rules: rules}, all)
		q.Partitions = parts
	}
	shown := s.clusterGate(ctx, sess)
	byCluster, err := s.nodeChoiceReservations(ctx)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	clustersOut := []tokenCluster{}
	for _, cc := range s.ks(r) {
		if !shown(cc.Name) {
			continue
		}
		cctx := s.in(ctx, cc)
		cluster := s.resCluster(cctx)
		choices, err := s.nodeChoicesIn(cctx, sess, byCluster[cluster])
		if err != nil {
			continue // away: nothing of it to show now
		}
		tc := tokenCluster{Name: s.clusterLabel(cc), Partitions: append([]string{}, parts[cluster]...), Machines: []tokenMachine{}}
		slices.Sort(tc.Partitions)
		for _, c := range choices {
			if c.Access == "denied" {
				continue
			}
			m := tokenMachine{Name: c.Name, GPUModel: c.GPUModel, GPUTotal: c.GPUTotal, Use: "ok", Rule: -1}
			if c.Access == "view" {
				m.Use = "view"
			}
			if q != nil {
				d := q.Decide(sess.User, groups, cluster, access.Node{Name: c.Name, Labels: c.Labels})
				m.Rule = d.Rule
				switch {
				case !d.Allow:
					m.Use = "no"
				case d.ReadOnly:
					m.Use = "view"
				}
			}
			tc.Machines = append(tc.Machines, m)
		}
		clustersOut = append(clustersOut, tc)
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"rules": rules, "problems": problems, "clusters": clustersOut})
}

// handleTokenRecord serves GET /api/me/tokens/{id}/record: what was asked
// with the token, the latest first (?refused=1: only what was refused).
func (s *Server) handleTokenRecord(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.browserSession(w, r)
	if !ok {
		return
	}
	if s.Audit == nil || s.Audit.Store == nil {
		s.writeJSON(w, http.StatusOK, page[store.EventRow]{Items: []store.EventRow{}})
		return
	}
	now := time.Now()
	f := store.EventFilter{Kind: eventKindToken, Object: r.PathValue("id"), Owner: sess.User,
		From: now.Add(-tokenRecordSpan), To: now.Add(time.Minute), Cursor: r.URL.Query().Get("cursor"), Limit: queryLimit(r)}
	if r.URL.Query().Get("refused") == "1" {
		f.Action = tokenRefused
	}
	items, next, err := s.Audit.Store.SearchEvents(r.Context(), f)
	if err != nil {
		s.auditStoreErr(w, err)
		return
	}
	if items == nil {
		items = []store.EventRow{}
	}
	s.writeJSON(w, http.StatusOK, page[store.EventRow]{Items: items, Next: next})
}

// tokenRecordSpan: how far back a token's record is read.
const tokenRecordSpan = 90 * 24 * time.Hour

// tokenUsage: when each of owner's tokens was last used, and how often
// refused in the last week (up to 100) — from their records; nothing
// where there is no audit store.
func (s *Server) tokenUsage(r *http.Request, owner string, v *tokenView) {
	if s.Audit == nil || s.Audit.Store == nil {
		return
	}
	now := time.Now()
	f := store.EventFilter{Kind: eventKindToken, Object: v.ID, Owner: owner, From: now.Add(-tokenRecordSpan), To: now.Add(time.Minute), Limit: 1}
	f.Action = tokenUse
	if items, _, err := s.Audit.Store.SearchEvents(r.Context(), f); err == nil && len(items) > 0 {
		t := items[0].TS
		v.LastUsed = &t
	}
	f.Action, f.From, f.Limit = tokenRefused, now.Add(-7*24*time.Hour), 100
	if items, _, err := s.Audit.Store.SearchEvents(r.Context(), f); err == nil {
		v.Refused = len(items)
		if len(items) > 0 && (v.LastUsed == nil || items[0].TS.After(*v.LastUsed)) {
			t := items[0].TS
			v.LastUsed = &t
		}
	}
}
