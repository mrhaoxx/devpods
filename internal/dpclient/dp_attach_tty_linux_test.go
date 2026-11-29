// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package dpclient

import (
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// outlives its Close).
func winsize(f *os.File) (*unix.Winsize, error) {
	rc, err := f.SyscallConn()
	if err != nil {
		return nil, err
	}
	var ws *unix.Winsize
	var ierr error
	if err := rc.Control(func(fd uintptr) { ws, ierr = unix.IoctlGetWinsize(int(fd), unix.TIOCGWINSZ) }); err != nil {
		return nil, err
	}
	return ws, ierr
}

func setWinsize(f *os.File, ws *unix.Winsize) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var ierr error
	if err := rc.Control(func(fd uintptr) { ierr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, ws) }); err != nil {
		return err
	}
	return ierr
}

// openPTY opens a new pseudo-terminal: its master and its slave.
func openPTY() (master, slave *os.File, err error) {
	master, err = os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	rc, err := master.SyscallConn()
	if err != nil {
		_ = master.Close()
		return nil, nil, err
	}
	var n uint32
	var ierr error
	err = rc.Control(func(fd uintptr) {
		if ierr = unix.IoctlSetPointerInt(int(fd), unix.TIOCSPTLCK, 0); ierr == nil { // unlock
			n, ierr = unix.IoctlGetUint32(int(fd), unix.TIOCGPTN)
		}
	})
	if err == nil {
		err = ierr
	}
	if err != nil {
		_ = master.Close()
		return nil, nil, err
	}
	slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		_ = master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}

// On a real terminal: its size goes first (the rank's gate opens on it) —
// 80×24 when the terminal says none — and the terminal is raw meanwhile.
func TestDPAttachTTYSize(t *testing.T) {
	quickRetries(t)
	for _, c := range []struct {
		cols, rows uint16
		want       string
	}{{0, 0, `"cols":80,"rows":24`}, {132, 43, `"cols":132,"rows":43`}} {
		master, slave, err := openPTY()
		if err != nil {
			t.Skipf("no pty here: %v", err)
		}
		if c.cols > 0 {
			if err := setWinsize(slave, &unix.Winsize{Col: c.cols, Row: c.rows}); err != nil {
				t.Fatal(err)
			}
		}
		f := &fakeConsole{cli: func([]string) []string {
			return []string{`{"a":{"job":"abc12","nodes":1,"tty":true}}`, `{"x":0}`}
		}}
		srv := httptest.NewServer(f)
		var out, errw syncBuf
		code := dpCall(srv.URL, "uid-1", "tok", []string{"srun", "--pty", "bash"}, "/", nil, nil,
			dpIO{in: strings.NewReader("exit\n"), out: &out, err: &errw, attach: true, tty: true, fd: int(slave.Fd()), term: "xterm-256color"})
		srv.Close()
		f.mu.Lock()
		sent, hdr := f.ttys[0], f.hdr
		f.mu.Unlock()
		if code != 0 || !strings.Contains(sent, c.want) {
			t.Fatalf("size %dx%d: code %d, sent %q, err %q", c.cols, c.rows, code, sent, errw.String())
		}
		if hdr.Get("X-DP-TTY") != "1" || hdr.Get("X-DP-Term") != "xterm-256color" {
			t.Fatalf("the terminal was not said: %v", hdr)
		}
		if st, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS); err != nil || st.Lflag&unix.ECHO == 0 {
			t.Fatalf("the terminal is not restored after: %v", err)
		}
		_ = master.Close()
		_ = slave.Close()
	}
}
