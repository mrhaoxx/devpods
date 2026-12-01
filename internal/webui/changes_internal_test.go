// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/cache/informertest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

func heard(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	case <-time.After(time.Second):
		return false
	}
}

// Every subscriber hears a change; one that does not listen holds nobody up.
func TestChangeBusFansOut(t *testing.T) {
	b := newChangeBus()
	a, stopA := b.Subscribe()
	c, stopC := b.Subscribe()
	defer stopC()
	deaf, stopDeaf := b.Subscribe()
	defer stopDeaf()
	_ = deaf
	done := make(chan struct{})
	go func() {
		for range 100 {
			b.Notify()
		}
		close(done)
	}()
	if !heard(done) {
		t.Fatal("Notify was held up by a subscriber that does not read")
	}
	if !heard(a) || !heard(c) {
		t.Fatal("a subscriber did not hear")
	}
	stopA()
	b.Notify()
	select {
	case <-a:
		t.Fatal("heard after its cancel")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestChangeBusGeneration(t *testing.T) {
	b := newChangeBus()
	g := b.Generation()
	b.Notify()
	b.Notify()
	if b.Generation() != g+2 {
		t.Fatalf("generation %d after two from %d", b.Generation(), g)
	}
}

// A cache watched twice says a change once; a write that changes nothing
// the pages read (a machine's heartbeat) says none.
func TestChangeBusWatchOnce(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := devpodv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	fake := &informertest.FakeInformers{Scheme: scheme}
	b := newChangeBus()
	objs := []client.Object{&devpodv1alpha1.Job{}, &corev1.Node{}}
	if err := b.watch(ctx, fake, objs...); err != nil {
		t.Fatal(err)
	}
	if err := b.watch(ctx, fake, objs...); err != nil {
		t.Fatal(err)
	}
	jobs, err := fake.FakeInformerFor(ctx, &devpodv1alpha1.Job{})
	if err != nil {
		t.Fatal(err)
	}
	g := b.Generation()
	jobs.Add(&devpodv1alpha1.Job{ObjectMeta: metav1.ObjectMeta{Name: "j1", ResourceVersion: "1"}})
	if got := b.Generation() - g; got != 1 {
		t.Fatalf("one job added made %d changes", got)
	}
	// written again as it was (a resync): nothing changed
	g = b.Generation()
	same := &devpodv1alpha1.Job{ObjectMeta: metav1.ObjectMeta{Name: "j1", ResourceVersion: "1"}}
	jobs.Update(same, same.DeepCopy())
	if b.Generation() != g {
		t.Fatal("a resync counted as a change")
	}
	jobs.Delete(same)
	if b.Generation() != g+1 {
		t.Fatal("a delete was not heard")
	}

	nodes, err := fake.FakeInformerFor(ctx, &corev1.Node{})
	if err != nil {
		t.Fatal(err)
	}
	node := func(rv string, cards int64, beat time.Time) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", ResourceVersion: rv},
			Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{"nvidia.com/gpu": *resource.NewQuantity(cards, resource.DecimalSI)},
				Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue, LastHeartbeatTime: metav1.NewTime(beat)}}}}
	}
	at := time.Now()
	g = b.Generation()
	nodes.Update(node("1", 8, at), node("2", 8, at.Add(10*time.Second)))
	if b.Generation() != g {
		t.Fatal("a machine's heartbeat counted as a change")
	}
	nodes.Update(node("2", 8, at), node("3", 4, at))
	if b.Generation() != g+1 {
		t.Fatal("a machine's cards changing was not heard")
	}
}
