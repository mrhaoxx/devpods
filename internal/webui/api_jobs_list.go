// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/audit/store"
)

// The job list as the pages ask it (design 2026-11-29): filtered, counted
// and paged here. Jobs waiting or under way are few and read from the
// cache; ended ones are many and read from the audit store, a page at a
// time.

var (
	activePhases = []string{string(devpodv1alpha1.JobQueued), string(devpodv1alpha1.JobStarting), string(devpodv1alpha1.JobRunning)}
	endedPhases  = []string{string(devpodv1alpha1.JobSucceeded), string(devpodv1alpha1.JobFailed), string(devpodv1alpha1.JobTimedOut), string(devpodv1alpha1.JobCancelled)}
)

const (
	jobPageDefault = 50
	jobPageMax     = 200
)

// jobListAsked: whether the request uses the list's own parameters (an
// older page or the CLI does not: it is answered as before).
func jobListAsked(r *http.Request) bool {
	q := r.URL.Query()
	for _, k := range []string{"state", "owner", "cluster", "partition", "q", "limit"} {
		if q.Has(k) {
			return true
		}
	}
	return false
}

// listJobsFiltered serves GET /api/jobs?state=…&owner=&cluster=&partition=
// &q=&cursor=&limit= [&mine=1]: the jobs under way first, in the line's
// order (all of them: they are few), then the ended, the last to end
// first, a page from cursor; counts by state under the same filter but
// for the states. state names any of the phases, or active (waiting,
// starting, running); none: all. owner is an admin's to say.
func (s *Server) listJobsFiltered(w http.ResponseWriter, r *http.Request, sess Session) {
	ctx, q := r.Context(), r.URL.Query()
	sees := s.nodeSight(ctx, sess)
	want := map[string]bool{}
	for _, st := range q["state"] {
		if st == "active" {
			for _, p := range activePhases {
				want[p] = true
			}
			continue
		}
		if !slices.Contains(activePhases, st) && !slices.Contains(endedPhases, st) {
			s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "state is active or one of "+strings.Join(append(slices.Clone(activePhases), endedPhases...), ", "), nil)
			return
		}
		want[st] = true
	}
	if len(want) == 0 {
		for _, p := range append(slices.Clone(activePhases), endedPhases...) {
			want[p] = true
		}
	}
	mine := q.Get("mine") == "1" || q.Get("mine") == "true"
	owner := ""
	switch {
	case mine:
		owner = sess.User
	case sess.Admin:
		owner = q.Get("owner")
	}
	cluster, partition, text, cursor := q.Get("cluster"), q.Get("partition"), strings.ToLower(q.Get("q")), q.Get("cursor")
	limit := queryLimit(r)
	if limit <= 0 {
		limit = jobPageDefault
	}
	limit = min(limit, jobPageMax)

	shown := s.clusterGate(ctx, sess)
	partitions := s.partitionClusters(ctx)
	matches := func(j *devpodv1alpha1.Job) bool {
		if owner != "" && j.Spec.Owner != owner {
			return false
		}
		if partition != "" && j.Spec.Partition != partition {
			return false
		}
		if cluster != "" && !slices.Contains(jobClustersOf(j, partitions), cluster) {
			return false
		}
		if text != "" && !strings.Contains(strings.ToLower(j.Spec.Title), text) && !strings.Contains(strings.ToLower(j.Name), text) {
			return false
		}
		// a token that names its clusters: none of another
		if !s.reaches(ctx, jobClustersOf(j, partitions)...) {
			return false
		}
		// its owner's and admins' anywhere; another's where the caller is shown
		return j.Spec.Owner == sess.User || sess.Admin || slices.ContainsFunc(jobClustersOf(j, partitions), shown)
	}
	view := func(j *devpodv1alpha1.Job) jobView {
		v := viewOfJob(j, sess.User, sess.Admin, sees)
		v.Cluster = jobCluster(j)
		return v
	}
	counts := map[string]int{}
	// in the cluster: those waiting or under way, and the ended not yet
	// let go — from the cache
	var all devpodv1alpha1.JobList
	if err := s.Client.List(ctx, &all); err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	var active, endedHere []*devpodv1alpha1.Job
	for i := range all.Items {
		j := &all.Items[i]
		if j.DeletionTimestamp != nil || !matches(j) {
			continue
		}
		if jobEnded(j.Status.Phase) {
			endedHere = append(endedHere, j)
			continue
		}
		phase := string(j.Status.Phase)
		if phase == "" {
			phase = string(devpodv1alpha1.JobQueued)
		}
		counts[phase]++
		if want[phase] {
			active = append(active, j)
		}
	}
	// the line's order: under way first, then waiting by place
	sort.SliceStable(active, func(a, b int) bool {
		ja, jb := active[a], active[b]
		wa, wb := ja.Status.Phase == devpodv1alpha1.JobQueued || ja.Status.Phase == "", jb.Status.Phase == devpodv1alpha1.JobQueued || jb.Status.Phase == ""
		if wa != wb {
			return !wa
		}
		// those with a place in line by it, before those with none (held)
		if pa, pb := ja.Status.Position, jb.Status.Position; wa && pa != pb {
			if pa > 0 && pb > 0 {
				return pa < pb
			}
			return pa > 0
		}
		return ja.CreationTimestamp.Time.Before(jb.CreationTimestamp.Time)
	})
	// DevPods waiting in line stand in it too
	devpods := []queuedDevPodView{}
	for _, d := range s.queuedDevPods(r, sess, mine, shown) {
		if (owner != "" && d.Owner != owner) || (cluster != "" && d.Cluster != cluster) || partition != "" ||
			(text != "" && !strings.Contains(strings.ToLower(d.Name), text)) {
			continue
		}
		counts[string(devpodv1alpha1.JobQueued)]++
		if want[string(devpodv1alpha1.JobQueued)] {
			devpods = append(devpods, d)
		}
	}

	items := []jobView{}
	if cursor == "" {
		for _, j := range active {
			items = append(items, view(j))
		}
	} else {
		devpods = []queuedDevPodView{}
	}

	// the ended: kept in the audit store, where they are filtered and paged
	var wantEnded []string
	for _, p := range endedPhases {
		if want[p] {
			wantEnded = append(wantEnded, p)
		}
	}
	next := ""
	var st AuditStore
	if s.Audit != nil {
		st = s.Audit.Store
	}
	f := store.JobFilter{Owner: owner, Cluster: cluster, Partition: partition, Query: q.Get("q"), Phases: wantEnded, Cursor: cursor, Limit: limit}
	if !sess.Admin && owner != sess.User {
		// another's: only in the clusters the caller is shown
		f.Clusters = []string{}
		for _, c := range s.knownClusters(ctx) {
			if shown(c) {
				f.Clusters = append(f.Clusters, c)
			}
		}
	}
	f.Clusters = s.tokenOnly(ctx, f.Clusters) // a token that names its clusters: of those only
	// a topic's own request (the jobs topic, worked out again at every
	// change) asks the store no more often than a page polling would: what
	// it said is kept storeMemoFor for the same viewer and question
	if st != nil && r.Header.Get(topicHeader) != "" {
		st = s.memoStore(st, sess, r.URL.RawQuery)
	}
	kept := map[string]bool{} // of those ended here, the ones the store has too
	if st != nil {
		// the store away: the jobs under way are still listed and counted
		// (from the cache); only a list of the ended fails, below
		n, err := st.CountJobs(ctx, f)
		if err != nil {
			slog.Warn("job_counts", "err", err)
		}
		for p, k := range n {
			counts[p] += k
		}
		for _, j := range endedHere {
			if row, err := st.GetJob(ctx, j.Name); err == nil && row != nil {
				kept[j.Name] = true
			}
		}
	}
	for _, j := range endedHere {
		if !kept[j.Name] {
			counts[string(j.Status.Phase)]++
		}
	}
	if len(wantEnded) > 0 {
		if cursor == "" {
			// ended and still here (kept in a moment): first, the last ended first
			sort.SliceStable(endedHere, func(a, b int) bool { return finishedOf(view(endedHere[a])).After(finishedOf(view(endedHere[b]))) })
			for _, j := range endedHere {
				if want[string(j.Status.Phase)] && !kept[j.Name] {
					items = append(items, view(j))
				}
			}
		}
		if st != nil {
			rows, n, err := st.SearchJobs(ctx, f)
			if err != nil {
				s.auditStoreErr(w, err)
				return
			}
			next = n
			for i := range rows {
				j, err := jobOfRow(&rows[i])
				if err != nil || !matches(j) {
					continue
				}
				items = append(items, view(j))
			}
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"items": items, "devpods": devpods, "next": next, "counts": counts})
}

