// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/audit/store"
	"github.com/mrhaoxx/devpod/internal/webui"
)

// jobListReader counts the reads of Jobs it passes on to the API server.
type jobListReader struct {
	client.Reader
	lists *atomic.Int32
}

func (c jobListReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if _, ok := list.(*devpodv1alpha1.JobList); ok {
		c.lists.Add(1)
	}
	return c.Reader.List(ctx, list, opts...)
}

type jobList struct {
	Items   []jobV
	DevPods []struct{ Name, Owner string }
	Next    string
	Counts  map[string]int
}

func listJobsFull(t *testing.T, s *webui.Server, c *http.Cookie, query string) jobList {
	t.Helper()
	rec := doJSON(t, s.HandleListJobsForTest(), "GET", "/api/jobs"+query, nil, c, "")
	var out jobList
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("list %s: %d %s", query, rec.Code, rec.Body)
	}
	return out
}

func idsOf(l jobList) []string {
	out := []string{}
	for _, v := range l.Items {
		out = append(out, v.ID)
	}
	return out
}

// keptJob: an ended job as the audit store keeps it.
func keptJob(id, owner, title, phase string, minutesAgo int) store.JobRow {
	spec, _ := json.Marshal(devpodv1alpha1.JobSpec{Owner: owner, Title: title, Nodes: 1, GPUsPerNode: 1, Command: "secret " + id})
	end := metav1.NewTime(time.Now().Add(-time.Duration(minutesAgo) * time.Minute))
	status, _ := json.Marshal(devpodv1alpha1.JobStatus{Phase: devpodv1alpha1.JobPhase(phase), FinishedAt: &end})
	return store.JobRow{ID: id, UID: "u-" + id, Owner: owner, Title: title, Phase: phase, SubmittedAt: end.Add(-time.Hour), FinishedAt: end.Time, Spec: string(spec), Status: string(status)}
}

