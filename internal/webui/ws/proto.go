// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

// Package ws is the console's one socket to a page: the page subscribes
// to topics on it and is sent each topic's answer, again whenever the
// answer changes (design 2026-12-01). It knows nothing of the console:
// what a topic is, and when anything changed, are given to it.
package ws

import (
	"context"
	"encoding/json"
	"time"
)

// In is a message from the page.
type In struct {
	Op     string          `json:"op"` // "sub" | "unsub" | "ping"
	ID     string          `json:"id,omitempty"`
	Topic  string          `json:"topic,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Out is a message to the page: the hello (Op, Now), a pong (Op), or —
// with ID — a subscription's answer (Data), its end (Error), an event of
// a stream topic (Event, Text), or word that events of it were dropped
// for this reader (Behind).
type Out struct {
	Op     string          `json:"op,omitempty"` // "hello" | "pong"
	Now    *time.Time      `json:"now,omitempty"`
	ID     string          `json:"id,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
	Error  *Error          `json:"error,omitempty"`
	Event  string          `json:"event,omitempty"`
	Text   string          `json:"text,omitempty"`
	Behind bool            `json:"behind,omitempty"`
}

// Error ends a subscription: what the request it mirrors would have said.
type Error struct {
	Status  int    `json:"status"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Answer works a subscription's answer out. A non-nil *Error ends it.
type Answer func(ctx context.Context) (json.RawMessage, *Error)

// Stream runs until ctx ends (or it has no more to say), calling emit for
// each event; emit never blocks.
type Stream func(ctx context.Context, emit func(event, text string)) *Error

// Topic is what a sub is given: an Answer (and the least time between two
// of its answers), or a Stream.
type Topic struct {
	Answer Answer
	Every  time.Duration
	Stream Stream
}

// Options is what a connection is served with.
type Options struct {
	// Open resolves a sub; a non-nil *Error refuses it.
	Open func(topic string, params json.RawMessage) (Topic, *Error)
	// Changes: a channel that gets a value whenever anything changed, and
	// its cancel.
	Changes func() (<-chan struct{}, func())
	// Resync: an answer is worked out again at least this often, a change
	// heard or not (default 10 s).
	Resync time.Duration
	Now    func() time.Time
	// MaxSubs: the subscriptions one connection may hold (default 32).
	MaxSubs int
	// StreamBuffer: the events kept for a stream's reader that is behind
	// (default 2048); past it the oldest go, and the reader is told.
	StreamBuffer int
	// StreamHigh, when set, is told how many events a stream holds unsent
	// each time one is added (tests: the buffer keeps to its bound).
	StreamHigh func(n int)
}

// Ended is the code of the Error a stream that had no more to say ends with.
const Ended = "ENDED"