// storeMemoFor: how long what the audit store said of the ended jobs is
// kept for a topic (a page polling asked every 5 s).
var storeMemoFor = 5 * time.Second

// jobStoreMemo: what the store said to one viewer's one question.
type jobStoreMemo struct {
	mu       sync.Mutex
	at       time.Time
	counts   map[string]int
	cerr     error
	counted  bool
	rows     []store.JobRow
	next     string
	serr     error
	searched bool
	got      map[string]*store.JobRow
}

// memoStore: st, as asked for sess's question — its answers kept storeMemoFor.
func (s *Server) memoStore(st AuditStore, sess Session, question string) AuditStore {
	key := sess.User + "\x00" + strconv.FormatBool(sess.Admin) + "\x00" + question
	now := time.Now()
	m, _ := s.jobStoreMemos.LoadOrStore(key, &jobStoreMemo{at: now})
	memo := m.(*jobStoreMemo)
	// old: a new one takes its place (never the old one overwritten — its
	// lock may be held by an answer still using it). at is set when a memo
	// is made and not written after, so it is read without the lock.
	if now.Sub(memo.at) >= storeMemoFor {
		memo = &jobStoreMemo{at: now}
		s.jobStoreMemos.Store(key, memo)
	}
	// those nobody asks any more are let go
	if s.jobStoreMemoSwept.Add(1)%64 == 0 {
		s.jobStoreMemos.Range(func(k, v any) bool {
			if now.Sub(v.(*jobStoreMemo).at) > 10*storeMemoFor {
				s.jobStoreMemos.Delete(k)
			}
			return true
		})
	}
	return memoedStore{AuditStore: st, m: memo}
}

