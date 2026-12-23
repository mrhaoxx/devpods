// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/access"
	"github.com/mrhaoxx/devpod/internal/audit/store"
	"github.com/mrhaoxx/devpod/internal/gpures"
)

type usageInfo struct {
	DevPods int               `json:"devpods"`
	Running int               `json:"running"`
	Compute map[string]string `json:"compute"`
	Storage string            `json:"storage"`
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	var u devpodv1alpha1.User
	userPtr := &u
	hasPassword := false
	if err := s.Client.Get(r.Context(), types.NamespacedName{Name: sess.User}, &u); err != nil {
		userPtr = nil
	} else {
		hasPassword = u.Spec.PasswordHash != ""
	}
	owned, err := s.devPods(r, sess.User)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	usageOf := func(cluster string, all bool) usageInfo {
		usage := usageInfo{Compute: map[string]string{}}
		compute := corev1.ResourceList{}
		storage := resource.Quantity{}
		for _, dp := range owned {
			if !all && dp.Cluster != cluster {
				continue
			}
			usage.DevPods++
			if dp.Spec.Persistence != nil {
				storage.Add(dp.Spec.Persistence.Size)
			}
			if !dp.Spec.Running || dp.Spec.Pod == nil {
				continue
			}
			usage.Running++
			for name, qty := range QuotaCompute(&dp.Spec.Pod.Spec) {
				cur := compute[name]
				cur.Add(qty)
				compute[name] = cur
			}
		}
		for name, qty := range compute {
			usage.Compute[string(name)] = qty.String()
		}
		// GPUs of every kind together, as a quota's total counts them
		if n := gpures.Count(compute); n > 0 {
			usage.Compute[string(gpures.Total)] = strconv.Itoa(n)
		}
		usage.Storage = storage.String()
		return usage
	}
	usage := usageOf("", true)
	// a quota is a cluster's: with several, each has its own count and cap
	var perCluster map[string]any
	if s.Clusters != nil {
		perCluster = map[string]any{}
		shown := s.clusterGate(r.Context(), sess)
		for _, cc := range s.ks(r) {
			mine := usageOf(cc.Name, false)
			if !shown(cc.Name) && (mine.DevPods == 0 || sess.Bound != "") {
				// a cluster the rules keep them off, with nothing of theirs —
				// or one a token's rules keep it off, whatever its owner has
				// there
				continue
			}
			of := map[string]any{
				"usage": mine,
				"quota": EffectiveQuota(userPtr, cc.Name, s.clusterQuota(r.Context(), cc)),
			}
			// where to connect for this cluster's DevPods, when a gateway says
			if ssh := s.sshOf(r.Context(), cc.Name); ssh != nil {
				of["ssh"] = ssh
			}
			perCluster[cc.Name] = of
		}
	}

	// the management permissions the user may hold somewhere (design
	// 2026-11-20 §6.5): what the pages show; each action is judged itself
	perms := map[string]bool{}
	var gs *access.GrantSet
	var groups map[string]bool
	if !sess.Admin { // an admin has every one anyway
		var err error
		if gs, groups, err = s.grantsFor(r.Context(), sess.User); err != nil {
			slog.Warn("me_grants", "user", sess.User, "err", err)
		}
	}
	for _, p := range []devpodv1alpha1.GrantPermission{devpodv1alpha1.PermSetReservable, devpodv1alpha1.PermViewAudit, devpodv1alpha1.PermDisconnectSessions, devpodv1alpha1.PermManageReservations} {
		perms[string(p)] = sess.Admin || (gs != nil && gs.Possible(p, sess.User, groups))
	}
	features := map[string]any{
		"pubkeySelfService": s.PubkeySelfService,
		"kore":              s.KoreEnabled,
		"clusters":          s.Clusters != nil,
		"passwordAuth":      s.PasswordAuth,
		"oidcAuth":          s.OIDC != nil,
		"audit":             s.Audit != nil,
		"telemetry":         s.Live != nil && s.Live.Hub != nil,
		"webshell":          s.Webshell != nil,
		"httpProxy":         s.HTTPProxy != nil,
		"snapshots":         s.Snapshots != nil,
		// a platform registry to save into without bringing credentials
		"snapshotDefaultRegistry": s.Snapshots != nil && s.Snapshots.ImageTemplate != "",
		// node reservations arrive with the reservation backend
		"reservations": s.Reservations != nil,
		"queue":        s.Queue != nil,
	}
	if !s.Modes.Empty() {
		// the reservation modes the clusters they see use, and those enabled
		features["reservationModes"] = s.modesInUse(r.Context(), sess)
		features["reservationModesEnabled"] = s.Modes.Names()
	}
	me := map[string]any{
		"user":        sess.User,
		"admin":       sess.Admin,
		"permissions": perms,
		"nameBudget":  NameBudget(sess.User),
		"quota":       EffectiveQuota(userPtr, "", s.DefaultQuota),
		"usage":       usage,
		"clusters":    perCluster,
		// in a console of one cluster, its environment (several: each
		// cluster's is in GET /api/clusters)
		"clusterEnv": s.ClusterEnv,
		// the kinds of GPU here, the default first; quotas limit their sum as devpod.io/gpu
		"gpuTypes":    gpures.Types(),
		"features":    features,
		"hasPassword": hasPassword,
		"ssh":         map[string]any{"host": s.SSHHost, "port": s.SSHPort, "loginSuffix": s.SSHLoginSuffix},
	}
	// the CLI over SSH, while it is on: run here, or by a gateway with the key
	if s.CLIUser != "" && (s.CLI != nil || len(s.CLIKey) > 0) {
		me["cli"] = s.CLIUser
	}
	if s.OIDC != nil {
		me["oidcName"] = s.OIDC.name // what the provider is called
	}
	// All token scopes can call /api/me. Keep personal details browser-only.
	if sess.Via == "" {
		me["loginMethod"] = sess.Src
		if userPtr != nil {
			me["displayName"] = u.Spec.DisplayName
			if sess.Src == SignedInWithOIDC && sess.Binding == oidcBinding(&u) {
				me["oidcDisplayName"] = u.Annotations[oidcNameKey]
			}
		}
	}
	s.writeJSON(w, http.StatusOK, me)
}

