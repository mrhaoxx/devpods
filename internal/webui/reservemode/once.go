// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package reservemode

import (
	"context"
	"sync"
)

// A request that only reads (or one round of the queue) reads the
// reservations once for all the clusters it goes over, not once for each:
// in a ctx of ReadOnce, Once reads each key at most once. Something that
// makes or changes a reservation reads afresh (Afresh).

type onceKey struct{}

type onceMemo struct {
	mu   sync.Mutex
	read map[any]*onceRead
}

type onceRead struct {
	once sync.Once
	val  any
	err  error
}

// ReadOnce: ctx in which Once reads each key at most once (at the first
// asking).
func ReadOnce(ctx context.Context) context.Context {
	return context.WithValue(ctx, onceKey{}, &onceMemo{read: map[any]*onceRead{}})
}

// Afresh: ctx in which Once reads anew at each asking, whatever ctx had
// read.
func Afresh(ctx context.Context) context.Context {
	return context.WithValue(ctx, onceKey{}, (*onceMemo)(nil))
}

// Once is read(), or what it gave the first time in ctx for key (ctx of
// ReadOnce). What it gives is shared: the caller copies what it changes.
func Once[T any](ctx context.Context, key any, read func() (T, error)) (T, error) {
	memo, _ := ctx.Value(onceKey{}).(*onceMemo)
	if memo == nil {
		return read()
	}
	memo.mu.Lock()
	r := memo.read[key]
	if r == nil {
		r = &onceRead{}
		memo.read[key] = r
	}
	memo.mu.Unlock()
	r.once.Do(func() { r.val, r.err = read() })
	v, _ := r.val.(T)
	return v, r.err
}
