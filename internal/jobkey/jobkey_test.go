// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package jobkey_test

import (
	"bytes"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/mrhaoxx/devpod/internal/jobkey"
)

// A job's key is the same each time it is derived, and no other job's or
// cluster's; its private half parses and its public half is the line a
// rank trusts.
func TestJobKeyStableAndPerJob(t *testing.T) {
	priv, line, err := jobkey.Key([]byte("cluster-key"), "k3f9a")
	if err != nil {
		t.Fatal(err)
	}
	_, again, _ := jobkey.Key([]byte("cluster-key"), "k3f9a")
	_, other, _ := jobkey.Key([]byte("cluster-key"), "p7c2x")
	_, elsewhere, _ := jobkey.Key([]byte("another-key"), "k3f9a")
	if !bytes.Equal(line, again) {
		t.Fatal("the same job's key differs between two derivations")
	}
	if bytes.Equal(line, other) || bytes.Equal(line, elsewhere) {
		t.Fatal("another job, or another cluster, has the same key")
	}
	signer, err := ssh.ParsePrivateKey(priv)
	if err != nil {
		t.Fatalf("the private half does not parse: %v", err)
	}
	pub, comment, _, _, err := ssh.ParseAuthorizedKey(line)
	if err != nil {
		t.Fatalf("the public half is not an authorized_keys line: %v", err)
	}
	if !bytes.Equal(pub.Marshal(), signer.PublicKey().Marshal()) {
		t.Fatal("the line is not the private half's public key")
	}
	if comment != "devpod-job:k3f9a" || !strings.HasSuffix(string(line), "\n") {
		t.Fatalf("line %q: want the comment devpod-job:k3f9a and a newline", line)
	}
	if _, _, err := jobkey.Key(nil, "k3f9a"); err == nil {
		t.Fatal("no cluster key: want an error, not a key anyone can derive")
	}
}

// A rank's host key is its job's to work out: from the job's key and the
// rank's name. Whoever holds the job's key (its ranks) knows each peer's
// host key and so that it speaks to the peer; nobody else can stand in.
func TestRankHostKey(t *testing.T) {
	jobPriv, _, err := jobkey.Key([]byte("cluster-seed"), "k3f9a")
	if err != nil {
		t.Fatal(err)
	}
	priv, pub, err := jobkey.RankHostKey(jobPriv, "alice-k3f9a-build-0")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(priv)
	if err != nil {
		t.Fatalf("the host key does not parse: %v", err)
	}
	want, _, _, _, err := ssh.ParseAuthorizedKey(pub)
	if err != nil || !bytes.Equal(want.Marshal(), signer.PublicKey().Marshal()) {
		t.Fatalf("the public line is not the host key's: %v", err)
	}
	again, _, _ := jobkey.RankHostKey(jobPriv, "alice-k3f9a-build-0")
	if !bytes.Equal(priv, again) {
		t.Fatal("a rank's host key differs between two derivations")
	}
	_, other, _ := jobkey.RankHostKey(jobPriv, "alice-k3f9a-ci-0")
	otherJob, _, _ := jobkey.Key([]byte("cluster-seed"), "p7c2x")
	_, elsewhere, _ := jobkey.RankHostKey(otherJob, "alice-k3f9a-build-0")
	if bytes.Equal(pub, other) || bytes.Equal(pub, elsewhere) {
		t.Fatal("another rank, or the same name under another job's key, has the same host key")
	}
	if _, _, err := jobkey.RankHostKey([]byte("not a key"), "x"); err == nil {
		t.Fatal("no job key: want an error")
	}
}
