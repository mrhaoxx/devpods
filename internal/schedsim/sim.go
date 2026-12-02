// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

// Package schedsim answers where the default kube-scheduler would take a
// Pod: its own framework and in-tree plugins, run over a snapshot of a
// cluster (the way cluster-autoscaler simulates), at the plugin behaviour
// of the cluster's Kubernetes version. The console's queue asks it before
// it pins a rank or a DevPod to a machine, so that what it pins is what the
// cluster's scheduler then accepts.
package schedsim

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"sync"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"
	fwk "k8s.io/kube-scheduler/framework"
	"k8s.io/kubernetes/pkg/scheduler/apis/config"
	schedcache "k8s.io/kubernetes/pkg/scheduler/backend/cache"
	"k8s.io/kubernetes/pkg/scheduler/framework"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/names"
	"k8s.io/kubernetes/pkg/scheduler/framework/plugins/nodevolumelimits"
	frameworkruntime "k8s.io/kubernetes/pkg/scheduler/framework/runtime"
	"k8s.io/kubernetes/pkg/scheduler/metrics"
)

// Kind names a kind of object the simulation reads beside Pods and Nodes.
type Kind string

const (
	KindNamespaces     Kind = "namespaces"
	KindPVCs           Kind = "persistentvolumeclaims"
	KindPVs            Kind = "persistentvolumes"
	KindStorageClasses Kind = "storageclasses"
	KindCSINodes       Kind = "csinodes"
	KindCSIDrivers     Kind = "csidrivers"
)

// volumeKinds: what the volume plugins read of a Pod's claims.
var volumeKinds = []Kind{KindPVCs, KindPVs, KindStorageClasses, KindCSINodes, KindCSIDrivers}

// State is a cluster as the simulation sees it. Missing: the kinds that
// could not be read (their lists are then empty, and the plugins that read
// them are blind: see Blind).
type State struct {
	// Version: the cluster's Kubernetes version ("v1.25.16"); "" = the
	// embedded one's.
	Version        string
	Nodes          []*corev1.Node
	Pods           []*corev1.Pod
	Namespaces     []*corev1.Namespace
	PVCs           []*corev1.PersistentVolumeClaim
	PVs            []*corev1.PersistentVolume
	StorageClasses []*storagev1.StorageClass
	CSINodes       []*storagev1.CSINode
	CSIDrivers     []*storagev1.CSIDriver
	Missing        []Kind
}

// Verdict is what the scheduler says of a Pod on one machine: whether its
// filters pass, the plugins' reasons when not, and the score of the rules
// that prefer (higher is better; 0 where it does not fit).
type Verdict struct {
	Node    string
	Fits    bool
	Reasons []string
	Plugin  string // the plugin that refused ("" fits, or refused before any)
	Score   int64
}

// ByRoom: refused for room alone (NodeResourcesFit) — what ends frees it.
func (v Verdict) ByRoom() bool { return !v.Fits && v.Plugin == names.NodeResourcesFit }

// shared: what the copies of one State share — read-only once made.
type shared struct {
	version  string
	nodes    []*corev1.Node
	missing  []Kind
	registry frameworkruntime.Registry
	full     *config.KubeSchedulerProfile // filters, and the scores of preferred rules
	static   *config.KubeSchedulerProfile // the filters that read no other Pod
	factory  informers.SharedInformerFactory
	client   *fake.Clientset

	staticOnce sync.Once
	staticFW   framework.Framework
	staticErr  error
}

// Sim is a cluster's snapshot with the scheduler's plugins over it. Its
// methods may be called from several goroutines; With makes a copy.
type Sim struct {
	sh *shared
	// a base: its Pods; a copy (base set): what it places on its base and
	// takes from it
	base *Sim
	pods []*corev1.Pod
	add  []*corev1.Pod
	gone map[types.UID]bool

	once   sync.Once
	fw     framework.Framework
	snap   *schedcache.Snapshot // a base's
	lister fwk.SharedLister
	err    error

	byUIDOnce sync.Once
	byUID     map[types.UID]*corev1.Pod // a base's Pods, placed
}

var metricsOnce sync.Once

