// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"testing"

	"k8s.io/client-go/rest"

	"github.com/mrhaoxx/devpod/internal/webui/clusters"
)

// A Pod's log (and attach) in another cluster goes through that
// cluster's agent — the registry as it is when asked, which is made
// after the readers are — and in the console's own cluster ("", or a
// console of one) through its own config.
func TestClusterConfigFollowsTheRegistry(t *testing.T) {
	local := &rest.Config{Host: "https://local"}
	var reg *clusters.Registry
	get := func() *clusters.Registry { return reg }
	if got := clusterConfig(local, get, "mulan"); got != local {
		t.Fatalf("a console of one: %q", got.Host)
	}
	reg = clusters.New(clusters.Options{}) // made later, as main does
	if got := clusterConfig(local, get, "mulan"); got.Host != "http://mulan" || got.Dial == nil {
		t.Fatalf("mulan's Pods are asked of %q", got.Host)
	}
	if got := clusterConfig(local, get, ""); got != local {
		t.Fatalf("its own cluster: %q", got.Host)
	}
}
