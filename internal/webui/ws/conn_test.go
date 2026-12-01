// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package ws_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mrhaoxx/devpod/internal/webui/ws"
)

// rig: a served socket, its change signal in the test's hand.
type rig struct {
	t       *testing.T
	c       *websocket.Conn
	changes chan struct{}
	gone    chan struct{} // the Changes cancel was called
}

func (r *rig) change() {
	select {
	case r.changes <- struct{}{}:
	default:
	}
}

func serve(t *testing.T, o ws.Options) *rig {
	t.Helper()
	r := &rig{t: t, changes: make(chan struct{}, 1), gone: make(chan struct{})}
	var once sync.Once
	o.Changes = func() (<-chan struct{}, func()) { return r.changes, func() { once.Do(func() { close(r.gone) }) } }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		c, err := websocket.Accept(w, req, nil)
		if err != nil {
			return
		}
		_ = ws.Serve(req.Context(), c, o)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	c.SetReadLimit(4 << 20)
	t.Cleanup(func() { _ = c.CloseNow() })
	r.c = c
	return r
}

func (r *rig) send(in ws.In) {
	r.t.Helper()
	b, _ := json.Marshal(in)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.c.Write(ctx, websocket.MessageText, b); err != nil {
		r.t.Fatal(err)
	}
}

// read: the next message within d (false: none came).
func (r *rig) read(d time.Duration) (ws.Out, bool) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	_, b, err := r.c.Read(ctx)
	if err != nil {
		return ws.Out{}, false
	}
	var out ws.Out
	if err := json.Unmarshal(b, &out); err != nil {
		r.t.Fatalf("bad message %s: %v", b, err)
	}
	return out, true
}

func (r *rig) must(d time.Duration) ws.Out {
	r.t.Helper()
	out, ok := r.read(d)
	if !ok {
		r.t.Fatal("no message")
	}
	return out
}

func (r *rig) hello() {
	r.t.Helper()
	if out := r.must(2 * time.Second); out.Op != "hello" {
		r.t.Fatalf("first message %+v", out)
	}
}

// counter: a topic whose answer is a number the test sets.
type counter struct {
	v     atomic.Int64
	calls atomic.Int64
}

func (c *counter) answer(context.Context) (json.RawMessage, *ws.Error) {
	c.calls.Add(1)
	return json.RawMessage(fmt.Sprintf(`{"n":%d}`, c.v.Load())), nil
}

func one(c *counter, every time.Duration) func(string, json.RawMessage) (ws.Topic, *ws.Error) {
	return func(string, json.RawMessage) (ws.Topic, *ws.Error) {
		return ws.Topic{Answer: c.answer, Every: every}, nil
	}
}

func TestHelloCarriesServerTime(t *testing.T) {
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	r := serve(t, ws.Options{Now: func() time.Time { return at }, Open: one(&counter{}, 0)})
	out := r.must(2 * time.Second)
	if out.Op != "hello" || out.Now == nil || !out.Now.Equal(at) {
		t.Fatalf("hello %+v", out)
	}
}

func TestSubAnswersAtOnce(t *testing.T) {
	c := &counter{}
	c.v.Store(7)
	r := serve(t, ws.Options{Open: one(c, 0)})
	r.hello()
	r.send(ws.In{Op: "sub", ID: "a", Topic: "x"})
	if out := r.must(2 * time.Second); out.ID != "a" || string(out.Data) != `{"n":7}` {
		t.Fatalf("answer %+v", out)
	}
}

func TestSameAnswerNotSentAgain(t *testing.T) {
	c := &counter{}
	r := serve(t, ws.Options{Open: one(c, 0)})
	r.hello()
	r.send(ws.In{Op: "sub", ID: "a", Topic: "x"})
	r.must(2 * time.Second)
	r.change()
	if out, ok := r.read(200 * time.Millisecond); ok {
		t.Fatalf("sent again: %+v", out)
	}
	if c.calls.Load() < 2 {
		t.Fatal("the change did not have it worked out again")
	}
}

func TestChangedAnswerSent(t *testing.T) {
	c := &counter{}
	r := serve(t, ws.Options{Open: one(c, 0)})
	r.hello()
	r.send(ws.In{Op: "sub", ID: "a", Topic: "x"})
	r.must(2 * time.Second)
	c.v.Store(1)
	r.change()
	if out := r.must(2 * time.Second); string(out.Data) != `{"n":1}` {
		t.Fatalf("answer %+v", out)
	}
	if out, ok := r.read(150 * time.Millisecond); ok {
		t.Fatalf("sent twice: %+v", out)
	}
}

