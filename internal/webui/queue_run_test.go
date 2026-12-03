// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/gpures"
)

// queueRig: jobRig with a clock the test moves, from 10:10 +08:00.
func queueRig(t *testing.T, prefix, user string) (*placeRig, *time.Time) {
	t.Helper()
	p := jobRig(t, prefix, user)
	clock := time.Date(2026, 11, 12, 2, 10, 0, 0, time.UTC)
	p.s.Queue.Now = func() time.Time { return clock }
	return p, &clock
}

// submit: user's job of nodes × gpus from <user>-dev1 (extra fields too).
func submit(t *testing.T, p *placeRig, user string, nodes, gpus int, extra map[string]any) string {
	t.Helper()
	body := map[string]any{"from": map[string]any{"devpod": user + "-dev1"}, "nodes": nodes, "gpus": gpus, "cpus": 4, "command": "python t.py"}
	for k, v := range extra {
		body[k] = v
	}
	code, v := submitJob(t, p.s, p.as(user), body)
	if code != http.StatusCreated {
		t.Fatalf("submit: %d %+v", code, v)
	}
	return v.ID
}

func jobNow(t *testing.T, id string) devpodv1alpha1.Job {
	t.Helper()
	var j devpodv1alpha1.Job
	if err := k8sManager.GetAPIReader().Get(context.Background(), types.NamespacedName{Name: id}, &j); err != nil {
		t.Fatal(err)
	}
	return j
}

// rankDevPods: the job's rank DevPods the cache has.
func rankDevPods(t *testing.T, id string) []devpodv1alpha1.DevPod {
	t.Helper()
	var l devpodv1alpha1.DevPodList
	if err := k8sClient.List(context.Background(), &l, client.InNamespace("devpods"), client.MatchingLabels{"devpod.io/job": id}); err != nil {
		t.Fatal(err)
	}
	var out []devpodv1alpha1.DevPod
	for _, d := range l.Items {
		if d.DeletionTimestamp == nil {
			out = append(out, d)
		}
	}
	return out
}

// ranksBecome waits until the cache has n ranks of the job.
func ranksBecome(t *testing.T, id string, n int) []devpodv1alpha1.DevPod {
	t.Helper()
	var got []devpodv1alpha1.DevPod
	waitFor(t, func() bool { got = rankDevPods(t, id); return len(got) == n })
	return got
}

// setRank plays the controller: the rank DevPod's phase (and exit code).
func setRank(t *testing.T, name string, phase devpodv1alpha1.DevPodPhase, code *int32) {
	t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var dp devpodv1alpha1.DevPod
		if err := k8sManager.GetAPIReader().Get(context.Background(), types.NamespacedName{Namespace: "devpods", Name: name}, &dp); err != nil {
			return err
		}
		dp.Status.Phase, dp.Status.ExitCode = phase, code
		return k8sClient.Status().Update(context.Background(), &dp)
	})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		var dp devpodv1alpha1.DevPod
		return k8sClient.Get(context.Background(), types.NamespacedName{Namespace: "devpods", Name: name}, &dp) == nil && dp.Status.Phase == phase
	})
}

// roundUntil runs rounds until the job is in phase.
func roundUntil(t *testing.T, p *placeRig, id string, phase devpodv1alpha1.JobPhase) devpodv1alpha1.Job {
	t.Helper()
	var j devpodv1alpha1.Job
	waitFor(t, func() bool {
		p.s.QueueRound(context.Background())
		j = jobNow(t, id)
		return j.Status.Phase == phase
	})
	return j
}

