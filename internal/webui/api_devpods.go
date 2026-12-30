// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/agent"
	"github.com/mrhaoxx/devpod/internal/gatewaycli"
	"github.com/mrhaoxx/devpod/internal/gpures"
	"github.com/mrhaoxx/devpod/internal/render"
	"github.com/mrhaoxx/devpod/internal/webui/clusters"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
	"github.com/mrhaoxx/devpod/internal/webui/ws"
)

// Server carries the webui backend's dependencies. Handlers run the
// fixed sequence: session → ownership → (mutations) quota → execute
// under the webui ServiceAccount.
type Server struct {
	// events: the record of what was done, on its way to the audit store
	// (events.go); eventRetry how often what it did not take is tried
	// again (0: 10 s)
	events eventWriter
	// the scheduler's simulation of each cluster, made at most every simTTL
	simMu          sync.Mutex
	sims           map[string]simCached
	simTTLOverride time.Duration // tests: another age
	// schedNodeFix (tests): a node as a kubelet would have it (envtest's
	// have none: never Ready, no pods allocatable)
	schedNodeFix func(*corev1.Node) *corev1.Node
	// LocalConfig reaches the console's own cluster (a console of one
	// cluster): the scheduler's view of it reads every Pod through it.
	LocalConfig *rest.Config
	tokenReads  tokenReads
	eventRetry  time.Duration
	// homeUnread: the clusters whose home volumes could not be read, said
	// once each
	homeUnread sync.Map
	// closedSaid: the machines (cluster/node) whose closing is recorded
	// while their stamp is still on — taken off, the closing is over
	closedSaid sync.Map
	// nudge: a round asked for soon (a start waits in line); made once
	nudge     chan struct{}
	nudgeOnce sync.Once
	// changes: the signal that something the queue's pages read changed
	// (changes.go); made on first use
	changes     *changeBus
	changesOnce sync.Once
	// inner: the console's routes as a topic's own request reaches them
	// (api_ws.go); built once
	inner     http.Handler
	innerOnce sync.Once
	// topicSeen, in tests: told what each job list request says of being
	// a topic's
	topicSeen func(string)
	// jobStoreMemos: what the audit store said of the ended jobs, kept a
	// few seconds for the jobs topic (api_jobs_list.go)
	jobStoreMemos     sync.Map
	jobStoreMemoSwept atomic.Int64
	// wsOptions, in tests: may change what a socket is served with
	wsOptions func(*ws.Options)

	Client client.Client // cached manager client
	Reader client.Reader // uncached APIReader: events, live Pod readback
	// accessLogged: the access rules' problems logged already (once each)
	accessLogged sync.Map
	Cache        cache.Cache // informers for the SSE watch
	NS           string      // devpods namespace
	Sessions     *SessionManager
	OIDC         *OIDC // when set, how people sign in: the other methods prove who owns an account, and a password signs an admin in
	DefaultQuota devpodv1alpha1.UserQuota
	KoreEnabled  bool
	Origin       string // allowed Origin for mutating requests

	// Clusters, when set, makes this the console of other clusters: their
	// agents connect here. Nil: the console of the cluster it runs in.
	Clusters *clusters.Registry
	// clusterObjects: tests only — read Cluster objects without a registry.
	clusterObjects bool
	// waitViews: each cluster's planner view as a waiting job's picture
	// reads it (cachedView), for a few seconds
	waitViews sync.Map
	// DPDir: where the dp program is, one <os>-<arch>/dp each, served at
	// /dp/download/<os>/<arch> ("": none)
	DPDir string
	// GatewayLinks: connections the gateways of several clusters keep to
	// this console, for watching and ending sessions they hold.
	GatewayLinks *GatewayLinks
	// gatewaysSeen: when each gateway's status was last written.
	gatewaysSeen map[string]time.Time
	// CLIKey lets the SSH gateway act for a user it authenticated (the
	// CLI over SSH); empty = off.
	CLIKey []byte
	// CLI is the DevPod CLI, run here for the gateways (cli_ssh.go); nil
	// leaves it to gateways that still run it themselves.
	CLI *gatewaycli.Server
	// IngestKey: the telemetry key, of which each DevPod's dp credential is
	// made (wire.DPToken); nil: dp is off.
	IngestKey []byte
	// CLIUser is the CLI's SSH login name (the gateways' --cli-user), told
	// to the page to show how to reach it; "" = not told.
	CLIUser string
	// CLILoopbackKey is what the console's own CLI calls its API with,
	// heard from loopback only; made at start, never kept.
	CLILoopbackKey []byte
	cliHostOnce    sync.Once
	cliHostKey     ssh.Signer
	cliHostErr     error
	// Reservations: node reservation rules; nil = off.
	Reservations *ReservationRules
	// Modes: the reservation modes enabled besides the built-in one (nil:
	// none); DefaultMode: the mode of a cluster that names none ("": the
	// built-in one). See modes.go.
	Modes       *reservemode.Registry
	DefaultMode string
	// LeaseNamespace: where modes keep their Leases ("": NS).
	LeaseNamespace string
	modeMu         sync.Mutex
	modeSet        atomic.Pointer[modeSet] // the console's modes, started
	modeLeads      atomic.Pointer[func() bool]
	// Queue: the job queue's rules; nil turns the queue off.
	Queue *QueueRules
	// PodLogs reads a Pod's log in a cluster ("" the console's own): job
	// ranks' output, shown live and kept when a job ends.
	PodLogs func(ctx context.Context, cluster, ns, pod, container string, follow bool) (io.ReadCloser, error)
	// PodAttach attaches to a job's rank (job_attach.go); nil: no attaching.
	PodAttach PodAttacher
	// clearMarked: clusters where this replica has marked DevPods to be
	// cleared (visited until none is); clearSwept: every cluster with
	// reservations has been visited once since it started
	clearMarked sync.Map
	clearSwept  atomic.Bool
	sweepOwed   atomic.Bool // a round not knowing every cluster's rows owes the full sweep (settleSweep)
	// queueCleaning: ended jobs whose output is being kept and ranks
	// deleted, in the background (by id)
	queueCleaning sync.Map
	// queueBeforeStarts: tests' hook, after a round's plan, before starts
	queueBeforeStarts func()
	// ctrlWord: this cluster's controller's word (devpod-controller), as
	// last read (at ctrlWordAt) — a console of one cluster
	// otherUsage: what workloads that are not DevPods hold on each machine
	// of a cluster (nil: its agent's word; tests set it)
	otherUsage func(cluster string) map[string]agent.NodeUsage
	ctrlWordMu sync.Mutex
	ctrlWord   *corev1.ConfigMap
	ctrlWordAt time.Time
	// Snapshots: saving a DevPod as an image; nil = off.
	Snapshots *Snapshots
	// HTTPProxy: DevPod ports published through the gateway; nil = off.
	HTTPProxy *HTTPProxy

	// PubkeySelfService gates the pubkey management surface. Disable
	// on deployments where LDAP (not the User CRD) owns SSH keys.
	PubkeySelfService bool
	// SSHHost/SSHPort are advertised to the frontend so it can render
	// copy-pastable `ssh [-p port] user+pod@host` command lines.
	SSHHost string
	// ClusterEnv: in a console of one cluster, the cluster's environment
	// (a console of several keeps each cluster's with its Cluster object)
	ClusterEnv []corev1.EnvVar
	SSHPort    int
	// SSHLoginSuffix, when set, is appended to the login as
	// "<owner>+<pod>+<suffix>" (e.g. a proxy/routing token). Empty =
	// the plain "<owner>+<pod>" form.
	SSHLoginSuffix string
	// ExposeNodeLabels: node labels shown in the node views (GET
	// /api/nodes, the live node data) besides the built-in ones — a key,
	// or a prefix ending in * (* alone: every label).
	ExposeNodeLabels []string

	// PasswordAuth enables the built-in username+password login path.
	PasswordAuth bool
	// LDAPAuth, when set, signs in users with their password in the
	// LDAP directory (the one the gateway takes SSH keys from). It needs
	// no User object.
	LDAPAuth PasswordChecker
	// PasswordMinLength gates password create/reset/change.
	PasswordMinLength int
	// Admins is the --admins username allowlist; effective admin also
	// includes User.spec.admin (kubectl-managed).
	Admins map[string]bool
	// SecureCookies sets the Secure attribute on session cookies (https
	// deployments true; plain-http dev/e2e false).
	SecureCookies bool

	// Audit holds the audit store backends; nil disables every audit
	// endpoint and hides the audit UI.
	Audit *AuditDeps
	// GatewayConfigName is the GatewayConfig whose audit policy is the
	// cluster default ("" = "default").
	GatewayConfigName string

	// Live is the phase-2 live telemetry layer; nil hides it.
	Live *LiveDeps
	// LiveSessions relays live session views from the gateways (audit
	// spec §16); nil disables live viewing.
	LiveSessions *LiveSessions

	// Webshell bridges browser terminals to the SSH gateway; nil turns
	// the web terminal off.
	Webshell *Webshell
	// Exec runs a command in a DevPod through the gateway (api_exec.go);
	// nil: the web terminal's way (Webshell), or none without it.
	Exec ExecRunner
	// ExecPerUser: such commands one person runs at once (0: 16).
	ExecPerUser int
	execMu      sync.Mutex
	execs       map[string]int

	// logins slows down the guessing of passwords (login_guard.go).
	logins loginGuard
}

type apiBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Detail  any    `json:"detail,omitempty"`
}

func (s *Server) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) writeErr(w http.ResponseWriter, status int, code, msg string, detail any) {
	if rec, ok := w.(*recorder); ok && rec.info != nil {
		rec.info.mu.Lock()
		rec.info.code = code
		rec.info.mu.Unlock()
	}
	s.writeJSON(w, status, apiBody{Code: code, Message: msg, Detail: detail})
}

// sessionFrom authenticates the request; on failure it has already
// written the 401.
func (s *Server) sessionFrom(w http.ResponseWriter, r *http.Request) (Session, bool) {
	if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		sess, ok := s.bearerSession(w, r, bearer)
		if ok {
			noteSession(r.Context(), sess)
			if sess.Bound != "" && boundRefused(r.Pattern) {
				e := errTokenRules("does not manage its owner's account")
				s.writeErr(w, e.status, e.Code, e.Message, nil)
				return Session{}, false
			}
		}
		return sess, ok
	}
	c, err := r.Cookie(SessionCookie)
	if err != nil {
		s.writeErr(w, http.StatusUnauthorized, "UNAUTHORIZED", "not logged in", nil)
		return Session{}, false
	}
	sess, err := s.Sessions.Verify(c.Value, time.Now())
	if err != nil {
		s.writeErr(w, http.StatusUnauthorized, "UNAUTHORIZED", err.Error(), nil)
		return Session{}, false
	}
	if sess, err = s.refreshSession(r.Context(), sess); err != nil {
		s.writeErr(w, http.StatusUnauthorized, "UNAUTHORIZED", err.Error(), nil)
		return Session{}, false
	}
	return sess, true
}

// refreshSession brings a signed-in session up to date with the User
// object, on every request. Whether they are an admin is its say (and
// --admins'), not what it was at sign-in — unless there is no object to
// say so (one of the directory who never got one), when the sign-in's
// stands. A password user whose object is gone has been deleted: their
// password went with it, and so does the session.
func (s *Server) refreshSession(ctx context.Context, sess Session) (Session, error) {
	if sess.Src == SignedInWithOIDC {
		if s.OIDC == nil {
			return Session{}, errors.New("login method changed")
		}
		u, ok := s.boundUser(ctx, sess)
		if !ok {
			return Session{}, errors.New("this sign-in's account binding no longer stands")
		}
		sess.Admin = s.adminFor(sess.User, u)
		return sess, nil
	}
	// Where sign-in is by an OIDC provider, a password's session is an
	// admin's alone, and for as long as they are one.
	if s.OIDC != nil && sess.Src != SignedInWithPassword && sess.Src != SignedInWithLDAP {
		return Session{}, errors.New("login method changed")
	}
	sess, err := s.refreshFromUser(ctx, sess)
	if err == nil && s.OIDC != nil && !sess.Admin {
		return Session{}, errors.New("only admins sign in with a password here")
	}
	return sess, err
}

func (s *Server) refreshFromUser(ctx context.Context, sess Session) (Session, error) {
	var u devpodv1alpha1.User
	err := s.Client.Get(ctx, types.NamespacedName{Name: sess.User}, &u)
	switch {
	case apierrors.IsNotFound(err):
		if sess.Src == SignedInWithPassword {
			return Session{}, errors.New("this account no longer exists")
		}
		return sess, nil
	case err != nil:
		return sess, nil // cannot tell now: as at sign-in
	}
	sess.Admin = s.adminFor(sess.User, &u)
	return sess, nil
}

// devPods lists DevPods of the request's clusters — its one cluster, or
// every cluster when it named none: owner's, or everyone's when owner is
// empty. By cluster, then name.
// sharedWanted: the request asks for the DevPods the caller is a
// collaborator of besides their own (?shared=1: the web's 我的 DevPod).
// Without it a list of mine is mine alone — what scripts and the SSH CLI
// act on.
func sharedWanted(r *http.Request) bool {
	v := r.URL.Query().Get("shared")
	return v == "1" || v == "true"
}