func TestChangesCloseTogetherMakeOneAnswer(t *testing.T) {
	c := &counter{}
	r := serve(t, ws.Options{Open: one(c, 300*time.Millisecond)})
	r.hello()
	r.send(ws.In{Op: "sub", ID: "a", Topic: "x"})
	r.must(2 * time.Second)
	for i := 1; i <= 5; i++ {
		c.v.Store(int64(i))
		r.change()
		time.Sleep(10 * time.Millisecond)
	}
	if out := r.must(2 * time.Second); string(out.Data) != `{"n":5}` {
		t.Fatalf("answer %+v", out)
	}
	if out, ok := r.read(450 * time.Millisecond); ok {
		t.Fatalf("a second answer: %+v", out)
	}
}

func TestResyncWithoutAChange(t *testing.T) {
	c := &counter{}
	r := serve(t, ws.Options{Open: one(c, 0), Resync: 50 * time.Millisecond})
	r.hello()
	r.send(ws.In{Op: "sub", ID: "a", Topic: "x"})
	r.must(2 * time.Second)
	c.v.Store(9) // nobody says so
	if out := r.must(2 * time.Second); string(out.Data) != `{"n":9}` {
		t.Fatalf("answer %+v", out)
	}
}

func TestUnsubEndsIt(t *testing.T) {
	c := &counter{}
	r := serve(t, ws.Options{Open: one(c, 0)})
	r.hello()
	r.send(ws.In{Op: "sub", ID: "a", Topic: "x"})
	r.must(2 * time.Second)
	r.send(ws.In{Op: "unsub", ID: "a"})
	r.send(ws.In{Op: "ping"}) // answered after the unsub was taken
	if out := r.must(2 * time.Second); out.Op != "pong" {
		t.Fatalf("%+v", out)
	}
	calls := c.calls.Load()
	c.v.Store(3)
	r.change()
	if out, ok := r.read(200 * time.Millisecond); ok {
		t.Fatalf("sent after unsub: %+v", out)
	}
	if c.calls.Load() != calls {
		t.Fatal("worked out after unsub")
	}
}

func TestAnswerErrorEndsSubscription(t *testing.T) {
	var calls atomic.Int64
	r := serve(t, ws.Options{Open: func(string, json.RawMessage) (ws.Topic, *ws.Error) {
		return ws.Topic{Answer: func(context.Context) (json.RawMessage, *ws.Error) {
			calls.Add(1)
			return nil, &ws.Error{Status: 404, Code: "NOT_FOUND", Message: "job not found"}
		}}, nil
	}})
	r.hello()
	r.send(ws.In{Op: "sub", ID: "a", Topic: "x"})
	out := r.must(2 * time.Second)
	if out.ID != "a" || out.Error == nil || out.Error.Status != 404 || out.Error.Code != "NOT_FOUND" {
		t.Fatalf("%+v", out)
	}
	r.change()
	if _, ok := r.read(200 * time.Millisecond); ok || calls.Load() != 1 {
		t.Fatalf("it went on: %d calls", calls.Load())
	}
}

func TestOpenRefusal(t *testing.T) {
	r := serve(t, ws.Options{Open: func(topic string, _ json.RawMessage) (ws.Topic, *ws.Error) {
		return ws.Topic{}, &ws.Error{Status: 404, Code: "NO_TOPIC", Message: "no topic " + topic}
	}})
	r.hello()
	r.send(ws.In{Op: "sub", ID: "a", Topic: "nope"})
	if out := r.must(2 * time.Second); out.ID != "a" || out.Error == nil || out.Error.Code != "NO_TOPIC" {
		t.Fatalf("%+v", out)
	}
}

func TestTooManySubs(t *testing.T) {
	c := &counter{}
	r := serve(t, ws.Options{Open: one(c, 0), MaxSubs: 2})
	r.hello()
	for _, id := range []string{"a", "b"} {
		r.send(ws.In{Op: "sub", ID: id, Topic: "x"})
		if out := r.must(2 * time.Second); out.ID != id || out.Data == nil {
			t.Fatalf("%+v", out)
		}
	}
	r.send(ws.In{Op: "sub", ID: "c", Topic: "x"})
	if out := r.must(2 * time.Second); out.ID != "c" || out.Error == nil || out.Error.Status != 429 || out.Error.Code != "TOO_MANY" {
		t.Fatalf("%+v", out)
	}
	c.v.Store(1)
	r.change()
	got := map[string]bool{}
	for range 2 {
		got[r.must(2*time.Second).ID] = true
	}
	if !got["a"] || !got["b"] {
		t.Fatalf("the first two: %v", got)
	}
}

