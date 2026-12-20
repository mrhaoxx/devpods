// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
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
	oidcIssuerKey = "devpod.io/oidc-issuer"
	oidcNameKey   = "devpod.io/oidc-display-name"
	pendingCookie = "devpod_oidc_pending"
	oidcFlow      = "devpod_oidc_flow"
	gitLabFlow    = "devpod_oidc_gitlab"
	linkPage      = "/login/link"
	gitLabFailed  = linkPage + "?error=gitlab"
	linkTTL       = 10 * time.Minute
)

// OIDCConfig is the OIDC provider that signs browsers in (--oidc-*).
type OIDCConfig struct {
	Name         string // what the provider is called in the console
	IssuerURL    string
	ClientID     string
	ClientSecret string
	RedirectURL  string
	Scopes       []string // besides openid
}

// OIDC authenticates a provider's identity. Only an existing or newly
// committed User binding turns that identity into a DevPods session.
type OIDC struct {
	name     string
	issuer   string
	provider *oidc.Provider
	oauth    *OAuth
}

// NewOIDC discovers the issuer.
func NewOIDC(ctx context.Context, cfg OIDCConfig) (*OIDC, error) {
	for _, raw := range []string{cfg.IssuerURL, cfg.RedirectURL} {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
			(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))) {
			return nil, fmt.Errorf("OIDC requires HTTPS issuer and callback URLs (except localhost)")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	provider, err := oidc.NewProvider(ctx, cfg.IssuerURL)
	if err != nil {
		return nil, fmt.Errorf("oidc discovery %s: %w", cfg.IssuerURL, err)
	}
	name := cfg.Name
	if name == "" {
		name = "OIDC"
	}
	scopes := []string{oidc.ScopeOpenID}
	for _, sc := range cfg.Scopes {
		if sc != "" && sc != oidc.ScopeOpenID {
			scopes = append(scopes, sc)
		}
	}
	return &OIDC{name: name, issuer: cfg.IssuerURL, provider: provider, oauth: &OAuth{
		oauth2Cfg: oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			Endpoint:     provider.Endpoint(),
			RedirectURL:  cfg.RedirectURL,
			Scopes:       scopes,
		},
		verifier: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
	}}, nil
}

// displayName is the person's name as the provider has it: the ID token's
// name claim, or else the UserInfo endpoint's ("" when neither has one).
func (o *OIDC) displayName(ctx context.Context, token *verifiedTokens) (string, error) {
	var claims struct {
		Name string `json:"name"`
	}
	valid := func() string {
		name := strings.TrimSpace(claims.Name)
		if len(name) > 512 {
			return ""
		}
		return name
	}
	if err := token.Claims(&claims); err == nil && valid() != "" {
		return valid(), nil
	}
	if o.provider.UserInfoEndpoint() == "" {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	info, err := o.provider.UserInfo(ctx, oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token.accessToken}))
	if err != nil {
		return "", err
	}
	if info.Subject != token.Subject {
		return "", fmt.Errorf("userinfo is of another subject")
	}
	claims.Name = ""
	if err := info.Claims(&claims); err != nil {
		return "", err
	}
	return valid(), nil
}

func (s *Server) oidcRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /auth/oidc/login", s.startOIDC)
	mux.HandleFunc("GET /auth/oidc/callback", s.oidcCallback)
	mux.HandleFunc("GET /api/auth/oidc/pending", s.withPending(s.showPending))
	mux.HandleFunc("POST /api/auth/oidc/register", s.withPending(s.registerOIDC))
	mux.HandleFunc("POST /api/auth/oidc/bind", s.withPending(s.bindOIDC))
	if s.PasswordAuth {
		mux.HandleFunc("POST /api/auth/oidc/verify/password", s.withPending(s.verifyOIDCPassword(SignedInWithPassword)))
	}
	if s.LDAPAuth != nil {
		mux.HandleFunc("POST /api/auth/oidc/verify/ldap", s.withPending(s.verifyOIDCPassword(SignedInWithLDAP)))
	}
	if s.OAuth != nil {
		mux.HandleFunc("GET /auth/login", s.withPending(s.startGitLabProof))
		mux.HandleFunc("GET /auth/callback", s.withPending(s.gitLabProof))
	}
}