func (s *Server) handleGetPubkeys(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	var u devpodv1alpha1.User
	if err := s.Client.Get(r.Context(), types.NamespacedName{Name: sess.User}, &u); err != nil && !apierrors.IsNotFound(err) {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"pubkeys": u.Spec.Pubkeys, "keys": s.keysOf(r.Context(), sess.User, u.Spec.Pubkeys)})
}

// keyView is one of a user's keys: the key, and when a session last
// signed in with it (nil: not in the time the audit store looks back).
type keyView struct {
	Key         string     `json:"key"`
	Fingerprint string     `json:"fingerprint"`
	LastUsed    *time.Time `json:"lastUsed"`
}

// keysOf: the user's keys — those kept here (pubkeys), and those their
// sessions of the last 90 days signed in with (keys kept elsewhere, a
// directory's, are known only so) — each with its last use.
func (s *Server) keysOf(ctx context.Context, user string, pubkeys []string) []keyView {
	out := []keyView{}
	at := map[string]int{}
	for _, k := range pubkeys {
		pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k))
		if err != nil {
			continue
		}
		fp := ssh.FingerprintSHA256(pk)
		if _, seen := at[fp]; !seen {
			at[fp] = len(out)
			out = append(out, keyView{Key: k, Fingerprint: fp})
		}
	}
	if s.Audit == nil || s.Audit.Store == nil {
		return out
	}
	now := time.Now()
	rows, _, err := s.Audit.Store.ListSessions(ctx, store.SessionFilter{User: user, From: now.Add(-90 * 24 * time.Hour), To: now.Add(time.Minute), Limit: 500})
	if err != nil {
		return out
	}
	for _, r := range rows {
		if r.PubkeyFP == "" || r.User != user {
			continue
		}
		i, seen := at[r.PubkeyFP]
		if !seen {
			i = len(out)
			at[r.PubkeyFP] = i
			out = append(out, keyView{Key: r.Pubkey, Fingerprint: r.PubkeyFP})
		}
		t := r.OpenedAt
		if r.LastActive.After(t) {
			t = r.LastActive
		}
		if out[i].LastUsed == nil || t.After(*out[i].LastUsed) {
			out[i].LastUsed = &t
		}
	}
	return out
}

func (s *Server) handlePutPubkeys(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	if !s.PubkeySelfService {
		s.writeErr(w, http.StatusForbidden, "FORBIDDEN",
			"pubkey self-service is disabled on this deployment (keys are managed externally)", nil)
		return
	}
	var req struct {
		Pubkeys []string `json:"pubkeys"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "malformed request body: "+err.Error(), nil)
		return
	}
	for i, k := range req.Pubkeys {
		if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k)); err != nil {
			s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST",
				fmt.Sprintf("pubkey #%d is not a valid OpenSSH authorized key", i+1), err.Error())
			return
		}
	}
	var u devpodv1alpha1.User
	if err := s.Client.Get(r.Context(), types.NamespacedName{Name: sess.User}, &u); err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	u.Spec.Pubkeys = req.Pubkeys
	if err := s.Client.Update(r.Context(), &u); err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", rejected("update", err), err.Error())
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"pubkeys": u.Spec.Pubkeys})
}
