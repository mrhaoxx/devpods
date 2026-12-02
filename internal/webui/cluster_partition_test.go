// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/agent"
	"github.com/mrhaoxx/devpod/internal/audit/store"
	"github.com/mrhaoxx/devpod/internal/gpures"
	"github.com/mrhaoxx/devpod/internal/webui"
)

// A job of a partition of two clusters starts in the one with room — its
// cluster said in its status, its rank made there — and, its start timed
// out, waits again with no cluster: its next start may be anywhere.
func TestQueuePartitionJobStarts(t *testing.T) {
	w := setupWorldWith(t, func(c string) agent.Info { return agent.Info{Cluster: c, Capabilities: []string{agent.CapJobs}} })
	queueOn(w.s)
	clock := time.Now()
	w.s.Queue.Now = func() time.Time { return clock }
	w.s.DefaultQuota = devpodv1alpha1.UserQuota{MaxDevPods: ptr.To(int32(100)), Compute: corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse("1000"), corev1.ResourceMemory: resource.MustParse("4Ti")}}
	ctx := context.Background()
	// a reservable machine of 8 cards in each cluster
	for _, m := range []struct {
		c    client.Client
		name string
	}{{w.a, "pq-a1"}, {w.b, "pq-b1"}} {
		n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: m.name, Labels: map[string]string{devpodv1alpha1.ReservableNodeLabel: "true"}}}
		if err := m.c.Create(ctx, n); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.c.Delete(context.Background(), n) })
		n.Status.Allocatable = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("192"), gpures.NVIDIA: resource.MustParse("8")}
		n.Status.Capacity = n.Status.Allocatable
		if err := m.c.Status().Update(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	// a's cards are held by other pods (its agent says): b has room
	w.s.SetOtherUsageForTest(func(c string) map[string]agent.NodeUsage {
		if c == "a" {
			return map[string]agent.NodeUsage{"pq-a1": {GPU: 8}}
		}
		return nil
	})
	for _, name := range []string{"a", "b"} {
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			var c devpodv1alpha1.Cluster
			if err := w.a.Get(ctx, types.NamespacedName{Name: name}, &c); err != nil {
				return err
			}
			c.Spec.Partitions = []string{"pq"}
			return w.a.Update(ctx, &c)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	src := &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: "pq-alice-dev1", Namespace: "devpods"}, Spec: devpodv1alpha1.DevPodSpec{Owner: "pq-alice",
		Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Image: "x"}}}}}}
	if err := w.a.Create(ctx, src); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.a.Delete(context.Background(), src) })
	var id string
	w.until("the job is had", func() bool {
		code, out, _ := w.call("pq-alice", "POST", "/api/clusters/a/jobs",
			`{"from":{"devpod":"pq-alice-dev1"},"partition":"pq","nodes":1,"gpus":4,"cpus":4,"command":"true"}`)
		if code == http.StatusCreated {
			id, _ = out["id"].(string)
		}
		return id != ""
	})
	// waiting, in no cluster yet: listed once, saying its partition; it
	// may be held and let go
	_, list, _ := w.call("pq-alice", "GET", "/api/jobs?mine=1", "")
	listed := 0
	for _, it := range list["items"].([]any) {
		if m := it.(map[string]any); m["id"] == id {
			listed++
			if m["partition"] != "pq" || m["cluster"] != nil {
				t.Fatalf("listed as %v", m)
			}
		}
	}
	if listed != 1 {
		t.Fatalf("listed %d times", listed)
	}
	for _, held := range []string{"true", "false"} {
		if code, out, _ := w.call("pq-alice", "PATCH", "/api/jobs/"+id, `{"held":`+held+`}`); code != http.StatusOK {
			t.Fatalf("held %s: %d %v", held, code, out)
		}
	}
	var j devpodv1alpha1.Job
	w.until("it starts", func() bool {
		w.s.QueueRound(ctx)
		return w.a.Get(ctx, types.NamespacedName{Name: id}, &j) == nil && j.Status.Phase == devpodv1alpha1.JobStarting
	})
	if j.Status.Cluster != "b" || j.Spec.Cluster != "" || j.Spec.Partition != "pq" {
		t.Fatalf("started: spec cluster %q partition %q, status cluster %q", j.Spec.Cluster, j.Spec.Partition, j.Status.Cluster)
	}
	if _, v, _ := w.call("pq-alice", "GET", "/api/jobs/"+id, ""); v["cluster"] != "b" || v["partition"] != "pq" {
		t.Fatalf("shown as %v", v)
	}
	w.until("its rank is in b", func() bool {
		var d devpodv1alpha1.DevPod
		return w.b.Get(ctx, types.NamespacedName{Namespace: "devpods", Name: "pq-alice-" + id + "-0"}, &d) == nil
	})
	// its ranks never all run: past the gang timeout it waits again, of no
	// cluster
	clock = clock.Add(10 * time.Minute)
	w.until("it waits again, of no cluster", func() bool {
		w.s.QueueRound(ctx)
		return w.a.Get(ctx, types.NamespacedName{Name: id}, &j) == nil && j.Status.Phase == devpodv1alpha1.JobQueued && j.Status.Cluster == ""
	})
}