// Temporary cookies are signed in distinct domains from each other and from
// devpod_session. The signed expiry is checked even if a cookie is replayed.
type oidcPending struct {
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
func (s *Server) oidcCookieName(name string) string {
	if s.SecureCookies {
		return "__Host-" + name
	}
	return name
}

func (s *Server) oidcCookie(w http.ResponseWriter, name string, v any) {
	c := &http.Cookie{Name: s.oidcCookieName(name), Path: "/", HttpOnly: true, Secure: s.SecureCookies, SameSite: http.SameSiteLaxMode, MaxAge: -1}
	if v != nil {
		raw, _ := json.Marshal(v)
		data := base64.RawURLEncoding.EncodeToString(raw)
		c.Value = data + "." + s.Sessions.sign(name+":"+data)
		c.MaxAge = int(linkTTL.Seconds())
	}
	http.SetCookie(w, c)
}

func (s *Server) readOIDCCookie(r *http.Request, name string, v any) bool {
	c, err := r.Cookie(s.oidcCookieName(name))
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

func (s *Server) clearOIDCCookies(w http.ResponseWriter) {
	for _, name := range []string{pendingCookie, oidcFlow, gitLabFlow} {
		s.oidcCookie(w, name, nil)
	}
}

func (s *Server) startOIDC(w http.ResponseWriter, r *http.Request) {
	s.oidcCookie(w, pendingCookie, nil)
	s.startFlow(w, r, s.OIDC.oauth, oidcFlow, "")
}

func (s *Server) startGitLabProof(w http.ResponseWriter, r *http.Request, p oidcPending) {
	s.startFlow(w, r, s.OAuth, gitLabFlow, p.ID)
}

func (s *Server) startFlow(w http.ResponseWriter, r *http.Request, o *OAuth, name, id string) {
	w.Header().Set("Cache-Control", "no-store")
	f := loginFlow{State: randToken(), Verifier: oauth2.GenerateVerifier(), PendingID: id, Expires: time.Now().Add(linkTTL).Unix()}
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(f.Verifier)}
	if name == oidcFlow {
		f.Nonce = randToken()
		opts = append(opts, oidc.Nonce(f.Nonce))
	}
	s.oidcCookie(w, name, f)
	http.Redirect(w, r, o.oauth2Cfg.AuthCodeURL(f.State, opts...), http.StatusFound)
}

func (s *Server) finishFlow(w http.ResponseWriter, r *http.Request, o *OAuth, name, id string) *verifiedTokens {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	var f loginFlow
	q := r.URL.Query()
	if !s.readOIDCCookie(r, name, &f) || time.Now().Unix() >= f.Expires || f.PendingID != id || len(q["state"]) != 1 || q.Get("state") != f.State {
		http.Error(w, "登录请求已失效，请重新登录", http.StatusBadRequest)
		return nil
	}
	s.oidcCookie(w, name, nil)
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
	if err == nil && name == oidcFlow && (f.Nonce == "" || token.Nonce != f.Nonce) {
		err = errors.New("nonce mismatch")
	}
	if err != nil {
		slog.Error("oidc exchange failed", "flow", name, "err", err)
		http.Error(w, "身份验证失败，请重新登录", http.StatusBadGateway)
		return nil
	}
	return token
}

func (s *Server) oidcCallback(w http.ResponseWriter, r *http.Request) {
	token := s.finishFlow(w, r, s.OIDC.oauth, oidcFlow, "")
	if token == nil {
		return
	}
	if token.Subject == "" {
		http.Error(w, "身份提供方未给出用户标识", http.StatusForbidden)
		return
	}
	// A name that cannot be had now must not undo a verified login.
	displayName, err := s.OIDC.displayName(r.Context(), token)
	if err != nil {
		slog.Warn("oidc name unavailable", "err", err)
	}
	u, err := s.oidcUser(r.Context(), token.Subject)
	if err != nil {
		http.Error(w, "无法确定绑定账号，请联系管理员", http.StatusServiceUnavailable)
		return
	}
	if u != nil {
		if setOIDCName(u, displayName) {
			// The resource version protects a concurrently changed binding.
			if err := s.Client.Update(r.Context(), u); err != nil {
				slog.Warn("could not sync the oidc name", "user", u.Name, "err", err)
			}
		}
		s.signInOIDC(w, u)
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	// A switch of identity must not leave a previous user's
	// browser session active during onboarding.
	if _, err := r.Cookie(SessionCookie); err == nil {
		s.clearSessionCookie(w)
	}
	p := oidcPending{ID: randToken(), Issuer: s.OIDC.issuer, Subject: token.Subject, DisplayName: displayName, Expires: time.Now().Add(linkTTL).Unix()}
	s.oidcCookie(w, pendingCookie, p)
	http.Redirect(w, r, linkPage, http.StatusFound)
}

type pendingHandler func(http.ResponseWriter, *http.Request, oidcPending)

func (s *Server) withPending(next pendingHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var p oidcPending
		if !s.readOIDCCookie(r, pendingCookie, &p) || p.Issuer != s.OIDC.issuer || p.ID == "" || p.Subject == "" || time.Now().Unix() >= p.Expires {
			s.writeErr(w, http.StatusUnauthorized, "OIDC_EXPIRED", "登录验证已过期，请重新登录", nil)
			return
		}
		if r.Method == "POST" && r.Header.Get("X-OIDC-Flow") != p.ID {
			s.writeErr(w, http.StatusForbidden, "OIDC_FLOW", "登录状态已变化，请刷新页面", nil)
			return
		}
		next(w, r, p)
	}
}

func (s *Server) showPending(w http.ResponseWriter, _ *http.Request, p oidcPending) {
	s.writeJSON(w, http.StatusOK, map[string]any{
		"provider": s.OIDC.name, "flow": p.ID, "subject": p.Subject, "displayName": p.DisplayName,
		"username": p.Username, "method": p.Method, "proof": p.Proof,
		"password": s.PasswordAuth, "ldap": s.LDAPAuth != nil, "gitlab": s.OAuth != nil,
	})
}

func (s *Server) verifyOIDCPassword(method string) pendingHandler {
	return func(w http.ResponseWriter, r *http.Request, p oidcPending) {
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

func (s *Server) gitLabProof(w http.ResponseWriter, r *http.Request, p oidcPending) {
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

func (s *Server) recordProof(w http.ResponseWriter, p *oidcPending, u *devpodv1alpha1.User, method string) bool {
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
	s.oidcCookie(w, pendingCookie, p)
	return true
}

func oidcBinding(u *devpodv1alpha1.User) string {
	sum := sha256.Sum256([]byte(u.Annotations[oidcIssuerKey] + "\x00" + u.Spec.OIDCSubject + "\x00" + string(u.UID)))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (s *Server) signInOIDC(w http.ResponseWriter, u *devpodv1alpha1.User) {
	s.clearOIDCCookies(w)
	s.setSessionCookie(w, s.Sessions.mint(Session{User: u.Name, Admin: s.adminFor(u.Name, u), Src: SignedInWithOIDC,
		Binding: oidcBinding(u), Expiry: time.Now().Add(s.Sessions.TTL()).Unix()}))
}
