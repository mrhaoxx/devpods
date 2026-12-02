// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"

	"github.com/mrhaoxx/devpod/internal/gatewaycli"
	"github.com/mrhaoxx/devpod/internal/jobpeer/peers"
	"github.com/mrhaoxx/devpod/internal/telemetry/wire"
	"github.com/mrhaoxx/devpod/internal/webui/clusters"
)

// dp, the command inside every DevPod (design 2026-11-26, stage 2): it
// posts what it was asked to the console — over its cluster's agent, or
// to the console's own listener in the console's own cluster — with the
// DevPod's credential (wire.DPToken of its UID, which only a controller
// holding the telemetry key can make). The console runs the CLI for the
// DevPod's owner, about that DevPod, and sends back what it writes as it
// writes it: one JSON line a piece — {"o": stdout}, {"e": stderr} — and
// last {"x": exit code}.

// dpMaxBody bounds one call (argv, cwd and the files it names).
const dpMaxBody = 4 << 20

type dpRequest struct {
	Argv  []string          `json:"argv"`
	Cwd   string            `json:"cwd"`
	Files map[string]string `json:"files"`
	Env   map[string]string `json:"env"` // the shell's, with a submit
	// Stdin: what was on dp's standard input, for a command that takes it
	// (exec -i) — bytes as they were (base64 in JSON), given to the command
	// as the file "-".
	Stdin []byte `json:"stdin"`
}

// decodeDPRequest reads a dp call's body — to its end: the server watches
// for the caller going away (and with it cancels what it is waiting on, a
// job it submitted) only once the body is read through.
func decodeDPRequest(w http.ResponseWriter, r *http.Request, req *dpRequest) error {
	body := http.MaxBytesReader(w, r.Body, dpMaxBody)
	if err := json.NewDecoder(body).Decode(req); err != nil {
		return err
	}
	if len(req.Stdin) > 0 {
		if req.Files == nil {
			req.Files = map[string]string{}
		}
		req.Files["-"] = string(req.Stdin)
	}
	_, err := io.Copy(io.Discard, body)
	return err
}

// HandleDP serves POST /dp/v1/cli.
func (s *Server) HandleDP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if s.CLI == nil {
		http.Error(w, "dp is not available on this console", http.StatusServiceUnavailable)
		return
	}
	dp, cluster, ok := s.dpCaller(w, r)
	if !ok {
		return
	}
	var req dpRequest
	if err := decodeDPRequest(w, r, &req); err != nil {
		http.Error(w, "bad call: "+err.Error(), http.StatusBadRequest)
		return
	}
	fw, stop := newFrameWriter(w)
	defer stop()
	origin := &gatewaycli.Origin{Cluster: cluster, DevPod: dp.Name, Cwd: req.Cwd, Env: req.Env, Group: dp.Labels[lblGroup], Bound: boundOf(dp)}
	// a rank of a job: its job
	if dp.Spec.Job != nil {
		origin.Job, origin.Group = dp.Spec.Job.Name, ""
	}
	// dp says it can attach (it reached /dp/v1/attach first), and whether
	// it is on a terminal: a job's ranks it submits wait for it, and it is
	// told when to attach — a frame {"a": …} of its own
	if r.Header.Get("X-DP-Attach") == "1" {
		origin.Attach = func(a gatewaycli.AttachTo) { fw.frame(map[string]any{"a": a}) }
		origin.TTY = r.Header.Get("X-DP-TTY") == "1"
		origin.Term = r.Header.Get("X-DP-Term")
	}
	code := s.CLI.Exec(r.Context(), gatewaycli.Meta{User: dp.Spec.Owner, Remote: r.RemoteAddr, AuthKind: "dp"}, req.Argv, origin, req.Files, fw.stream("o"), fw.stream("e"))
	fw.end(code)
}

// HandleDPPeer serves GET /dp/v1/peer?rank=N in the console's own
// cluster, which has no agent: where a peer of the asking rank's job
// listens (jobpeer) — a rank asks it when it finds the peer neither by
// name nor by an address it was told, and then reaches the peer straight.
// A call that came over another cluster's link is not for the console:
// that cluster's agent answers its own DevPods.
func (s *Server) HandleDPPeer(w http.ResponseWriter, r *http.Request) {
	if _, over := clusters.LinkCluster(r.Context()); over {
		http.Error(w, "ask the agent of your own cluster", http.StatusNotFound)
		return
	}
	// who asks is the DevPod its dp credential says (a UID alone is anyone's
	// to write); the peers are then of its job
	if _, _, ok := s.dpCaller(w, r); !ok {
		return
	}
	peers.Handler(s.Client, s.NS).ServeHTTP(w, r) // the cache: asked on every exec
}

