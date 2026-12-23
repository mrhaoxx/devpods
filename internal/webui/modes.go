// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/access"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
)

// Reservation modes (design 2026-12-23): the console's own reservations
// are the mode "legacy"; each other way of allocating reservable machines
// is a reservemode.Mode, enabled in Server.Modes. A cluster uses one mode
// (Cluster.spec.reservationMode, else Server.DefaultMode); one naming a
// mode not enabled is paused — no store's reservations count there.

// modesOn: whether modes are anything to this console — a mode enabled,
// or a console of several clusters (one of which may name a mode not
// enabled). A console of one cluster with none is as before modes.
func (s *Server) modesOn() bool { return !s.Modes.Empty() || s.Clusters != nil }

// modeOf: the mode of cluster's reservations (reservemode.Legacy or an
// enabled mode's name) and whether it is paused, from the cache.
func (s *Server) modeOf(ctx context.Context, cluster string) (string, bool) {
	name, paused, _ := s.readMode(ctx, cluster, s.Client)
	return name, paused
}

// readMode is modeOf through rd; an error is a paused answer too.
func (s *Server) readMode(ctx context.Context, cluster string, rd client.Reader) (string, bool, error) {
	name := ""
	if cluster != "" && s.Clusters != nil {
		var c devpodv1alpha1.Cluster
		switch err := rd.Get(ctx, types.NamespacedName{Name: cluster}, &c); {
		case err == nil:
			name = c.Spec.ReservationMode
		case apierrors.IsNotFound(err):
		case s.Modes.Empty():
			// nothing but the console's own to be in
		default:
			return name, true, err // not known now: nothing counts there
		}
	}
	if name == "" {
		name = s.DefaultMode
	}
	if name == "" || name == reservemode.Legacy {
		return reservemode.Legacy, false, nil
	}
	if _, ok := s.Modes.Get(name); ok {
		return name, false, nil
	}
	return name, true, nil
}

// rowMode: the mode a row is of (nil: the console's own).
func (s *Server) rowMode(nr *devpodv1alpha1.NodeReservation) reservemode.Mode {
	if s.Modes.Empty() {
		return nil
	}
	name := nr.Annotations[reservemode.Annotation]
	if name == "" {
		return nil
	}
	m, _ := s.Modes.Get(name)
	return m
}

// limits: whether nr caps interactive DevPods by its share (the
// console's own do; a mode's as it says).
func (s *Server) limits(nr *devpodv1alpha1.NodeReservation) bool {
	m := s.rowMode(nr)
	return m == nil || m.LimitsInteractive()
}

// limiting: the rows of rs that cap interactive DevPods — rs itself in a
// console without modes.
func (s *Server) limiting(rs []*devpodv1alpha1.NodeReservation) []*devpodv1alpha1.NodeReservation {
	if s.Modes.Empty() {
		return rs
	}
	var out []*devpodv1alpha1.NodeReservation
	for _, nr := range rs {
		if s.limits(nr) {
			out = append(out, nr)
		}
	}
	return out
}

// modeState: a cluster's mode and whether it is paused.
type modeState struct {
	mode   string
	paused bool
}

// withModes: of legacy (the console's own reservations), those of
// clusters in the legacy mode, and every enabled mode's live rows of the
// clusters in it. A mode's rows not known now are an error.
func (s *Server) withModes(ctx context.Context, legacy []devpodv1alpha1.NodeReservation) ([]devpodv1alpha1.NodeReservation, error) {
	seen := map[string]modeState{}
	of := func(cluster string) modeState {
		st, ok := seen[cluster]
		if !ok {
			st.mode, st.paused = s.modeOf(ctx, cluster)
			seen[cluster] = st
		}
		return st
	}
	out := legacy[:0]
	for i := range legacy {
		if st := of(legacy[i].Spec.Cluster); !st.paused && st.mode == reservemode.Legacy {
			out = append(out, legacy[i])
		}
	}
	if s.Modes.Empty() {
		return out, nil
	}
	for _, m := range s.Modes.Modes() {
		if !s.anyIn(ctx, m.Name(), of) {
			continue // no cluster uses it: nothing of it is read
		}
		rows, err := m.Live(ctx)
		if err != nil {
			return nil, fmt.Errorf("%s reservations: %w", m.Name(), err)
		}
		for i := range rows {
			if st := of(rows[i].Spec.Cluster); !st.paused && st.mode == m.Name() {
				out = append(out, markMode(rows[i], m.Name()))
			}
		}
	}
	return out, nil
}

