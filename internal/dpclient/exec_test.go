// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package dpclient

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/mrhaoxx/devpod/internal/execline"
	"github.com/mrhaoxx/devpod/internal/jobkey"
	"github.com/mrhaoxx/devpod/internal/jobpeer"
)

// dp's own spelling of a role's variable name is the console's.
func TestRoleEnvNameIsTheConsoles(t *testing.T) {
	for role, want := range map[string]string{"ps": "PS", "data-loader": "DATA_LOADER", "w1": "W1"} {
		if got := roleEnvName(role); got != want {
			t.Errorf("%s: %q, want %q", role, got, want)
		}
	}
}

func TestTargetRank(t *testing.T) {
	roles := map[string]string{"ROLES": "ps,worker", "PS_SIZE": "1", "WORKER_SIZE": "3", "WORLD_SIZE": "4"}
	plain := map[string]string{"WORLD_SIZE": "2"}
	for _, c := range []struct {
		env    map[string]string
		target string
		rank   int
		want   int
		err    string
	}{
		{roles, "worker/2", -1, 3, ""},
		{roles, "ps", -1, 0, ""},
		{roles, "ps/0", -1, 0, ""},
		{roles, "worker", -1, 0, "worker has 3 replicas: say which (worker/0 to worker/2)"},
		{roles, "gone", -1, 0, `no role "gone" (the job's: ps, worker)`},
		{roles, "worker/3", -1, 0, "worker has replicas 0 to 2"},
		{roles, "worker/x", -1, 0, "worker/x: the replica is a number"},
		{roles, "", 3, 3, ""},
		{plain, "", 1, 1, ""},
		{plain, "", 2, 0, "the job has ranks 0 to 1"},
		{plain, "worker", -1, 0, "the job has no roles: name a rank with --rank N"},
		{plain, "", -1, 0, "which replica? ROLE[/I], or --rank N"},
	} {
		got, err := targetRank(c.env, c.target, c.rank)
		if c.err != "" {
			if err == nil || err.Error() != c.err {
				t.Errorf("%q rank %d: error %v, want %q", c.target, c.rank, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%q rank %d: %d, %v — want %d", c.target, c.rank, got, err, c.want)
		}
	}
}

// A rank's job exec: the replica named becomes a rank, the cluster's
// agent is asked where it is — never the console — and the command is
// asked of it there, with the job's key.
func TestJobExec(t *testing.T) {
	env := map[string]string{"DEVPOD_JOB": "k3f9a", "ROLES": "ps,worker", "PS_SIZE": "1", "WORKER_SIZE": "3", "WORLD_SIZE": "4"}
	var askedRank int
	var got struct {
		peer jobpeer.Answer
		key  string
		line string
		in   string
	}
	var errw bytes.Buffer
	x := jobExec{
		env: env, in: strings.NewReader("piped"), out: &bytes.Buffer{}, err: &errw,
		key: func() ([]byte, error) { return []byte("KEY"), nil },
		find: func(rank int) (jobpeer.Answer, error) {
			askedRank = rank
			return jobpeer.Answer{DevPod: fmt.Sprintf("a-k3f9a-r%d", rank), Addr: "10.1.0.5:2222"}, nil
		},
		run: func(peer jobpeer.Answer, key []byte, line string, in io.Reader, _, _ io.Writer) int {
			got.peer, got.key, got.line, got.in = peer, string(key), line, ""
			if in != nil {
				b, _ := io.ReadAll(in)
				got.in = string(b)
			}
			return 7
		},
	}
	if code := x.do([]string{"worker/2", "--", "python", "-c", "print('a b')"}); code != 7 {
		t.Fatalf("exit %d (%s), want the command's 7", code, errw.String())
	}
	if askedRank != 3 || got.peer.DevPod != "a-k3f9a-r3" || got.peer.Addr != "10.1.0.5:2222" || got.key != "KEY" ||
		got.line != execline.Command([]string{"python", "-c", "print('a b')"}, false) || got.in != "" {
		t.Fatalf("asked rank %d; ran %+v", askedRank, got)
	}
	// started and left; the job named; a rank by number
	if code := x.do([]string{"-d", "--job", "k3f9a", "--rank=0", "--", "sleep 9"}); code != 7 || askedRank != 0 || got.line != execline.Command([]string{"sleep 9"}, true) {
		t.Fatalf("detached: exit %d, rank %d, line %q (%s)", code, askedRank, got.line, errw.String())
	}
	// its input is the command's only when -i says so
	x.in = strings.NewReader("piped")
	if x.do([]string{"-i", "ps", "--", "cat"}); got.in != "piped" {
		t.Fatalf("-i: the command's input %q", got.in)
	}
	for _, c := range []struct {
		args []string
		edit func(*jobExec)
		want string
	}{
		{[]string{"worker/0"}, nil, "no command (… -- command)"},
		{[]string{"worker", "--", "x"}, nil, "worker has 3 replicas"},
		{[]string{"--job", "other", "ps", "--", "x"}, nil, "its own job's replicas only (k3f9a)"},
		{[]string{"k3f9a", "ps", "--", "x"}, nil, "one replica at a time"},
		{[]string{"ps", "--rank", "1", "--", "x"}, nil, "not both"},
		{[]string{"ps", "--", "x"}, func(x *jobExec) { x.key = func() ([]byte, error) { return nil, fmt.Errorf("no such file") } }, "the cluster's controller is too old for job exec"},
		{[]string{"ps", "--", "x"}, func(x *jobExec) {
			x.find = func(int) (jobpeer.Answer, error) {
				return jobpeer.Answer{}, fmt.Errorf("dpa-k3f9a-ps-0 is not running")
			}
		}, "is not running"},
	} {
		y := x
		if c.edit != nil {
			c.edit(&y)
		}
		ran := false
		y.run = func(jobpeer.Answer, []byte, string, io.Reader, io.Writer, io.Writer) int { ran = true; return 0 }
		errw.Reset()
		if code := y.do(c.args); code == 0 || ran || !strings.Contains(errw.String(), c.want) {
			t.Errorf("%q: exit %d, ran %v, said %q — want %q and nothing run", c.args, code, ran, errw.String(), c.want)
		}
	}
}

// rankSSHD is a peer's sshd for a test: host is its host key, trusted
// the key it lets in (nil: any). It answers an exec with "out", "err" and
// exit status 7, and notes what was asked.
func rankSSHD(t *testing.T, host ssh.Signer, trusted ssh.PublicKey, asked *[]string) string {
	t.Helper()
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(c ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if trusted == nil || (c.User() == "root" && bytes.Equal(k.Marshal(), trusted.Marshal())) {
			return nil, nil
		}
		return nil, fmt.Errorf("not trusted")
	}}
	cfg.AddHostKey(host)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(nc, cfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for nch := range chans {
					ch, rs, _ := nch.Accept()
					go func() {
						for r := range rs {
							if r.Type != "exec" {
								_ = r.Reply(false, nil)
								continue
							}
							*asked = append(*asked, string(r.Payload[4:]))
							_ = r.Reply(true, nil)
							fmt.Fprint(ch, "out")
							fmt.Fprint(ch.Stderr(), "err")
							_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ S uint32 }{7}))
							_ = ch.Close()
						}
					}()
				}
			}()
		}
	}()
	return ln.Addr().String()
}