func gpuMachine(t *testing.T, name string) {
	t.Helper()
	ctx := context.Background()
	var n corev1.Node
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: name}, &n); err != nil {
		t.Fatal(err)
	}
	if n.Labels == nil {
		n.Labels = map[string]string{}
	}
	n.Labels[devpodv1alpha1.ReservableNodeLabel] = "true"
	if err := k8sClient.Update(ctx, &n); err != nil {
		t.Fatal(err)
	}
	n.Status.Allocatable = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("192"), gpures.NVIDIA: resource.MustParse("8")}
	n.Status.Capacity = n.Status.Allocatable
	if err := k8sClient.Status().Update(ctx, &n); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		var got corev1.Node
		q := got.Status.Allocatable[gpures.NVIDIA]
		_ = q
		return k8sClient.Get(ctx, types.NamespacedName{Name: name}, &got) == nil && got.Labels[devpodv1alpha1.ReservableNodeLabel] == "true" && len(got.Status.Allocatable) == 2
	})
}

// A job starts on a free machine, runs, and ends with its ranks.
func TestQueueStartsAndSucceeds(t *testing.T) {
	p, _ := queueRig(t, "qs", "qs-alice")
	id := submit(t, p, "qs-alice", 1, 4, nil)
	j := roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	ranks := ranksBecome(t, id, 1)
	r := ranks[0]
	if r.Name != "qs-alice-"+id+"-0" || r.Spec.Job == nil || r.Spec.Pod.Spec.NodeSelector["kubernetes.io/hostname"] != p.n1 || len(j.Status.Ranks) != 1 || j.Status.Attempts != 1 {
		t.Fatalf("rank %s %+v job %+v", r.Name, r.Spec.Job, j.Status)
	}
	setRank(t, r.Name, devpodv1alpha1.DevPodRunning, nil)
	if j := roundUntil(t, p, id, devpodv1alpha1.JobRunning); j.Status.StartedAt == nil {
		t.Fatal("no StartedAt")
	}
	zero := int32(0)
	setRank(t, r.Name, devpodv1alpha1.DevPodSucceeded, &zero)
	j = roundUntil(t, p, id, devpodv1alpha1.JobSucceeded)
	if j.Status.FinishedAt == nil || j.Status.Ranks[0].ExitCode == nil || *j.Status.Ranks[0].ExitCode != 0 {
		t.Fatalf("ended: %+v", j.Status)
	}
	ranksBecome(t, id, 0)
}

// One rank failing ends the job, and takes the others with it.
func TestQueueFailedRankEndsJob(t *testing.T) {
	p, _ := queueRig(t, "qf", "qf-alice")
	gpuMachine(t, p.n2)
	id := submit(t, p, "qf-alice", 2, 4, nil)
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	ranks := ranksBecome(t, id, 2)
	for _, r := range ranks {
		setRank(t, r.Name, devpodv1alpha1.DevPodRunning, nil)
	}
	roundUntil(t, p, id, devpodv1alpha1.JobRunning)
	three := int32(3)
	setRank(t, "qf-alice-"+id+"-1", devpodv1alpha1.DevPodFailed, &three)
	j := roundUntil(t, p, id, devpodv1alpha1.JobFailed)
	if j.Status.Detail["rank"] != "1" || j.Status.Detail["exit"] != "3" {
		t.Fatalf("detail %v", j.Status.Detail)
	}
	ranksBecome(t, id, 0)
}

// A job out of time is ended.
func TestQueueTimeLimit(t *testing.T) {
	p, clock := queueRig(t, "qt", "qt-alice")
	id := submit(t, p, "qt-alice", 1, 1, map[string]any{"timeLimitSeconds": 3600})
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	r := ranksBecome(t, id, 1)[0]
	setRank(t, r.Name, devpodv1alpha1.DevPodRunning, nil)
	roundUntil(t, p, id, devpodv1alpha1.JobRunning)
	*clock = clock.Add(61 * time.Minute)
	roundUntil(t, p, id, devpodv1alpha1.JobTimedOut)
	ranksBecome(t, id, 0)
}