// anyIn: whether a known cluster (or the default, for a cluster no longer
// known) is in mode now.
func (s *Server) anyIn(ctx context.Context, mode string, of func(string) modeState) bool {
	if s.DefaultMode == mode {
		return true
	}
	for _, cluster := range s.knownClusters(ctx) {
		if st := of(cluster); !st.paused && st.mode == mode {
			return true
		}
	}
	return false
}

// markMode: nr carrying mode's annotation.
func markMode(nr devpodv1alpha1.NodeReservation, mode string) devpodv1alpha1.NodeReservation {
	if nr.Annotations[reservemode.Annotation] != mode {
		nr.Annotations = maps.Clone(nr.Annotations)
		if nr.Annotations == nil {
			nr.Annotations = map[string]string{}
		}
		nr.Annotations[reservemode.Annotation] = mode
	}
	return nr
}

// asked: the mode a reservation list asks for (?mode=): nil for the
// console's own ("" or legacy, and anything in a console without modes);
// false when refused (written).
func (s *Server) asked(w http.ResponseWriter, r *http.Request) (reservemode.Mode, bool) {
	name := r.URL.Query().Get("mode")
	if s.Modes.Empty() || name == "" || name == reservemode.Legacy {
		return nil, true
	}
	m, ok := s.Modes.Get(name)
	if !ok {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", fmt.Sprintf("no reservation mode %q here", name), nil)
		return nil, false
	}
	return m, true
}

// inMode: whether cluster's reservations are m's (nil: the console's own)
// and not paused. Always so in a console without modes, for its own.
func (s *Server) inMode(ctx context.Context, cluster string, m reservemode.Mode) bool {
	if !s.modesOn() {
		return m == nil
	}
	name, paused := s.modeOf(ctx, cluster)
	if paused {
		return false
	}
	if m == nil {
		return name == reservemode.Legacy
	}
	return name == m.Name()
}

// modeRefusal: why the console's own reservations cannot be made or
// changed in ctx's cluster — it uses another mode, or is paused.
func (s *Server) modeRefusal(ctx context.Context) *serverErr {
	if !s.modesOn() {
		return nil
	}
	switch name, paused := s.modeOf(ctx, s.resCluster(ctx)); {
	case paused:
		return &serverErr{http.StatusConflict, "RESERVATION_PAUSED", fmt.Sprintf("该集群的预约方式 %s 未启用", name), map[string]any{"mode": name}}
	case name != reservemode.Legacy:
		return &serverErr{http.StatusConflict, "RESERVATION_MODE", fmt.Sprintf("该集群使用 %s 预约方式", name), map[string]any{"mode": name}}
	}
	return nil
}

// modeKey: one mode's rows of one cluster.
type modeKey struct{ cluster, mode string }

// endModeRows carries out the ends of modes' rows (by mode and cluster:
// their ids) inside each mode's EndRound, on the rows it hands over; all is
// what the round read.
func (s *Server) endModeRows(ctx context.Context, ended map[modeKey][]string, all []devpodv1alpha1.NodeReservation) {
	rowsOf := map[modeKey][]devpodv1alpha1.NodeReservation{}
	for i := range all {
		if m := s.rowMode(&all[i]); m != nil {
			k := modeKey{all[i].Spec.Cluster, m.Name()}
			rowsOf[k] = append(rowsOf[k], all[i])
		}
	}
	for k, ids := range ended {
		m, ok := s.Modes.Get(k.mode)
		if !ok {
			continue
		}
		want := map[string]bool{}
		for _, id := range ids {
			want[id] = true
		}
		rows := rowsOf[k]
		err := m.EndRound(ctx, k.cluster, rows, func(ctx context.Context, fresh []devpodv1alpha1.NodeReservation) {
			now := s.Reservations.Clock()
			for i := range fresh {
				fresh[i] = markMode(fresh[i], m.Name())
			}
			var rs []*devpodv1alpha1.NodeReservation
			for i := range fresh {
				nr := &fresh[i]
				if nr.Spec.Cluster != k.cluster || !want[nr.Name] || nr.Status.Ended || now.Before(overAt(nr)) {
					continue // extended, or ended, since the round looked
				}
				rs = append(rs, nr)
			}
			s.endInWith(ctx, k.cluster, rs, fresh, now, func(nr *devpodv1alpha1.NodeReservation, names []string, done bool) {
				s.recordModeEnd(ctx, m, nr, names, done)
			})
		})
		if err != nil {
			slog.Warn("reservation_end_round", "mode", k.mode, "cluster", k.cluster, "err", err)
		}
	}
}

