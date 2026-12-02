// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/clusterenv"
	"github.com/mrhaoxx/devpod/internal/podrules"
	"github.com/mrhaoxx/devpod/internal/render"
	"github.com/mrhaoxx/devpod/internal/schedsim"
)

// The scheduler's view of each cluster (design 2026-12-02): every Pod of
// every namespace, slimmed to what scheduling reads, its Nodes, and the
// kinds the volume plugins and namespaceSelector read — those the
// console's rights reach (an agent not updated cannot read them: they are
// then missing, and only what needs them is blind). Kept by informers of
// its own, beside the console's cache of the DevPod namespace (whose Pods
// stay whole for the pages). Shared by every Server of the process.

// schedRetry: how often kinds that could not be read are tried again.
const schedRetry = 10 * time.Minute

// schedSync: how long a question waits for a view's first sync.
const schedSync = 10 * time.Second

type schedView struct {
	cs      kubernetes.Interface
	factory informers.SharedInformerFactory
	pods    cache.SharedIndexInformer
	nodes   cache.SharedIndexInformer
	stop    chan struct{}

	mu       sync.Mutex
	opt      map[schedsim.Kind]cache.SharedIndexInformer // the optional kinds that can be read
	probedAt time.Time
	version  string
	started  bool      // Pods and Nodes read (their informers started)
	unreadAt time.Time // when they were last found not this console's to read
}

var schedViews sync.Map // its key (the cluster's config, or registry and name) → *schedView

// optional: each optional kind, its informer, and a list of one to probe it.
func (v *schedView) optional() map[schedsim.Kind]struct {
	inf   func() cache.SharedIndexInformer
	probe func(context.Context) error
} {
	one := metav1.ListOptions{Limit: 1}
	core, st := v.factory.Core().V1(), v.factory.Storage().V1()
	type opt = struct {
		inf   func() cache.SharedIndexInformer
		probe func(context.Context) error
	}
	return map[schedsim.Kind]opt{
		schedsim.KindNamespaces: {func() cache.SharedIndexInformer { return core.Namespaces().Informer() },
			func(ctx context.Context) error { _, err := v.cs.CoreV1().Namespaces().List(ctx, one); return err }},
		schedsim.KindPVCs: {func() cache.SharedIndexInformer { return core.PersistentVolumeClaims().Informer() },
			func(ctx context.Context) error {
				_, err := v.cs.CoreV1().PersistentVolumeClaims("").List(ctx, one)
				return err
			}},
		schedsim.KindPVs: {func() cache.SharedIndexInformer { return core.PersistentVolumes().Informer() },
			func(ctx context.Context) error {
				_, err := v.cs.CoreV1().PersistentVolumes().List(ctx, one)
				return err
			}},
		schedsim.KindStorageClasses: {func() cache.SharedIndexInformer { return st.StorageClasses().Informer() },
			func(ctx context.Context) error {
				_, err := v.cs.StorageV1().StorageClasses().List(ctx, one)
				return err
			}},
		schedsim.KindCSINodes: {func() cache.SharedIndexInformer { return st.CSINodes().Informer() },
			func(ctx context.Context) error { _, err := v.cs.StorageV1().CSINodes().List(ctx, one); return err }},
		schedsim.KindCSIDrivers: {func() cache.SharedIndexInformer { return st.CSIDrivers().Informer() },
			func(ctx context.Context) error { _, err := v.cs.StorageV1().CSIDrivers().List(ctx, one); return err }},
	}
}

func newSchedView(cfg *rest.Config) (*schedView, error) {
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	v := &schedView{cs: cs, factory: informers.NewSharedInformerFactory(cs, 0), stop: make(chan struct{}), opt: map[schedsim.Kind]cache.SharedIndexInformer{}}
	v.pods = v.factory.Core().V1().Pods().Informer()
	if err := v.pods.SetTransform(schedsim.Slim); err != nil {
		return nil, err
	}
	v.nodes = v.factory.Core().V1().Nodes().Informer()
	return v, nil // started once they are found readable
}

