// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

// Package jobpeer answers, inside a cluster, where a peer of a job's rank
// listens (design 2026-12-01): a rank that can find a peer neither by the
// cluster's names nor by an address it was told asks the cluster's own
// agent — which holds the cluster's DevPods — and then reaches the peer
// straight, as ever. Nothing leaves the cluster; the console is not the
// way. (In the console's own cluster, which has no agent, the console's
// listener for its DevPods answers the same.)
//
// This package is what both sides share and carries nothing of
// Kubernetes (dp is in the supervisor, copied into every DevPod); the
// answering itself is in jobpeer/peers.
package jobpeer

import "net/http"

// Path is where a rank asks: GET Path?rank=N, with X-DevPod-UID its own.
const Path = "/dp/v1/peer"

// Answer: the peer's DevPod and its sshd's address (host:port).
type Answer struct {
	DevPod string `json:"devpod"`
	Addr   string `json:"addr"`
}

// Local answers Path with peers and passes everything else to next.
func Local(peers, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == Path {
			peers.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