func (s *Server) recordModeEnd(ctx context.Context, m reservemode.Mode, nr *devpodv1alpha1.NodeReservation, names []string, done bool) {
	if !done && len(names) == 0 {
		return // nothing to record yet
	}
	if err := m.End(ctx, nr, names, done); err != nil {
		slog.Warn("reservation_end", "mode", m.Name(), "reservation", nr.Name, "err", err)
	}
}

// StartModes starts the enabled modes (before serving) and takes their
// routes' scopes for tokens; leads says whether this replica carries
// reservations out (nil: every replica).
func (s *Server) StartModes(ctx context.Context, leads func() bool) error {
	s.modeLeads.Store(&leads)
	s.modeScopes = map[string]string{}
	for _, m := range s.Modes.Modes() {
		for _, rt := range m.APIRoutes() {
			s.modeScopes[rt.Pattern] = rt.Scope
		}
		if err := m.Start(ctx, modeHost{s}); err != nil {
			return fmt.Errorf("reservation mode %s: %w", m.Name(), err)
		}
	}
	return nil
}

// modesInUse: the enabled modes clusters sess sees use.
func (s *Server) modesInUse(ctx context.Context, sess Session) []string {
	shown := s.clusterGate(ctx, sess)
	used := map[string]bool{}
	for _, cc := range s.ksc(ctx) {
		if name, paused := s.modeOf(ctx, s.resCluster(s.in(ctx, cc))); shown(cc.Name) && !paused && name != reservemode.Legacy {
			used[name] = true
		}
	}
	out := []string{}
	for _, n := range s.Modes.Names() {
		if used[n] {
			out = append(out, n)
		}
	}
	return out
}

// MarshalJSON: a view as before modes, a mode's fields (Extra) joining
// the object when there are any.
func (v reservationView) MarshalJSON() ([]byte, error) {
	type plain reservationView
	raw, err := json.Marshal(plain(v))
	return joinExtra(raw, err, v.Extra)
}

// MarshalJSON: the view and what the strip adds to it — the view's own
// MarshalJSON, promoted, would stand for the whole.
func (n nextReservation) MarshalJSON() ([]byte, error) {
	type plain reservationView
	type flat struct {
		plain
		AtEnd  []string      `json:"atEnd,omitempty"`
		Clears []nextCleared `json:"clears,omitempty"`
	}
	raw, err := json.Marshal(flat{plain(n.reservationView), n.AtEnd, n.Clears})
	return joinExtra(raw, err, n.Extra)
}