// A job of a partition that may cross clusters, no one of which can take
// it alone: its ranks start in both, each recorded with its cluster, rank
// 0 found at its machine's address; cancelled, its ranks go from both.
func TestQueueCrossClusterJob(t *testing.T) {
	w := setupWorldWith(t, func(c string) agent.Info { return agent.Info{Cluster: c, Capabilities: []string{agent.CapJobs}} })
	queueOn(w.s)
	w.s.DefaultQuota = devpodv1alpha1.UserQuota{MaxDevPods: ptr.To(int32(100)), Compute: corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse("1000"), corev1.ResourceMemory: resource.MustParse("4Ti")}}
	ctx := context.Background()
	for _, m := range []struct {
		c    client.Client
		name string
		ip   string
	}{{w.a, "px-a1", "10.0.0.1"}, {w.b, "px-b1", "10.0.0.2"}} {
		n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: m.name, Labels: map[string]string{devpodv1alpha1.ReservableNodeLabel: "true"}}}
		if err := m.c.Create(ctx, n); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.c.Delete(context.Background(), n) })
		n.Status.Allocatable = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("192"), gpures.NVIDIA: resource.MustParse("8")}
		n.Status.Capacity = n.Status.Allocatable
		n.Status.Addresses = []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: m.ip}}
		if err := m.c.Status().Update(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"a", "b"} {
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			var c devpodv1alpha1.Cluster
			if err := w.a.Get(ctx, types.NamespacedName{Name: name}, &c); err != nil {
				return err
			}
			c.Spec.Partitions = []string{"px"}
			return w.a.Update(ctx, &c)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	src := &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: "px-alice-dev1", Namespace: "devpods"}, Spec: devpodv1alpha1.DevPodSpec{Owner: "px-alice",
		Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Image: "x"}}}}}}
	if err := w.a.Create(ctx, src); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.a.Delete(context.Background(), src) })
	var id string
	w.until("the job is had", func() bool {
		code, out, _ := w.call("px-alice", "POST", "/api/clusters/a/jobs",
			`{"from":{"devpod":"px-alice-dev1"},"partition":"px","allowCrossCluster":true,"privileges":{"hostNetwork":true},"nodes":2,"gpus":8,"cpus":4,"command":"true"}`)
		if code == http.StatusCreated {
			id, _ = out["id"].(string)
		}
		return id != ""
	})
	var j devpodv1alpha1.Job
	w.until("it starts", func() bool {
		w.s.QueueRound(ctx)
		return w.a.Get(ctx, types.NamespacedName{Name: id}, &j) == nil && j.Status.Phase == devpodv1alpha1.JobStarting
	})
	if len(j.Status.Ranks) != 2 || j.Status.Ranks[0].Cluster == "" || j.Status.Ranks[0].Cluster == j.Status.Ranks[1].Cluster || j.Status.Cluster != j.Status.Ranks[0].Cluster {
		t.Fatalf("ranks %+v, status cluster %q", j.Status.Ranks, j.Status.Cluster)
	}
	in := map[string]client.Client{"a": w.a, "b": w.b}
	ip0 := map[string]string{"a": "10.0.0.1", "b": "10.0.0.2"}[j.Status.Ranks[0].Cluster]
	for _, r := range j.Status.Ranks {
		var d devpodv1alpha1.DevPod
		w.until("rank "+r.DevPod+" in "+r.Cluster, func() bool {
			return in[r.Cluster].Get(ctx, types.NamespacedName{Namespace: "devpods", Name: r.DevPod}, &d) == nil
		})
		for _, e := range d.Spec.Pod.Spec.Containers[0].Env {
			if e.Name == "MASTER_ADDR" && e.Value != ip0 {
				t.Fatalf("rank %d finds rank 0 at %q, not %q", r.Rank, e.Value, ip0)
			}
		}
	}
	// rank 1's output is read in its own cluster
	asked := ""
	w.s.PodLogs = func(_ context.Context, cluster, _, _, _ string, _ bool) (io.ReadCloser, error) {
		asked = cluster
		return io.NopCloser(strings.NewReader("hi\n")), nil
	}
	if code, _, _ := w.call("px-alice", "GET", "/api/jobs/"+id+"/logs?rank=1", ""); code != http.StatusOK || asked != j.Status.Ranks[1].Cluster {
		t.Fatalf("rank 1's logs: %d, asked of %q, not %q", code, asked, j.Status.Ranks[1].Cluster)
	}
	if code, out, _ := w.call("px-alice", "DELETE", "/api/jobs/"+id, ""); code != http.StatusNoContent && code != http.StatusOK {
		t.Fatalf("cancel: %d %v", code, out)
	}
	for _, r := range j.Status.Ranks {
		w.until("rank "+r.DevPod+" gone from "+r.Cluster, func() bool {
			w.s.QueueRound(ctx)
			var d devpodv1alpha1.DevPod
			return in[r.Cluster].Get(ctx, types.NamespacedName{Namespace: "devpods", Name: r.DevPod}, &d) != nil
		})
	}
}

