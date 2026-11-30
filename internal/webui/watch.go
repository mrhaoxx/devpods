// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"encoding/json"
	"fmt"
	"net/http"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	toolscache "k8s.io/client-go/tools/cache"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/render"
)

type watchEvent struct {
	// Cluster: the cluster it is in, in a console of several.
	Cluster string                 `json:"cluster,omitempty"`
	Type    string                 `json:"type"` // ADDED | MODIFIED | DELETED
	DevPod  *devpodv1alpha1.DevPod `json:"devpod"`
	Pod     *PodInfo               `json:"pod,omitempty"`
}

// handleWatchDevPods streams the session user's DevPod changes as
// Server-Sent Events, fed straight from the shared informer — no
// polling. One informer handler per connection; removed on
// disconnect.
func (s *Server) handleWatchDevPods(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	all, ok := s.listScope(w, r, sess)
	if !ok {
		return
	}
	shared := !all && sharedWanted(r)
	visible := func(dp *devpodv1alpha1.DevPod) bool { return all || mineOrShared(dp, sess.User, shared) }
	sees, hidden := s.nodeSight(r.Context(), sess), s.nodeHidden(r.Context(), sess)
	// another's DevPod (shared with me) says no machine I may not know of
	scrub := func(cluster string, ev watchEvent) watchEvent {
		if ev.DevPod == nil || ev.DevPod.Spec.Owner == sess.User || sess.Admin {
			return ev
		}
		seen := func(n string) bool { return sees(cluster, n) }
		ev.DevPod = sharedView(ev.DevPod, seen, func(w string) bool { return hidden(cluster, w) })
		if ev.Pod != nil && ev.Pod.Node != "" && !seen(ev.Pod.Node) {
			p := *ev.Pod
			p.Node = ""
			ev.Pod = &p
		}
		return ev
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", "streaming unsupported", nil)
		return
	}

	events := make(chan watchEvent, 64)
	send := func(ev watchEvent) {
		select {
		case events <- ev:
		default: // slow consumer: drop; the client re-lists on reconnect
		}
	}
	// every cluster the request covers (its one, or all of them): their
	// informers feed the one stream, each event saying its cluster
	for _, cc := range s.ks(r) {
		ctx := s.in(r.Context(), cc)
		label := s.clusterLabel(cc)
		informer, err := cc.Cache.GetInformer(ctx, &devpodv1alpha1.DevPod{})
		if err != nil {
			s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
			return
		}
		podInformer, err := cc.Cache.GetInformer(ctx, &corev1.Pod{})
		if err != nil {
			s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
			return
		}
		push := func(typ string, obj any) {
			dp, ok := unwrap(obj).(*devpodv1alpha1.DevPod)
			if !ok || dp.Namespace != s.NS || !visible(dp) {
				return
			}
			ev := watchEvent{Cluster: label, Type: typ, DevPod: dp}
			if typ != "DELETED" {
				ev.Pod = s.podInfo(ctx, dp)
			}
			send(scrub(label, ev))
		}
		// A Pod change (container start/restart, IP, node) re-pushes its
		// DevPod so the list's Up column follows container restarts.
		pushPod := func(obj any, deleted bool) {
			pod, ok := unwrap(obj).(*corev1.Pod)
			if !ok || pod.Namespace != s.NS {
				return
			}
			name := pod.Labels[render.LabelDevPod]
			if name == "" {
				return
			}
			var dp devpodv1alpha1.DevPod
			if err := cc.Client.Get(ctx, types.NamespacedName{Namespace: s.NS, Name: name}, &dp); err != nil || !visible(&dp) {
				return
			}
			ev := watchEvent{Cluster: label, Type: "MODIFIED", DevPod: &dp}
			if !deleted {
				ev.Pod = PodInfoFor(&dp, pod)
			}
			send(scrub(label, ev))
		}
		podReg, err := podInformer.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
			AddFunc:    func(obj any) { pushPod(obj, false) },
			UpdateFunc: func(_, obj any) { pushPod(obj, false) },
			DeleteFunc: func(obj any) { pushPod(obj, true) },
		})
		if err != nil {
			s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
			return
		}
		defer func() { _ = podInformer.RemoveEventHandler(podReg) }()
		reg, err := informer.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
			AddFunc:    func(obj any) { push("ADDED", obj) },
			UpdateFunc: func(_, obj any) { push("MODIFIED", obj) },
			DeleteFunc: func(obj any) { push("DELETED", obj) },
		})
		if err != nil {
			s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
			return
		}
		defer func() { _ = informer.RemoveEventHandler(reg) }()
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev := <-events:
			raw, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "data: %s\n\n", raw)
			flusher.Flush()
		}
	}
}