// joinExtra: the object raw with extra's keys it does not have.
func joinExtra(raw []byte, err error, extra map[string]any) ([]byte, error) {
	if err != nil || len(extra) == 0 {
		return raw, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	for k, x := range extra {
		if _, taken := m[k]; !taken {
			m[k] = x
		}
	}
	return json.Marshal(m)
}

// modeHost is what the console gives a mode.
type modeHost struct{ s *Server }

var _ reservemode.Host = modeHost{}

func (h modeHost) Now() time.Time {
	if h.s.Reservations != nil {
		return h.s.Reservations.Clock()
	}
	return time.Now()
}
func (modeHost) Location() *time.Location     { return reservationTZ }
func (h modeHost) Client() client.Client      { return h.s.Client }
func (h modeHost) Reader() client.Reader      { return h.s.Reader }
func (h modeHost) Cache() cache.Cache         { return h.s.Cache }
func (h modeHost) Notify()                    { h.s.bus().Notify() }
func (h modeHost) Sign(payload string) string { return h.s.Sessions.sign(payload) }
func (h modeHost) LeaseNamespace() string {
	if h.s.LeaseNamespace != "" {
		return h.s.LeaseNamespace
	}
	return h.s.NS
}
func (h modeHost) Rules() *reservemode.Rules { return h.s.Reservations }
func (h modeHost) RequestCluster(ctx context.Context) string {
	return h.s.resCluster(ctx)
}
func (h modeHost) Node(ctx context.Context, cluster, name string) (*corev1.Node, error) {
	cc := h.s.clientsOf(cluster)
	if cc == nil {
		return nil, fmt.Errorf("cluster %q is not reachable", cluster)
	}
	var n corev1.Node
	if err := cc.Client.Get(h.s.in(ctx, cc), types.NamespacedName{Name: name}, &n); err != nil {
		return nil, err
	}
	return &n, nil
}
func (h modeHost) Leads() bool {
	leads := h.s.modeLeads.Load()
	return leads == nil || *leads == nil || (*leads)()
}

func modeSession(sess Session) reservemode.Session {
	return reservemode.Session{User: sess.User, Admin: sess.Admin, Via: sess.Via, Ref: sess}
}

// sessionOf: the console's Session a mode handed back.
func sessionOf(sess reservemode.Session) Session {
	if s, ok := sess.Ref.(Session); ok {
		return s
	}
	return Session{User: sess.User, Admin: sess.Admin, Via: sess.Via}
}

func (h modeHost) Session(w http.ResponseWriter, r *http.Request) (reservemode.Session, bool) {
	sess, ok := h.s.sessionFrom(w, r)
	return modeSession(sess), ok
}
func (h modeHost) RequireAdmin(w http.ResponseWriter, r *http.Request) (reservemode.Session, bool) {
	sess, ok := h.s.requireAdmin(w, r)
	return modeSession(sess), ok
}
func (h modeHost) WriteJSON(w http.ResponseWriter, status int, v any) { h.s.writeJSON(w, status, v) }
func (h modeHost) WriteError(w http.ResponseWriter, status int, code, message string, detail any) {
	h.s.writeErr(w, status, code, message, detail)
}

func (h modeHost) Clusters(ctx context.Context, _ reservemode.Session) []string {
	var out []string
	for _, cc := range h.s.ksc(ctx) {
		out = append(out, cc.Name)
	}
	return out
}
func (h modeHost) ClusterReader(cluster string) (client.Reader, bool) {
	cc := h.s.clientsOf(cluster)
	if cc == nil {
		return nil, false
	}
	if h.s.Clusters != nil {
		if _, stale := h.s.Clusters.Stale(cluster); stale {
			return nil, false
		}
	}
	return cc.Reader, true
}
func (h modeHost) Reaches(ctx context.Context, _ reservemode.Session, cluster string) bool {
	return h.s.reaches(ctx, cluster)
}
func (h modeHost) ModeOf(ctx context.Context, cluster string, fresh bool) (string, bool, error) {
	rd := client.Reader(h.s.Client)
	if fresh {
		rd = h.s.Reader
	}
	return h.s.readMode(ctx, cluster, rd)
}
func (h modeHost) ClustersInMode(ctx context.Context, mode string) ([]string, error) {
	var out []string
	for _, cluster := range h.s.knownClusters(ctx) {
		if name, paused := h.s.modeOf(ctx, cluster); !paused && name == mode {
			out = append(out, cluster)
		}
	}
	return out, nil
}

// inCluster: ctx scoped to cluster (nil: not reachable now).
func (h modeHost) inCluster(ctx context.Context, cluster string) context.Context {
	cc := h.s.clientsOf(cluster)
	if cc == nil {
		return nil
	}
	return h.s.in(ctx, cc)
}

func (h modeHost) MayManage(ctx context.Context, sess reservemode.Session, cluster, node string) bool {
	here := h.inCluster(ctx, cluster)
	return here != nil && h.s.mayManageReservation(here, sessionOf(sess), node)
}
func (h modeHost) Unseen(ctx context.Context, sess reservemode.Session, cluster, node string) bool {
	here := h.inCluster(ctx, cluster)
	return here == nil || h.s.unseenNode(here, sessionOf(sess), node)
}
func (h modeHost) Decide(ctx context.Context, user, cluster string, node *corev1.Node) (access.Decision, bool, error) {
	here := h.inCluster(ctx, cluster)
	if here == nil {
		return access.Decision{}, false, fmt.Errorf("cluster %q is not reachable", cluster)
	}
	return h.s.decide(here, user, cluster, access.Node{Name: node.Name, Labels: node.Labels})
}

func (h modeHost) View(row *devpodv1alpha1.NodeReservation, viewer string) map[string]any {
	raw, err := json.Marshal(viewOfReservation(row, viewer, h.Now()))
	var m map[string]any
	if err != nil || json.Unmarshal(raw, &m) != nil {
		return map[string]any{"id": row.Name}
	}
	return m
}
func (h modeHost) History(ctx context.Context, row *devpodv1alpha1.NodeReservation, event string, names ...string) {
	h.s.reservationHistory(ctx, row, event, names...)
}

// mineOf: user's own rows of mode m, of the clusters now in m that the
// request covers (one, when it names one).
func (s *Server) mineOf(ctx context.Context, m reservemode.Mode, user string) ([]devpodv1alpha1.NodeReservation, error) {
	rows, err := m.Mine(ctx, user)
	if err != nil {
		return nil, err
	}
	covered := map[string]bool{}
	for _, cc := range s.ksc(ctx) {
		covered[s.resCluster(s.in(ctx, cc))] = true
	}
	out := rows[:0]
	for i := range rows {
		if c := rows[i].Spec.Cluster; covered[c] && s.reaches(ctx, c) && s.inMode(ctx, c, m) {
			out = append(out, markMode(rows[i], m.Name()))
		}
	}
	return out, nil
}

// switchMode runs editCluster with edit — inside the Switch of the mode
// the cluster leaves and of the one it enters, when its reservation mode
// changes (to, if set) from or to a mode. done is false when a Switch
// refused (written).
func (s *Server) switchMode(w http.ResponseWriter, r *http.Request, to *string, edit func(*devpodv1alpha1.Cluster)) (c *devpodv1alpha1.Cluster, ok, done bool) {
	apply := func(ctx context.Context) error {
		c, ok = s.editCluster(w, r.WithContext(ctx), edit)
		done = true
		return nil
	}
	var wrap []reservemode.Mode // outermost first: the mode left, then the one entered
	if to != nil && !s.Modes.Empty() {
		var cur devpodv1alpha1.Cluster
		if err := s.Reader.Get(r.Context(), types.NamespacedName{Name: r.PathValue("name")}, &cur); err == nil {
			from, next := cur.Spec.ReservationMode, *to
			if from == "" {
				from = s.DefaultMode
			}
			if next == "" {
				next = s.DefaultMode
			}
			if from != next {
				for _, name := range []string{from, next} {
					if m, has := s.Modes.Get(name); has {
						wrap = append(wrap, m)
					}
				}
			}
		}
	}
	run := apply
	for i := len(wrap) - 1; i >= 0; i-- {
		m, inner := wrap[i], run
		run = func(ctx context.Context) error { return m.Switch(ctx, r.PathValue("name"), inner) }
	}
	if err := run(r.Context()); err != nil && !done {
		s.writeErr(w, http.StatusServiceUnavailable, "RESERVATION_MODE_BUSY", "暂时无法切换预约方式，请稍后重试", nil)
	}
	return c, ok, done
}

// anyLegacy: whether a cluster's reservations are the console's own — the
// default mode's, or a cluster's that says so.
func (s *Server) anyLegacy(ctx context.Context) bool {
	if d := s.DefaultMode; d == "" || d == reservemode.Legacy {
		return true // unnamed clusters, and clusters no longer known
	}
	for _, cluster := range s.knownClusters(ctx) {
		if name, paused := s.modeOf(ctx, cluster); !paused && name == reservemode.Legacy {
			return true
		}
	}
	return false
}

// ownPermits adds to j the machines its owner holds now by the bookings of
// its cluster's mode, read from the mode itself (Mine): a mode's Live is a
// cache, and a booking just made is a permit at once.
func (s *Server) ownPermits(ctx context.Context, j *judge, now time.Time) error {
	if s.Modes.Empty() {
		return nil
	}
	name, paused := s.modeOf(ctx, j.cluster)
	m, ok := s.Modes.Get(name)
	if paused || !ok {
		return nil
	}
	mine, err := s.mineOf(ctx, m, j.owner)
	if err != nil {
		return err
	}
	for i := range mine {
		nr := &mine[i]
		if nr.Spec.Cluster == j.cluster && nr.Spec.User == j.owner && !now.Before(nr.Spec.Start.Time) && now.Before(overAt(nr)) {
			j.reserved[nr.Spec.Node] = true
		}
	}
	return nil
}
