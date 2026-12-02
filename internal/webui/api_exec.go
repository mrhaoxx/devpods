// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/types"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/execline"
	"github.com/mrhaoxx/devpod/internal/webui/clusters"
)

// exec from outside a job (design 2026-12-01): a command run in a running
// DevPod through the SSH gateway, as the web terminal goes — the console
// connects to the gateway as the caller with the proxy key it holds, and
// asks for the command and no terminal. It is a session of the gateway's
// like any other: the gateway decides who may, it is recorded, listed and
// can be cut. (A job's ranks reach each other straight, without any of
// this: dpclient/exec.go.)

// ExecRunner runs line in devpod (of cluster, through via — the web
// terminal's: Webshell.connect) as user: the command's exit code, or an
// error when it could not be asked.
type ExecRunner func(ctx context.Context, user, devpod, cluster string, via func(context.Context) (net.Conn, error), line string, stdin io.Reader, out, errw io.Writer) (int, error)

// maxExecStdin bounds the input sent with an exec.
const maxExecStdin = 8 << 20

type execRequest struct {
	Argv   []string `json:"argv"`
	Detach bool     `json:"detach"`
	// Stdin: the command's input, whole (base64 in JSON).
	Stdin []byte `json:"stdin"`
}

// handleDevPodExec serves POST /api/devpods/{name}/exec.
func (s *Server) handleDevPodExec(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	cc := s.k(r)
	var dp devpodv1alpha1.DevPod
	err := cc.Client.Get(r.Context(), types.NamespacedName{Name: r.PathValue("name"), Namespace: s.NS}, &dp)
	if err != nil {
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "devpod not found", nil)
		return
	}
	ev := eventFrom(r, sess)
	s.execIn(w, r, sess, cc, &dp, func(action, detail string) {
		s.recordDevPod(r.Context(), cc.Name, ev, &dp, action, detail)
	})
}

// handleJobExec serves POST /api/jobs/{id}/exec?rank=N: the same in a
// replica of a job.
func (s *Server) handleJobExec(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	j, ok := s.jobFor(w, r, sess, true)
	if !ok {
		return
	}
	rank, err := strconv.Atoi(r.URL.Query().Get("rank"))
	if err != nil || rank < 0 || rank >= int(j.Spec.Ranks()) {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", fmt.Sprintf("a rank of this job is 0 to %d", j.Spec.Ranks()-1), nil)
		return
	}
	if !s.reaches(r.Context(), rankCluster(j, int32(rank))) {
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "no such rank", nil)
		return
	}
	cc := s.clientsOf(rankCluster(j, int32(rank)))
	if cc == nil {
		s.writeErr(w, http.StatusServiceUnavailable, "CLUSTER_AWAY", "the job's cluster is away", nil)
		return
	}
	name := rankNameOf(j, int32(rank))
	var dp devpodv1alpha1.DevPod
	if jobEnded(j.Status.Phase) || cc.Client.Get(r.Context(), types.NamespacedName{Name: name, Namespace: s.NS}, &dp) != nil {
		s.writeErr(w, http.StatusConflict, "NOT_RUNNING", fmt.Sprintf("%s is not running", name), nil)
		return
	}
	ev := eventFrom(r, sess)
	s.execIn(w, r, sess, cc, &dp, func(action, detail string) {
		s.recordJob(r.Context(), ev, j, "replica-"+action, name+": "+detail)
	})
}

// execWords: what was run, for the record.
func execWords(req *execRequest) string {
	words := strings.Join(req.Argv, " ")
	if len(words) > 400 {
		words = strings.ToValidUTF8(words[:400], "") + "…"
	}
	if req.Detach {
		return "detached: " + words
	}
	return words
}

// defaultExecPerUser: commands one person runs at once through the
// gateway, where the console says no other number.
const defaultExecPerUser = 16

// execSlot takes one of user's slots (false: they run as many as they
// may); the func gives it back.
func (s *Server) execSlot(user string) (func(), bool) {
	most := s.ExecPerUser
	if most <= 0 {
		most = defaultExecPerUser
	}
	s.execMu.Lock()
	defer s.execMu.Unlock()
	if s.execs == nil {
		s.execs = map[string]int{}
	}
	if s.execs[user] >= most {
		return nil, false
	}
	s.execs[user]++
	return func() {
		s.execMu.Lock()
		defer s.execMu.Unlock()
		if s.execs[user]--; s.execs[user] <= 0 {
			delete(s.execs, user)
		}
	}, true
}

// execIn runs the request's command in dp (of cc's cluster) for sess and
// writes the answer: frames of output and the exit code, or why not.
// record is told when it starts ("exec", what is run — a long command is
// in the record while it runs) and when it ends ("exec-end", how).
func (s *Server) execIn(w http.ResponseWriter, r *http.Request, sess Session, cc *clusters.ClusterClients, dp *devpodv1alpha1.DevPod, record func(action, detail string)) {
	if !s.shellAccess(w, sess, dp, "run commands in a DevPod") {
		return
	}
	run := s.Exec
	if run == nil && s.Webshell != nil {
		run = s.Webshell.run
	}
	if run == nil {
		s.writeErr(w, http.StatusServiceUnavailable, "EXEC_DISABLED", "running commands through the gateway is not enabled on this console (it goes the web terminal's way)", nil)
		return
	}
	var req execRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxExecStdin*2)).Decode(&req); err != nil || len(req.Argv) == 0 || len(req.Stdin) > maxExecStdin {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "an exec is {argv: [command, …], detach?, stdin?}", nil)
		return
	}
	if dp.Status.Phase != devpodv1alpha1.DevPodRunning {
		s.writeErr(w, http.StatusConflict, "NOT_RUNNING", fmt.Sprintf("%s is not running", dp.Name), nil)
		return
	}
	cluster, via, ok := s.gatewayVia(r.Context(), w, cc.Name)
	if !ok {
		return
	}
	free, ok := s.execSlot(sess.User)
	if !ok {
		s.writeErr(w, http.StatusTooManyRequests, "TOO_MANY_EXECS", "you run as many commands through the gateway as one may at once; wait for one to end", nil)
		return
	}
	defer free()
	record("exec", execWords(&req))
	var stdin io.Reader
	if len(req.Stdin) > 0 && !req.Detach {
		stdin = bytes.NewReader(req.Stdin)
	}
	fw, stop := newFrameWriter(w)
	defer stop()
	code, err := run(r.Context(), sess.User, dp.Name, cluster, via, execline.Command(req.Argv, req.Detach), stdin, fw.stream("o"), fw.stream("e"))
	switch {
	case err != nil && r.Context().Err() != nil: // the caller went away: the command was told to end
		code = 130
	case err != nil:
		fw.frame(map[string]string{"e": "exec: through the SSH gateway: " + err.Error() + "\n"})
		code = 255
	}
	fw.end(code)
	if !req.Detach {
		record("exec-end", fmt.Sprintf("exit %d: %s", code, execWords(&req)))
	}
}
