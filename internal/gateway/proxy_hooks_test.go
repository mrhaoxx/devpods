// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package gateway_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/mrhaoxx/devpod/internal/audit"
	"github.com/mrhaoxx/devpod/internal/gateway"
)

// backendLog records what reached the backend.
type backendLog struct {
	mu       sync.Mutex
	channels int
	requests []string
}

func (b *backendLog) add(ch bool, req string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ch {
		b.channels++
	}
	if req != "" {
		b.requests = append(b.requests, req)
	}
}

func (b *backendLog) snapshot() (int, []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.channels, append([]string(nil), b.requests...)
}

// loggingBackend is an echo sshd that records channels and requests.
func loggingBackend(t *testing.T, allowed ssh.PublicKey, log *backendLog) string {
	t.Helper()
	_, hostPriv, _ := ed25519.GenerateKey(rand.Reader)
	hostSigner, _ := ssh.NewSignerFromKey(hostPriv)
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if bytes.Equal(k.Marshal(), allowed.Marshal()) {
			return &ssh.Permissions{}, nil
		}
		return nil, errors.New("no")
	}}
	cfg.AddHostKey(hostSigner)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			tc, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(tc, cfg)
				if err != nil {
					return
				}
				go func() {
					for r := range reqs {
						log.add(false, "global:"+r.Type)
						_ = r.Reply(true, nil)
					}
				}()
				for nc := range chans {
					log.add(true, "")
					ch, in, err := nc.Accept()
					if err != nil {
						return
					}
					// what was started on the channel, known once its request is
					// read: a command that ends the channel itself (sayErr), or
					// anything else, which the echo ends at its input's end
					sayErr, plain := make(chan struct{}), make(chan struct{})
					go func() {
						started := false
						for r := range in {
							log.add(false, r.Type)
							// a command that says a lot on its error output as it ends
							if r.Type == "exec" && bytes.HasSuffix(r.Payload, []byte("say-err")) {
								started = true
								close(sayErr)
								_ = r.Reply(true, nil)
								_, _ = ch.Write([]byte("out"))
								_, _ = ch.Stderr().Write(bytes.Repeat([]byte("e"), 200<<10))
								_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ S uint32 }{3}))
								_ = ch.Close()
								continue
							}
							if !started && (r.Type == "shell" || r.Type == "exec" || r.Type == "subsystem") {
								started = true
								close(plain)
							}
							_ = r.Reply(true, nil)
						}
					}()
					go func() {
						_, _ = io.Copy(ch, ch)
						select {
						case <-sayErr: // it ends the channel itself, with its exit status
						case <-plain:
							_ = ch.Close()
						case <-time.After(2 * time.Second): // nothing was started on it
							_ = ch.Close()
						}
					}()
				}
			}()
		}
	}()
	return ln.Addr().String()
}

