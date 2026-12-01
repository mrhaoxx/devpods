// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package ws

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	writeTimeout = 30 * time.Second
	// maxControl: the answers to the page's own messages (pongs, refusals)
	// kept for a page that sends and does not read; past it the connection
	// is closed.
	maxControl = 256
)

// sub: one subscription — what is to be sent of it, taken by the writer.
type sub struct {
	id     string
	cancel context.CancelFunc
	kick   chan struct{} // something changed

	// under conn.mu
	pending json.RawMessage // an answer not yet sent: replaced, never queued
	events  []Out           // a stream's events not yet sent
	behind  bool            // events of it were dropped
	end     *Error          // it is over: sent after what is left of it
}

type conn struct {
	c      *websocket.Conn
	o      Options
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	subs    map[string]*sub
	control []Out
	wake    chan struct{}
}

// Serve runs one connection until it closes or ctx ends.
func Serve(ctx context.Context, c *websocket.Conn, o Options) error {
	if o.Resync <= 0 {
		o.Resync = 10 * time.Second
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.MaxSubs <= 0 {
		o.MaxSubs = 32
	}
	if o.StreamBuffer <= 0 {
		o.StreamBuffer = 2048
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	k := &conn{c: c, o: o, ctx: ctx, cancel: cancel, subs: map[string]*sub{}, wake: make(chan struct{}, 1)}
	c.SetReadLimit(64 << 10)
	now := o.Now()
	k.say(Out{Op: "hello", Now: &now})

	changes, stop := o.Changes()
	defer stop()
	go k.fanOut(changes)
	go k.write()

	err := k.read()
	cancel()
	_ = c.Close(websocket.StatusNormalClosure, "")
	return err
}

// fanOut wakes every subscription when something changed.
func (k *conn) fanOut(changes <-chan struct{}) {
	for {
		select {
		case <-k.ctx.Done():
			return
		case _, ok := <-changes:
			if !ok {
				return
			}
			k.mu.Lock()
			for _, s := range k.subs {
				select {
				case s.kick <- struct{}{}:
				default:
				}
			}
			k.mu.Unlock()
		}
	}
}

func (k *conn) poke() {
	select {
	case k.wake <- struct{}{}:
	default:
	}
}

// say queues an answer to one of the page's own messages.
func (k *conn) say(out Out) {
	k.mu.Lock()
	k.control = append(k.control, out)
	over := len(k.control) > maxControl
	k.mu.Unlock()
	if over {
		k.cancel() // it sends and does not read
		return
	}
	k.poke()
}

func (k *conn) read() error {
	for {
		_, b, err := k.c.Read(k.ctx)
		if err != nil {
			return err
		}
		var in In
		if json.Unmarshal(b, &in) != nil {
			continue
		}
		switch in.Op {
		case "ping":
			k.say(Out{Op: "pong"})
		case "unsub":
			k.drop(in.ID)
		case "sub":
			k.open(in)
		}
	}
}

// drop ends subscription id, what is unsent of it with it.
func (k *conn) drop(id string) {
	k.mu.Lock()
	s := k.subs[id]
	delete(k.subs, id)
	k.mu.Unlock()
	if s != nil {
		s.cancel()
	}
}

func (k *conn) open(in In) {
	if in.ID == "" {
		return
	}
	k.drop(in.ID) // an id sent again takes the place of the one before
	k.mu.Lock()
	full := len(k.subs) >= k.o.MaxSubs
	k.mu.Unlock()
	if full {
		k.say(Out{ID: in.ID, Error: &Error{Status: 429, Code: "TOO_MANY", Message: "too many subscriptions on one connection"}})
		return
	}
	t, e := k.o.Open(in.Topic, in.Params)
	if e != nil {
		k.say(Out{ID: in.ID, Error: e})
		return
	}
	ctx, cancel := context.WithCancel(k.ctx)
	s := &sub{id: in.ID, cancel: cancel, kick: make(chan struct{}, 1)}
	k.mu.Lock()
	k.subs[in.ID] = s
	k.mu.Unlock()
	if t.Stream != nil {
		go k.stream(ctx, s, t.Stream)
		return
	}
	go k.answer(ctx, s, t)
}

// live: s is still the subscription of its id.
func (k *conn) live(s *sub) bool { return k.subs[s.id] == s }

// finish marks s over with e, sent after what is left of it.
func (k *conn) finish(s *sub, e *Error) {
	k.mu.Lock()
	if k.live(s) {
		s.end = e
	}
	k.mu.Unlock()
	k.poke()
}

// answer works s's answer out at once, then whenever something changed
// (no sooner than t.Every after the last time) and at least every Resync,
// and has it sent when it differs from the one before.
func (k *conn) answer(ctx context.Context, s *sub, t Topic) {
	var last [sha256.Size]byte
	first := true
	for {
		at := time.Now()
		data, e := t.Answer(ctx)
		if ctx.Err() != nil {
			return
		}
		if e != nil {
			k.finish(s, e)
			return
		}
		if sum := sha256.Sum256(data); first || sum != last {
			first, last = false, sum
			k.mu.Lock()
			if k.live(s) {
				s.pending = data
			}
			k.mu.Unlock()
			k.poke()
		}
		resync := time.NewTimer(k.o.Resync)
		select {
		case <-ctx.Done():
			resync.Stop()
			return
		case <-s.kick:
			resync.Stop()
		case <-resync.C:
		}
		// changes close together are taken as one
		if wait := t.Every - time.Since(at); wait > 0 {
			hold := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				hold.Stop()
				return
			case <-hold.C:
			}
		}
		select {
		case <-s.kick: // heard while waiting: this working-out answers it
		default:
		}
	}
}

// stream runs s's stream, keeping at most StreamBuffer of its events for
// a reader that is behind.
func (k *conn) stream(ctx context.Context, s *sub, run Stream) {
	emit := func(event, text string) {
		k.mu.Lock()
		if k.live(s) {
			if len(s.events) >= k.o.StreamBuffer {
				n := len(s.events) - k.o.StreamBuffer + 1
				s.events = append(s.events[:0], s.events[n:]...)
				s.behind = true
			}
			s.events = append(s.events, Out{ID: s.id, Event: event, Text: text})
			if k.o.StreamHigh != nil {
				k.o.StreamHigh(len(s.events))
			}
		}
		k.mu.Unlock()
		k.poke()
	}
	e := run(ctx, emit)
	if ctx.Err() != nil {
		return
	}
	if e == nil {
		e = &Error{Code: Ended, Message: "the stream ended"}
	}
	k.finish(s, e)
}

// write is the one writer: what the page's own messages are answered
// with first, then each subscription's unsent answer or events.
func (k *conn) write() {
	for {
		select {
		case <-k.ctx.Done():
			return
		case <-k.wake:
		}
		for {
			batch := k.take()
			if len(batch) == 0 {
				break
			}
			for _, out := range batch {
				if k.send(out) != nil {
					k.cancel()
					return
				}
			}
		}
	}
}

// take: what is to be sent now, taken from where it was kept. A stream's
// events are taken a part at a time, so that one stream does not hold up
// the rest.
func (k *conn) take() []Out {
	const part = 256
	k.mu.Lock()
	defer k.mu.Unlock()
	batch := k.control
	k.control = nil
	for id, s := range k.subs {
		if s.pending != nil {
			batch = append(batch, Out{ID: id, Data: s.pending})
			s.pending = nil
		}
		if s.behind && len(s.events) > 0 {
			batch = append(batch, Out{ID: id, Behind: true})
			s.behind = false
		}
		if n := min(len(s.events), part); n > 0 {
			batch = append(batch, s.events[:n]...)
			s.events = append(s.events[:0:0], s.events[n:]...)
		}
		if s.end != nil && len(s.events) == 0 {
			batch = append(batch, Out{ID: id, Error: s.end})
			delete(k.subs, id)
			s.cancel()
		}
	}
	return batch
}

func (k *conn) send(out Out) error {
	b, err := json.Marshal(out)
	if err != nil {
		return nil // nothing of ours fails to marshal; were it to, it is not sent
	}
	ctx, cancel := context.WithTimeout(k.ctx, writeTimeout)
	defer cancel()
	if err := k.c.Write(ctx, websocket.MessageText, b); err != nil {
		return errors.Join(errors.New("ws: write"), err)
	}
	return nil
}
