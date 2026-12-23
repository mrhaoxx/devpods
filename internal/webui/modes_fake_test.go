// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	coordination "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/gpures"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
)

// fakeMode is a reservation mode whose bookings are rows held in memory;
// it records what the console asks of it.
type fakeMode struct {
	name     string
	limits   bool
	hideLive bool  // Live (a cache) lags: it has none of the rows yet
	liveErr  error // Live fails: its rows cannot be had

	mu       sync.Mutex
	rows     []devpodv1alpha1.NodeReservation
	fresh    func([]devpodv1alpha1.NodeReservation) []devpodv1alpha1.NodeReservation // EndRound's rows (nil: rows)
	rounds   []string                                                                // clusters EndRound was asked for
	ends     map[string]bool                                                         // row → done, as End was told
	switches []string                                                                // clusters switched
	released []string
	cleared  []string // rows whose start cleared DevPods, as Cleared was told
	upkeep   int      // Round calls
	expired  []string // rows Round was given as over for keptFor
	// blockRound: Round waits on it (or its ctx); roundDeadline: its ctx's
	blockRound    chan struct{}
	roundDeadline time.Time
	roundBounded  bool
	host          reservemode.Host
}

func newFakeMode(name string) *fakeMode { return &fakeMode{name: name, ends: map[string]bool{}} }

func (f *fakeMode) Name() string { return f.name }
func (f *fakeMode) Start(_ context.Context, h reservemode.Host) error {
	f.host = h
	return nil
}
func (f *fakeMode) Routes(reservemode.Router)         {}
func (f *fakeMode) APIRoutes() []reservemode.APIRoute { return nil }
func (f *fakeMode) LimitsInteractive() bool           { return f.limits }
func (f *fakeMode) Decorate(context.Context, *devpodv1alpha1.NodeReservation, reservemode.Session) map[string]any {
	return map[string]any{"fake": true}
}

func (f *fakeMode) add(rows ...devpodv1alpha1.NodeReservation) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = append(f.rows, rows...)
}

func (f *fakeMode) of(keep func(*devpodv1alpha1.NodeReservation) bool) []devpodv1alpha1.NodeReservation {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []devpodv1alpha1.NodeReservation
	for i := range f.rows {
		if keep(&f.rows[i]) {
			out = append(out, *f.rows[i].DeepCopy())
		}
	}
	return out
}

func (f *fakeMode) Live(context.Context) ([]devpodv1alpha1.NodeReservation, error) {
	f.mu.Lock()
	err := f.liveErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return f.of(func(*devpodv1alpha1.NodeReservation) bool { return !f.hideLive }), nil
}
func (f *fakeMode) Calendar(_ context.Context, clusters []string, from, to time.Time, _ string) ([]devpodv1alpha1.NodeReservation, error) {
	return f.of(func(nr *devpodv1alpha1.NodeReservation) bool {
		return slices.Contains(clusters, nr.Spec.Cluster) && nr.Spec.Start.Time.Before(to) && from.Before(nr.Spec.End.Time)
	}), nil
}

// LiveCached: the fake's Live stands for a cache (hideLive: one lagging).
func (f *fakeMode) LiveCached() bool { return true }
func (f *fakeMode) Mine(_ context.Context, user string) ([]devpodv1alpha1.NodeReservation, error) {
	return f.of(func(nr *devpodv1alpha1.NodeReservation) bool { return nr.Spec.User == user }), nil
}

func (f *fakeMode) EndRound(ctx context.Context, cluster string, _ []devpodv1alpha1.NodeReservation, round func(context.Context, []devpodv1alpha1.NodeReservation)) error {
	rows := f.of(func(nr *devpodv1alpha1.NodeReservation) bool { return nr.Spec.Cluster == cluster })
	f.mu.Lock()
	f.rounds = append(f.rounds, cluster)
	fresh := f.fresh
	f.mu.Unlock()
	if fresh != nil {
		rows = fresh(rows)
	}
	round(ctx, rows)
	return nil
}

func (f *fakeMode) End(_ context.Context, row *devpodv1alpha1.NodeReservation, _ []string, done bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ends[row.Name] = done
	for i := range f.rows {
		if f.rows[i].Name == row.Name {
			f.rows[i].Status.Ended = done
		}
	}
	return nil
}