// Ranks that do not all run within the gang timeout are taken back.
func TestQueueGangTimeout(t *testing.T) {
	p, clock := queueRig(t, "qg", "qg-alice")
	id := submit(t, p, "qg-alice", 1, 1, nil)
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	ranksBecome(t, id, 1)
	*clock = clock.Add(6 * time.Minute)
	waitFor(t, func() bool {
		p.s.QueueRound(context.Background())
		j := jobNow(t, id)
		return j.Status.Reason == "gang-timeout" && j.Status.Phase != devpodv1alpha1.JobStarting && j.Status.Attempts == 1
	})
}

// A higher job stops a lower preemptible one, which waits again.
func TestQueuePreempts(t *testing.T) {
	p, _ := queueRig(t, "qp", "qp-alice")
	priorityRules(t, map[string]devpodv1alpha1.JobPriorityRuleSpec{"qp-alice": {Condition: "user = qp-alice", MaxPriority: 100}})
	low := submit(t, p, "qp-alice", 1, 8, map[string]any{"preemptible": true})
	roundUntil(t, p, low, devpodv1alpha1.JobStarting)
	setRank(t, ranksBecome(t, low, 1)[0].Name, devpodv1alpha1.DevPodRunning, nil)
	roundUntil(t, p, low, devpodv1alpha1.JobRunning)
	high := submit(t, p, "qp-alice", 1, 8, map[string]any{"priority": 100})
	j := roundUntil(t, p, low, devpodv1alpha1.JobQueued)
	if j.Status.Reason != "preempted" || j.Status.Preemptions != 1 {
		t.Fatalf("low: %+v", j.Status)
	}
	ranksBecome(t, low, 0)
	roundUntil(t, p, high, devpodv1alpha1.JobStarting)
}

// A rank stopped by hand ends its job.
func TestQueueRankStoppedByHand(t *testing.T) {
	p, _ := queueRig(t, "qh", "qh-alice")
	id := submit(t, p, "qh-alice", 1, 1, nil)
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	r := ranksBecome(t, id, 1)[0]
	setRank(t, r.Name, devpodv1alpha1.DevPodRunning, nil)
	roundUntil(t, p, id, devpodv1alpha1.JobRunning)
	p.patch("qh-alice", r.Name, `{"running":false}`, http.StatusOK)
	j := roundUntil(t, p, id, devpodv1alpha1.JobFailed)
	if j.Status.Reason != "rank-stopped" {
		t.Fatalf("reason %q", j.Status.Reason)
	}
}

// A console coming back (no memory of its own) starts nothing twice.
func TestQueueNoDoubleStart(t *testing.T) {
	p, clock := queueRig(t, "qd", "qd-alice")
	id := submit(t, p, "qd-alice", 1, 1, nil)
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	ranksBecome(t, id, 1)
	again, _ := newServer(t)
	queueOn(again)
	again.Queue.Now = func() time.Time { return *clock }
	again.QueueRound(context.Background())
	again.QueueRound(context.Background())
	if n := len(rankDevPods(t, id)); n != 1 {
		t.Fatalf("%d ranks", n)
	}
	if j := jobNow(t, id); j.Status.Phase != devpodv1alpha1.JobStarting || j.Status.Attempts != 1 {
		t.Fatalf("job %+v", j.Status)
	}
}

// Before submitting, a dry run says where the job would stand.
func TestJobDryRun(t *testing.T) {
	p, _ := queueRig(t, "qy", "qy-alice")
	dry := func() map[string]any {
		t.Helper()
		b := `{"from":{"devpod":"qy-alice-dev1"},"nodes":1,"gpus":8,"cpus":4,"command":"true","timeLimitSeconds":3600,"dryRun":true}`
		rec := doJSON(t, p.s.HandleSubmitJobForTest(), "POST", "/api/jobs", nil, p.as("qy-alice"), b)
		var out map[string]any
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("dry run: %d %s", rec.Code, rec.Body)
		}
		return out
	}
	if out := dry(); out["startsNow"] != true {
		t.Fatalf("free machine: %v", out)
	}
	id := submit(t, p, "qy-alice", 1, 8, map[string]any{"timeLimitSeconds": 7200})
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	if out := dry(); out["position"] != float64(1) || out["expectedStart"] == nil || out["reason"] != "capacity" {
		t.Fatalf("machine taken for 2h: %v", out)
	}
	if len(listJobs(t, p.s, p.as("qy-alice"), "?mine=1")) != 1 {
		t.Fatal("a dry run made a job")
	}
}