// mineOrShared: dp is user's, or — shared counting — shared with them.
func mineOrShared(dp *devpodv1alpha1.DevPod, user string, shared bool) bool {
	return dp.Spec.Owner == user || (shared && slices.Contains(dp.Spec.Collaborators, user))
}

func (s *Server) devPods(r *http.Request, owner string) ([]InCluster, error) {
	var out []InCluster
	for _, cc := range s.ks(r) {
		var list devpodv1alpha1.DevPodList
		if err := cc.Client.List(r.Context(), &list, client.InNamespace(s.NS)); err != nil {
			return nil, err
		}
		sort.Slice(list.Items, func(i, j int) bool { return list.Items[i].Name < list.Items[j].Name })
		for _, dp := range list.Items {
			if owner == "" || dp.Spec.Owner == owner {
				out = append(out, InCluster{DevPod: dp, Cluster: cc.Name})
			}
		}
	}
	return out, nil
}

// key is where a list keyed by DevPod puts this one: <cluster>/<name> in
// a console of several clusters (a name can be in two), the name alone
// otherwise.
func (d InCluster) key(s *Server) string {
	if s.Clusters == nil || d.Cluster == "" {
		return d.Name
	}
	return d.Cluster + "/" + d.Name
}

func plainDevPods(in []InCluster, err error) ([]devpodv1alpha1.DevPod, error) {
	if err != nil {
		return nil, err
	}
	var out []devpodv1alpha1.DevPod
	for i := range in {
		out = append(out, in[i].DevPod)
	}
	return out, nil
}

// ownedDevPods lists owner's DevPods in the request's clusters.
func (s *Server) ownedDevPods(r *http.Request, owner string) ([]devpodv1alpha1.DevPod, error) {
	return plainDevPods(s.devPods(r, owner))
}

// getOwned fetches one DevPod and enforces ownership. Non-owners get
// 404 (not 403) to avoid existence leaks. In a console of several
// clusters it also settles which cluster the request is about.
func (s *Server) getOwned(w http.ResponseWriter, r *http.Request, sess Session, name string) (*devpodv1alpha1.DevPod, bool) {
	return s.findDevPod(w, r, sess, name)
}

// koreErr enforces the stamping invariant for non-admins: no
// kore.zjusct.io/* annotations anywhere in the submitted object.
func koreErr(sess Session, dp *devpodv1alpha1.DevPod) *serverErr {
	if sess.Admin {
		return nil
	}
	offending := KoreAnnotationKeys(dp.Annotations)
	if dp.Spec.Pod != nil {
		offending = append(offending, KoreAnnotationKeys(dp.Spec.Pod.Metadata.Annotations)...)
	}
	if len(offending) > 0 {
		return &serverErr{http.StatusForbidden, "KORE_ANNOTATIONS_FORBIDDEN",
			"CPU-binding annotations can only come from a template (pick one via templateRef)", offending}
	}
	return nil
}

// quotaErrFor runs the quota gate for proposed. exclude names a DevPod
// to leave out of "existing" (the one being updated); pending are
// DevPods about to be created with proposed: counted as existing.
func (s *Server) quotaErrFor(r *http.Request, sess Session, proposed *devpodv1alpha1.DevPod, exclude string, pending ...*devpodv1alpha1.DevPod) *serverErr {
	if sess.Admin {
		return nil
	}
	cc := s.k(r) // a quota is a cluster's: the DevPods counted are that cluster's
	var u devpodv1alpha1.User
	userPtr := &u
	if err := s.Client.Get(r.Context(), types.NamespacedName{Name: sess.User}, &u); err != nil {
		userPtr = nil // no User CR: defaults apply
	}
	owned, err := s.ownedDevPods(r, sess.User)
	if err != nil {
		return &serverErr{http.StatusInternalServerError, "INTERNAL", err.Error(), nil}
	}
	var existing []devpodv1alpha1.DevPod
	for _, dp := range owned {
		if dp.Name != exclude {
			existing = append(existing, dp)
		}
	}
	for _, dp := range pending {
		existing = append(existing, *dp)
	}
	detached, err := s.keptHomes(r.Context(), cc, sess.User, owned, append([]*devpodv1alpha1.DevPod{proposed}, pending...))
	if err != nil {
		return &serverErr{http.StatusInternalServerError, "INTERNAL", err.Error(), nil}
	}
	if qErr := CheckQuotaDetached(EffectiveQuota(userPtr, cc.Name, s.clusterQuota(r.Context(), cc)), existing, proposed, detached); qErr != nil {
		return &serverErr{http.StatusConflict, "QUOTA_EXCEEDED", qErr.Error(), qErr.Violations}
	}
	return nil
}

// keptHomes: the storage of user's home disks in cc that no DevPod of
// theirs has — kept after their DevPods were deleted (a home survives
// its DevPod) — but for those a DevPod about to be (taking) has: making
// a DevPod of that name again takes its disk back.
func (s *Server) keptHomes(ctx context.Context, cc *clusters.ClusterClients, user string, owned []devpodv1alpha1.DevPod, taking []*devpodv1alpha1.DevPod) (resource.Quantity, error) {
	var sum resource.Quantity
	var pvcs corev1.PersistentVolumeClaimList
	if err := cc.Reader.List(ctx, &pvcs, client.InNamespace(s.NS), client.MatchingLabels{render.LabelOwner: user}); err != nil {
		return sum, err
	}
	has := map[string]bool{}
	for i := range owned {
		has[render.HomePVCName(&owned[i])] = true
	}
	for _, dp := range taking {
		if dp != nil {
			has[render.HomePVCName(dp)] = true
		}
	}
	for _, pvc := range pvcs.Items {
		if has[pvc.Name] || !pvc.DeletionTimestamp.IsZero() {
			continue
		}
		size := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
		if c, ok := pvc.Status.Capacity[corev1.ResourceStorage]; ok && c.Cmp(size) > 0 {
			size = c
		}
		sum.Add(size)
	}
	return sum, nil
}

// CreateRequest is the POST /api/devpods body. Either YAML (raw
// DevPod manifest) or the structured fields; TemplateRef composes
// with both (preset templates require no pod, overlays require one).
type CreateRequest struct {
	Name        string                          `json:"name,omitempty"` // suffix; full name = "<owner>-<name>"
	YAML        string                          `json:"yaml,omitempty"`
	Image       string                          `json:"image,omitempty"`
	CPU         string                          `json:"cpu,omitempty"`
	Memory      string                          `json:"memory,omitempty"`
	Shell       string                          `json:"shell,omitempty"`
	Persistence *devpodv1alpha1.PersistenceSpec `json:"persistence,omitempty"`
	GPU         string                          `json:"gpu,omitempty"` // how many GPUs
	// GPUType says which kind (a type's resource or label, see
	// gpures); "" is the default type. GPUs gives several kinds at
	// once: kind → how many.
	GPUType       string            `json:"gpuType,omitempty"`
	GPUs          map[string]string `json:"gpus,omitempty"`
	Collaborators []string          `json:"collaborators,omitempty"`
	// Node pins the DevPod to a node (form path; YAML sets the hostname
	// node selector itself). Refused while someone else holds the node.
	Node string `json:"node,omitempty"`
	// ClusterEnv: "none" declines the cluster's environment (form path;
	// YAML says spec.clusterEnv itself).
	ClusterEnv string `json:"clusterEnv,omitempty"`
}

