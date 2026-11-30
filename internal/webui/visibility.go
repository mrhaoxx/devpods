// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

// A machine the access rules keep a user off is not theirs to know of (the
// product owner, 2026-11-30: 没有权限的机器，用户不应该知道): not its name,
// not that it is there, not what it has or holds. What is said to a user
// about machines passes through their sight — an admin's sees all; a grant
// naming a machine counts as leave to see it where it applies.

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"sync"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/access"
)

// memoLocked: f's answers, each worked out once and kept — under a lock: a
// watch asks from the goroutines of several informers at once.
func memoLocked[K comparable, V any](f func(K) V) func(K) V {
	var mu sync.Mutex
	kept := map[K]V{}
	return func(k K) V {
		mu.Lock()
		v, ok := kept[k]
		mu.Unlock()
		if ok {
			return v
		}
		v = f(k)
		mu.Lock()
		kept[k] = v
		mu.Unlock()
		return v
	}
}

// nodeFact: of a node by its name, whether it is there to read and whether
// the viewer may know of it.
type nodeFact struct{ there, seen bool }

// nodeFacts: what sess may know of node of cluster — an admin all; anyone
// else what the access rules let them use (sightOf). A node not read is
// not seen: it fails closed. Kept for the request (or the watch).
func (s *Server) nodeFacts(ctx context.Context, sess Session) func(cluster, node string) nodeFact {
	sight := s.sightOf(ctx, sess)
	type key struct{ cluster, node string }
	m := memoLocked(func(k key) nodeFact {
		cctx := s.inCluster(ctx, k.cluster)
		if cctx == nil {
			return nodeFact{}
		}
		var n corev1.Node
		if s.kc(cctx).Client.Get(cctx, types.NamespacedName{Name: k.node}, &n) != nil {
			return nodeFact{}
		}
		return nodeFact{there: true, seen: sight(k.cluster, &n)}
	})
	return func(cluster, node string) nodeFact { return m(key{cluster, node}) }
}

// nodeSight: whether sess may know of node, of cluster, by its name.
func (s *Server) nodeSight(ctx context.Context, sess Session) func(cluster, node string) bool {
	if sess.Admin {
		return func(string, string) bool { return true }
	}
	facts := s.nodeFacts(ctx, sess)
	return func(cluster, node string) bool { return facts(cluster, node).seen }
}

// nodeHidden: whether word, in free text, names a node of cluster that sess
// may not know of (a word naming no node is not one).
func (s *Server) nodeHidden(ctx context.Context, sess Session) func(cluster, word string) bool {
	if sess.Admin {
		return func(string, string) bool { return false }
	}
	facts := s.nodeFacts(ctx, sess)
	return func(cluster, word string) bool {
		f := facts(cluster, word)
		return f.there && !f.seen
	}
}

var nodeWord = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9._-]*`)

// redactNodes: text with each word naming a node hidden says … instead.
func redactNodes(text string, hidden func(word string) bool) string {
	if text == "" {
		return text
	}
	return nodeWord.ReplaceAllStringFunc(text, func(w string) string {
		if hidden(w) {
			return "…"
		}
		return w
	})
}

// unseenNode: node, which the request names in ctx's cluster, is one sess
// may not know of — to be answered as if it were not there.
func (s *Server) unseenNode(ctx context.Context, sess Session, node string) bool {
	return !s.nodeSight(ctx, sess)(s.resCluster(ctx), node)
}

// noSuchNode: what a request naming a node not there is told — and one
// naming a node its maker may not know of, alike.
func noSuchNode(node string) *serverErr {
	return &serverErr{http.StatusBadRequest, "BAD_REQUEST", fmt.Sprintf("node %q not found", node), nil}
}

// othersDetail: a wait's detail as one not its owner reads it — not what
// is free (counted over its owner's machines), nor a scheduler's why
// (which may name one).
func othersDetail(d map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range d {
		if k != "free" && k != "freeCPU" && k != "fit" && k != "why" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// sharedView: dp as one it is shared with (not its owner, not an admin)
// sees it — a copy saying no machine they may not know of: not its
// owner's allow-list; not where it is pinned, where its Pod runs or the
// queue pinned it (sees); no annotation naming a machine (the queue's
// avoid, a reservation's name, a config's node variable); no free counts
// in its queue state; its messages with such machines said … (hidden).
func sharedView(dp *devpodv1alpha1.DevPod, sees func(node string) bool, hidden func(word string) bool) *devpodv1alpha1.DevPod {
	c := dp.DeepCopy()
	if c.Spec.Pod != nil {
		access.SetAllowed(c, nil)
		spec := &c.Spec.Pod.Spec
		if n := spec.NodeSelector[hostnameLabel]; n != "" && !sees(n) {
			delete(spec.NodeSelector, hostnameLabel)
			if len(spec.NodeSelector) == 0 {
				spec.NodeSelector = nil
			}
		}
		if spec.NodeName != "" && !sees(spec.NodeName) {
			spec.NodeName = ""
		}
	}
	if node, _, auto := autoPin(dp); auto && !sees(node) {
		delete(c.Annotations, devpodv1alpha1.AutoPinAnnotation)
	}
	for _, k := range []string{devpodv1alpha1.QueueAvoidAnnotation, devpodv1alpha1.HibernatedByAnnotation, devpodv1alpha1.ClearForAnnotation, annConfigVars} {
		delete(c.Annotations, k)
	}
	if _, ok := c.Annotations[devpodv1alpha1.QueueStateAnnotation]; ok {
		st := queueStateOf(c)
		st.Detail = othersDetail(st.Detail)
		setQueueState(c, st)
	}
	c.Status.Message = redactNodes(c.Status.Message, hidden)
	for i := range c.Status.Conditions {
		c.Status.Conditions[i].Message = redactNodes(c.Status.Conditions[i].Message, hidden)
	}
	return c
}
