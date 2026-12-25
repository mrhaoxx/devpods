// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

// Package reservemode is what a way of allocating reservable machines — a
// reservation mode — implements, and what the console gives it. Each mode
// is a package of its own: the built-in one every console has
// (reservemode/basic, the console's own reservations), and those enabled
// when the console starts (reservemode/credit). Each cluster uses exactly
// one mode (Cluster.spec.reservationMode, else the console's default).
//
// A mode reaches the console only through Host; the console reaches a mode
// only through Mode. Nothing here imports the console.
package reservemode

import (
	"context"
	"net/http"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/access"
)

// Annotation is put by the console on every row a mode returns, with the
// mode's name: the console hands the row back to that mode (End, Release).
const Annotation = "devpod.io/reservation-mode"

// ScopeAny: an APIRoute any token may call.
const ScopeAny = ""

// Session is who is asking: the user, whether an admin, and Via (non-empty
// when it is a token's or another program's request rather than a person's
// in the console).
type Session struct {
	User  string
	Admin bool
	Via   string
	// CalendarDetails includes the holder's display name and booking channel
	// on visible calendar rows for a personal access token or SSH CLI user.
	CalendarDetails bool
	// Ref is the console's own record of the caller (a token's limits
	// among it): a mode hands the Session back to Host untouched, and Host
	// judges by Ref.
	Ref any
}

// APIRoute is one route of a mode's API for the token table: the pattern
// ("GET /api/reservations/credit/account"), the scope a token needs and
// what it does.
type APIRoute struct{ Pattern, Scope, Summary string }

// Router is where a mode registers its HTTP handlers (Go 1.22 patterns);
// an *http.ServeMux is one.
type Router interface {
	HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request))
}

// Mode is one way of allocating reservable machines.
type Mode interface {
	// Name is the value of Cluster.spec.reservationMode that selects it:
	// a DNS label.
	Name() string
	// Start is called once on every console replica before it serves:
	// informers, background loops (work for one replica only asks
	// h.Leads()). An error stops the console.
	Start(ctx context.Context, h Host) error
	// Routes registers its API, under /api/reservations/<name>/ and
	// /api/admin/reservations/<name>/.
	Routes(r Router)
	// APIRoutes lists those routes for the token table.
	APIRoutes() []APIRoute

	// Live: the mode's rows of every cluster not yet ended — ended ones
	// may be among them; the console keeps those of the clusters in this
	// mode and judges each. Read once per request or round; an error means
	// "not known now" and every caller fails closed (no permit, no end
	// carried out).
	Live(ctx context.Context) ([]v1alpha1.NodeReservation, error)
	// Calendar: the rows of clusters that overlap [from, to), for the
	// timeline viewer looks at (rows the mode keeps private to their
	// holder may be left out; more may be given — the console filters).
	Calendar(ctx context.Context, clusters []string, from, to time.Time, viewer string) ([]v1alpha1.NodeReservation, error)
	// Mine: user's own rows of every cluster, as just written (a page
	// right after a booking must show it).
	Mine(ctx context.Context, user string) ([]v1alpha1.NodeReservation, error)
	// Decorate: the mode's own fields of row's view for sess, merged into
	// the console's view of it (nil: none).
	Decorate(ctx context.Context, row *v1alpha1.NodeReservation, sess Session) map[string]any
	// LimitsInteractive: whether its bookings cap interactive DevPods on
	// the machine by the share they hold (false: a booking is a permit
	// only). Queue jobs yield to every row whatever this says.
	LimitsInteractive() bool

	// EndRound wraps the console's end round for this mode's rows of
	// cluster: rows are what the round read; the mode takes what it needs
	// (a lock), may read its rows afresh, and calls round with the rows to
	// judge; the console then re-checks each row (over? another booking
	// still covers the holder?), hibernates, and calls End — all inside
	// round.
	EndRound(ctx context.Context, cluster string, rows []v1alpha1.NodeReservation, round func(ctx context.Context, fresh []v1alpha1.NodeReservation)) error
	// End records that row's end was carried out (done) or partly
	// (hibernated so far), inside EndRound.
	End(ctx context.Context, row *v1alpha1.NodeReservation, hibernated []string, done bool) error
	// Cleared records that row's start cleared names (DevPods hibernated
	// to make it room) — for a mode whose rows cap interactive DevPods.
	Cleared(ctx context.Context, row *v1alpha1.NodeReservation, names []string) error
	// Release cancels row now (its machine closed for reservations, or
	// an admin's action), by whom.
	Release(ctx context.Context, row *v1alpha1.NodeReservation, by string) error
	// Round is called once per enforcement round on the replica that
	// carries reservations out, after the round's ends and clearing, its
	// ctx bounded by the round: expired are the mode's rows over for
	// KeptFor (ended or not) as the round read them, which the console
	// leaves to it (no end of theirs is carried out late); and the mode's
	// own upkeep (archives, grants).
	Round(ctx context.Context, expired []v1alpha1.NodeReservation)
	// ListFields: what the mode adds to the timeline's answer (GET
	// /api/reservations) of clusters, the ones in it that the caller is
	// shown: key → value.
	ListFields(ctx context.Context, clusters []ListCluster) map[string]any
	// Switch runs apply — the write that moves cluster into or out of
	// this mode — as the mode needs it run (a lock around it).
	Switch(ctx context.Context, cluster string, apply func(ctx context.Context) error) error
}

