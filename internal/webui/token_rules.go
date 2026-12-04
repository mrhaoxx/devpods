// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/access"
	"github.com/mrhaoxx/devpod/internal/clusterenv"
)

// A token may carry rules of its own (APIToken.Rules), in the access
// rules' language. What applies to a request made with it — and to what
// that request makes, for as long as the token is there — is its owner's
// own decision and the token's, both: never more than the owner has.
//
// Who is bound is carried by the context, so that every judge of the
// access rules (accessFor) narrows without being told: the request's own
// token (reqInfo, filled when the session is read), and the token a
// DevPod or a job was made with (boundCtx, its BoundTokenAnnotation).

// reqInfo is what a request turns out to be, filled as it is served.
type reqInfo struct {
	mu    sync.Mutex
	user  string // whose session
	token string // the id of the token it came with ("" none)
	bound string // the id of the token whose rules bind it ("" none)
	code  string // the error code answered ("" none)
}

type reqInfoKey struct{}

func infoOf(ctx context.Context) *reqInfo {
	i, _ := ctx.Value(reqInfoKey{}).(*reqInfo)
	return i
}

// noteSession keeps who the request is on the request itself.
func noteSession(ctx context.Context, sess Session) {
	i := infoOf(ctx)
	if i == nil {
		return
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.user, i.bound = sess.User, sess.Bound
	if sess.Token != nil {
		i.token = sess.Token.ID
	}
}

type boundKey struct{}

type boundTo struct {
	owner, id string
	up        *boundTo
}

// withBound: under the returned context owner is judged inside the rules
// of their token id as well ("" adds nothing).
func withBound(ctx context.Context, owner, id string) context.Context {
	if id == "" {
		return ctx
	}
	up, _ := ctx.Value(boundKey{}).(*boundTo)
	return context.WithValue(ctx, boundKey{}, &boundTo{owner: owner, id: id, up: up})
}

// boundOf: the token a DevPod or a job was made with ("" none).
func boundOf(o metav1.Object) string {
	if o == nil {
		return ""
	}
	return o.GetAnnotations()[devpodv1alpha1.BoundTokenAnnotation]
}

// boundCtx: ctx for judging dp, its owner's — inside the rules of the
// token it was made with.
func boundCtx(ctx context.Context, dp *devpodv1alpha1.DevPod) context.Context {
	return withBound(ctx, dp.Spec.Owner, boundOf(dp))
}

// boundIDs: the tokens whose rules bind owner under ctx.
func boundIDs(ctx context.Context, owner string) []string {
	var ids []string
	if i := infoOf(ctx); i != nil {
		i.mu.Lock()
		if i.bound != "" && i.user == owner {
			ids = append(ids, i.bound)
		}
		i.mu.Unlock()
	}
	for b, _ := ctx.Value(boundKey{}).(*boundTo); b != nil; b = b.up {
		if b.owner == owner && !slices.Contains(ids, b.id) {
			ids = append(ids, b.id)
		}
	}
	return ids
}

// boundRules: the rules that bind owner under ctx, a set per token that
// still is the owner's and has some. A token gone binds nothing: what it
// made is plainly its owner's again.
func (s *Server) boundRules(ctx context.Context, owner string) [][]devpodv1alpha1.AccessRule {
	ids := boundIDs(ctx, owner)
	if len(ids) == 0 {
		return nil
	}
	var u devpodv1alpha1.User
	if err := s.Client.Get(ctx, types.NamespacedName{Name: owner}, &u); err != nil {
		return nil
	}
	var out [][]devpodv1alpha1.AccessRule
	for _, t := range u.Spec.APITokens {
		if slices.Contains(ids, t.ID) && len(t.Rules) > 0 {
			out = append(out, t.Rules)
		}
	}
	return out
}

// clusterPartitions: the partitions each cluster is in.
func (s *Server) clusterPartitions(ctx context.Context) map[string][]string {
	out := map[string][]string{}
	for p, cs := range s.partitionClusters(ctx) {
		for _, c := range cs {
			out[c] = append(out[c], p)
		}
	}
	return out
}

func partSet(names []string) map[string]bool {
	in := map[string]bool{}
	for _, n := range names {
		in[n] = true
	}
	return in
}

// needsOf: what dp's Pod asks beyond an ordinary one, and whether it
// mounts the shared home.
func needsOf(dp *devpodv1alpha1.DevPod) access.Needs {
	var n access.Needs
	if dp.Spec.Pod != nil {
		// what it mounts, with its cluster's variables filled in as its
		// controller will fill them
		spec := dp.Spec.Pod.Spec.DeepCopy()
		clusterenv.ExpandMounts(spec, clusterenv.Vars(dp.Annotations))
		n = access.NeedsOfPod(dp.Spec.Pod.Metadata.Annotations, spec)
	}
	n.Home = dp.Spec.Home != devpodv1alpha1.HomeNone
	return n
}

// needsOfRank: the same of a job's rank made from tmpl, with the job's
// (or its role's) say on the home, in the cluster whose variables are
// clusterVars (nil: the job declines them).
func needsOfRank(tmpl *devpodv1alpha1.PodWorkloadSpec, home string, clusterVars []corev1.EnvVar) access.Needs {
	spec := tmpl.Spec.DeepCopy()
	clusterenv.ExpandMounts(spec, clusterenv.Vars(map[string]string{clusterenv.VarsAnnotation: clusterenv.Annotation(clusterVars)}))
	n := access.NeedsOfPod(tmpl.Metadata.Annotations, spec)
	n.Home = home != devpodv1alpha1.HomeNone
	return n
}

// errTokenRules: a request bound by a token's rules asked for what such
// a request never does.
func errTokenRules(what string) *serverErr {
	return &serverErr{http.StatusForbidden, "TOKEN_RULES", "a token with rules " + what, nil}
}

// boundMayChange: a session bound by a token's rules changes, and opens
// shells or runs commands in, only what that token made — anything else
// of its owner's would do for it what its rules keep it from (its
// command, or dp inside it, acts as the owner unbound).
func boundMayChange(sess Session, o metav1.Object, what string) *serverErr {
	if sess.Bound == "" || boundOf(o) == sess.Bound {
		return nil
	}
	return errTokenRules(fmt.Sprintf("may %s only what it made itself", what))
}

// boundMark: what a session bound by a token's rules stamps on what it
// makes (nil: none) — the token whose rules bind it, and what it may
// change later (boundMayChange).
func boundMark(sess Session) map[string]string {
	if sess.Bound == "" {
		return nil
	}
	return map[string]string{devpodv1alpha1.BoundTokenAnnotation: sess.Bound}
}

// boundRefused: the endpoints no bound session reaches — those that
// would hand it its owner's whole account.
func boundRefused(pattern string) bool {
	_, path, _ := strings.Cut(pattern, " ")
	return strings.HasPrefix(path, "/api/me/tokens") || strings.HasPrefix(path, "/api/admin/") ||
		pattern == "PUT /api/me/pubkeys" || pattern == "PUT /api/me/password"
}

// recorder keeps a response's status for the record of a token's
// requests; it is the writer every handler is given.
type recorder struct {
	http.ResponseWriter
	status int
	info   *reqInfo
	began  time.Time // when its answer began (zero: not yet)
}

// begin notes when the answer began.
func (r *recorder) begin() {
	if r.began.IsZero() {
		r.began = time.Now()
	}
}

func (r *recorder) WriteHeader(code int) {
	r.begin()
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	r.begin()
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

func (r *recorder) Flush() {
	r.begin()
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	r.begin()
	if r.status == 0 {
		r.status = http.StatusSwitchingProtocols
	}
	return h.Hijack()
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
