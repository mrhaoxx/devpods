// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
	"k8s.io/apimachinery/pkg/types"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

const (
	larkIssuerKey = "devpod.io/oidc-issuer"
	larkNameKey   = "devpod.io/lark-display-name"
	pendingCookie = "devpod_lark_pending"
	portalFlow    = "devpod_lark_flow"
	gitLabFlow    = "devpod_lark_gitlab"
	linkPage      = "/login/link"
	gitLabFailed  = linkPage + "?error=gitlab"
	linkTTL       = 10 * time.Minute
)

// Lark authenticates a portal identity. Only an existing or newly committed
// User binding turns that identity into a DevPods session.
type Lark struct {
	issuer     string
	profileURL string
	oauth      *OAuth
}

// NewLark discovers the One Portal issuer and restricts the endpoints
// and requested scope to the portal's SSO contract.
func NewLark(ctx context.Context, cfg OAuthConfig) (*Lark, error) {
	for _, raw := range []string{cfg.IssuerURL, cfg.RedirectURL} {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
			(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))) {
			return nil, fmt.Errorf("Lark requires HTTPS issuer and callback URLs (except localhost)")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	provider, err := oidc.NewProvider(ctx, cfg.IssuerURL)
	if err != nil {
		return nil, fmt.Errorf("One Portal discovery: %w", err)
	}
	var metadata struct {
		Keys string `json:"jwks_uri"`
	}
	if err := provider.Claims(&metadata); err != nil {
		return nil, err
	}
	endpoint := provider.Endpoint()
	issuer, _ := url.Parse(cfg.IssuerURL)
	for _, raw := range []string{endpoint.AuthURL, endpoint.TokenURL, metadata.Keys} {
		u, err := url.Parse(raw)
		if err != nil || u.User != nil || u.Scheme != issuer.Scheme || u.Host != issuer.Host {
			return nil, fmt.Errorf("One Portal endpoints must share the issuer origin")
		}
	}
	endpoint.AuthStyle = oauth2.AuthStyleInHeader
	profile := issuer.ResolveReference(&url.URL{Path: "/api/v1/integrations/feishu/profile"})
	return &Lark{issuer: cfg.IssuerURL, profileURL: profile.String(), oauth: &OAuth{
		oauth2Cfg: oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			Endpoint:     endpoint,
			RedirectURL:  cfg.RedirectURL,
			Scopes:       []string{oidc.ScopeOpenID},
		},
		verifier: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
	}}, nil
}

