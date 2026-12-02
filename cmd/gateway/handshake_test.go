// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// A connection that sends nothing holds the gateway no longer than a
// sign-in may take; and past maxStartups handshakes at once, another is
// closed at once instead of waiting with the rest.
func TestHandshakeBounded(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(signer)
	old := handshakeTimeout
	handshakeTimeout = 200 * time.Millisecond
	t.Cleanup(func() { handshakeTimeout = old })

	server, client := net.Pipe()
	defer client.Close()
	done := make(chan error, 1)
	go func() { _, _, _, err := serverHandshake(server, cfg); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a client that sent nothing finished the handshake")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a client that sends nothing holds the handshake past its deadline")
	}

	for range maxStartups {
		startups <- struct{}{}
	}
	t.Cleanup(func() {
		for range maxStartups {
			<-startups
		}
	})
	s2, c2 := net.Pipe()
	defer c2.Close()
	start := time.Now()
	if _, _, _, err := serverHandshake(s2, cfg); !errors.Is(err, errTooManyStartups) || time.Since(start) > time.Second {
		t.Fatalf("with %d handshakes going: %v after %v — want errTooManyStartups at once", maxStartups, err, time.Since(start))
	}
}