// listScope reads ?scope=mine|all; all is for admins (the console's
// 全部 DevPod table, UI spec §5.1).
func (s *Server) listScope(w http.ResponseWriter, r *http.Request, sess Session) (all bool, ok bool) {
	switch r.URL.Query().Get("scope") {
	case "", "mine":
		return false, true
	case "all":
		if !sess.Admin {
			s.writeErr(w, http.StatusForbidden, "FORBIDDEN", "admin only", nil)
			return false, false
		}
		return true, true
	default:
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "scope must be mine or all", nil)
		return false, false
	}
}

// allDevPods lists every DevPod of the request's clusters.
func (s *Server) allDevPods(r *http.Request) ([]devpodv1alpha1.DevPod, error) {
	return plainDevPods(s.devPods(r, ""))
}

func (s *Server) handleListDevPods(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	all, ok := s.listScope(w, r, sess)
	if !ok {
		return
	}
	owner := sess.User
	shared := !all && sharedWanted(r)
	if all || shared {
		owner = ""
	}
	items, err := s.devPods(r, owner)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	if shared {
		items = slices.DeleteFunc(items, func(dp InCluster) bool { return !mineOrShared(&dp.DevPod, sess.User, true) })
	}
	if sess.Token != nil && len(sess.Token.DevPods) > 0 { // a token limited to some DevPods sees only those
		items = slices.DeleteFunc(items, func(dp InCluster) bool { return !sess.AllowsDevPod(dp.Name) })
	}
	if items == nil {
		items = []InCluster{}
	}
	// another's (shared with me): not the machines I may not know of
	sees, hidden := s.nodeSight(r.Context(), sess), s.nodeHidden(r.Context(), sess)
	var others []int
	for i := range items {
		if it := &items[i]; it.Spec.Owner != sess.User && !sess.Admin {
			it.DevPod = *sharedView(&it.DevPod, func(n string) bool { return sees(it.Cluster, n) }, func(w string) bool { return hidden(it.Cluster, w) })
			others = append(others, i)
		}
	}
	pods := s.podInfos(r.Context(), items)
	for _, i := range others {
		key := items[i].Name
		if items[i].Cluster != "" {
			key = items[i].Cluster + "/" + key
		}
		if p, ok := pods[key]; ok && p.Node != "" && !sees(items[i].Cluster, p.Node) {
			p.Node = ""
			pods[key] = p
		}
	}
	out := map[string]any{"items": items, "pods": pods}
	if stale := s.staleOf(w, s.ks(r)); stale != nil {
		out["stale"] = stale // cluster → since when its rows are the last known state
	}
	s.writeJSON(w, http.StatusOK, out)
}

// BindingInfo is the Kore readback shown on the detail page: desired
// (pool/pool-size from the stamped annotations) + actual (allocated
// cpuset / reserved NUMA written back by Kore onto the live Pod).
type BindingInfo struct {
	AllocatedCpuset string `json:"allocatedCpuset,omitempty"`
	ReservedNUMA    string `json:"reservedNuma,omitempty"`
	Pool            string `json:"pool,omitempty"`
	PoolSize        string `json:"poolSize,omitempty"`
}

type DevPodDetail struct {
	DevPod  devpodv1alpha1.DevPod `json:"devpod"`
	Cluster string                `json:"cluster,omitempty"`
	Binding *BindingInfo          `json:"binding,omitempty"`
	Pod     *PodInfo              `json:"pod,omitempty"`
	// ConfigOutdated: the config it came from has changed since (only
	// when the caller may see that config).
	ConfigOutdated *bool `json:"configOutdated,omitempty"`
}

func (s *Server) bindingInfo(r *http.Request, dp *devpodv1alpha1.DevPod) *BindingInfo {
	if !s.KoreEnabled || dp.Spec.Pod == nil {
		return nil
	}
	desired := dp.Spec.Pod.Metadata.Annotations
	if len(KoreAnnotationKeys(desired)) == 0 {
		return nil // unbound DevPod: no panel
	}
	info := &BindingInfo{
		Pool:     desired[KorePrefix+"pool"],
		PoolSize: desired[KorePrefix+"pool-size"],
	}
	if ref := dp.Status.WorkloadRef; ref != nil && ref.Kind == "Pod" {
		var pod corev1.Pod
		if err := s.k(r).Reader.Get(r.Context(), types.NamespacedName{Name: ref.Name, Namespace: s.NS}, &pod); err == nil {
			info.AllocatedCpuset = pod.Annotations[KorePrefix+"allocated-cpuset"]
			info.ReservedNUMA = pod.Annotations[KorePrefix+"reserved-numa"]
		}
	}
	return info
}

func (s *Server) handleGetDevPod(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	dp, ok := s.getOwned(w, r, sess, r.PathValue("name"))
	if !ok {
		return
	}
	s.writeJSON(w, http.StatusOK, DevPodDetail{DevPod: *dp, Cluster: s.k(r).Name, Binding: s.bindingInfo(r, dp), Pod: s.podInfo(r.Context(), dp),
		ConfigOutdated: s.configOutdated(r.Context(), sess, dp)})
}

func (s *Server) handleCreateDevPod(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	var req CreateRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "malformed request body: "+err.Error(), nil)
		return
	}

	dp, apiErr := s.prepareDevPod(r, sess, req, nil)
	if apiErr != nil {
		s.writeErr(w, apiErr.status, apiErr.Code, apiErr.Message, apiErr.Detail)
		return
	}
	unlock, limitErr := s.holdShares(r.Context(), false, dp)
	defer unlock()
	if limitErr != nil {
		s.writeServerErr(w, limitErr)
		return
	}
	if err := s.k(r).Client.Create(r.Context(), dp); err != nil {
		// k8s Status errors (CEL rejections etc.) pass through verbatim.
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", rejected("create", err), err.Error())
		return
	}
	s.devPodEvent(r, sess, dp, "create", createSummary(dp))
	s.writeJSON(w, http.StatusCreated, dp)
}

