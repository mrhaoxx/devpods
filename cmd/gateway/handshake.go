// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"net"
	"time"

	"golang.org/x/crypto/ssh"
)

// handshakeTimeout: how long a connection has to finish the SSH handshake
// and sign in (OpenSSH's LoginGraceTime): one that sends nothing holds the
// gateway no longer.
var handshakeTimeout = 120 * time.Second

// maxStartups: handshakes in progress at once (OpenSSH's MaxStartups):
// past it a new connection is closed at once.
const maxStartups = 256

var startups = make(chan struct{}, maxStartups)

var errTooManyStartups = errors.New("too many SSH handshakes in progress")

// serverHandshake is ssh.NewServerConn within handshakeTimeout and a slot
// of startups.
func serverHandshake(conn net.Conn, cfg *ssh.ServerConfig) (*ssh.ServerConn, <-chan ssh.NewChannel, <-chan *ssh.Request, error) {
	select {
	case startups <- struct{}{}:
	default:
		return nil, nil, nil, errTooManyStartups
	}
	defer func() { <-startups }()
	_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))
	sc, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return nil, nil, nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return sc, chans, reqs, nil
}