// New makes a Sim of st.
func New(st State) (*Sim, error) {
	metricsOnce.Do(metrics.Register) // the framework counts into them
	sh := &shared{version: st.Version, nodes: st.Nodes, missing: slices.Clone(st.Missing), registry: registryFor(st.Version)}
	var err error
	if sh.full, sh.static, err = profiles(); err != nil {
		return nil, err
	}
	sh.client = fake.NewClientset()
	sh.factory = informers.NewSharedInformerFactory(sh.client, 0)
	// the listers the plugins read, filled by hand: no informer runs
	fill := func(inf cache.SharedIndexInformer, objs ...runtime.Object) error {
		for _, o := range objs {
			if err := inf.GetIndexer().Add(o); err != nil {
				return err
			}
		}
		return nil
	}
	core, storage := sh.factory.Core().V1(), sh.factory.Storage().V1()
	for _, f := range []func() error{
		func() error { return fill(core.Nodes().Informer(), objs(st.Nodes)...) },
		func() error { return fill(core.Namespaces().Informer(), objs(st.Namespaces)...) },
		func() error { return fill(core.PersistentVolumeClaims().Informer(), objs(st.PVCs)...) },
		func() error { return fill(core.PersistentVolumes().Informer(), objs(st.PVs)...) },
		func() error { return fill(storage.StorageClasses().Informer(), objs(st.StorageClasses)...) },
		func() error { return fill(storage.CSINodes().Informer(), objs(st.CSINodes)...) },
		func() error { return fill(storage.CSIDrivers().Informer(), objs(st.CSIDrivers)...) },
		func() error { return fill(storage.VolumeAttachments().Informer()) },
		func() error { return fill(storage.CSIStorageCapacities().Informer()) },
		func() error { return fill(core.Services().Informer()) },
		func() error { return fill(core.ReplicationControllers().Informer()) },
		func() error { return fill(sh.factory.Apps().V1().ReplicaSets().Informer()) },
		func() error { return fill(sh.factory.Apps().V1().StatefulSets().Informer()) },
	} {
		if err := f(); err != nil {
			return nil, err
		}
	}
	// a Pod on a machine not among the Nodes (deleted before its Pods,
	// pinned to one gone) is no part of the snapshot, as in the scheduler's
	known := map[string]bool{}
	for _, n := range st.Nodes {
		known[n.Name] = true
	}
	pods := slices.DeleteFunc(slices.Clone(st.Pods), func(p *corev1.Pod) bool { return !known[p.Spec.NodeName] })
	return &Sim{sh: sh, pods: pods}, nil
}

func objs[T runtime.Object](in []T) []runtime.Object {
	out := make([]runtime.Object, len(in))
	for i, o := range in {
		out[i] = o
	}
	return out
}

// With is a copy of s with add placed (each with its Spec.NodeName) and
// the Pods whose UIDs are in gone taken away; s is unchanged. A copy
// shares its base's snapshot but for the machines it changes.
func (s *Sim) With(add []*corev1.Pod, gone []types.UID) *Sim {
	c := &Sim{sh: s.sh, base: s, gone: map[types.UID]bool{}}
	if s.base != nil {
		c.base = s.base
		maps.Copy(c.gone, s.gone)
	}
	for _, u := range gone {
		c.gone[u] = true
	}
	for _, p := range append(slices.Clone(s.add), add...) {
		if !c.gone[p.UID] {
			c.add = append(c.add, p)
		}
	}
	return c
}

// framework: this Sim's framework over its snapshot, made once — a base's
// of its Pods, a copy's of its base's with the machines it changes cloned.
func (s *Sim) framework() (framework.Framework, fwk.SharedLister, error) {
	s.once.Do(func() {
		if s.base == nil {
			s.snap = schedcache.NewSnapshot(s.pods, s.sh.nodes)
			s.lister = s.snap
		} else if _, _, err := s.base.framework(); err != nil {
			s.err = err
			return
		} else {
			s.lister = s.base.overlay(s.add, s.gone)
		}
		s.fw, s.err = s.sh.newFramework(s.sh.full, s.lister)
	})
	return s.fw, s.lister, s.err
}

// placed: a base's Pods on a machine, by UID.
func (s *Sim) placed() map[types.UID]*corev1.Pod {
	s.byUIDOnce.Do(func() {
		s.byUID = make(map[types.UID]*corev1.Pod, len(s.pods))
		for _, p := range s.pods {
			if p.Spec.NodeName != "" {
				s.byUID[p.UID] = p
			}
		}
	})
	return s.byUID
}