// prepareDevPod is everything between a create request and the write:
// the DevPod it describes, with every rule applied — who may own it,
// the stamping and Secret guards, the template, limits, the node choice
// and the quota. pending are DevPods accepted earlier in the same batch
// and not yet created: they count toward the quota.
func (s *Server) prepareDevPod(r *http.Request, sess Session, req CreateRequest, pending []*devpodv1alpha1.DevPod) (*devpodv1alpha1.DevPod, *serverErr) {
	dp, apiErr := s.buildDevPod(sess, req)
	if apiErr != nil {
		return nil, apiErr
	}
	dropConsoleMarks(dp)
	s.markRulesAsWritten(r.Context(), dp)
	if sess.Bound != "" {
		// made with a token with rules: it stays inside them
		if dp.Annotations == nil {
			dp.Annotations = map[string]string{}
		}
		dp.Annotations[devpodv1alpha1.BoundTokenAnnotation] = sess.Bound
	}
	if apiErr := s.checkWriting(sess, dp); apiErr != nil {
		return nil, apiErr
	}
	if apiErr := s.quotaErrFor(r, sess, dp, "", pending...); apiErr != nil {
		return nil, apiErr
	}
	if req.Node != "" {
		if dp.Spec.Pod == nil {
			return nil, &serverErr{http.StatusBadRequest, "BAD_REQUEST", "only pod workloads can be pinned to a node", nil}
		}
		if dp.Spec.Pod.Spec.NodeSelector == nil {
			dp.Spec.Pod.Spec.NodeSelector = map[string]string{}
		}
		dp.Spec.Pod.Spec.NodeSelector[hostnameLabel] = req.Node
	}
	// spec.nodeName would bypass the scheduler and the node choice rule:
	// it becomes the same pin as a node picked in the form
	if dp.Spec.Pod != nil && dp.Spec.Pod.Spec.NodeName != "" {
		name := dp.Spec.Pod.Spec.NodeName
		if sel := dp.Spec.Pod.Spec.NodeSelector[hostnameLabel]; sel != "" && sel != name {
			return nil, &serverErr{http.StatusBadRequest, "BAD_REQUEST", fmt.Sprintf("nodeName %q and the %s node selector %q name different nodes", name, hostnameLabel, sel), nil}
		}
		if dp.Spec.Pod.Spec.NodeSelector == nil {
			dp.Spec.Pod.Spec.NodeSelector = map[string]string{}
		}
		dp.Spec.Pod.Spec.NodeSelector[hostnameLabel] = name
		dp.Spec.Pod.Spec.NodeName = ""
	}
	if node := pinnedNode(dp); node != "" {
		var n corev1.Node
		if err := s.k(r).Client.Get(r.Context(), types.NamespacedName{Name: node}, &n); err != nil || s.unseenNode(r.Context(), sess, node) {
			return nil, noSuchNode(node)
		}
	}
	// where it may run (the access rules): made running, it starts as any
	// start does — through the queue's line
	if dp.Spec.Running {
		queued, apiErr := s.admitStart(r.Context(), dp, 0, pending...)
		if apiErr != nil {
			return nil, apiErr
		}
		if !queued {
			if apiErr := s.placeDevPod(r.Context(), dp); apiErr != nil {
				return nil, apiErr
			}
		}
	} else if node := pinnedNode(dp); node != "" {
		if apiErr := s.nodeErr(boundCtx(r.Context(), dp), dp.Spec.Owner, node, false); apiErr != nil {
			return nil, apiErr
		}
	}
	return dp, nil
}

// checkWriting is what a person may write in a DevPod themselves: no
// Kore annotations unless an admin, nothing that reaches Secrets or a
// service account token, a pod (not a VM) unless an admin.
func (s *Server) checkWriting(sess Session, dp *devpodv1alpha1.DevPod) *serverErr {
	if apiErr := jobFieldsErr(nil, dp); apiErr != nil {
		return apiErr
	}
	if apiErr := koreErr(sess, dp); apiErr != nil {
		return apiErr
	}
	if dp.Spec.Pod != nil {
		if apiErr := s.schedWritingErr(&dp.Spec.Pod.Spec, sess.Admin); apiErr != nil {
			return apiErr
		}
	}
	if sess.Admin {
		return nil
	}
	if dp.Spec.VM != nil {
		return &serverErr{http.StatusBadRequest, "BAD_REQUEST", "vm workloads cannot be metered for quota; admins only", nil}
	}
	if dp.Spec.Pod == nil {
		return &serverErr{http.StatusBadRequest, "BAD_REQUEST", "spec.pod is required", nil}
	}
	return guardUserPodSpec(&dp.Spec.Pod.Spec, sess.User)
}

// rejected is the message for something the API server refused: what was
// tried, and the server's reason — in the message, where a person sees
// it, not only in the detail. For a validation failure the reason is the
// rules that failed, without the server's packaging around them.
func rejected(what string, err error) string {
	reason := err.Error()
	var st apierrors.APIStatus
	if errors.As(err, &st) {
		status := st.Status()
		reason = status.Message
		if d := status.Details; d != nil && len(d.Causes) > 0 {
			var parts []string
			for _, c := range d.Causes {
				msg := c.Message
				// a rule on the whole object is reported as: Invalid value: "object": <the rule's message>
				for _, wrap := range []string{`Invalid value: "object": `, `Invalid value: "string": `, `Invalid value: "integer": `} {
					msg = strings.TrimPrefix(msg, wrap)
				}
				if c.Field != "" && c.Field != "<nil>" && !strings.Contains(msg, c.Field) {
					msg = c.Field + ": " + msg
				}
				if !slices.Contains(parts, msg) {
					parts = append(parts, msg)
				}
			}
			reason = strings.Join(parts, "; ")
		}
	}
	return what + " rejected: " + reason
}

type serverErr struct {
	status  int
	Code    string
	Message string
	Detail  any
}

