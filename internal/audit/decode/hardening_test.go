// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package decode

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"

	"github.com/mrhaoxx/devpod/internal/audit/policy"
)

// An offset sftp-server cannot seek to (past int64: a negative off_t) is
// refused here as there — not judged against the limits as a negative
// number, nor captured at one.
func TestSFTP_OffsetPastInt64(t *testing.T) {
	sink := &fakeSink{}
	d := NewSFTP(policy.Effective{MaxFileSize: 1024}, sink)
	d.Feed(ClientToBackend, sftpOpen(1, "/tmp/up", fxfWrite|fxfCreat))
	d.Feed(BackendToClient, sftpHandle(1, "H1"))
	res := d.Feed(ClientToBackend, sftpWrite(2, "H1", 1<<63, bytes.Repeat([]byte("a"), 100)))
	if len(res.Pass) != 0 {
		t.Fatal("a write past int64 was forwarded")
	}
	if id, code, _ := parseStatus(t, res.Reply); id != 2 || code != fxFailure {
		t.Fatalf("status id=%d code=%d", id, code)
	}
	res = d.Feed(ClientToBackend, sftpWrite(3, "H1", 1<<63-10, bytes.Repeat([]byte("a"), 100))) // its end past int64
	if len(res.Pass) != 0 {
		t.Fatal("a write ending past int64 was forwarded")
	}
	d.Feed(ClientToBackend, sftpOpen(4, "/tmp/down", fxfRead))
	d.Feed(BackendToClient, sftpHandle(4, "H2"))
	if res := d.Feed(ClientToBackend, sftpRead(5, "H2", 1<<63, 100)); len(res.Pass) != 0 {
		t.Fatal("a read past int64 was forwarded")
	}
	for _, f := range sink.files {
		if len(f.data) > 0 {
			t.Fatalf("captured %d bytes of %s", len(f.data), f.meta.Path)
		}
	}
}

// Under a fail-closed policy with something to deny, a decoder that can
// no longer follow the stream closes the channel: nothing goes on
// unjudged.
func TestSFTP_OversizePacketFailClosed(t *testing.T) {
	sink := &fakeSink{}
	d := NewSFTP(policy.Effective{DenyDownload: true, FailClosed: true}, sink)
	head := []byte{0x00, 0x20, 0x00, 0x00, fxpOpen, 'a', 'b', 'c'} // claims 2 MiB
	res := d.Feed(ClientToBackend, head)
	if !res.CloseChannel || len(res.Pass) != 0 {
		t.Fatalf("fail-closed: close %v, passed %x", res.CloseChannel, res.Pass)
	}
	if res := d.Feed(ClientToBackend, sftpOpen(1, "/etc/passwd", fxfRead)); len(res.Pass) != 0 {
		t.Fatal("after giving up under fail-closed, bytes still pass")
	}
}

func TestSCP_GiveUpFailClosed(t *testing.T) {
	d := NewSCP(SCPSink, policy.Effective{MaxFileSize: 1 << 20, FailClosed: true}, &fakeSink{})
	long := append([]byte("C0644 10 "), bytes.Repeat([]byte("x"), 64<<10)...)
	res := d.Feed(ClientToBackend, long)
	if !res.CloseChannel || len(res.Pass) != 0 {
		t.Fatalf("fail-closed: close %v, passed %d bytes", res.CloseChannel, len(res.Pass))
	}
	if res := d.Feed(ClientToBackend, []byte("C0644 5 f\nhello")); len(res.Pass) != 0 {
		t.Fatal("after giving up under fail-closed, bytes still pass")
	}
	// fail-open: as before, it goes on unjudged
	d = NewSCP(SCPSink, policy.Effective{MaxFileSize: 1 << 20}, &fakeSink{})
	if res := d.Feed(ClientToBackend, long); res.CloseChannel || len(res.Pass) == 0 {
		t.Fatalf("fail-open: close %v, passed %d bytes", res.CloseChannel, len(res.Pass))
	}
}

// zesc escapes ZMODEM bytes as a sender does.
func zesc(b []byte) []byte {
	var out []byte
	for _, c := range b {
		switch c {
		case 0x18, 0x10, 0x90, 0x11, 0x91, 0x13, 0x93:
			out = append(out, 0x18, c^0x40)
		default:
			out = append(out, c)
		}
	}
	return out
}

// zframe: a binary (CRC-16) header of typ at pos, then one data
// subpacket per element of subs (the last ended ZCRCW, the others ZCRCG).
func zframe(typ byte, pos uint32, subs ...[]byte) []byte {
	hdr := []byte{typ, byte(pos), byte(pos >> 8), byte(pos >> 16), byte(pos >> 24)}
	hdr = binary.BigEndian.AppendUint16(hdr, crc16(hdr))
	out := append([]byte{'*', 0x18, 'A'}, zesc(hdr)...)
	for i, sub := range subs {
		end := byte(zCRCG)
		if i == len(subs)-1 {
			end = zCRCW
		}
		out = append(out, zesc(sub)...)
		out = append(out, 0x18, end)
		out = append(out, zesc(binary.BigEndian.AppendUint16(nil, crc16(append(append([]byte{}, sub...), end))))...)
	}
	return out
}