// The job list filtered, counted and paged by the server: active jobs
// from the cache (the API server is not asked), ended ones from the audit
// store by state, owner and text; counts by state under the same filter.
func TestJobListFilteredCountedPaged(t *testing.T) {
	p, _ := queueRig(t, "jl", "jl-alice")
	p.create("jl-bob", http.StatusCreated)
	st := &fakeAuditStore{}
	p.s.Audit = &webui.AuditDeps{Store: st, Objects: fakeObjects{}}
	for i, r := range []store.JobRow{
		keptJob("ka001", "jl-alice", "train-a", "Succeeded", 50),
		keptJob("ka002", "jl-alice", "eval", "Succeeded", 40),
		keptJob("ka003", "jl-alice", "Train-b", "Failed", 30),
		keptJob("kb001", "jl-bob", "train-c", "Succeeded", 20),
	} {
		if err := st.InsertJob(context.Background(), r, "t"+string(rune('a'+i))); err != nil {
			t.Fatal(err)
		}
	}
	alice, bob, root := p.as("jl-alice"), p.as("jl-bob"), forge(p.sm, "jl-root", true)
	run := submit(t, p, "jl-alice", 1, 4, map[string]any{"title": "now"})
	roundUntil(t, p, run, devpodv1alpha1.JobStarting)
	wait := submit(t, p, "jl-alice", 1, 8, map[string]any{"title": "later"})
	bobs := submit(t, p, "jl-bob", 1, 8, map[string]any{"title": "trainer"})
	var n atomic.Int32
	p.s.Reader = jobListReader{Reader: p.s.Reader, lists: &n}

	// my active jobs: the one under way first, then the line; from the cache
	var mine jobList
	waitFor(t, func() bool {
		n.Store(0)
		mine = listJobsFull(t, p.s, alice, "?mine=1&state=active")
		return len(mine.Items) == 2
	})
	if got := idsOf(mine); !slices.Equal(got, []string{run, wait}) || n.Load() != 0 {
		t.Fatalf("my active: %v, %d reads of the API server", got, n.Load())
	}
	if c := mine.Counts; c["Starting"] != 1 || c["Queued"] != 1 || c["Succeeded"] != 2 || c["Failed"] != 1 {
		t.Fatalf("my counts: %v", c)
	}
	// ended, by states and text (any case), mine only
	if got := idsOf(listJobsFull(t, p.s, alice, "?mine=1&state=Succeeded&state=Failed&q=TRAIN")); !slices.Equal(got, []string{"ka003", "ka001"}) {
		t.Fatalf("my ended trains: %v", got)
	}
	// the line as everyone in the cluster sees it: others' too, not what they run
	var line jobList
	waitFor(t, func() bool { line = listJobsFull(t, p.s, bob, "?state=active"); return len(line.Items) == 3 })
	for _, v := range line.Items {
		if v.Owner == "jl-alice" && (v.Command != "" || v.CanManage) {
			t.Fatalf("bob sees alice's %+v", v)
		}
	}
	// an admin by owner; a page of one, then the next
	first := listJobsFull(t, p.s, root, "?owner=jl-alice&state=Succeeded&state=Failed&limit=2")
	if got := idsOf(first); !slices.Equal(got, []string{"ka003", "ka002"}) || first.Next == "" {
		t.Fatalf("alice's ended, first page: %v next %q", got, first.Next)
	}
	if got := idsOf(listJobsFull(t, p.s, root, "?owner=jl-alice&state=Succeeded&state=Failed&limit=2&cursor="+first.Next)); !slices.Equal(got, []string{"ka001"}) {
		t.Fatalf("second page: %v", got)
	}
	// someone not an admin naming an owner is not given another's
	if got := listJobsFull(t, p.s, bob, "?owner=jl-alice&mine=1&state=Succeeded"); len(got.Items) != 1 || got.Items[0].ID != "kb001" {
		t.Fatalf("bob asking for alice's: %v", idsOf(got))
	}
	// the page is at most 200
	listJobsFull(t, p.s, root, "?state=Succeeded&limit=5000")
	if st.jobF.Limit != 200 {
		t.Fatalf("limit asked of the store: %d", st.jobF.Limit)
	}
	// ended, still in the cluster and already kept: counted once
	if rec := doJSON(t, p.s.HandleCancelJobForTest(), "DELETE", "/api/jobs/"+bobs, map[string]string{"id": bobs}, bob, ""); rec.Code >= 300 {
		t.Fatalf("cancel: %d %s", rec.Code, rec.Body)
	}
	if err := st.InsertJob(context.Background(), keptJob(bobs, "jl-bob", "trainer", "Cancelled", 0), "dup"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		c := listJobsFull(t, p.s, bob, "?mine=1&state=Cancelled")
		return len(c.Items) == 1 && c.Counts["Cancelled"] == 1 && c.Counts["Queued"] == 0
	})
}

// The audit store down: the jobs under way are still listed (counted
// from the cache); only asking for the ended fails.
func TestJobListWithoutTheAuditStore(t *testing.T) {
	p, _ := queueRig(t, "jd", "jd-alice")
	st := &fakeAuditStore{jobErr: errors.New("clickhouse is down")}
	p.s.Audit = &webui.AuditDeps{Store: st, Objects: fakeObjects{}}
	id := submit(t, p, "jd-alice", 1, 4, nil)
	var l jobList
	waitFor(t, func() bool {
		l = listJobsFull(t, p.s, p.as("jd-alice"), "?mine=1&state=active")
		return len(l.Items) == 1
	})
	if l.Items[0].ID != id || l.Counts["Queued"] < 1 { // the job, and any DevPod of hers in line
		t.Fatalf("active with the store down: %+v %v", idsOf(l), l.Counts)
	}
	if rec := doJSON(t, p.s.HandleListJobsForTest(), "GET", "/api/jobs?mine=1&state=Succeeded", nil, p.as("jd-alice"), ""); rec.Code < 500 {
		t.Fatalf("ended with the store down: %d", rec.Code)
	}
}