// partitionWorld: the two-cluster world, both clusters running jobs, in
// partition part, each with the machines given (name: cards).
func partitionWorld(t *testing.T, part string, a, b map[string]int64) *world {
	t.Helper()
	w := setupWorldWith(t, func(c string) agent.Info { return agent.Info{Cluster: c, Capabilities: []string{agent.CapJobs}} })
	queueOn(w.s)
	w.s.DefaultQuota = devpodv1alpha1.UserQuota{MaxDevPods: ptr.To(int32(100)), Compute: corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse("1000"), corev1.ResourceMemory: resource.MustParse("4Ti")}}
	ctx := context.Background()
	for c, ms := range map[client.Client]map[string]int64{w.a: a, w.b: b} {
		for name, cards := range ms {
			n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{devpodv1alpha1.ReservableNodeLabel: "true"}}}
			if err := c.Create(ctx, n); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Delete(context.Background(), n) })
			n.Status.Allocatable = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("192"), gpures.NVIDIA: *resource.NewQuantity(cards, resource.DecimalSI)}
			n.Status.Capacity = n.Status.Allocatable
			n.Status.Addresses = []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.0.0.9"}}
			if err := c.Status().Update(ctx, n); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, name := range []string{"a", "b"} {
		partitionsOf(t, w, name, part)
	}
	src := &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: part + "-alice-dev1", Namespace: "devpods"}, Spec: devpodv1alpha1.DevPodSpec{Owner: part + "-alice",
		Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Image: "x"}}}}}}
	if err := w.a.Create(ctx, src); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.a.Delete(context.Background(), src) })
	return w
}