func containerEnv(c corev1.Container, name string) string {
	for _, e := range c.Env {
		if e.Name == name {
			return e.Value
		}
	}
	return ""
}

// Two ranks of one card on one machine: both made there, each told its
// place on the machine and how many are there; the world is two ranks,
// and its output is asked for rank by rank.
func TestQueueTwoRanksOneMachine(t *testing.T) {
	p, _ := queueRig(t, "qm", "qm-alice")
	id := submit(t, p, "qm-alice", 1, 1, nil)
	// the shape (the API's own test is the submission's)
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var j devpodv1alpha1.Job
		if err := k8sManager.GetAPIReader().Get(context.Background(), types.NamespacedName{Name: id}, &j); err != nil {
			return err
		}
		j.Spec.TasksPerNode, j.Spec.Tasks = 2, 2
		return k8sClient.Update(context.Background(), &j)
	})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		var j devpodv1alpha1.Job
		return k8sClient.Get(context.Background(), types.NamespacedName{Name: id}, &j) == nil && j.Spec.Tasks == 2
	})
	j := roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	ranks := ranksBecome(t, id, 2)
	local := map[string]bool{}
	for _, r := range ranks {
		c := r.Spec.Pod.Spec.Containers[0]
		if r.Spec.Pod.Spec.NodeSelector["kubernetes.io/hostname"] != p.n1 || containerEnv(c, "WORLD_SIZE") != "2" || containerEnv(c, "DEVPOD_TASKS_HERE") != "2" {
			t.Fatalf("rank %s on %s: WORLD_SIZE %q here %q", r.Name, r.Spec.Pod.Spec.NodeSelector["kubernetes.io/hostname"], containerEnv(c, "WORLD_SIZE"), containerEnv(c, "DEVPOD_TASKS_HERE"))
		}
		local[containerEnv(c, "DEVPOD_LOCAL_TASK")] = true
	}
	if !local["0"] || !local["1"] || len(j.Status.Ranks) != 2 || j.Status.Ranks[1].Node != p.n1 {
		t.Fatalf("local tasks %v, ranks %+v", local, j.Status.Ranks)
	}
	web := httptest.NewServer(p.s.Routes())
	defer web.Close()
	logs := func(rank string) int {
		req, _ := http.NewRequest(http.MethodGet, web.URL+"/api/jobs/"+id+"/logs?rank="+rank, nil)
		req.AddCookie(p.as("qm-alice"))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if logs("1") == http.StatusBadRequest || logs("2") != http.StatusBadRequest {
		t.Fatalf("rank 1: %d, rank 2: %d", logs("1"), logs("2"))
	}
}

// The time limit counts from the start being made: a job still starting
// when it is up ends timed out (its machines are not held past it).
func TestTimeLimitCountsStarting(t *testing.T) {
	p, clock := queueRig(t, "tl", "tl-alice")
	p.s.Queue.GangTimeout = 2 * time.Hour
	id := submit(t, p, "tl-alice", 1, 4, map[string]any{"timeLimitSeconds": 1800})
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	*clock = clock.Add(31 * time.Minute)
	if j := roundUntil(t, p, id, devpodv1alpha1.JobTimedOut); j.Status.Reason != "time-limit" {
		t.Fatalf("%+v", j.Status)
	}
}

