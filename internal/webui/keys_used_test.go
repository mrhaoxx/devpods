// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/audit/store"
	"github.com/mrhaoxx/devpod/internal/webui"
)

func newKeyLine(t *testing.T) (line, fp string) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k))), ssh.FingerprintSHA256(k)
}

// A user's keys are listed with when each was last used: those kept
// here, and those kept elsewhere (a directory's) that their sessions
// signed in with — another's sessions say nothing of them.
func TestKeysWithLastUse(t *testing.T) {
	setupSuite(t)
	s, sm := newServer(t)
	ctx := context.Background()
	here, hereFP := newKeyLine(t)
	idle, idleFP := newKeyLine(t)
	away, awayFP := newKeyLine(t)
	u := &devpodv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: "ku-alice"}, Spec: devpodv1alpha1.UserSpec{Pubkeys: []string{here + " laptop", idle}}}
	if err := k8sClient.Create(ctx, u); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(ctx, u) })
	t0 := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	row := func(user, fp, key string, at time.Time) store.SessionSummary {
		return store.SessionSummary{SessionRow: store.SessionRow{User: user, PubkeyFP: fp, Pubkey: key, OpenedAt: at, LastActive: at}}
	}
	st := &fakeAuditStore{sessList: []store.SessionSummary{
		row("ku-alice", hereFP, here, t0),
		row("ku-alice", hereFP, here, t0.Add(10*time.Minute)),
		row("ku-alice", awayFP, away, t0.Add(5*time.Minute)),
		row("ku-bob", idleFP, idle, t0.Add(20*time.Minute)),
	}}
	s.Audit = &webui.AuditDeps{Store: st, Objects: fakeObjects{}}
	var body struct {
		Pubkeys []string
		Keys    []struct {
			Key, Fingerprint string
			LastUsed         *time.Time
		}
	}
	waitFor(t, func() bool {
		rec := doJSON(t, s.HandleGetPubkeysForTest(), "GET", "/api/me/pubkeys", nil, forge(sm, "ku-alice", false), "")
		return rec.Code == http.StatusOK && json.Unmarshal(rec.Body.Bytes(), &body) == nil && len(body.Pubkeys) == 2
	})
	if len(body.Keys) != 3 {
		t.Fatalf("keys %+v — want the two kept here and the one a session used", body.Keys)
	}
	got := map[string]*time.Time{}
	for _, k := range body.Keys {
		got[k.Fingerprint] = k.LastUsed
	}
	if l := got[hereFP]; l == nil || !l.Equal(t0.Add(10*time.Minute)) {
		t.Errorf("the key kept here: last used %v, want its latest session", l)
	}
	if l, ok := got[idleFP]; !ok || l != nil {
		t.Errorf("the key never used by its owner: %v (listed %v) — want listed, no use", l, ok)
	}
	if l := got[awayFP]; l == nil || !l.Equal(t0.Add(5*time.Minute)) || body.Keys[2].Key != away {
		t.Errorf("the key kept elsewhere: %v %q", l, body.Keys[2].Key)
	}
	if st.sessF.User != "ku-alice" {
		t.Errorf("sessions were searched for %q", st.sessF.User)
	}
}