// partitionsOf makes cluster's partitions these.
func partitionsOf(t *testing.T, w *world, cluster string, partitions ...string) {
	t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var c devpodv1alpha1.Cluster
		if err := w.a.Get(context.Background(), types.NamespacedName{Name: cluster}, &c); err != nil {
			return err
		}
		c.Spec.Partitions = partitions
		return w.a.Update(context.Background(), &c)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// submitTo submits body (from part-alice's DevPod) and says its id.
func submitTo(t *testing.T, w *world, part, body string) string {
	t.Helper()
	var id string
	w.until("the job is had", func() bool {
		code, out, _ := w.call(part+"-alice", "POST", "/api/clusters/a/jobs", `{"from":{"devpod":"`+part+`-alice-dev1"},"partition":"`+part+`",`+body+`}`)
		if code == http.StatusCreated {
			id, _ = out["id"].(string)
		}
		return id != ""
	})
	return id
}

// setStatus rewrites job id's status as change says.
func setStatus(t *testing.T, w *world, id string, change func(*devpodv1alpha1.JobStatus)) {
	t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var j devpodv1alpha1.Job
		if err := w.a.Get(context.Background(), types.NamespacedName{Name: id}, &j); err != nil {
			return err
		}
		change(&j.Status)
		return w.a.Status().Update(context.Background(), &j)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A job across clusters, one of which is away (never joined since the
// console began): not followed — none of its ranks is taken for gone.
func TestQueueCrossJobKeptWhileAClusterIsAway(t *testing.T) {
	w := partitionWorld(t, "pk", map[string]int64{"pk-a1": 8}, map[string]int64{"pk-b1": 8})
	ctx := context.Background()
	far := &devpodv1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "pkfar"}, Spec: devpodv1alpha1.ClusterSpec{Partitions: []string{"pk"}}}
	if err := w.a.Create(ctx, far); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.a.Delete(context.Background(), far) })
	id := submitTo(t, w, "pk", `"allowCrossCluster":true,"privileges":{"hostNetwork":true},"nodes":2,"gpus":8,"cpus":4,"command":"true"`)
	long := metav1.NewTime(time.Now().Add(-time.Hour))
	setStatus(t, w, id, func(st *devpodv1alpha1.JobStatus) {
		st.Phase, st.Cluster, st.Attempts, st.AttemptAt, st.StartedAt = devpodv1alpha1.JobRunning, "a", 1, &long, &long
		st.Ranks = []devpodv1alpha1.JobRank{{Rank: 0, Cluster: "a", Node: "pk-a1", DevPod: "pk-alice-" + id + "-0"}, {Rank: 1, Cluster: "pkfar", Node: "pk-f1", DevPod: "pk-alice-" + id + "-1"}}
	})
	for range 3 {
		w.s.QueueRound(ctx)
	}
	var j devpodv1alpha1.Job
	if err := w.a.Get(ctx, types.NamespacedName{Name: id}, &j); err != nil || j.Status.Phase != devpodv1alpha1.JobRunning {
		t.Fatalf("with a cluster of its away: %s %s %v (%v)", j.Status.Phase, j.Status.Reason, j.Status.Detail, err)
	}
}

// A start whose status was never written (its job changed meanwhile):
// its ranks stay where they were made — the job's next start there takes
// them, and cancelled, they go from there.
func TestQueuePartitionStartNeverSaid(t *testing.T) {
	w := partitionWorld(t, "pn", map[string]int64{"pn-a1": 8}, map[string]int64{"pn-b1": 8})
	ctx := context.Background()
	w.s.SetOtherUsageForTest(func(c string) map[string]agent.NodeUsage {
		if c == "a" {
			return map[string]agent.NodeUsage{"pn-a1": {GPU: 8}}
		}
		return nil
	})
	unsaid := func(id string) {
		setStatus(t, w, id, func(st *devpodv1alpha1.JobStatus) {
			st.Phase, st.Cluster, st.Ranks, st.Attempts, st.AttemptAt = devpodv1alpha1.JobQueued, "", nil, 0, nil
		})
	}
	rankIn := func(c client.Client, id string) bool {
		var d devpodv1alpha1.DevPod
		return c.Get(ctx, types.NamespacedName{Namespace: "devpods", Name: "pn-alice-" + id + "-0"}, &d) == nil && d.DeletionTimestamp == nil
	}
	started := func(id string) devpodv1alpha1.Job {
		var j devpodv1alpha1.Job
		w.until("it starts", func() bool {
			w.s.QueueRound(ctx)
			return w.a.Get(ctx, types.NamespacedName{Name: id}, &j) == nil && j.Status.Phase == devpodv1alpha1.JobStarting
		})
		return j
	}
	id := submitTo(t, w, "pn", `"nodes":1,"gpus":4,"cpus":4,"command":"true"`)
	if j := started(id); j.Status.Cluster != "b" || !rankIn(w.b, id) {
		t.Fatalf("started in %q", j.Status.Cluster)
	}
	// its start not said; a has room now: it starts again where its rank is
	unsaid(id)
	w.s.SetOtherUsageForTest(nil)
	if j := started(id); j.Status.Cluster != "b" || rankIn(w.a, id) {
		t.Fatalf("started again in %q; a rank in a: %v", j.Status.Cluster, rankIn(w.a, id))
	}
	// not said again, and cancelled: its rank goes from b
	unsaid(id)
	if code, out, _ := w.call("pn-alice", "DELETE", "/api/jobs/"+id, ""); code != http.StatusNoContent && code != http.StatusOK {
		t.Fatalf("cancel: %d %v", code, out)
	}
	w.until("its rank is gone from b", func() bool {
		w.s.QueueRound(ctx)
		return !rankIn(w.b, id)
	})
}

