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

	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/webui"
)

type larkBrowser struct {
	t       *testing.T
	h       http.Handler
	cookies map[string]*http.Cookie
	flow    string
}

func (b *larkBrowser) request(path, body string, want int) *httptest.ResponseRecorder {
	b.t.Helper()
	method := "GET"
	if body != "" {
		method = "POST"
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Lark-Flow", b.flow)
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

func (b *larkBrowser) portal() string {
	b.t.Helper()
	login := b.request("/auth/lark/login", "", 302)
	u, err := url.Parse(login.Header().Get("Location"))
	if err != nil {
		b.t.Fatal(err)
	}
	q := u.Query()
	if q.Get("scope") != "openid" || q.Get("nonce") == "" || q.Get("code_challenge_method") != "S256" || q.Get("state") == "" {
		b.t.Fatal(q)
	}
	return "/auth/lark/callback?code=" + q.Get("nonce") + "&state=" + q.Get("state")
}

func (b *larkBrowser) pending() map[string]any {
	b.t.Helper()
	var p map[string]any
	if err := json.Unmarshal(b.request("/api/auth/lark/pending", "", 200).Body.Bytes(), &p); err != nil {
		b.t.Fatal(err)
	}
	b.flow = p["flow"].(string)
	return p
}

func larkSetup(t *testing.T) (*webui.Server, *larkBrowser) {
	t.Helper()
	return larkSetupProfile(t, func(w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"displayName":"张三","openId":"ou_test","userId":"42"}`))
	})
}

func larkSetupProfile(t *testing.T, profile func(http.ResponseWriter)) (*webui.Server, *larkBrowser) {
	t.Helper()
	setupSuite(t)
	s, _ := newServer(t)
	f := newFakeIssuer(t)
	f.srv.Config.Handler.(*http.ServeMux).HandleFunc("/api/v1/integrations/feishu/profile", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer at" ||
			json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 1 || body["openId"] != "ou_test" {
			t.Error("bad profile request")
			w.WriteHeader(400)
			return
		}
		profile(w)
	})
	var err error
	s.Lark, err = webui.NewLark(context.Background(), webui.OAuthConfig{IssuerURL: f.srv.URL, ClientID: "webui-client", ClientSecret: "secret", RedirectURL: "https://ui.example.com/auth/lark/callback"})
	if err != nil {
		t.Fatal(err)
	}
	s.OAuth, _ = newOAuthForTest(t, newFakeIssuer(t), "gl-", nil)
	s.Admins = map[string]bool{"reserved": true}
	s.PasswordAuth = true
	s.LDAPAuth = &fakeDirectory{people: map[string]string{"gl-alice": "directory", "missing": "directory"}}
	if err := s.Client.Create(context.Background(), &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: "devpod-lark-bindings", Namespace: s.NS}}); err != nil {
		t.Fatal(err)
	}
	return s, &larkBrowser{t: t, h: s.Routes(), cookies: map[string]*http.Cookie{}}
}

func TestLarkRegistration(t *testing.T) {
	s, b := larkSetup(t)
	cfg := b.request("/api/auth/config", "", 200).Body.String()
	if !strings.Contains(cfg, `"lark":true`) || strings.Contains(cfg, `"password":true`) || strings.Contains(cfg, `"oauth":true`) {
		t.Fatal(cfg)
	}
	b.request("/api/auth/password", `{}`, 404)
	b.request("/auth/login", "", 401)
	b.request("/auth/callback", "", 401)
	b.request("/api/auth/lark/verify/password", `{}`, 401)
	b.request("/api/auth/lark/register", `{}`, 401)
	b.cookies[webui.SessionCookie] = forge(s.Sessions, "reserved", true)
	b.request("/api/me", "", 401)
	delete(b.cookies, webui.SessionCookie)

	b.request(b.portal()+"&state=other", "", 400)
	badNonce := strings.Replace(b.portal(), "code=", "code=wrong", 1)
	b.request(badNonce, "", 502)
	callback := b.portal()
	if loc := b.request(callback, "", 302).Header().Get("Location"); loc != "/login/link" {
		t.Fatal(loc)
	}
	b.request(callback, "", 400)
	b.request("/api/me", "", 401)
	b.request("/api/auth/lark/register", `{"username":"alice"}`, 403)
	if b.pending()["displayName"] != "张三" {
		t.Fatal("missing verified employee name")
	}
	b.request("/api/auth/lark/register", `{"username":"alice","displayName":"other"}`, 400)
	b.request("/api/auth/lark/bind", `{"proof":"made-up"}`, 403)
	b.request("/api/auth/lark/register", `{"username":"reserved"}`, 409)
	b.request("/api/auth/lark/register", `{"username":"Bad.Name"}`, 400)
	b.request("/api/auth/lark/register", `{"username":"alice"}`, 204)
	registered := getUser(t, "alice")
	if registered.Spec.DisplayName != "张三" || registered.Annotations["devpod.io/lark-display-name"] != "张三" {
		t.Fatal("missing employee name on registration")
	}
	if rec := doJSON(t, s.HandlePatchUserForTest(), "PATCH", "/api/admin/users/alice", map[string]string{"name": "alice"}, b.cookies[webui.SessionCookie], `{"displayName":"other"}`); rec.Code != 403 {
		t.Fatalf("ordinary user patch got %d", rec.Code)
	}
	b.request("/api/auth/lark/pending", "", 401)
	sess, err := s.Sessions.Verify(b.cookies[webui.SessionCookie].Value, time.Now())
	if err != nil || sess.User != "alice" || sess.Admin || sess.Src != "lark" {
		t.Fatalf("%+v %v", sess, err)
	}
	b.request("/api/me", "", 200)
	b.request("/auth/logout", `{}`, 204)
	if loc := b.request(b.portal(), "", 302).Header().Get("Location"); loc != "/" {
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
	b.request("/api/me", "", 401)
}

func TestLarkProof(t *testing.T) {
	for _, method := range []string{"password", "ldap", "gitlab"} {
		t.Run(method, func(t *testing.T) {
			s, b := larkSetup(t)
			ctx := context.Background()
			hash, err := webui.HashPassword("password", 8)
			if err != nil {
				t.Fatal(err)
			}
			u := &devpodv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: "gl-alice"}, Spec: devpodv1alpha1.UserSpec{PasswordHash: hash, Admin: true, DisplayName: "Alice"}}
			if err := s.Client.Create(ctx, u); err != nil {
				t.Fatal(err)
			}
			b.request(b.portal(), "", 302)
			p := b.pending()
			if p[method] != true {
				t.Fatal(p)
			}
			switch method {
			case "password":
				b.request("/api/auth/lark/verify/password", `{"username":"gl-alice","password":"directory"}`, 401)
				b.request("/api/auth/lark/verify/password", `{"username":"gl-alice","password":"password"}`, 200)
			case "ldap":
				b.request("/api/auth/lark/verify/ldap", `{"username":"missing","password":"directory"}`, 409)
				b.request("/api/auth/lark/verify/ldap", `{"username":"gl-alice","password":"password"}`, 401)
				b.request("/api/auth/lark/verify/ldap", `{"username":"gl-alice","password":"directory"}`, 200)
			case "gitlab":
				login := b.request("/auth/login", "", 302)
				loc, err := url.Parse(login.Header().Get("Location"))
				if err != nil {
					t.Fatal(err)
				}
				b.request("/auth/callback?code=gitlab&state="+loc.Query().Get("state"), "", 302)
			}
			p = b.pending()
			if p["username"] != "gl-alice" || p["method"] != method || p["proof"] == "" || b.cookies[webui.SessionCookie] != nil {
				t.Fatal(p)
			}
			b.request("/api/auth/lark/bind", `{"username":"other","proof":"`+p["proof"].(string)+`"}`, 403)
			b.request("/api/auth/lark/bind", `{"proof":"`+p["proof"].(string)+`"}`, 204)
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
			if saved.Spec.DisplayName != "张三" || saved.Annotations["devpod.io/lark-display-name"] != "张三" {
				t.Fatal("missing employee name on binding")
			}
			rec := doJSON(t, s.HandlePatchUserForTest(), "PATCH", "/api/admin/users/"+u.Name, map[string]string{"name": u.Name}, b.cookies[webui.SessionCookie], `{"displayName":"Alias"}`)
			edited := getUser(t, u.Name)
			if rec.Code != 204 || edited.Spec.DisplayName != "Alias" || edited.Annotations["devpod.io/lark-display-name"] != "张三" {
				t.Fatalf("admin display name edit failed or changed the portal name: %d", rec.Code)
			}
			var me map[string]any
			if err := json.Unmarshal(b.request("/api/me", "", 200).Body.Bytes(), &me); err != nil {
				t.Fatal(err)
			}
			if me["user"] != u.Name || me["loginMethod"] != "lark" || me["displayName"] != "Alias" || me["larkDisplayName"] != "张三" {
				t.Fatalf("profile does not distinguish account and portal names: %v", me)
			}
			b.request(b.portal(), "", 302)
			if getUser(t, u.Name).Spec.DisplayName != "张三" {
				t.Fatal("login did not restore the portal name")
			}
		})
	}
}

func TestLarkProfileRefresh(t *testing.T) {
	var calls atomic.Int32
	_, b := larkSetupProfile(t, func(w http.ResponseWriter) {
		switch calls.Add(1) {
		case 1:
			_, _ = w.Write([]byte(`{"openId":"ou_test","userId":"42","displayName":"张三"}`))
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 3:
			_, _ = w.Write([]byte(`{"openId":"wrong","userId":"42","displayName":"other"}`))
		case 4:
			_, _ = w.Write([]byte(`{"openId":"ou_test","userId":"wrong","displayName":"other"}`))
		case 5:
			_, _ = w.Write([]byte(`{"openId":"ou_test","userId":"42","displayName":" "}`))
		default:
			_, _ = w.Write([]byte(`{"openId":"ou_test","userId":"42","displayName":"张小三"}`))
		}
	})
	b.request(b.portal(), "", 302)
	b.pending()
	b.request("/api/auth/lark/register", `{"username":"alice"}`, 204)
	for _, want := range []string{"张三", "张三", "张三", "张三", "张小三"} {
		b.request("/auth/logout", `{}`, 204)
		b.request(b.portal(), "", 302)
		b.request("/api/me", "", 200)
		u := getUser(t, "alice")
		if u.Spec.DisplayName != want || u.Annotations["devpod.io/lark-display-name"] != want || u.Spec.OIDCSubject != "42" {
			t.Fatalf("unexpected name after lookup %d", calls.Load())
		}
	}
}

func TestLarkConcurrentRegistration(t *testing.T) {
	s, b := larkSetup(t)
	b.request(b.portal(), "", 302)
	b.pending()
	other := &larkBrowser{t: t, h: s.Routes(), cookies: map[string]*http.Cookie{}}
	other.request(other.portal(), "", 302)
	other.pending()
	result := make(chan int, 2)
	go func() { result <- b.request("/api/auth/lark/register", `{"username":"first"}`, 0).Code }()
	go func() { result <- other.request("/api/auth/lark/register", `{"username":"second"}`, 0).Code }()
	a, c := <-result, <-result
	if a != 204 {
		a, c = c, a
	}
	if a != 204 || (c != 409 && c != 503) {
		t.Fatalf("statuses: %d and %d", a, c)
	}
	var users devpodv1alpha1.UserList
	if err := s.Reader.List(context.Background(), &users); err != nil || len(users.Items) != 1 {
		t.Fatalf("users: %d err=%v", len(users.Items), err)
	}
}

func TestLarkStaleProof(t *testing.T) {
	s, b := larkSetup(t)
	ctx := context.Background()
	b.request(b.portal(), "", 302)
	b.pending()
	// The first tab's GitLab callback must not prove ownership for the
	// second tab's new portal flow, even with a valid state and code.
	login := b.request("/auth/login", "", 302)
	loc, err := url.Parse(login.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	b.request(b.portal(), "", 302)
	b.request("/auth/callback?code=gitlab&state="+loc.Query().Get("state"), "", 400)
	b.request("/api/auth/lark/register", `{"username":"from-old-tab"}`, 403)
	b.pending()

	u := &devpodv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: "gl-alice"}}
	if err := s.Client.Create(ctx, u); err != nil {
		t.Fatal(err)
	}
	b.request("/api/auth/lark/register", `{"username":"gl-alice"}`, 409)
	b.request("/api/auth/lark/verify/ldap", `{"username":"gl-alice","password":"directory"}`, 200)
	proof := b.pending()["proof"].(string)
	if err := s.Client.Delete(ctx, u); err != nil {
		t.Fatal(err)
	}
	replacement := &devpodv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: u.Name}, Spec: devpodv1alpha1.UserSpec{Admin: true}}
	if err := s.Client.Create(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	b.request("/api/auth/lark/bind", `{"proof":"`+proof+`"}`, 409)
	replacement.Spec.OIDCSubject = "someone-else"
	if err := s.Client.Update(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	b.request("/api/auth/lark/verify/ldap", `{"username":"gl-alice","password":"directory"}`, 409)
	b.request("/api/me", "", 401)
}

func TestLarkOnly(t *testing.T) {
	s, b := larkSetup(t)
	s.PasswordAuth = false
	s.LDAPAuth = nil
	s.OAuth = nil
	s.SecureCookies = true
	b.h = s.Routes()
	b.request(b.portal(), "", 302)
	p := b.pending()
	if p["password"] != false || p["gitlab"] != false || p["ldap"] != false {
		t.Fatal(p)
	}
	b.request("/api/auth/lark/verify/password", `{}`, 404)
	b.request("/api/auth/lark/verify/ldap", `{}`, 404)
	c := b.cookies["__Host-devpod_lark_pending"]
	if c == nil || !c.Secure || !c.HttpOnly || c.MaxAge != 600 {
		t.Fatal("insecure pending cookie")
	}
	c.Value = "invalid" + c.Value
	b.request("/api/auth/lark/register", `{"username":"alice"}`, 401)
}

func TestLarkGitLabMissingUser(t *testing.T) {
	s, b := larkSetup(t)
	// A user switching identities must finish onboarding before they
	// can use the console in this browser again.
	b.cookies[webui.SessionCookie] = forge(s.Sessions, "previous", false)
	b.request(b.portal(), "", 302)
	b.pending()
	if b.cookies[webui.SessionCookie] != nil {
		t.Fatal("old browser session survived identity switch")
	}
	login := b.request("/auth/login", "", 302)
	loc, err := url.Parse(login.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	cb := b.request("/auth/callback?code=gitlab&state="+loc.Query().Get("state"), "", 302)
	if cb.Header().Get("Location") != "/login/link?error=gitlab" || b.pending()["proof"] != "" {
		t.Fatal("unexpected GitLab link")
	}
	var users devpodv1alpha1.UserList
	if err := s.Reader.List(context.Background(), &users); err != nil || len(users.Items) != 0 {
		t.Fatalf("verification provisioned a user: %v", err)
	}
}
