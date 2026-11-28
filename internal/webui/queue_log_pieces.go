// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/mrhaoxx/devpod/internal/audit/store"
)

// A rank's output a piece at a time (design 2026-11-29): a kept log is
// read by range — its end, or the piece before an offset — never whole; a
// running rank's by its last lines; either is searched here.

type tailLinesKey struct{}

// WithTailLines: ctx asking a Pod's log for its last n lines only.
func WithTailLines(ctx context.Context, n int64) context.Context {
	return context.WithValue(ctx, tailLinesKey{}, n)
}

// TailLines: how many of its last lines ctx asks of a Pod's log (0: all).
func TailLines(ctx context.Context) int64 {
	n, _ := ctx.Value(tailLinesKey{}).(int64)
	return n
}

const (
	logPieceDefault = 256 << 10
	logPieceMax     = 4 << 20
	grepMax         = 1000
	grepLineMax     = 500
)

// logPieceAsked: whether the request asks for a piece of a kept log.
func logPieceAsked(r *http.Request) bool {
	q := r.URL.Query()
	return q.Has("tail") || q.Has("before")
}

// keptLogPiece answers ?tail=<bytes> (the log's end) or ?before=<offset>
// &bytes=<n> (the piece ending at offset) of the kept log at key: cut at a
// line's start unless it begins the log (or holds no line's end), with
// where it is in X-Log-Start / X-Log-End and the log's size in X-Log-Size.
func (s *Server) keptLogPiece(w http.ResponseWriter, r *http.Request, key string) {
	if key == "" || s.Audit == nil || s.Audit.Objects == nil {
		s.writeErr(w, http.StatusNotFound, "NO_LOGS", "this rank's output is not there (not running, and none was kept)", nil)
		return
	}
	q := r.URL.Query()
	num := func(name string, dflt int64) (int64, bool) {
		v := q.Get(name)
		if v == "" {
			return dflt, true
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", name+" is a number of bytes", nil)
			return 0, false
		}
		return n, true
	}
	size, body, err := s.keptLogBytes(r.Context(), key, func(size int64) (int64, int64, bool) {
		end := size
		var n int64
		var ok bool
		if q.Has("before") {
			if end, ok = num("before", size); !ok {
				return 0, 0, false
			}
			if n, ok = num("bytes", logPieceDefault); !ok {
				return 0, 0, false
			}
		} else if n, ok = num("tail", logPieceDefault); !ok {
			return 0, 0, false
		}
		end, n = min(end, size), min(n, logPieceMax)
		return max(0, end-n), end, true
	})
	if err != nil {
		if err != errAnswered {
			s.writeErr(w, http.StatusNotFound, "NO_LOGS", "this rank's kept output cannot be read: "+err.Error(), nil)
		}
		return
	}
	start, end := body.start, body.start+int64(len(body.b))
	// from a line's start: what is before the first line's end belongs to
	// the piece before — unless that is most of this piece (a line longer
	// than half of it: a progress bar's), which is then given as it is.
	// A piece asked for is never empty while the log has more before it:
	// the next asking would be for the same place again.
	if start > 0 {
		if i := bytes.IndexByte(body.b, '\n'); i >= 0 && i+1 < len(body.b) && i+1 <= len(body.b)/2 {
			body.b, start = body.b[i+1:], start+int64(i)+1
		}
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Log-Size", strconv.FormatInt(size, 10))
	h.Set("X-Log-Start", strconv.FormatInt(start, 10))
	h.Set("X-Log-End", strconv.FormatInt(end, 10))
	_, _ = w.Write(body.b)
}

var errAnswered = io.ErrNoProgress // the request was answered already (a bad parameter)

type logBytes struct {
	start int64
	b     []byte
}

// keptLogBytes reads the bytes [start, end) that pick chooses given the
// log's size — by range where the store can, else from the whole.
func (s *Server) keptLogBytes(ctx context.Context, key string, pick func(size int64) (start, end int64, ok bool)) (int64, logBytes, error) {
	if rs, ok := s.Audit.Objects.(store.RangedObjectStore); ok {
		size, err := rs.Size(ctx, key)
		if err != nil {
			return 0, logBytes{}, err
		}
		start, end, ok := pick(size)
		if !ok {
			return 0, logBytes{}, errAnswered
		}
		rc, err := rs.GetRange(ctx, key, start, end)
		if err != nil {
			return 0, logBytes{}, err
		}
		defer func() { _ = rc.Close() }()
		b, err := io.ReadAll(io.LimitReader(rc, end-start))
		return size, logBytes{start, b}, err
	}
	rc, err := s.Audit.Objects.Get(ctx, key)
	if err != nil {
		return 0, logBytes{}, err
	}
	defer func() { _ = rc.Close() }()
	all, err := io.ReadAll(io.LimitReader(rc, maxRankLog))
	if err != nil {
		return 0, logBytes{}, err
	}
	start, end, ok := pick(int64(len(all)))
	if !ok {
		return 0, logBytes{}, errAnswered
	}
	return int64(len(all)), logBytes{start, all[start:end]}, nil
}

// grepMatch: a line that holds what was searched for — where it is (its
// first byte's offset in a kept log; its number, from 0, in a running
// rank's) and its text (its first grepLineMax bytes).
type grepMatch struct {
	At   int64  `json:"at"`
	Line string `json:"line"`
}

// grepLog answers ?grep=<text>: the lines of rc that hold text, whatever
// the case — at most grepMax (more: there are others) — read as a stream.
// byLine: places are line numbers, not offsets.
func (s *Server) grepLog(w http.ResponseWriter, rc io.Reader, text string, byLine bool) {
	needle := []byte(strings.ToLower(text))
	// read at most a buffer at a time: a line (or a log drawn with carriage
	// returns only) longer than that is searched in pieces, never held whole
	br := bufio.NewReaderSize(rc, 64<<10)
	matches, more := []grepMatch{}, false
	var offset, n int64
read:
	for {
		seg, err := br.ReadSlice('\n')
		// each drawing of a line redrawn is searched by itself
		for at := offset; len(seg) > 0; {
			part := seg
			if i := bytes.IndexByte(seg, '\r'); i >= 0 {
				part = seg[:i+1]
			}
			if bytes.Contains(bytes.ToLower(part), needle) {
				if len(matches) >= grepMax {
					more = true
					break read
				}
				place := at
				if byLine {
					place = n
				}
				shown := bytes.TrimRight(part, "\r\n")
				matches = append(matches, grepMatch{At: place, Line: string(shown[:min(len(shown), grepLineMax)])})
			}
			at += int64(len(part))
			seg = seg[len(part):]
			offset = at
		}
		if err == nil {
			n++ // a line ended
		} else if err != bufio.ErrBufferFull {
			break
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"matches": matches, "more": more})
}