func (f *fakeMode) Cleared(_ context.Context, row *devpodv1alpha1.NodeReservation, names []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleared = append(f.cleared, row.Name)
	return nil
}
func (f *fakeMode) Round(ctx context.Context, expired []devpodv1alpha1.NodeReservation) {
	f.mu.Lock()
	f.upkeep++
	for i := range expired {
		f.expired = append(f.expired, expired[i].Name)
	}
	f.roundDeadline, f.roundBounded = ctx.Deadline()
	block := f.blockRound
	f.mu.Unlock()
	if block != nil {
		select { // stuck (a cache that never syncs) until released or out of time
		case <-block:
		case <-ctx.Done():
		}
	}
}
func (f *fakeMode) ListFields(_ context.Context, clusters []reservemode.ListCluster) map[string]any {
	of := map[string]string{}
	for _, c := range clusters {
		of[c.Label] = "of " + c.Name
	}
	return map[string]any{"fakeField": of}
}

func (f *fakeMode) Release(_ context.Context, row *devpodv1alpha1.NodeReservation, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.released = append(f.released, row.Name)
	return nil
}

func (f *fakeMode) Switch(ctx context.Context, cluster string, apply func(context.Context) error) error {
	f.mu.Lock()
	f.switches = append(f.switches, cluster)
	f.mu.Unlock()
	return apply(ctx)
}

func (f *fakeMode) seen() (rounds, switches []string, ends map[string]bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e := map[string]bool{}
	for k, v := range f.ends {
		e[k] = v
	}
	return slices.Clone(f.rounds), slices.Clone(f.switches), e
}

// fakeRow: a booking of the fake mode name.
func fakeRow(mode, name, cluster, node, user string, start, end time.Time) devpodv1alpha1.NodeReservation {
	return devpodv1alpha1.NodeReservation{
		ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: map[string]string{reservemode.Annotation: mode, devpodv1alpha1.ClearsAnnotation: "true"}},
		Spec:       devpodv1alpha1.NodeReservationSpec{Cluster: cluster, Node: node, User: user, Start: metav1.NewTime(start), End: metav1.NewTime(end)},
	}
}

// modeNode makes a reservable machine of 8 cards in k.
func modeNode(t *testing.T, k client.Client, name string) {
	t.Helper()
	ctx := context.Background()
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{devpodv1alpha1.ReservableNodeLabel: "true", "kubernetes.io/hostname": name}}}
	if err := k.Create(ctx, n); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k.Delete(context.Background(), n) })
	n.Status.Allocatable = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("192"), corev1.ResourceMemory: resource.MustParse("1Ti"),
		corev1.ResourcePods: resource.MustParse("110"), gpures.NVIDIA: resource.MustParse("8")}
	n.Status.Capacity = n.Status.Allocatable
	n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
	if err := k.Status().Update(ctx, n); err != nil {
		t.Fatal(err)
	}
}

// recordingReader / recordingClient note the kinds of what they read.
type recordingReader struct {
	client.Reader
	mu    sync.Mutex
	kinds []string
}

func (r *recordingReader) note(obj any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.kinds = append(r.kinds, typeOf(obj))
}
func (r *recordingReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	r.note(obj)
	return r.Reader.Get(ctx, key, obj, opts...)
}
func (r *recordingReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	r.note(list)
	return r.Reader.List(ctx, list, opts...)
}
func (r *recordingReader) seen() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.kinds)
}

type recordingClient struct {
	client.Client
	rec *recordingReader
}

func (c *recordingClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	c.rec.note(obj)
	return c.Client.Get(ctx, key, obj, opts...)
}
func (c *recordingClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	c.rec.note(list)
	return c.Client.List(ctx, list, opts...)
}

func typeOf(obj any) string {
	switch obj.(type) {
	case *devpodv1alpha1.Cluster, *devpodv1alpha1.ClusterList:
		return "Cluster"
	case *devpodv1alpha1.UserCredit, *devpodv1alpha1.UserCreditList:
		return "UserCredit"
	case *devpodv1alpha1.UserCreditHistory, *devpodv1alpha1.UserCreditHistoryList:
		return "UserCreditHistory"
	}
	switch obj.(type) {
	case *coordination.Lease, *coordination.LeaseList:
		return "Lease"
	}
	return fmt.Sprintf("%T", obj)
}