// Over a real SSH connection, with a job's key: the output and the exit
// status come through; a key that is not the job's is not let in; and one
// that listens in the peer's place without the peer's host key (which
// only the job's key gives) is not spoken to.
func TestSSHRun(t *testing.T) {
	priv, line, err := jobkey.Key([]byte("cluster"), "k3f9a", "", "")
	if err != nil {
		t.Fatal(err)
	}
	trusted, _, _, _, _ := ssh.ParseAuthorizedKey(line)
	const name = "a-k3f9a-build-0"
	peerHost, _, _ := jobkey.RankHostKey(priv, name)
	hostSigner, _ := ssh.ParsePrivateKey(peerHost)
	var asked []string
	peer := jobpeer.Answer{DevPod: name, Addr: rankSSHD(t, hostSigner, trusted, &asked)}
	ctx := context.Background()

	var out, errw bytes.Buffer
	if code := sshRun(ctx, peer, priv, "the line", nil, &out, &errw); code != 7 || out.String() != "out" || errw.String() != "err" || len(asked) != 1 || asked[0] != "the line" {
		t.Fatalf("exit %d out %q err %q asked %q", code, out.String(), errw.String(), asked)
	}
	other, _, _ := jobkey.Key([]byte("cluster"), "p7c2x", "", "")
	errw.Reset()
	if code := sshRun(ctx, peer, other, "x", nil, &out, &errw); code != 255 || !strings.Contains(errw.String(), "job exec:") {
		t.Fatalf("another job's key: exit %d, said %q — want 255 and why", code, errw.String())
	}
	// in the peer's place, letting anyone in: not the peer
	_, squatterPriv, _ := ed25519.GenerateKey(rand.Reader)
	squatter, _ := ssh.NewSignerFromKey(squatterPriv)
	fake := jobpeer.Answer{DevPod: name, Addr: rankSSHD(t, squatter, nil, &asked)}
	errw.Reset()
	n := len(asked)
	if code := sshRun(ctx, fake, priv, "secret command", nil, &out, &errw); code != 255 || len(asked) != n || !strings.Contains(errw.String(), "is not the job's replica") {
		t.Fatalf("one in the peer's place: exit %d, asked %q, said %q — want 255, nothing sent", code, asked[n:], errw.String())
	}
}