func TestDuplicateIDReplaces(t *testing.T) {
	first, second := &counter{}, &counter{}
	second.v.Store(100)
	n := 0
	r := serve(t, ws.Options{Open: func(string, json.RawMessage) (ws.Topic, *ws.Error) {
		n++
		if n == 1 {
			return ws.Topic{Answer: first.answer}, nil
		}
		return ws.Topic{Answer: second.answer}, nil
	}})
	r.hello()
	r.send(ws.In{Op: "sub", ID: "a", Topic: "x"})
	r.must(2 * time.Second)
	r.send(ws.In{Op: "sub", ID: "a", Topic: "y"})
	if out := r.must(2 * time.Second); string(out.Data) != `{"n":100}` {
		t.Fatalf("%+v", out)
	}
	calls := first.calls.Load()
	first.v.Store(5)
	second.v.Store(101)
	r.change()
	if out := r.must(2 * time.Second); string(out.Data) != `{"n":101}` {
		t.Fatalf("%+v", out)
	}
	if first.calls.Load() != calls {
		t.Fatal("the first went on")
	}
}

func TestSlowReaderGetsLatestOnly(t *testing.T) {
	pad := strings.Repeat("x", 1<<20) // a megabyte each: a hundred are more than the connection buffers
	var v atomic.Int64
	r := serve(t, ws.Options{Open: func(string, json.RawMessage) (ws.Topic, *ws.Error) {
		return ws.Topic{Answer: func(context.Context) (json.RawMessage, *ws.Error) {
			return json.RawMessage(fmt.Sprintf(`{"n":%d,"pad":"%s"}`, v.Load(), pad)), nil
		}}, nil
	}})
	r.hello()
	r.send(ws.In{Op: "sub", ID: "a", Topic: "x"})
	// it does not read while a hundred answers are worked out
	for i := 1; i <= 100; i++ {
		v.Store(int64(i))
		r.change()
		time.Sleep(2 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	// what it then reads ends with the latest, and is far fewer than a hundred
	read, last := 0, int64(-1)
	for {
		out, ok := r.read(400 * time.Millisecond)
		if !ok {
			break
		}
		read++
		var a struct{ N int64 }
		_ = json.Unmarshal(out.Data, &a)
		last = a.N
	}
	if last != 100 {
		t.Fatalf("the last read is %d, not the latest", last)
	}
	if read > 50 {
		t.Fatalf("%d answers were queued for a reader that was not reading", read)
	}
}

func TestPing(t *testing.T) {
	r := serve(t, ws.Options{Open: one(&counter{}, 0)})
	r.hello()
	r.send(ws.In{Op: "ping"})
	if out := r.must(2 * time.Second); out.Op != "pong" {
		t.Fatalf("%+v", out)
	}
}

func TestCloseCancelsEverything(t *testing.T) {
	answerCtx := make(chan context.Context, 1)
	streamDone := make(chan struct{})
	r := serve(t, ws.Options{Open: func(topic string, _ json.RawMessage) (ws.Topic, *ws.Error) {
		if topic == "s" {
			return ws.Topic{Stream: func(ctx context.Context, _ func(event, text string)) *ws.Error {
				<-ctx.Done()
				close(streamDone)
				return nil
			}}, nil
		}
		return ws.Topic{Answer: func(ctx context.Context) (json.RawMessage, *ws.Error) {
			select {
			case answerCtx <- ctx:
			default:
			}
			return json.RawMessage(`1`), nil
		}}, nil
	}})
	r.hello()
	r.send(ws.In{Op: "sub", ID: "a", Topic: "x"})
	r.must(2 * time.Second)
	r.send(ws.In{Op: "sub", ID: "s", Topic: "s"})
	ctx := <-answerCtx
	_ = r.c.Close(websocket.StatusNormalClosure, "")
	for name, ch := range map[string]<-chan struct{}{"answer": ctx.Done(), "stream": streamDone, "changes": r.gone} {
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatalf("%s was not let go", name)
		}
	}
}