// overlay: the base's snapshot (made) with add placed and gone taken —
// the machines they are on cloned, the rest shared.
func (s *Sim) overlay(add []*corev1.Pod, gone map[types.UID]bool) *overlay {
	o := &overlay{base: s.snap, touched: map[string]*framework.NodeInfo{}, pvcs: map[string]bool{}}
	clone := func(node string) *framework.NodeInfo {
		if ni := o.touched[node]; ni != nil {
			return ni
		}
		b, err := s.snap.NodeInfos().Get(node)
		if err != nil {
			return nil // a machine the snapshot does not have
		}
		ni := b.(*framework.NodeInfo).SnapshotConcrete()
		o.touched[node] = ni
		return ni
	}
	byUID := s.placed()
	for u := range gone {
		if p := byUID[u]; p != nil {
			if ni := clone(p.Spec.NodeName); ni != nil {
				_ = ni.RemovePod(klog.Background(), p)
			}
		}
	}
	for _, p := range add {
		if ni := clone(p.Spec.NodeName); ni != nil {
			ni.AddPod(p)
		}
		for _, k := range claimsOf(p) {
			o.pvcs[k] = true
		}
	}
	// a claim whose every Pod is taken is used by none of the base's
	for u := range gone {
		if p := byUID[u]; p != nil {
			for _, k := range claimsOf(p) {
				if o.freed == nil {
					o.freed = map[string]bool{}
				}
				o.freed[k] = true
			}
		}
	}
	if len(o.freed) > 0 {
		for u, p := range byUID {
			if !gone[u] {
				for _, k := range claimsOf(p) {
					delete(o.freed, k)
				}
			}
		}
	}
	all, _ := s.snap.NodeInfos().List()
	o.list = make([]fwk.NodeInfo, len(all))
	for i, ni := range all {
		o.list[i] = ni
		if t := o.touched[ni.Node().Name]; t != nil {
			o.list[i] = t
		}
		if len(o.list[i].GetPodsWithAffinity()) > 0 {
			o.affinity = append(o.affinity, o.list[i])
		}
		if len(o.list[i].GetPodsWithRequiredAntiAffinity()) > 0 {
			o.anti = append(o.anti, o.list[i])
		}
	}
	return o
}

// overlay is a copy's snapshot: its base's, but for the machines touched.
type overlay struct {
	base     *schedcache.Snapshot
	touched  map[string]*framework.NodeInfo
	list     []fwk.NodeInfo
	affinity []fwk.NodeInfo
	anti     []fwk.NodeInfo
	pvcs     map[string]bool // claims of the Pods placed
	freed    map[string]bool // claims of the base's whose every Pod is taken
}

// claimsOf: the claims p uses, as namespace/name.
func claimsOf(p *corev1.Pod) []string {
	var out []string
	for _, v := range p.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			out = append(out, p.Namespace+"/"+v.PersistentVolumeClaim.ClaimName)
		}
	}
	return out
}

func (o *overlay) NodeInfos() fwk.NodeInfoLister           { return o }
func (o *overlay) StorageInfos() fwk.StorageInfoLister     { return o }
func (o *overlay) PodGroupStates() fwk.PodGroupStateLister { return o.base.PodGroupStates() }
func (o *overlay) List() ([]fwk.NodeInfo, error)           { return o.list, nil }
func (o *overlay) HavePodsWithAffinityList() ([]fwk.NodeInfo, error) {
	return o.affinity, nil
}
func (o *overlay) HavePodsWithRequiredAntiAffinityList() ([]fwk.NodeInfo, error) {
	return o.anti, nil
}

func (o *overlay) Get(name string) (fwk.NodeInfo, error) {
	if ni := o.touched[name]; ni != nil {
		return ni, nil
	}
	return o.base.NodeInfos().Get(name)
}

func (o *overlay) IsPVCUsedByPods(key string) bool {
	return o.pvcs[key] || (!o.freed[key] && o.base.IsPVCUsedByPods(key))
}

func (sh *shared) newFramework(p *config.KubeSchedulerProfile, lister fwk.SharedLister) (framework.Framework, error) {
	return frameworkruntime.NewFramework(context.Background(), sh.registry, p,
		frameworkruntime.WithClientSet(sh.client),
		frameworkruntime.WithInformerFactory(sh.factory),
		frameworkruntime.WithSnapshotSharedLister(lister),
		// what CSILimits reads of each machine (the scheduler shares one)
		frameworkruntime.WithSharedCSIManager(nodevolumelimits.NewCSIManager(sh.factory.Storage().V1().CSINodes().Lister())),
		frameworkruntime.WithParallelism(4),
	)
}

