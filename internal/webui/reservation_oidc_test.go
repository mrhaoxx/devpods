// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/webui"
)

func TestReservationOwnerBinding(t *testing.T) {
	for _, mode := range []string{"basic", "credit"} {
		t.Run(mode, func(t *testing.T) {
			s, sm, now, node := rsvRig(t, "binding-"+mode)
			ctx := context.Background()
			const owner, admin = "booking-owner", "booking-admin"
			for _, name := range []string{owner, admin} {
				if err := s.Client.Create(ctx, &api.User{ObjectMeta: metav1.ObjectMeta{Name: name}}); err != nil {
					t.Fatal(err)
				}
			}
			s.CLIKey = []byte("booking-gateway")
			s.Admins = map[string]bool{admin: true}
			start := now.Truncate(time.Hour).Add(time.Hour)
			body := map[string]any{"node": node, "start": start, "end": start.Add(time.Hour), "gpu": 1}
			change := map[string]any{"end": start.Add(2 * time.Hour), "gpu": 2}
			create, edit := "/api/reservations", "/api/reservations/"
			if mode == "credit" {
				creditOn(t, s)
				create, edit = "/api/reservations/credit/book", "/api/reservations/credit/bookings/"
				body = map[string]any{"targets": []map[string]string{{"node": node}}, "start": start, "end": start.Add(time.Hour),
					"resourceType": "gpu", "purpose": "training", "requestId": "before"}
				change = map[string]any{"end": start.Add(2 * time.Hour), "resourceType": "whole"}
			}

			// A token and a reservation from before OIDC was enabled.
			cookie := forge(sm, owner, false)
			status, tok := creditCall(t, s, cookie, "POST", "/api/me/tokens", `{"name":"booking","scopes":["reservations:write"]}`)
			if status != 201 {
				t.Fatal(status, tok)
			}
			token := tok["token"].(string)
			waitFor(t, func() bool {
				var u api.User
				return s.Client.Get(ctx, clientKey(owner), &u) == nil && len(u.Spec.APITokens) == 1
			})
			status, old := creditCall(t, s, cookie, "POST", create, jsonBody(body))
			if status != 201 {
				t.Fatal(status, old)
			}
			if mode == "credit" {
				old = old["items"].([]any)[0].(map[string]any)
			}
			edit += old["id"].(string)

			issuer := newFakeIssuer(t).srv.URL
			var err error
			s.OIDC, err = webui.NewOIDC(ctx, webui.OIDCConfig{Name: "飞书", IssuerURL: issuer, RedirectURL: "https://ui.example.com/auth/oidc/callback"})
			if err != nil {
				t.Fatal(err)
			}
			handler := s.Routes()
			call := func(as, method, path string, data map[string]any, want int) {
				t.Helper()
				r := httptest.NewRequest(method, path, strings.NewReader(jsonBody(data)))
				switch as {
				case "admin":
					r.AddCookie(&http.Cookie{Name: webui.SessionCookie, Value: sm.MintFrom(admin, true, webui.SignedInWithPassword, time.Now())})
				case "cli":
					r.Header.Set("Authorization", "Bearer gwk_booking-gateway")
					r.Header.Set("X-DevPod-User", owner)
				case "token":
					r.Header.Set("Authorization", "Bearer "+token)
				}
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				if w.Code != want {
					t.Fatalf("%s %s %s: got %d, want %d: %s", as, method, path, w.Code, want, w.Body)
				}
				if want == 403 {
					var response rsvView
					if json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Code != "OIDC_BINDING_REQUIRED" || !strings.Contains(response.Message, "飞书") {
						t.Fatal(w.Body)
					}
				}
			}
			if mode == "credit" {
				// A retry of a successful request creates nothing.
				call("token", "POST", create, body, 201)
				body["requestId"] = "after"
			}
			call("token", "PATCH", edit, change, 200)
			call("cli", "DELETE", edit, nil, 204)
			if mode == "credit" {
				call("token", "POST", "/api/reservations/credit/quote", body, 200)
			}
			call("token", "POST", create, body, 403)
			call("cli", "POST", create, body, 403)
			call("admin", "POST", create, body, 403)
			body["user"] = owner
			call("admin", "POST", create, body, 403)

			// Only the owner's link to the current issuer counts. No display
			// name is required, and the acting admin can remain unlinked.
			u := getUser(t, owner)
			u.Spec.OIDCSubject = "42"
			u.Annotations = map[string]string{"devpod.io/oidc-issuer": "https://old.example.com"}
			if err := s.Client.Update(ctx, &u); err != nil {
				t.Fatal(err)
			}
			call("admin", "POST", create, body, 403)
			u.Annotations["devpod.io/oidc-issuer"] = issuer
			if err := s.Client.Update(ctx, &u); err != nil {
				t.Fatal(err)
			}
			call("admin", "POST", create, body, 201)
			delete(body, "user")
			body["start"], body["end"] = start.Add(time.Hour), start.Add(2*time.Hour)
			call("token", "POST", create, body, 201)
		})
	}
}
