// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"fmt"
	"runtime"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/gpures"
	"github.com/mrhaoxx/devpod/internal/schedsim"
)

// The design's measure (2026-12-02): with a snapshot the size of shanhu's
// (356 machines, its Pods) and b300's other clusters, a queue round stays
// under 2 s and a replica's memory grows by at most 512 MiB.

// benchCluster: a cluster's machines of 8 cards and 20 Pods on each, a
// tenth of them with rules about other Pods.
type benchCluster struct {
	name  string
	nodes []*corev1.Node
	pods  []*corev1.Pod // as the API server gives them (not slimmed)
}

func benchClusters() []benchCluster {
	out := []benchCluster{benchClusterOf("shanhu", 356)}
	for i := range 8 {
		out = append(out, benchClusterOf(fmt.Sprintf("c%d", i), 20))
	}
	return out
}

func benchClusterOf(name string, machines int) benchCluster {
	c := benchCluster{name: name}
	for m := range machines {
		node := fmt.Sprintf("%s-n%03d", name, m)
		rl := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("192"), corev1.ResourceMemory: resource.MustParse("2Ti"),
			corev1.ResourcePods: resource.MustParse("110"), gpures.NVIDIA: resource.MustParse("8")}
		c.nodes = append(c.nodes, &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: node, Labels: map[string]string{hostnameLabel: node, "topology.kubernetes.io/zone": fmt.Sprintf("z%d", m%8),
				"nvidia.com/gpu.product": "NVIDIA-H100-80GB-HBM3", "node.kubernetes.io/instance-type": "gpu-8x"}},
			Status: corev1.NodeStatus{Allocatable: rl, Capacity: rl, Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}},
		})
		for k := range 20 {
			c.pods = append(c.pods, benchPod(fmt.Sprintf("%s-p%03d-%02d", name, m, k), node, (m*20+k)%10 == 0))
		}
	}
	return c
}

// benchPod: a Pod as a workload's: two containers with their environment,
// mounts, probes; its status; ruled — a rule about other Pods (by turns
// required anti-affinity, preferred affinity, a spread over zones).
func benchPod(name, node string, ruled bool) *corev1.Pod {
	var env []corev1.EnvVar
	for i := range 30 {
		env = append(env, corev1.EnvVar{Name: fmt.Sprintf("SETTING_%02d", i), Value: "a value of some forty characters, roughly"})
	}
	mounts := []corev1.VolumeMount{{Name: "data", MountPath: "/data"}, {Name: "cache", MountPath: "/cache"}, {Name: "shm", MountPath: "/dev/shm"}}
	ctr := func(n string, cpu string) corev1.Container {
		return corev1.Container{Name: n, Image: "registry.example.com/team/" + n + ":v1.2.3", Command: []string{"/bin/sh", "-c", "exec /app/run --flag --other-flag"},
			Env: env, VolumeMounts: mounts,
			Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse("4Gi")},
				Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse("4Gi")}},
			ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/ready"}}, PeriodSeconds: 10}}
	}
	app := fmt.Sprintf("svc-%d", len(name)%37)
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "team", UID: types.UID(name), Labels: map[string]string{"app": app, "pod-template-hash": "5f7d8c9b6"},
			Annotations:     map[string]string{"kubectl.kubernetes.io/restartedAt": "2026-11-30T10:00:00Z", "prometheus.io/scrape": "true"},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: app + "-5f7d8c9b6", UID: "rs-uid"}},
			ManagedFields:   []metav1.ManagedFieldsEntry{{Manager: "kube-controller-manager", Operation: metav1.ManagedFieldsOperationUpdate, FieldsType: "FieldsV1", FieldsV1: &metav1.FieldsV1{Raw: make([]byte, 2048)}}}},
		Spec: corev1.PodSpec{NodeName: node, Containers: []corev1.Container{ctr("main", "1"), ctr("sidecar", "100m")},
			Volumes: []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/mnt/data"}}},
				{Name: "cache", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
				{Name: "shm", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.1.2.3",
			Conditions:        []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}, {Type: corev1.PodScheduled, Status: corev1.ConditionTrue}},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "main", Ready: true, ImageID: "sha256:0123456789abcdef"}, {Name: "sidecar", Ready: true, ImageID: "sha256:fedcba9876543210"}}},
	}
	if ruled {
		term := corev1.PodAffinityTerm{LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": app}}, TopologyKey: hostnameLabel}
		switch len(name) % 3 {
		case 0:
			p.Spec.Affinity = &corev1.Affinity{PodAntiAffinity: &corev1.PodAntiAffinity{RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{term}}}
		case 1:
			p.Spec.Affinity = &corev1.Affinity{PodAffinity: &corev1.PodAffinity{PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{{Weight: 50, PodAffinityTerm: term}}}}
		default:
			p.Spec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{{MaxSkew: 1, TopologyKey: "topology.kubernetes.io/zone",
				WhenUnsatisfiable: corev1.ScheduleAnyway, LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": app}}}}
		}
	}
	return p
}

// simOfBench: c's Sim, its Pods slimmed as the console's informers keep them.
func simOfBench(tb testing.TB, c benchCluster) *schedsim.Sim {
	st := schedsim.State{Version: "v1.36.0", Nodes: c.nodes, Missing: []schedsim.Kind{}}
	for _, p := range c.pods {
		o, err := schedsim.Slim(p)
		if err != nil {
			tb.Fatal(err)
		}
		st.Pods = append(st.Pods, o.(*corev1.Pod))
	}
	sim, err := schedsim.New(st)
	if err != nil {
		tb.Fatal(err)
	}
	return sim
}

// benchJobs: n jobs waiting — of one to four machines of 8 or 4 cards; a
// tenth a job of roles whose store sits beside its prefill, one a machine.
func benchJobs(cluster string, n int) []qEntry {
	var out []qEntry
	for i := range n {
		name := fmt.Sprintf("%s-j%03d", cluster, i)
		j := qjob(name, int32(i%3), int32(1+i%4), int32(4+4*(i%2)), 4*time.Hour, time.Duration(i)*time.Second)
		j.Spec.Owner = fmt.Sprintf("u%d", i%17)
		j.Spec.Template = devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: "x", Command: []string{"true"}}}}}
		if i%10 == 0 {
			beside := func(role, anti string) *corev1.Affinity {
				t := func(r string) corev1.PodAffinityTerm {
					return corev1.PodAffinityTerm{LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{jobRoleLabel: r}},
						TopologyKey: hostnameLabel, MatchLabelKeys: []string{"devpod.io/job"}}
				}
				return &corev1.Affinity{PodAffinity: &corev1.PodAffinity{RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{t(role)}},
					PodAntiAffinity: &corev1.PodAntiAffinity{RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{t(anti)}}}
			}
			tmpl := func(a *corev1.Affinity) devpodv1alpha1.PodWorkloadSpec {
				return devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Affinity: a, Containers: []corev1.Container{{Name: "main", Image: "x", Command: []string{"true"}}}}}
			}
			j.Spec.Nodes, j.Spec.GPUsPerNode, j.Spec.Tasks = 0, 0, 4
			j.Spec.Roles = []devpodv1alpha1.JobRole{
				{Name: "prefill", Replicas: 2, Master: true, GPUs: 8, CPUs: resource.MustParse("24"), Template: tmpl(nil)},
				{Name: "store", Replicas: 2, CPUs: resource.MustParse("4"), Template: tmpl(beside("prefill", "store"))},
			}
		}
		out = append(out, jobEntry(j))
	}
	return out
}

