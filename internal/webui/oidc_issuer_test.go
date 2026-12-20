// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// fakeIssuer is a minimal OIDC provider good enough for go-oidc:
// discovery, JWKS, and a token endpoint that returns an RS256 id_token
// for a fixed subject regardless of the code presented.
type fakeIssuer struct {
	srv      *httptest.Server
	key      *rsa.PrivateKey
	username string
	name     string // the ID token's name claim ("": none)
}

func newFakeIssuer(t *testing.T) *fakeIssuer { return newFakeIssuerUserInfo(t, nil) }

// newFakeIssuerUserInfo: one with a UserInfo endpoint, when userinfo is set.
func newFakeIssuerUserInfo(t *testing.T, userinfo http.HandlerFunc) *fakeIssuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIssuer{key: key, username: "alice"}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		doc := map[string]any{
			"issuer":                                f.srv.URL,
			"authorization_endpoint":                f.srv.URL + "/auth",
			"token_endpoint":                        f.srv.URL + "/token",
			"jwks_uri":                              f.srv.URL + "/keys",
			"id_token_signing_alg_values_supported": []string{"RS256"},
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
		}
		if userinfo != nil {
			doc["userinfo_endpoint"] = f.srv.URL + "/userinfo"
		}
		_ = json.NewEncoder(w).Encode(doc)
	})
	if userinfo != nil {
		mux.HandleFunc("/userinfo", userinfo)
	}
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		pub := &f.key.PublicKey
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "test",
				"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
				"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
			}},
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		// The OIDC sign-in test sends the expected nonce as its fake code.
		if r.FormValue("code_verifier") == "" {
			http.Error(w, "missing verifier", 400)
			return
		}
		idToken := f.signIDToken(t, "webui-client", r.FormValue("code"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "at", "token_type": "Bearer", "expires_in": 3600,
			"id_token": idToken,
		})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIssuer) signIDToken(t *testing.T, aud, nonce string) string {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"test"}`))
	m := map[string]any{
		"iss": f.srv.URL, "aud": aud, "sub": "42",
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
		"preferred_username": f.username,
		"nonce":              nonce,
	}
	if f.name != "" {
		m["name"] = f.name
	}
	claims, _ := json.Marshal(m)
	payload := base64.RawURLEncoding.EncodeToString(claims)
	signing := header + "." + payload
	h := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, h[:])
	if err != nil {
		t.Fatal(err)
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig)
}