// Crossing clusters, a cluster none of whose machines could hold a rank
// does not refuse it: the others hold it between them.
func TestSubmitCrossClusterBesideAClusterOfSmallerCards(t *testing.T) {
	w := partitionWorld(t, "ps", map[string]int64{"ps-a1": 8, "ps-a2": 8}, map[string]int64{"ps-b1": 4})
	var code int
	var out map[string]any
	w.until("its source is seen", func() bool {
		code, out, _ = w.call("ps-alice", "POST", "/api/clusters/a/jobs",
			`{"from":{"devpod":"ps-alice-dev1"},"partition":"ps","allowCrossCluster":true,"privileges":{"hostNetwork":true},"nodes":2,"gpus":8,"command":"true","dryRun":true}`)
		return code != http.StatusNotFound
	})
	if code != http.StatusOK {
		t.Fatalf("dry run: %d %v", code, out)
	}
}

// countingReader counts the reads of the reservations it passes on.
type countingReader struct {
	client.Reader
	reservationLists *atomic.Int32
}

func (c countingReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if _, ok := list.(*devpodv1alpha1.NodeReservationList); ok {
		c.reservationLists.Add(1)
	}
	return c.Reader.List(ctx, list, opts...)
}

// One request for the free cards reads the reservations once, however
// many clusters it covers (they are read from the API server, not a
// cache); so does a round of the queue with nothing to start.
func TestReservationsReadOncePerRequest(t *testing.T) {
	w := partitionWorld(t, "pr", map[string]int64{"pr-a1": 8}, map[string]int64{"pr-b1": 8})
	w.s.Reservations = &webui.ReservationRules{}
	var n atomic.Int32
	w.s.Reader = countingReader{Reader: w.s.Reader, reservationLists: &n}
	var items []any
	w.until("both clusters say their free cards", func() bool {
		n.Store(0)
		code, out, _ := w.call("pr-alice", "GET", "/api/jobs/free", "")
		items, _ = out["items"].([]any)
		return code == http.StatusOK && len(items) == 2
	})
	if got := n.Load(); got != 1 {
		t.Fatalf("the free cards of %d clusters read the reservations %d times", len(items), got)
	}
	// a job waiting (a's cards are held by other pods): the round plans
	// both clusters as one
	w.s.SetOtherUsageForTest(func(c string) map[string]agent.NodeUsage {
		if c == "a" {
			return map[string]agent.NodeUsage{"pr-a1": {GPU: 8}}
		}
		return nil
	})
	submitTo(t, w, "pr", `"nodes":2,"gpus":8,"cpus":4,"command":"true","allowCrossCluster":true,"privileges":{"hostNetwork":true}`)
	n.Store(0)
	w.s.QueueRound(context.Background())
	if got := n.Load(); got != 1 {
		t.Fatalf("a round over 2 clusters read the reservations %d times", got)
	}
}

// A console of one cluster has no Cluster objects to read — nor, as the
// chart installs it, leave to: it does not ask for them (asking through
// the cache would wait for ever, and with it every job list and every
// round of the queue).
func TestOneClusterConsoleReadsNoClusters(t *testing.T) {
	s := &webui.Server{} // no client at all: a read would panic
	if got := s.PartitionClustersForTest(context.Background()); got != nil {
		t.Fatalf("partitions: %v", got)
	}
	if got := s.ClusterNamesForTest(context.Background()); got != nil {
		t.Fatalf("clusters: %v", got)
	}
}