// benchView: c's view — its machines, half of them with their cards
// taken by a running job each, n jobs waiting — asking sim.
func benchView(c benchCluster, sim *schedsim.Sim, n int) queueView {
	var ms []qMachine
	var runs []qRun
	for i, node := range c.nodes {
		ms = append(ms, qMachine{Name: node.Name, Cap: amount{8, 192000}, OthersCPU: 22000})
		if i%2 == 0 {
			runs = append(runs, qrun(fmt.Sprintf("%s-run%03d", c.name, i), 0, false, 8, time.Duration(1+i%9)*time.Hour, -time.Hour, node.Name))
		}
	}
	v := entriesView(ms, runs, benchJobs(c.name, n)...)
	r := &rulesJudge{sim: sim, ns: "devpods", real: map[string]bool{}, uids: map[string][]types.UID{}, devpods: map[string]*devpodv1alpha1.DevPod{},
		asWritten: func(string, string) bool { return false }, sims: map[string]*schedsim.Sim{}, pods: map[string]*corev1.Pod{}}
	for _, run := range runs {
		r.real[run.Key] = true // running: its Pods are the cluster's own
	}
	v.Rules = r
	return v
}

// A round over every cluster: shanhu with 200 jobs waiting, the others 20.
func BenchmarkQueueRoundRules(b *testing.B) {
	cs := benchClusters()
	sims := make([]*schedsim.Sim, len(cs))
	for i, c := range cs {
		sims[i] = simOfBench(b, c)
	}
	b.ResetTimer()
	for range b.N {
		started, waits := 0, 0
		for i, c := range cs {
			n := 20
			if i == 0 {
				n = 200
			}
			p := planQueue(benchView(c, sims[i], n))
			started += len(p.Starts)
			waits += len(p.Waits)
		}
		b.ReportMetric(float64(started), "starts")
		b.ReportMetric(float64(waits), "waits")
	}
}

// The slimmed Pods and Nodes of every cluster, and a Sim of each judged
// once (its framework and snapshot made), then a round's copies: the heap
// grows by at most 512 MiB.
func TestSnapshotMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("builds b300's clusters")
	}
	heap := func() uint64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	before := heap()
	var sims []*schedsim.Sim
	for _, c := range benchClusters() {
		sim := simOfBench(t, c)
		sim.Judge(benchPod("probe", "", true), []string{c.nodes[0].Name})
		sims = append(sims, sim)
	}
	steady := heap()
	// a round's copies, all kept at once (as a judge keeps them)
	var views []queueView
	for i, c := range benchClusters() {
		n := 20
		if i == 0 {
			n = 200
		}
		v := benchView(c, sims[i], n)
		planQueue(v)
		views = append(views, v)
	}
	peak := heap()
	copies := 0
	for _, v := range views {
		copies += len(v.Rules.(*rulesJudge).sims)
	}
	t.Logf("steady %d MiB, during a round %d MiB (%d copies)", (steady-before)>>20, (peak-before)>>20, copies)
	if peak-before > 512<<20 {
		t.Fatalf("grew by %d MiB — want at most 512", (peak-before)>>20)
	}
	runtime.KeepAlive(sims)
	runtime.KeepAlive(views)
}
