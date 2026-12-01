// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os/exec"
	"strings"
	"testing"
)

// The supervisor is copied into every DevPod, and dp is part of it: it
// carries nothing of Kubernetes' client packages (they once came in by an
// import of dp's and made it four times its size).
func TestSupervisorCarriesNoKubernetes(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").CombinedOutput()
	if err != nil {
		t.Skipf("go list: %v", err)
	}
	for _, pkg := range strings.Fields(string(out)) {
		if strings.HasPrefix(pkg, "k8s.io/") || strings.HasPrefix(pkg, "sigs.k8s.io/") {
			t.Fatalf("the supervisor carries %s (see `go list -deps ./cmd/supervisor`): dp and what it uses must not import the console's or the controller's packages", pkg)
		}
	}
}