// A partition job's picture has a group per cluster of it — only those
// the viewer is shown (as the free cards are).
func TestJobWaitPartitionClusters(t *testing.T) {
	w := partitionWorld(t, "pw", map[string]int64{"pw-a1": 8}, map[string]int64{"pw-b1": 8})
	w.s.SetOtherUsageForTest(func(c string) map[string]agent.NodeUsage {
		return map[string]agent.NodeUsage{"pw-a1": {GPU: 8}, "pw-b1": {GPU: 8}}
	})
	id := submitTo(t, w, "pw", `"nodes":1,"gpus":8,"cpus":4,"command":"true"`)
	w.until("it waits", func() bool {
		w.s.QueueRound(context.Background())
		var j devpodv1alpha1.Job
		return w.a.Get(context.Background(), types.NamespacedName{Name: id}, &j) == nil && j.Status.Phase == devpodv1alpha1.JobQueued && j.Status.Reason != ""
	})
	groups := func(user string) []string {
		code, out, _ := w.call(user, "GET", "/api/jobs/"+id+"/wait", "")
		if code != http.StatusOK {
			t.Fatalf("%s: %d %v", user, code, out)
		}
		var cs []string
		for _, g := range out["groups"].([]any) {
			for _, c := range g.(map[string]any)["clusters"].([]any) {
				cs = append(cs, c.(string))
			}
		}
		slices.Sort(cs)
		return cs
	}
	if got := groups("pw-alice"); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("the owner: %v", got)
	}
	setRules(t, devpodv1alpha1.AccessRule{Cluster: "b", Subject: &devpodv1alpha1.AccessSubject{Kind: "some", Users: []string{"pw-carol"}}})
	if got := groups("pw-carol"); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("carol, not shown b: %v", got)
	}
}

// A token whose rules keep it to one cluster is told of that cluster only
// (whoami): not of its owner's others, though they have DevPods there —
// its owner, signed in, sees them all.
func TestTokenRulesMeOnlyItsClusters(t *testing.T) {
	w := setupWorldWith(t, func(c string) agent.Info { return agent.Info{Cluster: c, Capabilities: []string{agent.CapJobs}} })
	ctx := context.Background()
	u := &devpodv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: "wm-alice"}}
	if err := w.a.Create(ctx, u); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.a.Delete(context.Background(), u) })
	dp := &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: "wm-alice-dev", Namespace: "devpods"}, Spec: devpodv1alpha1.DevPodSpec{Owner: "wm-alice",
		Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Image: "x"}}}}}}
	if err := w.b.Create(ctx, dp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.b.Delete(context.Background(), dp) })
	body := `{"name":"ci","scopes":["jobs:read"],"rules":[{"match":"cluster = a","effect":{"allow":true}}]}`
	var tok string
	w.until("minted", func() bool {
		code, out, _ := w.call("wm-alice", "POST", "/api/me/tokens", body)
		if code == http.StatusCreated {
			tok, _ = out["token"].(string)
		}
		return tok != ""
	})
	clustersOf := func(auth func(*http.Request)) []string {
		var rec *httptest.ResponseRecorder
		w.until("known", func() bool { // a token is known once the cache has it
			req := httptest.NewRequest("GET", "/api/me", nil)
			auth(req)
			rec = httptest.NewRecorder()
			w.h.ServeHTTP(rec, req)
			return rec.Code == http.StatusOK
		})
		var me struct{ Clusters map[string]any }
		_ = json.Unmarshal(rec.Body.Bytes(), &me)
		var out []string
		for c := range me.Clusters {
			out = append(out, c)
		}
		slices.Sort(out)
		return out
	}
	w.until("the owner sees their DevPod's cluster", func() bool {
		return slices.Equal(clustersOf(func(r *http.Request) { r.AddCookie(forge(w.sm, "wm-alice", false)) }), []string{"a", "b"})
	})
	if got := clustersOf(func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+tok) }); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("the token is told of clusters %v — want only a", got)
	}
}