// A job ended while its ranks run (cancelled here) says them stopped: a
// rank's last phase seen is not left "Running" on a job that ended.
func TestEndedJobRanksStopped(t *testing.T) {
	p, _ := queueRig(t, "es", "es-alice")
	id := submit(t, p, "es-alice", 1, 1, nil)
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	setRank(t, ranksBecome(t, id, 1)[0].Name, devpodv1alpha1.DevPodRunning, nil)
	roundUntil(t, p, id, devpodv1alpha1.JobRunning)
	roundsUntil(t, p, "rank seen running", func() bool {
		j := jobNow(t, id)
		return len(j.Status.Ranks) == 1 && j.Status.Ranks[0].Phase == string(devpodv1alpha1.DevPodRunning)
	})
	if rec := doJSON(t, p.s.HandleCancelJobForTest(), "DELETE", "/api/jobs/"+id, map[string]string{"id": id}, p.as("es-alice"), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("cancel: %d %s", rec.Code, rec.Body)
	}
	j := roundUntil(t, p, id, devpodv1alpha1.JobCancelled)
	if got := j.Status.Ranks[0].Phase; got != "Stopped" {
		t.Fatalf("rank after the job was cancelled: %q", got)
	}
}

// rankPod gives the rank of job id its Pod — on its machine (scheduled)
// or not, its container waiting for reason — as a kubelet would; the
// returned func changes them.
func rankPod(t *testing.T, p *placeRig, id string, scheduled bool, reason string) func(bool, string) {
	t.Helper()
	ctx := context.Background()
	d := ranksBecome(t, id, 1)[0]
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: d.Name, Namespace: "devpods"},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "dev", Image: "big:1"}}}}
	if err := k8sClient.Create(ctx, pod); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(ctx, pod) })
	set := func(scheduled bool, reason string) {
		t.Helper()
		on := corev1.ConditionFalse
		if scheduled {
			on = corev1.ConditionTrue
		}
		pod.Status = corev1.PodStatus{Phase: corev1.PodPending,
			Conditions: []corev1.PodCondition{{Type: corev1.PodScheduled, Status: on}},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "dev", Image: "big:1",
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: "from the kubelet"}}}}}
		if err := k8sClient.Status().Update(ctx, pod); err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { // the console's cache sees it
			var got corev1.Pod
			return p.s.Client.Get(ctx, client.ObjectKeyFromObject(pod), &got) == nil && len(got.Status.ContainerStatuses) == 1 &&
				got.Status.ContainerStatuses[0].State.Waiting.Reason == reason && len(got.Status.Conditions) == 1 && got.Status.Conditions[0].Status == on
		})
	}
	set(scheduled, reason)
	return set
}

// A gang is its ranks on their machines together: every rank's Pod
// scheduled, the job runs — pulling its image is the job's time, not the
// gang's (its time limit counts it). A rank not on its machine in time
// is the gang timeout's.
func TestQueueGangIsPlacement(t *testing.T) {
	p, clock := queueRig(t, "qi", "qi-alice")
	ctx := context.Background()
	id := submit(t, p, "qi-alice", 1, 1, nil)
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	set := rankPod(t, p, id, false, "ContainerCreating")
	p.s.QueueRound(ctx)
	if j := jobNow(t, id); j.Status.Phase != devpodv1alpha1.JobStarting {
		t.Fatalf("its rank not on its machine: %s — want starting", j.Status.Phase)
	}
	set(true, "ContainerCreating") // on its machine, its image pulling
	j := roundUntil(t, p, id, devpodv1alpha1.JobRunning)
	*clock = clock.Add(20 * time.Minute)
	for range 3 {
		p.s.QueueRound(ctx)
	}
	if j = jobNow(t, id); j.Status.Phase != devpodv1alpha1.JobRunning || j.Status.GangTimeouts != 0 {
		t.Fatalf("pulling for 20 minutes: %s, %d gang timeouts — want running", j.Status.Phase, j.Status.GangTimeouts)
	}
}

