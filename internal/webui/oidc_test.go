// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	coordination "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/webui"
)

type oidcBrowser struct {
	t       *testing.T
	h       http.Handler
	cookies map[string]*http.Cookie
	flow    string
}

func (b *oidcBrowser) request(path, body string, want int) *httptest.ResponseRecorder {
	b.t.Helper()
	method := "GET"
	if body != "" {
		method = "POST"
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-OIDC-Flow", b.flow)
	for _, c := range b.cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	b.h.ServeHTTP(rec, req)
	if want != 0 && rec.Code != want {
		b.t.Fatalf("%s: got %d, want %d: %s", path, rec.Code, want, rec.Body)
	}
	for _, c := range rec.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(b.cookies, c.Name)
		} else {
			b.cookies[c.Name] = c
		}
	}
	return rec
}

func (b *oidcBrowser) signIn() string {
	b.t.Helper()
	login := b.request("/auth/oidc/login", "", 302)
	u, err := url.Parse(login.Header().Get("Location"))
	if err != nil {
		b.t.Fatal(err)
	}
	q := u.Query()
	if q.Get("scope") != "openid profile" || q.Get("nonce") == "" || q.Get("code_challenge_method") != "S256" || q.Get("state") == "" {
		b.t.Fatal(q)
	}
	return "/auth/oidc/callback?code=" + q.Get("nonce") + "&state=" + q.Get("state")
}

func (b *oidcBrowser) pending() map[string]any {
	b.t.Helper()
	var p map[string]any
	if err := json.Unmarshal(b.request("/api/auth/oidc/pending", "", 200).Body.Bytes(), &p); err != nil {
		b.t.Fatal(err)
	}
	b.flow = p["flow"].(string)
	return p
}