// A file that says it is small and sends more is held to the limit by what
// it sends: cancelled, and not captured past it.
func TestZmodem_DataPastTheDeclaredSize(t *testing.T) {
	sink := &fakeSink{}
	d := NewZmodem(policy.Effective{MaxFileSize: 100}, sink)
	var replies []byte
	feed := func(b []byte) {
		res := d.Feed(ClientToBackend, b)
		replies = append(replies, res.Reply...)
	}
	feed(zframe(zFILE, 0, []byte("up.bin\x0010 0 0")))
	if pol := sink.eventsOf(EventPolicy); len(pol) != 0 || len(sink.files) != 1 {
		t.Fatalf("the header (10 bytes declared): events %+v, %d files", pol, len(sink.files))
	}
	chunk := bytes.Repeat([]byte("z"), 64)
	feed(zframe(zDATA, 0, chunk, chunk, chunk, chunk, chunk))
	pol := sink.eventsOf(EventPolicy)
	if len(pol) != 1 || pol[0].Rule != "maxFileSize" || pol[0].Path != "up.bin" {
		t.Fatalf("policy events %+v", pol)
	}
	if !strings.HasPrefix(string(replies), ZmodemCancel) {
		t.Fatalf("the sender is not cancelled: %q", replies)
	}
	if n := len(sink.files[0].data); n > 100 {
		t.Fatalf("captured %d bytes past the limit of 100", n)
	}
}

// A frame that never ends (a header, then bytes without a ZDLE end) is
// not buffered without end: past the longest subpacket a sender makes it
// is no frame, and what was held goes on.
func TestZmodem_SubpacketBounded(t *testing.T) {
	for _, typ := range []byte{zDATA, zFILE} {
		d := NewZmodem(policy.Effective{}, &fakeSink{}).(*zmodemDecoder)
		passed := 0
		passed += len(d.Feed(ClientToBackend, zframe(typ, 0)[:len(zframe(typ, 0))]).Pass)
		chunk := bytes.Repeat([]byte("q"), 64<<10)
		for range 16 {
			passed += len(d.Feed(ClientToBackend, chunk).Pass)
		}
		s := &d.side[ClientToBackend]
		if len(s.sub) > maxZSub || len(s.pending) > maxZSub+64 {
			t.Fatalf("frame %d: %d bytes of subpacket, %d held — want at most %d", typ, len(s.sub), len(s.pending), maxZSub)
		}
		if passed < 15*64<<10 {
			t.Fatalf("frame %d: %d bytes passed of 1 MiB — held back", typ, passed)
		}
	}
}

// What the decoder keeps of open files and pending requests is bounded
// (each file it captures is a file open on the gateway): past the bound a
// file is not captured — what is denied is denied all the same.
func TestSFTP_TrackingBounded(t *testing.T) {
	sink := &fakeSink{}
	d := NewSFTP(policy.Effective{}, sink).(*sftpDecoder)
	for i := range maxSFTPTracked + 500 {
		id := uint32(i + 1)
		d.Feed(ClientToBackend, sftpOpen(id, "/tmp/f", fxfWrite|fxfCreat))
		d.Feed(BackendToClient, sftpHandle(id, "H"+string(rune('a'+i%26))+strings.Repeat("x", i/26)))
	}
	for i := range maxSFTPTracked + 500 {
		d.Feed(ClientToBackend, sftpOpen(uint32(100000+i), "/tmp/g", fxfRead)) // never answered
	}
	if len(d.handles) > maxSFTPTracked || len(d.opens) > maxSFTPTracked || len(sink.files) > maxSFTPTracked {
		t.Fatalf("%d handles, %d pending opens, %d captures — want at most %d each", len(d.handles), len(d.opens), len(sink.files), maxSFTPTracked)
	}
	// past the bound, a denied upload is still denied
	d2 := NewSFTP(policy.Effective{DenyUpload: true}, &fakeSink{}).(*sftpDecoder)
	for i := range maxSFTPTracked + 10 {
		d2.Feed(ClientToBackend, sftpOpen(uint32(i+1), "/tmp/r", fxfRead))
	}
	if res := d2.Feed(ClientToBackend, sftpOpen(99999, "/tmp/w", fxfWrite|fxfCreat)); len(res.Pass) != 0 {
		t.Fatal("an upload past the bound passed under DenyUpload")
	}
}