// pullFailed records count failed pulls of uid's Pod name, as the
// kubelet's event says them.
func pullFailed(t *testing.T, name string, uid types.UID, count int32) {
	t.Helper()
	ctx := context.Background()
	ev := &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: name + "." + string(uid), Namespace: "devpods"},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "devpods", Name: name, UID: uid},
		Reason:         "Failed", Message: `Failed to pull image "big:1": not found`, Type: corev1.EventTypeWarning,
		Source: corev1.EventSource{Component: "kubelet"}, Count: count}
	var have corev1.Event
	if k8sClient.Get(ctx, client.ObjectKeyFromObject(ev), &have) == nil {
		have.Count = count
		if err := k8sClient.Update(ctx, &have); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := k8sClient.Create(ctx, ev); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(ctx, ev) })
}

// The kubelet tries a failed pull again by itself, on the rank's machine:
// the job fails once its Pod's pulls failed three times — not at the
// first (a registry that stumbled), and not for an earlier Pod of that
// name. A name that is no image's fails it at once: no try mends it.
func TestQueueImagePullRetries(t *testing.T) {
	p, _ := queueRig(t, "qf", "qf-alice")
	ctx := context.Background()
	id := submit(t, p, "qf-alice", 1, 1, nil)
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	set := rankPod(t, p, id, true, "ErrImagePull")
	d := ranksBecome(t, id, 1)[0]
	var pod corev1.Pod
	if err := k8sClient.Get(ctx, client.ObjectKey{Namespace: "devpods", Name: d.Name}, &pod); err != nil {
		t.Fatal(err)
	}
	pullFailed(t, d.Name, pod.UID, 1)
	pullFailed(t, d.Name, "an-earlier-pod", 5)
	set(true, "ImagePullBackOff")
	roundUntil(t, p, id, devpodv1alpha1.JobRunning)
	for range 3 {
		p.s.QueueRound(ctx)
	}
	if j := jobNow(t, id); j.Status.Phase != devpodv1alpha1.JobRunning {
		t.Fatalf("one failed pull (five of an earlier Pod): %s %s — want still running", j.Status.Phase, j.Status.Reason)
	}
	pullFailed(t, d.Name, pod.UID, 3)
	j := roundUntil(t, p, id, devpodv1alpha1.JobFailed)
	if j.Status.Reason != "image-pull" || !strings.Contains(j.Status.Detail["why"], "ImagePullBackOff") || j.Status.Detail["rank"] != "0" {
		t.Fatalf("three failed pulls: %+v", j.Status)
	}
}

func TestQueueInvalidImageNameFailsAtOnce(t *testing.T) {
	p, _ := queueRig(t, "qn", "qn-alice")
	id := submit(t, p, "qn-alice", 1, 1, nil)
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	rankPod(t, p, id, true, "InvalidImageName")
	j := roundUntil(t, p, id, devpodv1alpha1.JobFailed)
	if j.Status.Reason != "image-pull" || !strings.Contains(j.Status.Detail["why"], "InvalidImageName") {
		t.Fatalf("%+v", j.Status)
	}
}

// A job asked to keep its ranks says so, and so does each rank: its
// command's end leaves its DevPod running (until the job ends).
func TestJobKeepsItsRanks(t *testing.T) {
	p, _ := queueRig(t, "qk", "qk-alice")
	id := submit(t, p, "qk-alice", 1, 1, map[string]any{"keep": true})
	if j := jobNow(t, id); !j.Spec.Keep {
		t.Fatalf("job spec keep %v", j.Spec.Keep)
	}
	roundUntil(t, p, id, devpodv1alpha1.JobStarting)
	if d := ranksBecome(t, id, 1)[0]; d.Spec.Job == nil || !d.Spec.Job.Keep {
		t.Fatalf("rank %s job %+v — want it kept", d.Name, d.Spec.Job)
	}
	plain := submit(t, p, "qk-alice", 1, 1, nil)
	if j := jobNow(t, plain); j.Spec.Keep {
		t.Fatal("a job not asked to keep its ranks keeps them")
	}
}