// ListCluster is a cluster of a timeline: its name, as rows say it, and
// its label, as the answer says it.
type ListCluster struct{ Name, Label string }

// Cached is a Mode whose Live is read from a cache: what admits a DevPod
// or job of a user then adds the user's own rows read through Mine, so a
// booking just made is a permit at once.
type Cached interface {
	LiveCached() bool
}

// Host is what the console gives a mode.
type Host interface {
	// Now is the console's clock (Rules' when reservations are on).
	Now() time.Time
	// Client reads the console's cluster through the cache and writes;
	// Reader reads it from the API server; Cache gives informers.
	Client() client.Client
	Reader() client.Reader
	Cache() cache.Cache
	// LeaseNamespace is where a mode keeps its Leases.
	LeaseNamespace() string
	// Leads: whether this replica is the one that carries reservations out.
	Leads() bool
	// Rules are the console's reservation rules (nil: reservations are
	// off). Partial: whether reservations of cluster may be of part of a
	// machine.
	Rules() *Rules
	Partial(ctx context.Context, cluster string) bool
	// Notify tells live pages that reservations changed.
	Notify()
	// Sign signs payload with the console's session key (a quote id).
	Sign(payload string) string

	// Session is the caller of r (false: the answer is written already);
	// RequireAdmin the same for an admin only.
	Session(w http.ResponseWriter, r *http.Request) (Session, bool)
	RequireAdmin(w http.ResponseWriter, r *http.Request) (Session, bool)
	// RequireReservationOwner checks the holder of a new reservation after
	// authorization, including when booked on their behalf. Writes on failure.
	RequireReservationOwner(ctx context.Context, w http.ResponseWriter, user string) bool
	WriteJSON(w http.ResponseWriter, status int, v any)
	WriteError(w http.ResponseWriter, status int, code, message string, detail any)
	// Rejected: why the API server refused to what (an error of a write),
	// as the console says it.
	Rejected(what string, err error) string

	// Clusters: the clusters the request covers (its path's, else all its
	// token names, else all), by name ("" in a console of one cluster).
	// ClusterReader reads one of them (false: unknown or away). Reaches:
	// whether the request's token reaches cluster. Shown: whether sess is
	// shown cluster — the access rules let them on it, or a 管理预约 grant of
	// theirs may hold there (a cluster kept from them is never named to
	// them). RequestCluster: the cluster the request is about (its path or
	// ?cluster=; "" in a console of one). Node: a machine of cluster, from
	// its cache.
	RequestCluster(ctx context.Context) string
	Node(ctx context.Context, cluster, name string) (*corev1.Node, error)
	Clusters(ctx context.Context, sess Session) []string
	ClusterReader(cluster string) (client.Reader, bool)
	Reaches(ctx context.Context, sess Session, cluster string) bool
	Shown(ctx context.Context, sess Session, cluster string) bool
	// ModeOf: cluster's mode (a mode's name), whether it is
	// paused (it names a mode not enabled), from the cache — or from the
	// API server when fresh. ClustersInMode: the clusters using mode.
	ModeOf(ctx context.Context, cluster string, fresh bool) (mode string, paused bool, err error)
	ClustersInMode(ctx context.Context, mode string) ([]string, error)

	// MayManage: whether sess may manage reservations of node (an admin,
	// or a 管理预约 grant). Unseen: whether node is one the access rules
	// keep sess off — never to be revealed to them. Decide: what the
	// access rules say of user on node, and whether user is an admin.
	MayManage(ctx context.Context, sess Session, cluster, node string) bool
	Unseen(ctx context.Context, sess Session, cluster, node string) bool
	Decide(ctx context.Context, user, cluster string, node *corev1.Node) (access.Decision, bool, error)

	// View is the console's view of row for viewer, as the reservation
	// API shows rows. History records event of row in the reservation
	// history (best effort), with the DevPods it names.
	View(row *v1alpha1.NodeReservation, viewer string) map[string]any
	History(ctx context.Context, row *v1alpha1.NodeReservation, event string, names ...string)
}
