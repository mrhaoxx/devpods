// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package gatewaycli

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"
)

// A config piped in before the command reads it (`ssh gw config save x
// < big.yaml`) is kept whole up to the largest config, so the size
// check sees all of it instead of a silently cut copy.
func TestInputKeepsAWholeConfig(t *testing.T) {
	want := bytes.Repeat([]byte("a: b\n"), (maxConfigContent+5<<10)/5)
	in := newInput(bytes.NewReader(want), false)
	deadline := time.Now().Add(5 * time.Second)
	for {
		in.mu.Lock()
		ended := in.err != nil
		in.mu.Unlock()
		if ended {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("input never ended")
		}
		time.Sleep(10 * time.Millisecond)
	}
	got, _ := io.ReadAll(in)
	if len(got) != len(want) {
		t.Fatalf("kept %d of %d bytes", len(got), len(want))
	}
}

// endless: bytes without end — a line that never ends, or lines that do.
type endless struct{ b byte }

func (e endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = e.b
		if e.b == 'y' && i%100 == 99 {
			p[i] = '\n'
		}
	}
	return len(p), nil
}

// What a client streams in is bounded by what any command takes (a
// config's content at most): a line without end, or lines without end,
// are refused, not gathered into the gateway's memory.
func TestInputBounded(t *testing.T) {
	in := newInput(endless{'x'}, false)
	done := make(chan error, 1)
	go func() { _, err := in.line(nil); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a line without end was taken")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a line without end is still being read")
	}
	in = newInput(endless{'y'}, false)
	e := &Env{StdinLine: func() (string, error) { return in.line(nil) }}
	go func() { _, err := readAll(e); done <- err }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "standard input") {
			t.Fatalf("lines without end: %v — want refused", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("lines without end are still being read")
	}
}