// One Portal serves the employee profile at the portal root, outside
// the Hydra issuer path. Never forward the bearer credential on redirects.
func (l *Lark) displayName(ctx context.Context, token *verifiedTokens, openID string) (string, error) {
	body, _ := json.Marshal(map[string]string{"openId": openID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.profileURL, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token.accessToken)
	client := http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("profile HTTP %d", resp.StatusCode)
	}
	var profile struct {
		OpenID string `json:"openId"`
		UserID string `json:"userId"`
		Name   string `json:"displayName"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&profile); err != nil {
		return "", err
	}
	name := strings.TrimSpace(profile.Name)
	if profile.OpenID != openID || profile.UserID != token.Subject || name == "" || len(name) > 512 {
		return "", fmt.Errorf("invalid employee profile")
	}
	return name, nil
}

func (s *Server) larkRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /auth/lark/login", s.startPortal)
	mux.HandleFunc("GET /auth/lark/callback", s.portalCallback)
	mux.HandleFunc("GET /api/auth/lark/pending", s.withPending(s.showPending))
	mux.HandleFunc("POST /api/auth/lark/register", s.withPending(s.registerLark))
	mux.HandleFunc("POST /api/auth/lark/bind", s.withPending(s.bindLark))
	if s.PasswordAuth {
		mux.HandleFunc("POST /api/auth/lark/verify/password", s.withPending(s.verifyLarkPassword(SignedInWithPassword)))
	}
	if s.LDAPAuth != nil {
		mux.HandleFunc("POST /api/auth/lark/verify/ldap", s.withPending(s.verifyLarkPassword(SignedInWithLDAP)))
	}
	if s.OAuth != nil {
		mux.HandleFunc("GET /auth/login", s.withPending(s.startGitLabProof))
		mux.HandleFunc("GET /auth/callback", s.withPending(s.gitLabProof))
	}
}

// Temporary cookies are signed in distinct domains from each other and from
// devpod_session. The signed expiry is checked even if a cookie is replayed.
type larkPending struct {
	ID, Issuer, Subject     string
	DisplayName             string
	Expires                 int64
	Username, Method, Proof string
	UID                     types.UID
}

type loginFlow struct {
	State, Verifier, Nonce, PendingID string
	Expires                           int64
}

// HTTPS deployments may share a parent domain with user-controlled
// DevPod hosts. A __Host- cookie cannot be set from a sibling subdomain.
func (s *Server) larkCookieName(name string) string {
	if s.SecureCookies {
		return "__Host-" + name
	}
	return name
}

func (s *Server) larkCookie(w http.ResponseWriter, name string, v any) {
	c := &http.Cookie{Name: s.larkCookieName(name), Path: "/", HttpOnly: true, Secure: s.SecureCookies, SameSite: http.SameSiteLaxMode, MaxAge: -1}
	if v != nil {
		raw, _ := json.Marshal(v)
		data := base64.RawURLEncoding.EncodeToString(raw)
		c.Value = data + "." + s.Sessions.sign(name+":"+data)
		c.MaxAge = int(linkTTL.Seconds())
	}
	http.SetCookie(w, c)
}

func (s *Server) readLarkCookie(r *http.Request, name string, v any) bool {
	c, err := r.Cookie(s.larkCookieName(name))
	if err != nil {
		return false
	}
	data, sig, ok := strings.Cut(c.Value, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(s.Sessions.sign(name+":"+data))) {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(data)
	return err == nil && json.Unmarshal(raw, v) == nil
}

func (s *Server) clearLarkCookies(w http.ResponseWriter) {
	for _, name := range []string{pendingCookie, portalFlow, gitLabFlow} {
		s.larkCookie(w, name, nil)
	}
}

func (s *Server) startPortal(w http.ResponseWriter, r *http.Request) {
	s.larkCookie(w, pendingCookie, nil)
	s.startFlow(w, r, s.Lark.oauth, portalFlow, "")
}

func (s *Server) startGitLabProof(w http.ResponseWriter, r *http.Request, p larkPending) {
	s.startFlow(w, r, s.OAuth, gitLabFlow, p.ID)
}

func (s *Server) startFlow(w http.ResponseWriter, r *http.Request, o *OAuth, name, id string) {
	w.Header().Set("Cache-Control", "no-store")
	f := loginFlow{State: randToken(), Verifier: oauth2.GenerateVerifier(), PendingID: id, Expires: time.Now().Add(linkTTL).Unix()}
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(f.Verifier)}
	if name == portalFlow {
		f.Nonce = randToken()
		opts = append(opts, oidc.Nonce(f.Nonce))
	}
	s.larkCookie(w, name, f)
	http.Redirect(w, r, o.oauth2Cfg.AuthCodeURL(f.State, opts...), http.StatusFound)
}

func (s *Server) finishFlow(w http.ResponseWriter, r *http.Request, o *OAuth, name, id string) *verifiedTokens {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	var f loginFlow
	q := r.URL.Query()
	if !s.readLarkCookie(r, name, &f) || time.Now().Unix() >= f.Expires || f.PendingID != id || len(q["state"]) != 1 || q.Get("state") != f.State {
		http.Error(w, "登录请求已失效，请重新登录", http.StatusBadRequest)
		return nil
	}
	s.larkCookie(w, name, nil)
	if q.Has("error") || len(q["code"]) != 1 || q.Get("code") == "" {
		if name == gitLabFlow {
			http.Redirect(w, r, gitLabFailed, http.StatusFound)
			return nil
		}
		msg := "未获得应用授权，请联系管理员或重新登录"
		if q.Get("error") == "temporarily_unavailable" {
			msg = "暂时无法验证权限，请稍后重试"
		}
		http.Error(w, msg, http.StatusForbidden)
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	token, err := o.exchange(r.WithContext(ctx), f.Verifier)
	if err != nil || (name == portalFlow && (f.Nonce == "" || token.Nonce != f.Nonce)) {
		http.Error(w, "身份验证失败，请重新登录", http.StatusBadGateway)
		return nil
	}
	return token
}

func (s *Server) portalCallback(w http.ResponseWriter, r *http.Request) {
	token := s.finishFlow(w, r, s.Lark.oauth, portalFlow, "")
	if token == nil {
		return
	}
	var claims struct {
		UserID string `json:"feishu_user_id"`
		OpenID string `json:"feishu_open_id"`
	}
	if err := token.Claims(&claims); err != nil || token.Subject == "" || claims.UserID != token.Subject || claims.OpenID == "" {
		http.Error(w, "无效的飞书身份", http.StatusForbidden)
		return
	}
	// As in sub1, a profile outage must not invalidate a verified login.
	displayName, err := s.Lark.displayName(r.Context(), token, claims.OpenID)
	if err != nil {
		slog.Warn("One Portal name unavailable", "err", err)
	}
	u, err := s.larkUser(r.Context(), token.Subject)
	if err != nil {
		http.Error(w, "无法确定绑定账号，请联系管理员", http.StatusServiceUnavailable)
		return
	}
	if u != nil {
		if setLarkName(u, displayName) {
			// The resource version protects a concurrently changed binding.
			if err := s.Client.Update(r.Context(), u); err != nil {
				slog.Warn("could not sync One Portal name", "user", u.Name, "err", err)
			}
		}
		s.signInLark(w, u)
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	// A switch of portal identity must not leave a previous user's
	// browser session active during onboarding.
	if _, err := r.Cookie(SessionCookie); err == nil {
		s.clearSessionCookie(w)
	}
	p := larkPending{ID: randToken(), Issuer: s.Lark.issuer, Subject: token.Subject, DisplayName: displayName, Expires: time.Now().Add(linkTTL).Unix()}
	s.larkCookie(w, pendingCookie, p)
	http.Redirect(w, r, linkPage, http.StatusFound)
}

type pendingHandler func(http.ResponseWriter, *http.Request, larkPending)

func (s *Server) withPending(next pendingHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var p larkPending
		if !s.readLarkCookie(r, pendingCookie, &p) || p.Issuer != s.Lark.issuer || p.ID == "" || p.Subject == "" || time.Now().Unix() >= p.Expires {
			s.writeErr(w, http.StatusUnauthorized, "LARK_EXPIRED", "飞书验证已过期，请重新登录", nil)
			return
		}
		if r.Method == "POST" && r.Header.Get("X-Lark-Flow") != p.ID {
			s.writeErr(w, http.StatusForbidden, "LARK_FLOW", "登录状态已变化，请刷新页面", nil)
			return
		}
		next(w, r, p)
	}
}

func (s *Server) showPending(w http.ResponseWriter, _ *http.Request, p larkPending) {
	s.writeJSON(w, http.StatusOK, map[string]any{
		"flow": p.ID, "subject": p.Subject, "displayName": p.DisplayName,
		"username": p.Username, "method": p.Method, "proof": p.Proof,
		"password": s.PasswordAuth, "ldap": s.LDAPAuth != nil, "gitlab": s.OAuth != nil,
	})
}

func (s *Server) verifyLarkPassword(method string) pendingHandler {
	return func(w http.ResponseWriter, r *http.Request, p larkPending) {
		name, u, _ := s.verifyCredentials(w, r, method)
		if name == "" {
			return
		}
		if !s.recordProof(w, &p, u, method) {
			return
		}
		s.showPending(w, r, p)
	}
}

func (s *Server) gitLabProof(w http.ResponseWriter, r *http.Request, p larkPending) {
	token := s.finishFlow(w, r, s.OAuth, gitLabFlow, p.ID)
	if token == nil {
		return
	}
	name, err := s.OAuth.gitLabUsername(token.IDToken)
	if err != nil {
		http.Redirect(w, r, gitLabFailed, http.StatusFound)
		return
	}
	var u devpodv1alpha1.User
	if err := s.Reader.Get(r.Context(), types.NamespacedName{Name: name}, &u); err != nil {
		http.Redirect(w, r, gitLabFailed, http.StatusFound)
		return
	}
	if !s.recordProof(w, &p, &u, "gitlab") {
		return
	}
	http.Redirect(w, r, linkPage, http.StatusFound)
}

func (s *Server) recordProof(w http.ResponseWriter, p *larkPending, u *devpodv1alpha1.User, method string) bool {
	if u == nil || !canLink(u) {
		if method == "gitlab" {
			w.Header().Set("Location", gitLabFailed)
			w.WriteHeader(http.StatusFound)
		} else {
			s.writeErr(w, http.StatusConflict, "NOT_LINKABLE", "账号不存在或已绑定，请选择其他账号", nil)
		}
		return false
	}
	p.Username, p.Method, p.UID, p.Proof = u.Name, method, u.UID, randToken()
	s.larkCookie(w, pendingCookie, p)
	return true
}

func larkBinding(u *devpodv1alpha1.User) string {
	sum := sha256.Sum256([]byte(u.Annotations[larkIssuerKey] + "\x00" + u.Spec.OIDCSubject + "\x00" + string(u.UID)))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (s *Server) signInLark(w http.ResponseWriter, u *devpodv1alpha1.User) {
	s.clearLarkCookies(w)
	s.setSessionCookie(w, s.Sessions.mint(Session{User: u.Name, Admin: s.adminFor(u.Name, u), Src: SignedInWithLark,
		Binding: larkBinding(u), Expiry: time.Now().Add(s.Sessions.TTL()).Unix()}))
}