// buildDevPod turns a CreateRequest into the pre-stamping DevPod.
func (s *Server) buildDevPod(sess Session, req CreateRequest) (*devpodv1alpha1.DevPod, *serverErr) {
	if req.YAML != "" {
		var dp devpodv1alpha1.DevPod
		if err := yaml.UnmarshalStrict([]byte(req.YAML), &dp); err != nil {
			return nil, &serverErr{http.StatusBadRequest, "BAD_REQUEST", "invalid YAML: " + err.Error(), nil}
		}
		dp.Namespace = s.NS
		if dp.Spec.Owner == "" {
			dp.Spec.Owner = sess.User
		}
		if !sess.Admin {
			if dp.Spec.Owner != sess.User {
				return nil, &serverErr{http.StatusForbidden, "FORBIDDEN", "owner must be yourself", nil}
			}
			if !strings.HasPrefix(dp.Name, sess.User+"-") {
				return nil, &serverErr{http.StatusBadRequest, "BAD_REQUEST",
					fmt.Sprintf("name must start with %q (budget: %d chars after the prefix)", sess.User+"-", NameBudget(sess.User)), nil}
			}
		}
		return &dp, nil
	}

	if req.Name == "" {
		return nil, &serverErr{http.StatusBadRequest, "BAD_REQUEST", "name is required", nil}
	}
	name := sess.User + "-" + req.Name
	if len(name) > MaxDevPodNameLen || !dns1123Label.MatchString(name) {
		return nil, &serverErr{http.StatusBadRequest, "BAD_REQUEST",
			fmt.Sprintf("name %q invalid or too long (max %d chars for the suffix)", name, NameBudget(sess.User)), nil}
	}
	dp := &devpodv1alpha1.DevPod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: s.NS},
		Spec: devpodv1alpha1.DevPodSpec{
			Owner:         sess.User,
			Running:       true,
			Shell:         req.Shell,
			ClusterEnv:    req.ClusterEnv,
			Persistence:   req.Persistence,
			Collaborators: req.Collaborators,
		},
	}
	if req.Image != "" { // absent for preset-template creates
		limits := corev1.ResourceList{}
		want, serr := gpuLimits(req.GPU, req.GPUType, req.GPUs)
		if serr != nil {
			return nil, serr
		}
		want[corev1.ResourceCPU], want[corev1.ResourceMemory] = req.CPU, req.Memory
		for res, val := range want {
			if err := setLimit(limits, res, val); err != nil {
				return nil, err
			}
		}
		dp.Spec.Pod = &devpodv1alpha1.PodWorkloadSpec{
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{
					Name:      "dev",
					Image:     req.Image,
					Resources: corev1.ResourceRequirements{Limits: limits},
				}},
			},
		}
	}
	return dp, nil
}

// gpuResource is the resource of the GPU type asked for ("": the default).
func gpuResource(kind string) (corev1.ResourceName, *serverErr) {
	res, ok := gpures.Resolve(kind)
	if !ok {
		var known []string
		for _, t := range gpures.Types() {
			known = append(known, t.Label+" ("+string(t.Resource)+")")
		}
		return "", &serverErr{http.StatusBadRequest, "BAD_REQUEST", fmt.Sprintf("unknown GPU type %q: %s", kind, strings.Join(known, ", ")), nil}
	}
	return res, nil
}

// gpuLimits is what a request asks of GPUs, by resource: n of kind (""
// for n: nothing asked that way), and each of several kinds.
func gpuLimits(n, kind string, several map[string]string) (map[corev1.ResourceName]string, *serverErr) {
	out := map[corev1.ResourceName]string{}
	if n != "" || kind != "" {
		res, err := gpuResource(kind)
		if err != nil {
			return nil, err
		}
		out[res] = n
	}
	for k, v := range several {
		res, err := gpuResource(k)
		if err != nil {
			return nil, err
		}
		out[res] = v
	}
	return out, nil
}

// setLimit parses val into limits[res]; "" (and "0" for the GPU) drops
// the limit.
func setLimit(limits corev1.ResourceList, res corev1.ResourceName, val string) *serverErr {
	if val == "" || (gpures.Is(res) && val == "0") {
		delete(limits, res)
		return nil
	}
	q, err := resource.ParseQuantity(val)
	if err != nil || q.Sign() < 0 {
		return &serverErr{http.StatusBadRequest, "BAD_REQUEST", fmt.Sprintf("invalid %s quantity %q", res, val), nil}
	}
	limits[res] = q
	return nil
}

// PatchRequest is the PATCH body: the running flag plus the editable
// fields of the edit drawer (UI spec §5.6). Absent fields stay as they
// are; persistence is immutable after creation.
type PatchRequest struct {
	Running *bool `json:"running,omitempty"`
	// Priority: with running true, the DevPod's priority in the queue's
	// line (at most the owner's cap; 0 when not given)
	Priority *int32  `json:"priority,omitempty"`
	Image    *string `json:"image,omitempty"`
	CPU      *string `json:"cpu,omitempty"`
	Memory   *string `json:"memory,omitempty"`
	GPU      *string `json:"gpu,omitempty"`
	GPUType  *string `json:"gpuType,omitempty"` // with GPU: which kind ("": the default)
	// GPUs sets several kinds at once (kind → how many, "0" for none).
	// A kind not named keeps what it has: a DevPod may have several.
	GPUs          map[string]string `json:"gpus,omitempty"`
	Shell         *string           `json:"shell,omitempty"`
	Collaborators *[]string         `json:"collaborators,omitempty"`
	// Node migrates the DevPod (admin only): it pins the Pod to that
	// node through a hostname node selector; "" leaves the choice to
	// the scheduler again.
	Node        *string                         `json:"node,omitempty"`
	Persistence *devpodv1alpha1.PersistenceSpec `json:"persistence,omitempty"`
}

// PatchResponse: Rebuild reports that a running DevPod's Pod is being
// recreated (its sessions drop).
type PatchResponse struct {
	DevPod  *devpodv1alpha1.DevPod `json:"devpod"`
	Rebuild bool                   `json:"rebuild"`
	// Queued: the start waits in the queue's line (the DevPod says where)
	Queued bool `json:"queued"`
}

func (req *PatchRequest) editsSpec() bool {
	return req.Image != nil || req.CPU != nil || req.Memory != nil || req.GPU != nil || len(req.GPUs) > 0
}

// applyEdits applies req's spec edits to dp.
func applyEdits(dp *devpodv1alpha1.DevPod, req *PatchRequest) *serverErr {
	if req.Persistence != nil && !equality.Semantic.DeepEqual(req.Persistence, dp.Spec.Persistence) {
		return &serverErr{http.StatusBadRequest, "IMMUTABLE", "persistence cannot change after creation", nil}
	}
	if req.Shell != nil {
		dp.Spec.Shell = *req.Shell
	}
	if req.Collaborators != nil {
		dp.Spec.Collaborators = *req.Collaborators
	}
	if !req.editsSpec() {
		return nil
	}
	if dp.Spec.Pod == nil {
		return &serverErr{http.StatusBadRequest, "BAD_REQUEST", "only pod workloads can be edited", nil}
	}
	name := targetContainerName(dp)
	var c *corev1.Container
	for i := range dp.Spec.Pod.Spec.Containers {
		if dp.Spec.Pod.Spec.Containers[i].Name == name {
			c = &dp.Spec.Pod.Spec.Containers[i]
		}
	}
	if c == nil {
		return &serverErr{http.StatusBadRequest, "BAD_REQUEST", fmt.Sprintf("target container %q not found", name), nil}
	}
	if req.Image != nil {
		if *req.Image == "" {
			return &serverErr{http.StatusBadRequest, "BAD_REQUEST", "image cannot be empty", nil}
		}
		c.Image = *req.Image
	}
	if c.Resources.Limits == nil {
		c.Resources.Limits = corev1.ResourceList{}
	}
	gpuN, gpuType := "", ""
	if req.GPU != nil {
		gpuN = *req.GPU
		if gpuN == "" {
			gpuN = "0" // asked for: none of that kind
		}
	}
	if req.GPUType != nil {
		gpuType = *req.GPUType
	}
	gpus, serr := gpuLimits(gpuN, gpuType, req.GPUs)
	if serr != nil {
		return serr
	}
	want := map[corev1.ResourceName]*string{corev1.ResourceCPU: req.CPU, corev1.ResourceMemory: req.Memory}
	for res, n := range gpus {
		want[res] = &n
	}
	for res, val := range want {
		if val == nil {
			continue
		}
		if err := setLimit(c.Resources.Limits, res, *val); err != nil {
			return err
		}
		// requests above the new limit would be rejected by the apiserver
		if q, ok := c.Resources.Requests[res]; ok {
			if lim, has := c.Resources.Limits[res]; !has || q.Cmp(lim) > 0 {
				delete(c.Resources.Requests, res)
			}
		}
	}
	return nil
}

