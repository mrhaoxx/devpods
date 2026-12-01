// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// changeBus says that something the queue's pages read changed (design
// 2026-12-01): a signal, not what changed — whoever hears it works its
// answer out again. It is fed by the caches' informers, in every replica
// by its own: what the scheduler decides reaches the others as the
// objects it writes.
type changeBus struct {
	gen     atomic.Uint64
	mu      sync.Mutex
	subs    map[chan struct{}]struct{}
	watched sync.Map // cache.Cache → the kinds watched in it (*sync.Map of type name)
}

func newChangeBus() *changeBus { return &changeBus{subs: map[chan struct{}]struct{}{}} }

// Notify says something changed. It never blocks.
func (b *changeBus) Notify() {
	b.gen.Add(1)
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		select {
		case ch <- struct{}{}:
		default: // it has one unread already: a signal, not a count
		}
	}
}

// Subscribe returns a channel that gets a value after a change, and its
// cancel.
func (b *changeBus) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subs, ch)
			b.mu.Unlock()
		})
	}
}

// Generation counts the changes said so far: what was made at one
// generation is as old as that.
func (b *changeBus) Generation() uint64 { return b.gen.Load() }

// watch has c's informers of objs say their changes — once for each kind
// in each cache, however often it is asked.
func (b *changeBus) watch(ctx context.Context, c cache.Cache, objs ...client.Object) error {
	if c == nil {
		return nil
	}
	kinds, _ := b.watched.LoadOrStore(c, &sync.Map{})
	for _, obj := range objs {
		kind := typeName(obj)
		if _, done := kinds.(*sync.Map).Load(kind); done {
			continue
		}
		inf, err := c.GetInformer(ctx, obj)
		if err != nil {
			return err
		}
		// asked for at once by two: the first to say so adds the handler
		if _, done := kinds.(*sync.Map).LoadOrStore(kind, true); done {
			continue
		}
		if _, err := inf.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
			AddFunc:    func(any) { b.Notify() },
			DeleteFunc: func(any) { b.Notify() },
			UpdateFunc: func(old, cur any) {
				if !sameForPages(old, cur) {
					b.Notify()
				}
			},
		}); err != nil {
			kinds.(*sync.Map).Delete(kind)
			return err
		}
	}
	return nil
}

func typeName(obj client.Object) string { return fmt.Sprintf("%T", obj) }

// sameForPages: an update that changes nothing the pages read — the
// object written again as it was (a resync), or a machine saying it is
// still there (its heartbeat: every machine, every few seconds).
func sameForPages(old, cur any) bool {
	o, ok1 := old.(client.Object)
	c, ok2 := cur.(client.Object)
	if !ok1 || !ok2 {
		return false
	}
	if o.GetResourceVersion() == c.GetResourceVersion() {
		return true
	}
	on, ok1 := old.(*corev1.Node)
	cn, ok2 := cur.(*corev1.Node)
	if !ok1 || !ok2 {
		return false
	}
	return equality.Semantic.DeepEqual(on.Labels, cn.Labels) && equality.Semantic.DeepEqual(on.Annotations, cn.Annotations) &&
		equality.Semantic.DeepEqual(on.Spec, cn.Spec) && equality.Semantic.DeepEqual(on.Status.Allocatable, cn.Status.Allocatable) &&
		nodeReady(on) == nodeReady(cn)
}

func nodeReady(n *corev1.Node) corev1.ConditionStatus {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status
		}
	}
	return corev1.ConditionUnknown
}

// bus: the server's change signal, made on first use.
func (s *Server) bus() *changeBus {
	s.changesOnce.Do(func() { s.changes = newChangeBus() })
	return s.changes
}