// dpCaller: the DevPod a dp call is from — its UID and its dp credential,
// which only a controller holding the key can make — and its cluster; an
// answer (and false) when it is none.
func (s *Server) dpCaller(w http.ResponseWriter, r *http.Request) (*devpodv1alpha1.DevPod, string, bool) {
	if len(s.IngestKey) == 0 {
		http.Error(w, "dp is not available on this console", http.StatusServiceUnavailable)
		return nil, "", false
	}
	uid := r.Header.Get("X-DevPod-UID")
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if uid == "" || subtle.ConstantTimeCompare([]byte(tok), []byte(wire.DPToken(s.IngestKey, uid))) != 1 {
		http.Error(w, "not a DevPod's dp", http.StatusUnauthorized)
		return nil, "", false
	}
	dp, cluster, ok := s.DevPodByUID(r.Context(), uid)
	if !ok {
		http.Error(w, "no such DevPod", http.StatusUnauthorized)
		return nil, "", false
	}
	// over a cluster's link, only that cluster's DevPods: one cluster's
	// controller (which holds the key) speaks for no other's
	if link, over := clusters.LinkCluster(r.Context()); over && link != cluster {
		slog.Warn("dp_refused", "devpod", dp.Name, "cluster", cluster, "link", link)
		http.Error(w, "not a DevPod of this cluster", http.StatusUnauthorized)
		return nil, "", false
	}
	return dp, cluster, true
}

// frameWriter writes JSON lines, one per write, flushed at once; stdout
// and stderr share it.
type frameWriter struct {
	mu      sync.Mutex
	w       io.Writer
	flush   func()
	streams []*frameStream // what they hold back goes out with end
}

// cliKeepalive: how often a quiet frame stream carries a blank line (dp
// skips them): a proxy on the way does not cut it as idle — and with it
// cancel the job it waits for.
var cliKeepalive = 20 * time.Second

// newFrameWriter starts w's frame stream: the headers, flushed writes, and
// a blank line every cliKeepalive until stop.
func newFrameWriter(w http.ResponseWriter) (fw *frameWriter, stop func()) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no") // nginx: not held back
	w.WriteHeader(http.StatusOK)
	fw = &frameWriter{w: w}
	fl, _ := w.(http.Flusher)
	fw.flush = func() {
		if fl != nil {
			fl.Flush()
		}
	}
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(cliKeepalive)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				fw.mu.Lock()
				_, _ = fw.w.Write([]byte("\n"))
				fw.flush()
				fw.mu.Unlock()
			}
		}
	}()
	var once sync.Once
	return fw, func() { once.Do(func() { close(done) }) }
}

func (f *frameWriter) frame(v any) {
	b, _ := json.Marshal(v)
	f.mu.Lock()
	defer f.mu.Unlock()
	_, _ = f.w.Write(append(b, '\n'))
	f.flush()
}

// frameStream writes what a command wrote as frames, byte for byte: text
// as a string ({"o": …}), a character cut in two by a read held until its
// rest comes, and bytes that are no text as base64 ({"ob": …}).
type frameStream struct {
	f    *frameWriter
	key  string
	held []byte // the start of a character whose rest has not come
}

// stream is the writer of the frames of key ("o", "e"); what it holds
// back goes out with the frame writer's end.
func (f *frameWriter) stream(key string) io.Writer {
	s := &frameStream{f: f, key: key}
	f.streams = append(f.streams, s)
	return s
}

// end says how it ended — after what the streams still hold (an output
// that ended in half a character).
func (f *frameWriter) end(code int) {
	for _, s := range f.streams {
		s.send(s.held)
		s.held = nil
	}
	f.frame(map[string]any{"x": code})
}

func (s *frameStream) Write(p []byte) (int, error) {
	b := append(s.held, p...)
	s.held = nil
	// a character begun at the very end and not finished: kept for the next write
	for cut := 1; cut <= 3 && cut <= len(b); cut++ {
		if tail := b[len(b)-cut:]; utf8.RuneStart(tail[0]) {
			if !utf8.FullRune(tail) {
				s.held, b = append([]byte(nil), tail...), b[:len(b)-cut]
			}
			break
		}
	}
	s.send(b)
	return len(p), nil
}

func (s *frameStream) send(b []byte) {
	switch {
	case len(b) == 0:
	case utf8.Valid(b):
		s.f.frame(map[string]string{s.key: string(b)})
	default:
		s.f.frame(map[string][]byte{s.key + "b": b})
	}
}
