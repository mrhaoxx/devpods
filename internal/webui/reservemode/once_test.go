// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package reservemode_test

import (
	"context"
	"testing"

	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
)

// TestOnce: in a ctx of ReadOnce each key is read once; elsewhere, and in
// a ctx made Afresh, at each asking.
func TestOnce(t *testing.T) {
	n := 0
	read := func() (int, error) { n++; return n, nil }
	type k struct{}
	ctx := reservemode.ReadOnce(context.Background())
	a, _ := reservemode.Once(ctx, k{}, read)
	b, _ := reservemode.Once(ctx, k{}, read)
	if a != 1 || b != 1 || n != 1 {
		t.Fatalf("once: %d %d (%d reads)", a, b, n)
	}
	if v, _ := reservemode.Once(ctx, "other", read); v != 2 {
		t.Fatalf("another key: %d", v)
	}
	if v, _ := reservemode.Once(reservemode.Afresh(ctx), k{}, read); v != 3 {
		t.Fatalf("afresh: %d", v)
	}
	if v, _ := reservemode.Once(context.Background(), k{}, read); v != 4 {
		t.Fatalf("plain ctx: %d", v)
	}
}