// A token that names its clusters reaches its owner's jobs only there: one
// in another cluster is, to it, not there — not read, not its output, not
// cancelled, not listed.
func TestTokenClustersHoldJobs(t *testing.T) {
	w := setupWorldWith(t, func(c string) agent.Info { return agent.Info{Cluster: c, Capabilities: []string{agent.CapJobs}} })
	queueOn(w.s)
	ctx := context.Background()
	u := &devpodv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: "wx-alice"}}
	if err := w.a.Create(ctx, u); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.a.Delete(context.Background(), u) })
	for _, m := range []struct {
		c    client.Client
		name string
	}{{w.a, "wx-a1"}, {w.b, "wx-b1"}} {
		n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: m.name, Labels: map[string]string{devpodv1alpha1.ReservableNodeLabel: "true"}}}
		if err := m.c.Create(ctx, n); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.c.Delete(context.Background(), n) })
		n.Status.Allocatable = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("16"), corev1.ResourceMemory: resource.MustParse("64Gi")}
		n.Status.Capacity = n.Status.Allocatable
		if err := m.c.Status().Update(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []client.Client{w.a, w.b} {
		src := &devpodv1alpha1.DevPod{ObjectMeta: metav1.ObjectMeta{Name: "wx-alice-src", Namespace: "devpods"}, Spec: devpodv1alpha1.DevPodSpec{Owner: "wx-alice",
			Pod: &devpodv1alpha1.PodWorkloadSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Image: "x"}}}}}}
		if err := c.Create(ctx, src); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Delete(context.Background(), src) })
	}
	submitIn := func(cluster string) string {
		var id string
		w.until("submitted in "+cluster, func() bool {
			code, out, _ := w.call("wx-alice", "POST", "/api/clusters/"+cluster+"/jobs", `{"from":{"devpod":"wx-alice-src"},"nodes":1,"gpus":0,"cpus":1,"command":"true"}`)
			if code == http.StatusCreated {
				id, _ = out["id"].(string)
			}
			return id != ""
		})
		return id
	}
	inA, inB := submitIn("a"), submitIn("b")
	var tok string
	w.until("minted", func() bool {
		code, out, _ := w.call("wx-alice", "POST", "/api/me/tokens", `{"name":"ci","scopes":["jobs:read","jobs:write"],"clusters":["a"]}`)
		if code == http.StatusCreated {
			tok, _ = out["token"].(string)
		}
		return tok != ""
	})
	ask := func(method, path string) (int, string) {
		var rec *httptest.ResponseRecorder
		w.until("the token is known", func() bool {
			req := httptest.NewRequest(method, path, nil)
			req.Header.Set("Authorization", "Bearer "+tok)
			rec = httptest.NewRecorder()
			w.h.ServeHTTP(rec, req)
			return rec.Code != http.StatusUnauthorized
		})
		return rec.Code, rec.Body.String()
	}
	if code, _ := ask("GET", "/api/jobs/"+inA); code != http.StatusOK {
		t.Fatalf("its own cluster's job: %d", code)
	}
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/jobs/" + inB},
		{"GET", "/api/jobs/" + inB + "/logs?rank=0"},
		{"DELETE", "/api/jobs/" + inB},
	} {
		if code, body := ask(c.method, c.path); code != http.StatusNotFound {
			t.Errorf("%s %s with a token of cluster a: %d %.160s — want 404", c.method, c.path, code, body)
		}
	}
	if _, body := ask("GET", "/api/jobs?q=&limit=50"); strings.Contains(body, inB) || !strings.Contains(body, inA) {
		t.Errorf("the list: %.300s — want %s, not %s", body, inA, inB)
	}
	// ended, as the audit store keeps them: the same
	kept := func(id, cluster string) store.JobRow {
		spec := fmt.Sprintf(`{"owner":"wx-alice","cluster":%q,"nodes":1,"gpusPerNode":0,"cpusPerNode":"1","timeLimit":"1h","command":"true"}`, cluster)
		status := fmt.Sprintf(`{"phase":"Succeeded","cluster":%q}`, cluster)
		return store.JobRow{ID: id, Owner: "wx-alice", Cluster: cluster, Phase: "Succeeded", Spec: spec, Status: status, SubmittedAt: time.Now().Add(-time.Hour), FinishedAt: time.Now()}
	}
	w.s.Audit = &webui.AuditDeps{Store: &fakeAuditStore{jobs: []store.JobRow{kept("endaa", "a"), kept("endbb", "b")}}, Objects: fakeObjects{}}
	for _, path := range []string{"/api/jobs?ended=1&mine=1", "/api/jobs?state=Succeeded&limit=50"} {
		if _, body := ask("GET", path); strings.Contains(body, "endbb") || !strings.Contains(body, "endaa") {
			t.Errorf("%s: %.300s — want endaa, not endbb", path, body)
		}
	}
}