func oidcSetup(t *testing.T) (*webui.Server, *oidcBrowser) {
	t.Helper()
	return oidcSetupProfile(t, func(w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"sub":"42","name":"张三"}`))
	})
}

// oidcSetupProfile: a console signing in by a provider whose ID token has
// no name, which is asked of its UserInfo endpoint (profile answers it).
func oidcSetupProfile(t *testing.T, profile func(http.ResponseWriter)) (*webui.Server, *oidcBrowser) {
	t.Helper()
	return oidcSetupIssuer(t, newFakeIssuerUserInfo(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer at" {
			t.Error("bad userinfo request")
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		profile(w)
	}))
}

func oidcSetupIssuer(t *testing.T, f *fakeIssuer) (*webui.Server, *oidcBrowser) {
	t.Helper()
	setupSuite(t)
	s, _ := newServer(t)
	var err error
	s.OIDC, err = webui.NewOIDC(context.Background(), webui.OIDCConfig{Name: "GitLab", IssuerURL: f.srv.URL, ClientID: "webui-client", ClientSecret: "secret",
		RedirectURL: "https://ui.example.com/auth/oidc/callback", Scopes: []string{"profile"}})
	if err != nil {
		t.Fatal(err)
	}
	s.Admins = map[string]bool{"reserved": true}
	s.PasswordAuth = true
	s.LDAPAuth = &fakeDirectory{people: map[string]string{"gl-alice": "directory", "missing": "directory"}}
	return s, &oidcBrowser{t: t, h: s.Routes(), cookies: map[string]*http.Cookie{}}
}

// meEventually: /api/me once it says want of key (the User it reads is the
// cache's, a moment behind a write).
func (b *oidcBrowser) meEventually(key string, want any) map[string]any {
	b.t.Helper()
	var me map[string]any
	for i := 0; i < 100; i++ {
		me = nil
		if err := json.Unmarshal(b.request("/api/me", "", 200).Body.Bytes(), &me); err != nil {
			b.t.Fatal(err)
		}
		if me[key] == want {
			return me
		}
		time.Sleep(50 * time.Millisecond)
	}
	b.t.Fatalf("/api/me %s: %v, want %v", key, me[key], want)
	return nil
}

func TestOIDCRegistration(t *testing.T) {
	s, b := oidcSetup(t)
	cfg := b.request("/api/auth/config", "", 200).Body.String()
	if !strings.Contains(cfg, `"oidc":true`) || !strings.Contains(cfg, `"oidcName":"GitLab"`) || strings.Contains(cfg, `"password":true`) {
		t.Fatal(cfg)
	}
	if !strings.Contains(cfg, `"adminPassword":true`) {
		t.Fatal(cfg)
	}
	b.request("/api/auth/oidc/verify/password", `{}`, 401)
	b.request("/api/auth/oidc/register", `{}`, 401)
	b.cookies[webui.SessionCookie] = forge(s.Sessions, "reserved", true)
	b.request("/api/me", "", 401)
	delete(b.cookies, webui.SessionCookie)

	b.request(b.signIn()+"&state=other", "", 400)
	badNonce := strings.Replace(b.signIn(), "code=", "code=wrong", 1)
	b.request(badNonce, "", 502)
	callback := b.signIn()
	if loc := b.request(callback, "", 302).Header().Get("Location"); loc != "/login/link" {
		t.Fatal(loc)
	}
	b.request(callback, "", 400)
	b.request("/api/me", "", 401)
	b.request("/api/auth/oidc/register", `{"username":"alice"}`, 403)
	if p := b.pending(); p["displayName"] != "张三" || p["provider"] != "GitLab" {
		t.Fatalf("pending without the provider's name of the person or of itself: %v", p)
	}
	b.request("/api/auth/oidc/register", `{"username":"alice","displayName":"other"}`, 400)
	b.request("/api/auth/oidc/bind", `{"proof":"made-up"}`, 403)
	b.request("/api/auth/oidc/register", `{"username":"reserved"}`, 409)
	b.request("/api/auth/oidc/register", `{"username":"Bad.Name"}`, 400)
	b.request("/api/auth/oidc/register", `{"username":"alice"}`, 204)
	registered := getUser(t, "alice")
	if registered.Spec.DisplayName != "张三" || registered.Annotations["devpod.io/oidc-display-name"] != "张三" {
		t.Fatal("missing provider name on registration")
	}
	if rec := doJSON(t, s.HandlePatchUserForTest(), "PATCH", "/api/admin/users/alice", map[string]string{"name": "alice"}, b.cookies[webui.SessionCookie], `{"displayName":"other"}`); rec.Code != 403 {
		t.Fatalf("ordinary user patch got %d", rec.Code)
	}
	b.request("/api/auth/oidc/pending", "", 401)
	sess, err := s.Sessions.Verify(b.cookies[webui.SessionCookie].Value, time.Now())
	if err != nil || sess.User != "alice" || sess.Admin || sess.Src != "oidc" {
		t.Fatalf("%+v %v", sess, err)
	}
	b.request("/api/me", "", 200)
	b.request("/auth/logout", `{}`, 204)
	if loc := b.request(b.signIn(), "", 302).Header().Get("Location"); loc != "/" {
		t.Fatal(loc)
	}
	b.request("/api/me", "", 200)
	var u devpodv1alpha1.User
	ctx := context.Background()
	if err := s.Reader.Get(ctx, types.NamespacedName{Name: "alice"}, &u); err != nil {
		t.Fatal(err)
	}
	if u.Spec.OIDCSubject != "42" || u.Spec.PasswordHash != "" || u.Spec.Admin {
		t.Fatal("unexpected registration")
	}
	u.Spec.OIDCSubject = "reassigned"
	if err := s.Client.Update(ctx, &u); err != nil {
		t.Fatal(err)
	}
	// the session goes with its binding, once the cache has the change
	for i := 0; b.request("/api/me", "", 0).Code != 401; i++ {
		if i == 100 {
			t.Fatal("session outlived its binding")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestOIDCProof(t *testing.T) {
	for _, method := range []string{"password", "ldap"} {
		t.Run(method, func(t *testing.T) {
			s, b := oidcSetup(t)
			ctx := context.Background()
			hash, err := webui.HashPassword("password", 8)
			if err != nil {
				t.Fatal(err)
			}
			u := &devpodv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: "gl-alice"}, Spec: devpodv1alpha1.UserSpec{PasswordHash: hash, Admin: true, DisplayName: "Alice"}}
			if err := s.Client.Create(ctx, u); err != nil {
				t.Fatal(err)
			}
			b.request(b.signIn(), "", 302)
			p := b.pending()
			if p[method] != true {
				t.Fatal(p)
			}
			switch method {
			case "password":
				b.request("/api/auth/oidc/verify/password", `{"username":"gl-alice","password":"directory"}`, 401)
				b.request("/api/auth/oidc/verify/password", `{"username":"gl-alice","password":"password"}`, 200)
			case "ldap":
				b.request("/api/auth/oidc/verify/ldap", `{"username":"missing","password":"directory"}`, 409)
				b.request("/api/auth/oidc/verify/ldap", `{"username":"gl-alice","password":"password"}`, 401)
				b.request("/api/auth/oidc/verify/ldap", `{"username":"gl-alice","password":"directory"}`, 200)
			}
			p = b.pending()
			if p["username"] != "gl-alice" || p["method"] != method || p["proof"] == "" || b.cookies[webui.SessionCookie] != nil {
				t.Fatal(p)
			}
			b.request("/api/auth/oidc/bind", `{"username":"other","proof":"`+p["proof"].(string)+`"}`, 403)
			b.request("/api/auth/oidc/bind", `{"proof":"`+p["proof"].(string)+`"}`, 204)
			sess, err := s.Sessions.Verify(b.cookies[webui.SessionCookie].Value, time.Now())
			if err != nil || !sess.Admin || sess.User != "gl-alice" {
				t.Fatalf("%+v %v", sess, err)
			}
			var saved devpodv1alpha1.User
			if err := s.Reader.Get(ctx, types.NamespacedName{Name: u.Name}, &saved); err != nil {
				t.Fatal(err)
			}
			if saved.UID != u.UID || saved.Spec.OIDCSubject != "42" || saved.Spec.PasswordHash != hash {
				t.Fatal("existing user not preserved")
			}
			if saved.Spec.DisplayName != "张三" || saved.Annotations["devpod.io/oidc-display-name"] != "张三" {
				t.Fatal("missing provider name on binding")
			}
			rec := doJSON(t, s.HandlePatchUserForTest(), "PATCH", "/api/admin/users/"+u.Name, map[string]string{"name": u.Name}, b.cookies[webui.SessionCookie], `{"displayName":"Alias"}`)
			edited := getUser(t, u.Name)
			if rec.Code != 204 || edited.Spec.DisplayName != "Alias" || edited.Annotations["devpod.io/oidc-display-name"] != "张三" {
				t.Fatalf("admin display name edit failed or changed the provider name: %d", rec.Code)
			}
			me := b.meEventually("displayName", "Alias")
			if me["user"] != u.Name || me["loginMethod"] != "oidc" || me["oidcDisplayName"] != "张三" || me["oidcName"] != "GitLab" {
				t.Fatalf("profile does not distinguish account and provider names: %v", me)
			}
			// the provider's name has not changed: the admin's edit stays
			b.request(b.signIn(), "", 302)
			if getUser(t, u.Name).Spec.DisplayName != "Alias" {
				t.Fatal("a sign-in undid the admin's display name though the provider's name was the same")
			}
			// in OIDC mode an admin still makes users and sets passwords
			if rec := doJSON(t, s.HandleCreateUserForTest(), "POST", "/api/admin/users", nil, b.cookies[webui.SessionCookie], `{"username":"made-by-admin","password":"password1"}`); rec.Code/100 != 2 {
				t.Fatalf("admin could not create a user in OIDC mode: %d %s", rec.Code, rec.Body)
			}
		})
	}
}

// Where sign-in is by the provider, a password still signs an admin in —
// an admin alone, for as long as they are one.
func TestOIDCAdminPassword(t *testing.T) {
	s, b := oidcSetup(t)
	ctx := context.Background()
	hash, err := webui.HashPassword("password", 8)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"boss", "plain"} {
		u := &devpodv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: devpodv1alpha1.UserSpec{PasswordHash: hash, Admin: name == "boss"}}
		if err := s.Client.Create(ctx, u); err != nil {
			t.Fatal(err)
		}
		waitUser(t, name)
	}
	b.request("/api/auth/password", `{"username":"plain","password":"password"}`, 403)
	b.request("/api/auth/password", `{"username":"boss","password":"wrong"}`, 401)
	if b.cookies[webui.SessionCookie] != nil {
		t.Fatal("a session without an admin's password")
	}
	// a directory person who is no admin: refused, and no User object made
	b.request("/api/auth/password", `{"username":"missing","password":"directory"}`, 403)
	b.request("/api/auth/password", `{"username":"boss","password":"password"}`, 200)
	var me map[string]any
	if err := json.Unmarshal(b.request("/api/me", "", 200).Body.Bytes(), &me); err != nil || me["admin"] != true || me["loginMethod"] != "password" {
		t.Fatalf("%v %v", me, err)
	}
	var users devpodv1alpha1.UserList
	if err := s.Reader.List(ctx, &users); err != nil || len(users.Items) != 2 {
		t.Fatalf("users: %d %v", len(users.Items), err)
	}
	// no longer an admin: the session goes
	boss := getUser(t, "boss")
	boss.Spec.Admin = false
	if err := s.Client.Update(ctx, &boss); err != nil {
		t.Fatal(err)
	}
	for i := 0; b.request("/api/me", "", 0).Code != 401; i++ {
		if i == 100 {
			t.Fatal("a password session outlived its admin")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// one of --admins with no password of their own cannot be signed in as
	b.request("/api/auth/password", `{"username":"reserved","password":"password"}`, 401)
	// password sign-in off: no form for admins either
	s.PasswordAuth, s.LDAPAuth = false, nil
	b.h = s.Routes()
	b.request("/api/auth/password", `{"username":"boss","password":"password"}`, 404)
	if cfg := b.request("/api/auth/config", "", 200).Body.String(); !strings.Contains(cfg, `"adminPassword":false`) {
		t.Fatal(cfg)
	}
}

func TestOIDCProfileRefresh(t *testing.T) {
	var calls atomic.Int32
	_, b := oidcSetupProfile(t, func(w http.ResponseWriter) {
		switch calls.Add(1) {
		case 1:
			_, _ = w.Write([]byte(`{"sub":"42","name":"张三"}`))
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 3:
			_, _ = w.Write([]byte(`{"sub":"wrong","name":"other"}`))
		case 4:
			_, _ = w.Write([]byte(`{"sub":"42","name":" "}`))
		case 5:
			_, _ = w.Write([]byte(`{"sub":"42"}`))
		default:
			_, _ = w.Write([]byte(`{"sub":"42","name":"张小三"}`))
		}
	})
	b.request(b.signIn(), "", 302)
	b.pending()
	b.request("/api/auth/oidc/register", `{"username":"alice"}`, 204)
	for _, want := range []string{"张三", "张三", "张三", "张三", "张小三"} {
		b.request("/auth/logout", `{}`, 204)
		b.request(b.signIn(), "", 302)
		b.request("/api/me", "", 200)
		u := getUser(t, "alice")
		if u.Spec.DisplayName != want || u.Annotations["devpod.io/oidc-display-name"] != want || u.Spec.OIDCSubject != "42" {
			t.Fatalf("unexpected name after lookup %d", calls.Load())
		}
	}
}

// The ID token's own name claim is the name, and UserInfo is not asked;
// a provider with neither still signs in, without a name.
func TestOIDCNameClaim(t *testing.T) {
	f := newFakeIssuerUserInfo(t, func(http.ResponseWriter, *http.Request) { t.Error("userinfo asked though the ID token has the name") })
	f.name = "李四"
	_, b := oidcSetupIssuer(t, f)
	b.request(b.signIn(), "", 302)
	if b.pending()["displayName"] != "李四" {
		t.Fatal("the ID token's name claim was not taken")
	}
	b.request("/api/auth/oidc/register", `{"username":"lisi"}`, 204)
	if u := getUser(t, "lisi"); u.Spec.DisplayName != "李四" {
		t.Fatalf("display name %q", u.Spec.DisplayName)
	}

	_, b = oidcSetupIssuer(t, newFakeIssuer(t)) // no name claim, no UserInfo endpoint
	b.request(b.signIn(), "", 302)
	if n := b.pending()["displayName"]; n != "" {
		t.Fatalf("a name from nowhere: %v", n)
	}
	b.request("/api/auth/oidc/register", `{"username":"nameless"}`, 204)
	b.request("/api/me", "", 200)
}

// Two replicas commit the same identity to different users. The second
// writer must see the first binding before attempting its own write.
func TestOIDCConcurrentRegistration(t *testing.T) {
	for _, action := range []string{"register", "bind"} {
		t.Run(action, func(t *testing.T) {
			s, b := oidcSetup(t)
			replica, _ := newServer(t)
			replica.OIDC, replica.LDAPAuth = s.OIDC, s.LDAPAuth
			other := &oidcBrowser{t: t, h: replica.Routes(), cookies: map[string]*http.Cookie{}}
			for _, browser := range []*oidcBrowser{b, other} {
				browser.request(browser.signIn(), "", 302)
				browser.pending()
			}
			body := `{"username":"second"}`
			if action == "bind" {
				mkUser(t, "gl-alice", nil)
				waitUser(t, "gl-alice")
				other.request("/api/auth/oidc/verify/ldap", `{"username":"gl-alice","password":"directory"}`, 200)
				body = `{"proof":"` + other.pending()["proof"].(string) + `"}`
			}
			result := make(chan *httptest.ResponseRecorder, 2)
			go func() { result <- b.request("/api/auth/oidc/register", `{"username":"first"}`, 0) }()
			go func() { result <- other.request("/api/auth/oidc/"+action, body, 0) }()
			winner, loser := <-result, <-result
			if winner.Code != 204 {
				winner, loser = loser, winner
			}
			if winner.Code != 204 || loser.Code != 409 || !strings.Contains(loser.Body.String(), "ALREADY_LINKED") {
				t.Fatalf("got %d %s and %d %s", winner.Code, winner.Body, loser.Code, loser.Body)
			}
			var users devpodv1alpha1.UserList
			if err := s.Reader.List(context.Background(), &users); err != nil {
				t.Fatal(err)
			}
			bound := 0
			for _, u := range users.Items {
				if u.Spec.OIDCSubject == "42" {
					bound++
				}
			}
			if bound != 1 {
				t.Fatalf("got %d bindings", bound)
			}
		})
	}
}

func TestOIDCBindingLease(t *testing.T) {
	s, b := oidcSetup(t)
	s.LeaseNamespace = "default"
	ctx := context.Background()
	holder := "another-replica"
	lease := coordination.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: "devpod-oidc-binding-write-lock", Namespace: s.LeaseNamespace},
		Spec:       coordination.LeaseSpec{HolderIdentity: &holder, RenewTime: &metav1.MicroTime{Time: time.Now()}},
	}
	if err := s.Client.Create(ctx, &lease); err != nil {
		t.Fatal(err)
	}
	b.request(b.signIn(), "", 302)
	b.pending()
	// A request that runs out of time waiting must never write a User.
	handler := b.h
	b.h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		short, cancel := context.WithTimeout(r.Context(), 250*time.Millisecond)
		defer cancel()
		handler.ServeHTTP(w, r.WithContext(short))
	})
	b.request("/api/auth/oidc/register", `{"username":"alice"}`, 503)
	b.h = handler
	var users devpodv1alpha1.UserList
	if err := s.Reader.List(ctx, &users); err != nil || len(users.Items) != 0 {
		t.Fatalf("while locked: %d users, err=%v", len(users.Items), err)
	}

	// Recover a stale binding Lease even if the booking writer is busy.
	lease.Spec.RenewTime = &metav1.MicroTime{Time: time.Now().Add(-2 * time.Minute)}
	if err := s.Client.Update(ctx, &lease); err != nil {
		t.Fatal(err)
	}
	booking := coordination.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: "devpod-reservation-write-lock", Namespace: s.LeaseNamespace},
		Spec:       coordination.LeaseSpec{HolderIdentity: &holder, RenewTime: &metav1.MicroTime{Time: time.Now()}},
	}
	if err := s.Client.Create(ctx, &booking); err != nil {
		t.Fatal(err)
	}
	b.request("/api/auth/oidc/register", `{"username":"alice"}`, 204)
	var released coordination.Lease
	key := types.NamespacedName{Namespace: lease.Namespace, Name: lease.Name}
	if err := s.Reader.Get(ctx, key, &released); err != nil || released.Spec.HolderIdentity != nil {
		t.Fatalf("binding lease not released: %v", err)
	}
	// Returning users do not acquire the binding Lease.
	b.request(b.signIn(), "", 302)
	b.request("/api/me", "", 200)
	var after coordination.Lease
	if err := s.Reader.Get(ctx, key, &after); err != nil || after.ResourceVersion != released.ResourceVersion {
		t.Fatalf("lease changed on sign-in: %v", err)
	}
}

// An identity found on two Users (a binding written by hand, or one not
// taken back) signs in as neither.
func TestOIDCAmbiguousBinding(t *testing.T) {
	s, b := oidcSetup(t)
	for _, name := range []string{"one", "two"} {
		u := &devpodv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: map[string]string{"devpod.io/oidc-issuer": s.OIDC.IssuerForTest()}},
			Spec: devpodv1alpha1.UserSpec{OIDCSubject: "42"}}
		if err := s.Client.Create(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	b.request(b.signIn(), "", 503)
	if b.cookies[webui.SessionCookie] != nil {
		t.Fatal("signed in with an ambiguous binding")
	}
}

func TestOIDCStaleProof(t *testing.T) {
	s, b := oidcSetup(t)
	ctx := context.Background()
	b.request(b.signIn(), "", 302)
	b.pending()
	// A second sign-in (another tab) begins anew: what the first tab still
	// holds acts on nothing.
	b.request(b.signIn(), "", 302)
	b.request("/api/auth/oidc/register", `{"username":"from-old-tab"}`, 403)
	b.pending()

	u := &devpodv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: "gl-alice"}}
	if err := s.Client.Create(ctx, u); err != nil {
		t.Fatal(err)
	}
	b.request("/api/auth/oidc/register", `{"username":"gl-alice"}`, 409)
	b.request("/api/auth/oidc/verify/ldap", `{"username":"gl-alice","password":"directory"}`, 200)
	proof := b.pending()["proof"].(string)
	if err := s.Client.Delete(ctx, u); err != nil {
		t.Fatal(err)
	}
	replacement := &devpodv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: u.Name}, Spec: devpodv1alpha1.UserSpec{Admin: true}}
	if err := s.Client.Create(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	b.request("/api/auth/oidc/bind", `{"proof":"`+proof+`"}`, 409)
	replacement.Spec.OIDCSubject = "someone-else"
	if err := s.Client.Update(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	b.request("/api/auth/oidc/verify/ldap", `{"username":"gl-alice","password":"directory"}`, 409)
	b.request("/api/me", "", 401)
}

func TestOIDCOnly(t *testing.T) {
	s, b := oidcSetup(t)
	s.PasswordAuth = false
	s.LDAPAuth = nil
	s.SecureCookies = true
	b.h = s.Routes()
	b.request(b.signIn(), "", 302)
	p := b.pending()
	if p["password"] != false || p["ldap"] != false {
		t.Fatal(p)
	}
	b.request("/api/auth/oidc/verify/password", `{}`, 404)
	b.request("/api/auth/oidc/verify/ldap", `{}`, 404)
	c := b.cookies["__Host-devpod_oidc_pending"]
	if c == nil || !c.Secure || !c.HttpOnly || c.MaxAge != 600 {
		t.Fatal("insecure pending cookie")
	}
	c.Value = "invalid" + c.Value
	b.request("/api/auth/oidc/register", `{"username":"alice"}`, 401)
}

func TestOIDCIdentitySwitch(t *testing.T) {
	s, b := oidcSetup(t)
	// A user switching identities must finish onboarding before they
	// can use the console in this browser again.
	b.cookies[webui.SessionCookie] = forge(s.Sessions, "previous", false)
	b.request(b.signIn(), "", 302)
	b.pending()
	if b.cookies[webui.SessionCookie] != nil {
		t.Fatal("old browser session survived identity switch")
	}
	// proving a directory account that has no User here makes none
	b.request("/api/auth/oidc/verify/ldap", `{"username":"missing","password":"directory"}`, 409)
	if b.pending()["proof"] != "" {
		t.Fatal("unexpected link")
	}
	var users devpodv1alpha1.UserList
	if err := s.Reader.List(context.Background(), &users); err != nil || len(users.Items) != 0 {
		t.Fatalf("verification provisioned a user: %v", err)
	}
}
