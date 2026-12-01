// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package execline

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// The line asked of a DevPod's sshd is a program of the supervisor's and
// two plain words: it means the same to every login shell (bash, zsh,
// fish read a path and hex alike), and begins with /opt/devpod/, which a
// DevPod whose login is the node's runs in the container all the same.
// The words of the command come back from it as they were given.
func TestCommandAndDecode(t *testing.T) {
	for _, c := range []struct {
		argv   []string
		script string
	}{
		{[]string{"printf", "%s|", "a b", "c'd", `e"f`, "$HOME", `g\h`, "-x"}, `'printf' '%s|' 'a b' 'c'\''d' 'e"f' '$HOME' 'g\h' '-x'`},
		{[]string{"echo a && echo b\nexit 3"}, "echo a && echo b\nexit 3"}, // one word: a script, as given
		{[]string{"-v"}, "-v"},
		{[]string{"中文 && true"}, "中文 && true"},
	} {
		for _, detach := range []bool{false, true} {
			line := Command(c.argv, detach)
			words := strings.Fields(line)
			if words[0] != Program || len(words) != map[bool]int{false: 2, true: 3}[detach] || strings.ContainsAny(line, `'"\$`) {
				t.Fatalf("line %q: want the supervisor's program and plain words", line)
			}
			script, d, err := Decode(words[1:])
			if err != nil || script != c.script || d != detach {
				t.Errorf("%q: decoded %q detach %v (%v), want %q detach %v", c.argv, script, d, err, c.script, detach)
			}
		}
	}
	if Command(nil, false) != "" {
		t.Fatal("no words: no line")
	}
	for _, bad := range [][]string{nil, {"zz"}, {"6563686f", "x"}, {"6563686f", "d", "more"}} {
		if _, _, err := Decode(bad); err == nil {
			t.Errorf("Decode(%q): want an error", bad)
		}
	}
}

// sshServer is an sshd for one test: it trusts any key, answers an exec
// with what serve does, and tells of signals sent to the command.
func sshServer(t *testing.T, serve func(line string, ch ssh.Channel, signals <-chan string)) *ssh.Client {
	t.Helper()
	_, hostPriv, _ := ed25519.GenerateKey(rand.Reader)
	host, _ := ssh.NewSignerFromKey(hostPriv)
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(host)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		nc, err := ln.Accept()
		if err != nil {
			return
		}
		_, chans, reqs, err := ssh.NewServerConn(nc, cfg)
		if err != nil {
			return
		}
		go ssh.DiscardRequests(reqs)
		for nch := range chans {
			ch, rs, _ := nch.Accept()
			go func() {
				signals := make(chan string, 4)
				for r := range rs {
					switch r.Type {
					case "exec":
						_ = r.Reply(true, nil)
						go serve(string(r.Payload[4:]), ch, signals)
					case "signal":
						signals <- string(r.Payload[4:])
					default:
						_ = r.Reply(false, nil)
					}
				}
			}()
		}
	}()
	client, err := ssh.Dial("tcp", ln.Addr().String(), &ssh.ClientConfig{User: "root", HostKeyCallback: ssh.InsecureIgnoreHostKey()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	return client
}

func exit(ch ssh.Channel, code uint32) {
	_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ S uint32 }{code}))
	_ = ch.Close()
}

// Run asks a line over a connection: the output and the error output
// apart, the input passed, the exit code the command's.
func TestRun(t *testing.T) {
	client := sshServer(t, func(line string, ch ssh.Channel, _ <-chan string) {
		in := make([]byte, 16)
		n, _ := ch.Read(in)
		fmt.Fprintf(ch, "%s:%s", line, in[:n])
		fmt.Fprint(ch.Stderr(), "err")
		exit(ch, 7)
	})
	var out, errw bytes.Buffer
	code, err := Run(context.Background(), client, "the line", strings.NewReader("in"), &out, &errw)
	if err != nil || code != 7 || out.String() != "the line:in" || errw.String() != "err" {
		t.Fatalf("exit %d (%v) out %q err %q", code, err, out.String(), errw.String())
	}
}

// When its caller goes away the command is told to end (closing the
// connection alone leaves a command with no terminal running), and Run
// returns what the command then says.
func TestRunTellsTheCommandToEnd(t *testing.T) {
	started := make(chan struct{})
	got := make(chan string, 1)
	client := sshServer(t, func(_ string, ch ssh.Channel, signals <-chan string) {
		close(started)
		got <- <-signals
		exit(ch, 143)
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() {
		code, _ := Run(ctx, client, "forever", nil, &bytes.Buffer{}, &bytes.Buffer{})
		done <- code
	}()
	<-started
	cancel()
	select {
	case sig := <-got:
		if sig != "TERM" {
			t.Fatalf("signal %q, want TERM", sig)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the command was not told to end")
	}
	if code := <-done; code != 143 {
		t.Fatalf("exit %d, want the command's 143", code)
	}
}