func (s *Server) handlePatchDevPod(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	dp, ok := s.getOwned(w, r, sess, r.PathValue("name"))
	if !ok {
		return
	}
	var req PatchRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "malformed request body: "+err.Error(), nil)
		return
	}
	// The change is applied to the DevPod as the API server has it, not
	// the cached copy: that can trail a change made a moment ago, and
	// undoing such a change would look like nothing to do (answered 200,
	// nothing written).
	fresh := &devpodv1alpha1.DevPod{}
	if err := s.k(r).Reader.Get(r.Context(), client.ObjectKeyFromObject(dp), fresh); err != nil {
		if apierrors.IsNotFound(err) {
			s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "devpod not found", nil)
			return
		}
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	dp = fresh
	// On a version conflict (the controller's status writes) it is read
	// again and applied again.
	for attempt := 0; ; attempt++ {
		resp, apiErr := s.patchDevPod(r, sess, dp, &req)
		if apiErr == nil {
			s.writeJSON(w, http.StatusOK, resp)
			return
		}
		if apiErr.Code != "CONFLICT" || attempt >= 4 {
			s.writeErr(w, apiErr.status, apiErr.Code, apiErr.Message, apiErr.Detail)
			return
		}
		fresh := &devpodv1alpha1.DevPod{}
		if err := s.k(r).Reader.Get(r.Context(), client.ObjectKeyFromObject(dp), fresh); err != nil {
			s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
			return
		}
		dp = fresh
	}
}

// patchDevPod applies req to dp and writes it; a version conflict comes
// back as code CONFLICT.
func (s *Server) patchDevPod(r *http.Request, sess Session, dp *devpodv1alpha1.DevPod, req *PatchRequest) (PatchResponse, *serverErr) {
	before := dp.DeepCopy()
	dp = dp.DeepCopy()
	_, wasQueued := queuedAt(dp)
	if wasQueued && s.Queue == nil {
		clearQueued(dp) // the queue off: there is no line to be in
		wasQueued = false
	}
	if req.Running != nil {
		switch {
		case wasQueued && *req.Running && !dp.Spec.Running:
			// in line already: it keeps its place
		case wasQueued:
			// it leaves the line (one running with a mark left over: the
			// mark goes, and a stop stops it)
			clearQueued(dp)
			dp.Spec.Running = *req.Running
		default:
			dp.Spec.Running = *req.Running
		}
	}
	if before.Spec.Running && !dp.Spec.Running {
		if _, _, ok := autoPin(dp); ok {
			unpinAuto(dp) // the queue's pin lasts one run
		}
		delete(dp.Annotations, devpodv1alpha1.ExpectClearAnnotation) // nothing runs to be cleared
	}
	if req.editsSpec() || req.Shell != nil || req.Collaborators != nil || req.Node != nil {
		if e := boundMayChange(sess, dp, "change"); e != nil {
			return PatchResponse{}, e
		}
	}
	if sess.Token != nil {
		edits := req.editsSpec() || req.Shell != nil || req.Collaborators != nil || req.Node != nil
		if ((req.Running != nil || req.Priority != nil) && !sess.Token.has("devpods:power")) || (edits && !sess.Token.has("devpods:update")) {
			return PatchResponse{}, &serverErr{http.StatusForbidden, "SCOPE", "this token lacks the scope for this change (devpods:power to start / stop, devpods:update to edit)", nil}
		}
	}
	if apiErr := applyEdits(dp, req); apiErr != nil {
		return PatchResponse{}, apiErr
	}
	if req.Node != nil {
		if apiErr := s.applyNode(r, sess, dp, *req.Node); apiErr != nil {
			return PatchResponse{}, apiErr
		}
	}
	// waiting in line: its priority there (a start's is the start's, below)
	if starting := !before.Spec.Running && dp.Spec.Running; req.Priority != nil && !starting {
		if _, inLine := queuedAt(dp); !inLine {
			return PatchResponse{}, &serverErr{http.StatusConflict, "NOT_QUEUED", "only a DevPod waiting in line has a priority to change", nil}
		}
		if apiErr := s.priorityOK(r.Context(), sess, dp.Spec.Owner, s.resCluster(r.Context()), *req.Priority, queuePriority(dp)); apiErr != nil {
			return PatchResponse{}, apiErr
		}
		annotate(dp, devpodv1alpha1.QueuePriorityAnnotation, strconv.Itoa(int(*req.Priority)))
		s.nudgeQueue()
	}
	if equality.Semantic.DeepEqual(before.Spec, dp.Spec) && maps.Equal(before.Annotations, dp.Annotations) {
		return PatchResponse{DevPod: dp, Queued: wasQueued}, nil // no-op
	}
	queued, quotaJudged := false, false
	if !before.Spec.Running && dp.Spec.Running {
		// a start: through the queue's line (or placed at once, the queue
		// off); its quota is judged first, as a start's always was
		if dp.Spec.Pod != nil {
			if apiErr := s.quotaErrFor(r, sess, dp, dp.Name); apiErr != nil {
				return PatchResponse{}, apiErr
			}
			quotaJudged = true
		}
		var prio int32
		if req.Priority != nil {
			prio = *req.Priority
		}
		var apiErr *serverErr
		if queued, apiErr = s.admitStart(r.Context(), dp, prio); apiErr != nil {
			return PatchResponse{}, apiErr
		}
	}
	// edited while in line: held to what its start was held to (a machine
	// that could ever take it, leave to be on its pinned one)
	if _, inLine := queuedAt(dp); inLine && wasQueued && !equality.Semantic.DeepEqual(before.Spec.Pod, dp.Spec.Pod) {
		started := dp.DeepCopy()
		started.Spec.Running = true
		if _, apiErr := s.admitStart(r.Context(), started, 0); apiErr != nil {
			return PatchResponse{}, apiErr
		}
	}
	// where it may run (the access rules): when it starts, moves, or its
	// Pod is made anew; a stopped one moved only needs leave to be there
	if !queued {
		if apiErr := s.placeOnChange(r.Context(), before, dp); apiErr != nil {
			return PatchResponse{}, apiErr
		}
	}
	// waking, or resizing a running DevPod, re-enters the compute quota
	if dp.Spec.Running && (!before.Spec.Running || req.editsSpec()) && !quotaJudged {
		if apiErr := s.quotaErrFor(r, sess, dp, dp.Name); apiErr != nil {
			return PatchResponse{}, apiErr
		}
	}
	if dp.Spec.Running && (!before.Spec.Running || remakesPod(before, dp)) {
		unlock, limitErr := s.holdShares(r.Context(), false, dp)
		defer unlock()
		if limitErr != nil {
			return PatchResponse{}, limitErr
		}
	}
	// the Pod is recreated when its rendered spec changes while running
	rebuild := before.Spec.Running && dp.Spec.Running && remakesPod(before, dp)
	if err := s.k(r).Client.Update(r.Context(), dp); err != nil {
		if apierrors.IsConflict(err) {
			return PatchResponse{}, &serverErr{http.StatusConflict, "CONFLICT", "the DevPod changed meanwhile", err.Error()}
		}
		return PatchResponse{}, &serverErr{http.StatusBadRequest, "BAD_REQUEST", rejected("update", err), err.Error()}
	}
	for _, c := range devPodActions(before, dp) {
		s.devPodEvent(r, sess, dp, c.action, c.detail)
	}
	_, inLine := queuedAt(dp)
	return PatchResponse{DevPod: dp, Rebuild: rebuild, Queued: inLine}, nil
}