// readable: Pods and Nodes of every namespace may be read here (the
// console's role, or its agent's). Not: no simulation of this cluster —
// it is placed as before the scheduler was asked (a console upgraded
// before its ClusterRole halts nothing) — said in the log, and asked again
// every schedRetry.
func (v *schedView) readable(ctx context.Context) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.started {
		return true
	}
	if !v.unreadAt.IsZero() && time.Since(v.unreadAt) < schedRetry {
		return false
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	one := metav1.ListOptions{Limit: 1}
	_, err := v.cs.CoreV1().Pods("").List(pctx, one)
	if err == nil {
		_, err = v.cs.CoreV1().Nodes().List(pctx, one)
	}
	if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
		v.unreadAt = time.Now()
		slog.Warn("sched_view_unreadable", "err", err,
			"hint", "give the console's (or its agent's) ClusterRole get, list, watch on pods and nodes: until then placements here are not judged by the scheduler's rules")
		return false
	}
	v.started = true // read, or away for now: the informers keep trying
	v.factory.Start(v.stop)
	return true
}

// probe starts the informers of the optional kinds that can be read now
// (every schedRetry, those not yet).
func (v *schedView) probe(ctx context.Context) {
	v.mu.Lock()
	if time.Since(v.probedAt) < schedRetry && !v.probedAt.IsZero() {
		v.mu.Unlock()
		return
	}
	v.probedAt = time.Now()
	v.mu.Unlock()
	started := false
	for k, o := range v.optional() {
		v.mu.Lock()
		have := v.opt[k] != nil
		v.mu.Unlock()
		if have {
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := o.probe(pctx)
		cancel()
		if err != nil {
			continue // not this console's to read (an agent not updated), or away
		}
		inf := o.inf()
		v.mu.Lock()
		v.opt[k] = inf
		v.mu.Unlock()
		started = true
	}
	if started {
		v.factory.Start(v.stop)
	}
}

// synced: Pods and Nodes are in, waiting at most until ctx ends or schedSync.
func (v *schedView) synced(ctx context.Context) bool {
	if v.pods.HasSynced() && v.nodes.HasSynced() {
		return true
	}
	wctx, cancel := context.WithTimeout(ctx, schedSync)
	defer cancel()
	return cache.WaitForCacheSync(wctx.Done(), v.pods.HasSynced, v.nodes.HasSynced)
}

// schedViewFor: the view of cluster ("" the console's own), made at first.
func (s *Server) schedViewFor(cluster string) *schedView {
	var key any
	var cfg *rest.Config
	if s.Clusters == nil {
		if s.LocalConfig == nil {
			return nil
		}
		key, cfg = s.LocalConfig, s.LocalConfig
	} else {
		key, cfg = [2]any{s.Clusters, cluster}, s.Clusters.RESTConfig(cluster)
	}
	if v, ok := schedViews.Load(key); ok {
		return v.(*schedView)
	}
	v, err := newSchedView(cfg)
	if err != nil {
		slog.Warn("sched_view", "cluster", cluster, "err", err)
		return nil
	}
	if old, loaded := schedViews.LoadOrStore(key, v); loaded {
		close(v.stop)
		return old.(*schedView)
	}
	return v
}

// simCached: a cluster's Sim, what it was made of (its fingerprint) and
// when.
type simCached struct {
	sim *schedsim.Sim
	of  string
	at  time.Time
}

// simTTL: how long a cluster's Sim answers while nothing it is made of
// has changed (the optional kinds and the version are read again then).
const simTTL = 30 * time.Second

// simOf is the scheduler's simulation of cluster ("" the console's own) as
// it is now: false — no placement there now (the cluster away, its Pods or
// Nodes not read yet). Made again when its Pods, Nodes or DevPods change.
func (s *Server) simOf(ctx context.Context, cluster string) (*schedsim.Sim, bool) {
	cc := s.clientsOf(cluster)
	if cc == nil {
		return nil, false
	}
	if s.Clusters != nil {
		if _, stale := s.Clusters.Stale(cluster); stale {
			return nil, false
		}
	}
	v := s.schedViewFor(cluster)
	if v == nil || !v.readable(ctx) || !v.synced(ctx) {
		return nil, false
	}
	var dps devpodv1alpha1.DevPodList
	if err := cc.Client.List(ctx, &dps, client.InNamespace(s.NS)); err != nil {
		return nil, false
	}
	of := v.pods.LastSyncResourceVersion() + "/" + v.nodes.LastSyncResourceVersion() + "/" + devPodsVersion(dps.Items)
	s.simMu.Lock()
	if c, ok := s.sims[cluster]; ok && c.of == of && time.Since(c.at) < s.simMaxAge() {
		s.simMu.Unlock()
		return c.sim, true
	}
	s.simMu.Unlock()
	sim, ok := s.buildSim(ctx, cluster, v, dps.Items)
	if !ok {
		return nil, false
	}
	s.simMu.Lock()
	if s.sims == nil {
		s.sims = map[string]simCached{}
	}
	s.sims[cluster] = simCached{sim, of, time.Now()}
	s.simMu.Unlock()
	return sim, true
}

// devPodsVersion: what changes when any of dps does.
func devPodsVersion(dps []devpodv1alpha1.DevPod) string {
	var b strings.Builder
	for i := range dps {
		b.WriteString(dps[i].Name)
		b.WriteByte(':')
		b.WriteString(dps[i].ResourceVersion)
		b.WriteByte(';')
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}

func (s *Server) simMaxAge() time.Duration {
	if s.simTTLOverride != 0 {
		return s.simTTLOverride
	}
	return simTTL
}

func (s *Server) buildSim(ctx context.Context, cluster string, v *schedView, items []devpodv1alpha1.DevPod) (*schedsim.Sim, bool) {
	v.probe(ctx)
	dps := devpodv1alpha1.DevPodList{Items: items}
	st := schedsim.State{Version: s.clusterVersion(ctx, cluster, v)}
	for _, o := range v.nodes.GetStore().List() {
		n := o.(*corev1.Node)
		if s.schedNodeFix != nil {
			n = s.schedNodeFix(n)
		}
		st.Nodes = append(st.Nodes, n)
	}
	// the Pods: those of DevPods as the DevPods say (a pinned one before its
	// Pod is made, a rank whose Pod lags), every other as the cluster has it
	byDevPod := map[string]*devpodv1alpha1.DevPod{}
	for i := range dps.Items {
		byDevPod[dps.Items[i].Name] = &dps.Items[i]
	}
	placed := map[string]bool{}
	for _, o := range v.pods.GetStore().List() {
		p := o.(*corev1.Pod)
		if p.Spec.NodeName == "" || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		if dp := byDevPod[p.Name]; dp != nil && p.Namespace == s.NS && dp.Spec.Running && dp.Spec.Pod != nil {
			sp := schedPodOf(dp)
			sp.Spec.NodeName = p.Spec.NodeName
			st.Pods = append(st.Pods, sp)
			placed[dp.Name] = true
			continue
		}
		st.Pods = append(st.Pods, p)
	}
	for _, dp := range byDevPod {
		if placed[dp.Name] || !dp.Spec.Running || dp.Spec.Pod == nil || pinnedNode(dp) == "" {
			continue
		}
		sp := schedPodOf(dp)
		sp.Spec.NodeName = pinnedNode(dp)
		st.Pods = append(st.Pods, sp)
	}
	v.mu.Lock()
	for _, k := range []schedsim.Kind{schedsim.KindNamespaces, schedsim.KindPVCs, schedsim.KindPVs, schedsim.KindStorageClasses, schedsim.KindCSINodes, schedsim.KindCSIDrivers} {
		inf := v.opt[k]
		if inf == nil || !inf.HasSynced() {
			st.Missing = append(st.Missing, k)
			continue
		}
		for _, o := range inf.GetStore().List() {
			switch x := o.(type) {
			case *corev1.Namespace:
				st.Namespaces = append(st.Namespaces, x)
			case *corev1.PersistentVolumeClaim:
				st.PVCs = append(st.PVCs, x)
			case *corev1.PersistentVolume:
				st.PVs = append(st.PVs, x)
			case *storagev1.StorageClass:
				st.StorageClasses = append(st.StorageClasses, x)
			case *storagev1.CSINode:
				st.CSINodes = append(st.CSINodes, x)
			case *storagev1.CSIDriver:
				st.CSIDrivers = append(st.CSIDrivers, x)
			}
		}
	}
	v.mu.Unlock()
	sim, err := schedsim.New(st)
	if err != nil {
		slog.Warn("sched_sim", "cluster", cluster, "err", err)
		return nil, false
	}
	return sim, true
}

// clusterVersion: the cluster's Kubernetes version — its Cluster's status
// in a console of several, its API server's word for the console's own.
func (s *Server) clusterVersion(ctx context.Context, cluster string, v *schedView) string {
	if s.Clusters != nil {
		var c devpodv1alpha1.Cluster
		if err := s.Client.Get(ctx, client.ObjectKey{Name: cluster}, &c); err == nil {
			return c.Status.KubernetesVersion
		}
		return ""
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.version == "" {
		if info, err := v.cs.Discovery().ServerVersion(); err == nil {
			v.version = info.GitVersion
		}
	}
	return v.version
}

// schedPodOf is the part of the Pod the controller will make for dp that
// scheduling reads — its labels as render sets them, its spec with the
// cluster's variables in its mounts and its rules narrowed as podrules
// narrows them — not placed (no node), with the DevPod's UID.
func schedPodOf(dp *devpodv1alpha1.DevPod) *corev1.Pod {
	labels := render.DevPodLabels(dp)
	for k, v := range dp.Spec.Pod.Metadata.Labels {
		if _, taken := labels[k]; !taken { // its own stand, as the controller makes them
			labels[k] = v
		}
	}
	if dp.Spec.Job != nil {
		labels[render.JobLabel] = dp.Spec.Job.Name
		labels[render.RankLabel] = itoa(dp.Spec.Job.Rank)
	}
	spec := dp.Spec.Pod.Spec.DeepCopy()
	clusterenv.ExpandMounts(spec, clusterenv.Vars(dp.Annotations))
	podrules.Narrow(spec, labels, dp.Spec.Owner, dp.Annotations[podrules.AsWrittenAnnotation] == "true")
	spec.NodeName = ""
	apiDefaults(spec)
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: dp.Name, Namespace: dp.Namespace, UID: dp.UID, Labels: labels}, Spec: *spec,
		Status: corev1.PodStatus{Phase: corev1.PodRunning}}
}

// apiDefaults: what the API server gives a Pod that scheduling reads — a
// port's host port on the host's network, and the tolerations of a node
// not ready or unreachable (DefaultTolerationSeconds).
func apiDefaults(spec *corev1.PodSpec) {
	if spec.HostNetwork {
		for _, cs := range [][]corev1.Container{spec.InitContainers, spec.Containers} {
			for i := range cs {
				for j := range cs[i].Ports {
					if p := &cs[i].Ports[j]; p.HostPort == 0 {
						p.HostPort = p.ContainerPort
					}
				}
			}
		}
	}
	for i := range spec.Containers {
		for j := range spec.Containers[i].Ports {
			if p := &spec.Containers[i].Ports[j]; p.Protocol == "" {
				p.Protocol = corev1.ProtocolTCP
			}
		}
	}
	seconds := int64(300)
	for _, key := range []string{corev1.TaintNodeNotReady, corev1.TaintNodeUnreachable} {
		if !slices.ContainsFunc(spec.Tolerations, func(t corev1.Toleration) bool {
			return t.Key == key || (t.Key == "" && t.Operator == corev1.TolerationOpExists)
		}) {
			spec.Tolerations = append(spec.Tolerations, corev1.Toleration{Key: key, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: &seconds})
		}
	}
}
