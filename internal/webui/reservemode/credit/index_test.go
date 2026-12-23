// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"context"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
)

// stuckCache: an informer that never syncs (no RBAC for it, say).
type stuckCache struct{ cache.Cache }

func (stuckCache) GetInformer(ctx context.Context, _ client.Object, _ ...cache.InformerGetOption) (cache.Informer, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

type stuckHost struct{ reservemode.Host }

func (stuckHost) Cache() cache.Cache { return stuckCache{} }

// TestLiveDoesNotWait: while the bookings' index is not ready a read fails
// at once — it never waits for the informer (every reservation read of the
// console asks credit's Live).
func TestLiveDoesNotWait(t *testing.T) {
	m := New(CreditRules{})
	m.h = stuckHost{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.startIndex(ctx)
	for range 3 {
		began := time.Now()
		if _, err := m.Live(context.Background()); err == nil {
			t.Fatal("Live with no index: no error")
		}
		if d := time.Since(began); d > 200*time.Millisecond {
			t.Fatalf("Live waited %s for an index that does not sync", d)
		}
	}
}