// startProxy wires client → in-process front sshd → Proxy(hooks) → backend.
func startProxy(t *testing.T, hooks audit.SessionHooks) (*ssh.Client, *backendLog, <-chan error) {
	t.Helper()
	_, gwPriv, _ := ed25519.GenerateKey(rand.Reader)
	gwSigner, _ := ssh.NewSignerFromKey(gwPriv)
	log := &backendLog{}
	backendAddr := loggingBackend(t, gwSigner.PublicKey(), log)

	_, frontPriv, _ := ed25519.GenerateKey(rand.Reader)
	frontSigner, _ := ssh.NewSignerFromKey(frontPriv)
	frontCfg := &ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
		return &ssh.Permissions{}, nil
	}}
	frontCfg.AddHostKey(frontSigner)
	frontLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = frontLn.Close() })

	proxyDone := make(chan error, 1)
	go func() {
		tc, err := frontLn.Accept()
		if err != nil {
			return
		}
		defer tc.Close()
		srv, srvChans, srvReqs, err := ssh.NewServerConn(tc, frontCfg)
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cli, cliChans, cliReqs, err := gateway.NewDialer(gwSigner).Dial(ctx, backendAddr)
		if err != nil {
			srv.Close()
			return
		}
		proxyDone <- gateway.Proxy(srv, srvChans, srvReqs, cli, cliChans, cliReqs, &gateway.ProxyStats{}, hooks)
	}()

	_, clientPriv, _ := ed25519.GenerateKey(rand.Reader)
	clientSigner, _ := ssh.NewSignerFromKey(clientPriv)
	client, err := ssh.Dial("tcp", frontLn.Addr().String(), &ssh.ClientConfig{
		User: "alice+hello", Auth: []ssh.AuthMethod{ssh.PublicKeys(clientSigner)}, HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client, log, proxyDone
}

type fakeHooks struct {
	openErr    error
	denyReq    map[string]bool
	denyGlobal map[string]bool
	filter     func(audit.Dir, []byte) audit.Result
	done       chan struct{}
	closeDelay time.Duration
	opened     atomic.Int32
	closed     atomic.Int32
}

func (h *fakeHooks) OpenChannel(audit.Dir, string, []byte) (audit.ChannelHooks, error) {
	if h.openErr != nil {
		return nil, h.openErr
	}
	h.opened.Add(1)
	return &fakeChan{h: h}, nil
}

func (h *fakeHooks) GlobalRequest(_ audit.Dir, typ string, _ []byte) error {
	if h.denyGlobal[typ] {
		return &audit.DenyError{Msg: "denied"}
	}
	return nil
}

func (h *fakeHooks) Done() <-chan struct{}      { return h.done }
func (h *fakeHooks) Close(string, int64, int64) {}

type fakeChan struct{ h *fakeHooks }

func (c *fakeChan) Request(_ audit.Dir, typ string, _ bool, _ []byte) error {
	if c.h.denyReq[typ] {
		return &audit.DenyError{Msg: "denied"}
	}
	return nil
}
func (c *fakeChan) RequestResult(audit.Dir, string, bool) {}
func (c *fakeChan) Data(d audit.Dir, _ bool, p []byte) audit.Result {
	if c.h.filter != nil {
		return c.h.filter(d, p)
	}
	return audit.Result{Pass: p}
}
func (c *fakeChan) Close() {
	time.Sleep(c.h.closeDelay)
	c.h.closed.Add(1)
}

func TestProxy_RejectsChannelOpen(t *testing.T) {
	client, log, _ := startProxy(t, &fakeHooks{openErr: &audit.DenyError{Msg: "nope"}})
	_, err := client.NewSession()
	var oce *ssh.OpenChannelError
	if !errors.As(err, &oce) || oce.Reason != ssh.Prohibited || oce.Message != "nope" {
		t.Fatalf("got %v", err)
	}
	if n, _ := log.snapshot(); n != 0 {
		t.Fatalf("backend saw %d channels", n)
	}
}

func TestProxy_RequestDenied(t *testing.T) {
	client, log, _ := startProxy(t, &fakeHooks{denyReq: map[string]bool{"exec": true}})
	sess, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Start("ls"); err == nil {
		t.Fatal("denied exec must fail")
	}
	time.Sleep(100 * time.Millisecond)
	if _, reqs := log.snapshot(); len(reqs) != 0 {
		t.Fatalf("backend received %v", reqs)
	}
}

func TestProxy_DataFilterPassAndReply(t *testing.T) {
	h := &fakeHooks{filter: func(d audit.Dir, p []byte) audit.Result {
		if d == audit.ClientToBackend && bytes.Contains(p, []byte("secret")) {
			return audit.Result{Pass: bytes.ReplaceAll(p, []byte("secret"), nil), Reply: []byte("NO")}
		}
		return audit.Result{Pass: p}
	}}
	client, _, _ := startProxy(t, h)
	sess, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	stdin, _ := sess.StdinPipe()
	stdout, _ := sess.StdoutPipe()
	if err := sess.Shell(); err != nil {
		t.Fatal(err)
	}
	_, _ = stdin.Write([]byte("secret\n"))
	got := make([]byte, 3)
	if _, err := io.ReadFull(stdout, got); err != nil {
		t.Fatal(err)
	}
	s := string(got)
	if !strings.Contains(s, "NO") || !strings.Contains(s, "\n") || strings.Contains(s, "secret") {
		t.Fatalf("client read %q", s)
	}
}

func TestProxy_GlobalRequestDenied(t *testing.T) {
	client, log, _ := startProxy(t, &fakeHooks{denyGlobal: map[string]bool{"blocked@test": true}})
	ok, _, err := client.SendRequest("blocked@test", true, nil)
	if err != nil || ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	ok, _, _ = client.SendRequest("allowed@test", true, nil)
	if !ok {
		t.Fatal("other global requests must still be forwarded")
	}
	if _, reqs := log.snapshot(); len(reqs) != 1 || reqs[0] != "global:allowed@test" {
		t.Fatalf("backend saw %v", reqs)
	}
}

func TestProxy_DoneClosesConnection(t *testing.T) {
	h := &fakeHooks{done: make(chan struct{})}
	client, _, proxyDone := startProxy(t, h)
	if _, err := client.NewSession(); err != nil {
		t.Fatal(err)
	}
	close(h.done)
	select {
	case <-proxyDone:
	case <-time.After(time.Second):
		t.Fatal("Proxy did not return after Done")
	}
}

func TestProxy_NoticeGoesToClientStderr(t *testing.T) {
	h := &fakeHooks{filter: func(d audit.Dir, p []byte) audit.Result {
		if d == audit.ClientToBackend {
			return audit.Result{Pass: p, Notice: []byte("heads up\n")}
		}
		return audit.Result{Pass: p}
	}}
	client, _, _ := startProxy(t, h)
	sess, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	stdin, _ := sess.StdinPipe()
	stderr, _ := sess.StderrPipe()
	if err := sess.Shell(); err != nil {
		t.Fatal(err)
	}
	_, _ = stdin.Write([]byte("x"))
	got := make([]byte, len("heads up\n"))
	if _, err := io.ReadFull(stderr, got); err != nil || string(got) != "heads up\n" {
		t.Fatalf("stderr %q %v", got, err)
	}
}

func TestProxy_DeniedRequestReasonOnStderr(t *testing.T) {
	client, _, _ := startProxy(t, &fakeHooks{denyReq: map[string]bool{"exec": true}})
	sess, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	stderr, _ := sess.StderrPipe()
	if err := sess.Start("scp -f /etc/shadow"); err == nil {
		t.Fatal("denied exec must fail")
	}
	got := make([]byte, len("denied\n"))
	if _, err := io.ReadFull(stderr, got); err != nil || string(got) != "denied\n" {
		t.Fatalf("stderr %q %v", got, err)
	}
}

// The session's hooks are closed as soon as Proxy returns, so every
// channel's Close (which emits its final rows) must have run by then —
// also when the client vanishes without closing its channels.
func TestProxy_WaitsForChannelsOnAbruptDisconnect(t *testing.T) {
	h := &fakeHooks{closeDelay: 100 * time.Millisecond}
	client, _, done := startProxy(t, h)
	for i := 0; i < 3; i++ {
		sess, err := client.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		if err := sess.Shell(); err != nil {
			t.Fatal(err)
		}
	}
	_ = client.Close() // drops the transport, no channel-close messages
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("proxy did not return")
	}
	if o, c := h.opened.Load(), h.closed.Load(); c != o {
		t.Fatalf("Proxy returned with %d of %d channels closed", c, o)
	}
}

// What a command writes on its error output as it ends reaches the
// client whole: the channel is not closed under it (a short command's
// last words were lost otherwise).
func TestProxy_StderrWholeAtTheEnd(t *testing.T) {
	client, _, _ := startProxy(t, &fakeHooks{})
	for i := 0; i < 20; i++ {
		sess, err := client.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		var out, errw bytes.Buffer
		sess.Stdout, sess.Stderr = &out, &errw
		err = sess.Run("say-err")
		var exit *ssh.ExitError
		if !errors.As(err, &exit) || exit.ExitStatus() != 3 {
			t.Fatalf("run %d: %v, want exit 3", i, err)
		}
		if out.String() != "out" || errw.Len() != 200<<10 {
			t.Fatalf("run %d: out %q, %d bytes of error output — want all %d", i, out.String(), errw.Len(), 200<<10)
		}
	}
}