// Judge says, for each of nodes, whether pod (not placed) passes the
// default scheduler's filters there, the plugins' reasons when not, and
// for those it fits the preferred rules' score.
func (s *Sim) Judge(pod *corev1.Pod, nodes []string) []Verdict {
	out := make([]Verdict, len(nodes))
	for i, n := range nodes {
		out[i].Node = n
	}
	fw, snap, err := s.framework()
	if err != nil {
		return refuseAll(out, err.Error())
	}
	pod = forJudging(pod)
	ctx := context.Background()
	state := framework.NewCycleState()
	pre, st, _ := fw.RunPreFilterPlugins(ctx, state, pod)
	if !st.IsSuccess() {
		out = refuseAll(out, st.Reasons()...)
		for i := range out {
			out[i].Plugin = st.Plugin()
		}
		return out
	}
	var feasible []fwk.NodeInfo
	at := map[string]int{}
	for i := range out {
		ni, err := snap.NodeInfos().Get(out[i].Node)
		switch {
		case err != nil:
			out[i].Reasons = []string{fmt.Sprintf("node %q not found", out[i].Node)}
			continue
		case pre != nil && !pre.AllNodes() && !pre.NodeNames.Has(out[i].Node):
			out[i].Reasons = []string{"node(s) didn't satisfy the plugins' pre-filter"}
			continue
		}
		if st := fw.RunFilterPlugins(ctx, state, pod, ni); !st.IsSuccess() {
			out[i].Reasons, out[i].Plugin = st.Reasons(), st.Plugin()
			continue
		}
		out[i].Fits = true
		at[out[i].Node] = i
		feasible = append(feasible, ni)
	}
	if len(feasible) == 0 {
		return out
	}
	if st := fw.RunPreScorePlugins(ctx, state, pod, feasible); !st.IsSuccess() && !st.IsSkip() {
		return out // no scores: all equal
	}
	scores, st := fw.RunScorePlugins(ctx, state, pod, feasible)
	if !st.IsSuccess() {
		return out
	}
	for _, sc := range scores {
		out[at[sc.Name]].Score = sc.TotalScore
	}
	return out
}

func refuseAll(out []Verdict, reasons ...string) []Verdict {
	for i := range out {
		out[i].Fits, out[i].Reasons = false, reasons
	}
	return out
}

// forJudging: pod as the scheduler takes it — not placed.
func forJudging(pod *corev1.Pod) *corev1.Pod {
	if pod.Spec.NodeName == "" {
		return pod
	}
	p := pod.DeepCopy()
	p.Spec.NodeName = ""
	return p
}

// Static says whether pod could go on node by what reads no other Pod:
// its name, being cordoned, taints, node affinity and selectors, and the
// node's allocatable alone.
func (s *Sim) Static(pod *corev1.Pod, node string) bool {
	sh := s.sh
	sh.staticOnce.Do(func() {
		sh.staticFW, sh.staticErr = sh.newFramework(sh.static, schedcache.NewSnapshot(nil, sh.nodes))
	})
	if sh.staticErr != nil {
		return false
	}
	var n *corev1.Node
	for _, x := range sh.nodes {
		if x.Name == node {
			n = x
		}
	}
	if n == nil {
		return false
	}
	pod = forJudging(pod)
	ctx := context.Background()
	state := framework.NewCycleState()
	pre, st, _ := sh.staticFW.RunPreFilterPlugins(ctx, state, pod)
	if !st.IsSuccess() || (pre != nil && !pre.AllNodes() && !pre.NodeNames.Has(node)) {
		return false
	}
	ni := framework.NewNodeInfo()
	ni.SetNode(n)
	return sh.staticFW.RunFilterPlugins(ctx, state, pod, ni).IsSuccess()
}

// Blind: the kinds pod needs read that this snapshot could not — the
// volume kinds for a Pod with claims, namespaces for a term with a
// namespaceSelector — in a fixed order; none: it can be judged.
func (s *Sim) Blind(pod *corev1.Pod) []Kind {
	need := map[Kind]bool{}
	for _, v := range pod.Spec.Volumes {
		if v.PersistentVolumeClaim != nil || v.Ephemeral != nil {
			for _, k := range volumeKinds {
				need[k] = true
			}
		}
	}
	if hasNamespaceSelector(pod) {
		need[KindNamespaces] = true
	}
	var out []Kind
	for _, k := range append([]Kind{KindNamespaces}, volumeKinds...) {
		if need[k] && slices.Contains(s.sh.missing, k) {
			out = append(out, k)
		}
	}
	return out
}

func hasNamespaceSelector(pod *corev1.Pod) bool {
	a := pod.Spec.Affinity
	if a == nil {
		return false
	}
	var terms []corev1.PodAffinityTerm
	if a.PodAffinity != nil {
		terms = append(terms, a.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution...)
		for _, w := range a.PodAffinity.PreferredDuringSchedulingIgnoredDuringExecution {
			terms = append(terms, w.PodAffinityTerm)
		}
	}
	if a.PodAntiAffinity != nil {
		terms = append(terms, a.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution...)
		for _, w := range a.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution {
			terms = append(terms, w.PodAffinityTerm)
		}
	}
	return slices.ContainsFunc(terms, func(t corev1.PodAffinityTerm) bool { return t.NamespaceSelector != nil })
}

// Version: the cluster's Kubernetes version the snapshot is of ("" unknown).
func (s *Sim) Version() string { return s.sh.version }

// Nodes: the names of the snapshot's machines, sorted.
func (s *Sim) Nodes() []string {
	out := make([]string, 0, len(s.sh.nodes))
	for _, n := range s.sh.nodes {
		out = append(out, n.Name)
	}
	sort.Strings(out)
	return out
}