const hostnameLabel = "kubernetes.io/hostname"

// applyNode pins dp to node ("" unpins).
func (s *Server) applyNode(r *http.Request, sess Session, dp *devpodv1alpha1.DevPod, node string) *serverErr {
	if dp.Spec.Pod == nil {
		return &serverErr{http.StatusBadRequest, "BAD_REQUEST", "only pod workloads can be migrated", nil}
	}
	// a pin set by its user is theirs, the queue's (if it was) no more
	delete(dp.Annotations, devpodv1alpha1.AutoPinAnnotation)
	sel := dp.Spec.Pod.Spec.NodeSelector
	if node == "" {
		delete(sel, hostnameLabel)
		if len(sel) == 0 {
			dp.Spec.Pod.Spec.NodeSelector = nil
		}
		return nil
	}
	var n corev1.Node
	if err := s.k(r).Client.Get(r.Context(), types.NamespacedName{Name: node}, &n); err != nil || s.unseenNode(r.Context(), sess, node) {
		return noSuchNode(node)
	}
	if sel == nil {
		sel = map[string]string{}
		dp.Spec.Pod.Spec.NodeSelector = sel
	}
	sel[hostnameLabel] = node
	return nil
}

// handleRedeployDevPod serves POST /api/devpods/{name}/redeploy: it
// deletes the DevPod's Pod and the controller creates a fresh one (the
// home volume stays; SSH sessions drop).
func (s *Server) handleRedeployDevPod(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	dp, ok := s.getOwned(w, r, sess, r.PathValue("name"))
	if !ok {
		return
	}
	ref := dp.Status.WorkloadRef
	if !dp.Spec.Running || ref == nil || ref.Kind != "Pod" {
		s.writeErr(w, http.StatusConflict, "NOT_RUNNING", "the DevPod has no Pod to redeploy; start it instead", nil)
		return
	}
	// made anew: where it may run is decided again, as for a start
	placed := dp.DeepCopy()
	unlock, limitErr := s.holdShares(r.Context(), false, placed)
	defer unlock()
	if limitErr != nil {
		s.writeServerErr(w, limitErr)
		return
	}
	if apiErr := s.placeDevPod(r.Context(), placed); apiErr != nil {
		s.writeServerErr(w, apiErr)
		return
	}
	if !equality.Semantic.DeepEqual(placed.Spec, dp.Spec) || !maps.Equal(placed.Annotations, dp.Annotations) {
		if err := s.k(r).Client.Update(r.Context(), placed); err != nil {
			if apierrors.IsConflict(err) {
				s.writeErr(w, http.StatusConflict, "CONFLICT", "the DevPod changed meanwhile: reload and try again", nil)
				return
			}
			s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
			return
		}
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: ref.Name, Namespace: s.NS}}
	if err := s.k(r).Client.Delete(r.Context(), pod); err != nil && !apierrors.IsNotFound(err) {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	s.devPodEvent(r, sess, placed, "redeploy", devPodChanges(dp, placed, true))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDeleteDevPod(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	dp, ok := s.getOwned(w, r, sess, r.PathValue("name"))
	if !ok {
		return
	}
	if err := s.k(r).Client.Delete(r.Context(), dp); err != nil && !apierrors.IsNotFound(err) {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	s.devPodEvent(r, sess, dp, "delete", "")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDevPodEvents(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	dp, ok := s.getOwned(w, r, sess, r.PathValue("name"))
	if !ok {
		return
	}
	var events corev1.EventList
	if err := s.k(r).Reader.List(r.Context(), &events,
		client.InNamespace(s.NS),
		client.MatchingFields{"involvedObject.name": dp.Name}); err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	sort.Slice(events.Items, func(i, j int) bool {
		return events.Items[j].LastTimestamp.Before(&events.Items[i].LastTimestamp)
	})
	s.writeJSON(w, http.StatusOK, map[string]any{"items": events.Items})
}

// jobFieldsErr: dp (before it, old; nil for a new one) sets what makes a
// DevPod a queue job's rank — spec.job, the job and rank labels — which
// only the queue writes: a DevPod naming someone's job could otherwise
// pass for its rank. Kept as they were on an edit, they may stay.
func jobFieldsErr(old, dp *devpodv1alpha1.DevPod) *serverErr {
	var oldJob *devpodv1alpha1.DevPodJob
	var oldLabels map[string]string
	if old != nil {
		oldJob, oldLabels = old.Spec.Job, old.Labels
	}
	same := equality.Semantic.DeepEqual(oldJob, dp.Spec.Job)
	for _, k := range []string{jobLabel, rankLabel} {
		if dp.Labels[k] != oldLabels[k] {
			same = false
		}
	}
	if !same {
		return &serverErr{http.StatusForbidden, "JOB_FIELDS_FORBIDDEN", "spec.job and the devpod.io/job and devpod.io/rank labels are the queue's: submit a job instead", nil}
	}
	return nil
}