// memoedStore answers the job list's three questions from its memo.
type memoedStore struct {
	AuditStore
	m *jobStoreMemo
}

func (ms memoedStore) CountJobs(ctx context.Context, f store.JobFilter) (map[string]int, error) {
	ms.m.mu.Lock()
	defer ms.m.mu.Unlock()
	if !ms.m.counted {
		ms.m.counts, ms.m.cerr = ms.AuditStore.CountJobs(ctx, f)
		ms.m.counted = true
	}
	return ms.m.counts, ms.m.cerr
}

func (ms memoedStore) SearchJobs(ctx context.Context, f store.JobFilter) ([]store.JobRow, string, error) {
	ms.m.mu.Lock()
	defer ms.m.mu.Unlock()
	if !ms.m.searched {
		ms.m.rows, ms.m.next, ms.m.serr = ms.AuditStore.SearchJobs(ctx, f)
		ms.m.searched = true
	}
	return ms.m.rows, ms.m.next, ms.m.serr
}

func (ms memoedStore) GetJob(ctx context.Context, id string) (*store.JobRow, error) {
	ms.m.mu.Lock()
	defer ms.m.mu.Unlock()
	if row, ok := ms.m.got[id]; ok {
		return row, nil
	}
	row, err := ms.AuditStore.GetJob(ctx, id)
	if err == nil {
		if ms.m.got == nil {
			ms.m.got = map[string]*store.JobRow{}
		}
		ms.m.got[id] = row
	}
	return row, err
}
