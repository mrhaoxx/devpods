// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/oklog/ulid/v2"
)

// freshDB opens a migrated, empty database unique to this test.
func freshDB(t *testing.T) *CH {
	t.Helper()
	ctx := context.Background()
	db := fmt.Sprintf("q_%d", time.Now().UnixNano())
	c := openTestCH(t, db)
	if err := Migrate(ctx, c, DefaultRetention(30)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db) })
	return c
}

// base is a recent moment (the shortest retention is 48 hours: a fixed
// date would age out of it), early enough in its day that the rows the
// tests place after it stay within that day.
var base = func() time.Time {
	y := time.Now().UTC().Add(-24 * time.Hour)
	return time.Date(y.Year(), y.Month(), y.Day(), 8, 0, 0, 0, time.UTC)
}()

func sess(id, user, uid string, at time.Time, version uint64, closed bool) SessionRow {
	r := SessionRow{SessionID: id, User: user, DevPod: user + "-dev", DevPodUID: uid, OpenedAt: at, Version: version}
	if closed {
		c := at.Add(time.Minute)
		r.ClosedAt = &c
		r.CloseReason = "client_disconnect"
	}
	return r
}

func mustInsert(t *testing.T, c *CH, b Batch, token string) {
	t.Helper()
	if err := c.Insert(context.Background(), b, token); err != nil {
		t.Fatal(err)
	}
}

func day() SessionFilter {
	return SessionFilter{From: base.Add(-time.Hour), To: base.Add(24 * time.Hour)}
}

func TestListSessions_FiltersAndCursor(t *testing.T) {
	c := freshDB(t)
	var b Batch
	for i := 0; i < 250; i++ {
		b.Sessions = append(b.Sessions, sess(fmt.Sprintf("A%03d", i), "alice", "u1", base.Add(time.Duration(i)*time.Second), 1, false))
	}
	for i := 0; i < 10; i++ {
		b.Sessions = append(b.Sessions, sess(fmt.Sprintf("B%03d", i), "bob", "u2", base, 1, false))
	}
	mustInsert(t, c, b, "seed")

	f := day()
	f.User, f.Limit = "alice", 100
	seen := map[string]bool{}
	var sizes []int
	for page := 0; page < 5; page++ {
		rows, next, err := c.ListSessions(context.Background(), f)
		if err != nil {
			t.Fatal(err)
		}
		sizes = append(sizes, len(rows))
		for i, r := range rows {
			if r.User != "alice" {
				t.Fatalf("user filter leaked %s", r.User)
			}
			if seen[r.SessionID] {
				t.Fatalf("session %s returned twice", r.SessionID)
			}
			seen[r.SessionID] = true
			if i > 0 && r.OpenedAt.After(rows[i-1].OpenedAt) {
				t.Fatal("not newest-first")
			}
		}
		if next == "" {
			break
		}
		f.Cursor = next
	}
	if fmt.Sprint(sizes) != "[100 100 50]" || len(seen) != 250 {
		t.Fatalf("page sizes %v, %d distinct", sizes, len(seen))
	}
}

func TestListSessions_FinalUsesLatestVersion(t *testing.T) {
	c := freshDB(t)
	mustInsert(t, c, Batch{Sessions: []SessionRow{sess("S1", "alice", "u1", base, 1, false)}}, "v1")
	mustInsert(t, c, Batch{Sessions: []SessionRow{sess("S1", "alice", "u1", base, 2, true)}}, "v2")
	rows, _, err := c.ListSessions(context.Background(), day())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ClosedAt == nil || rows[0].CloseReason != "client_disconnect" {
		t.Fatalf("got %+v", rows)
	}
}

// A session through a gateway of several clusters says which gateway it
// came in at and which cluster its DevPod is in; the others say nothing.
func TestListSessions_Origin(t *testing.T) {
	c := freshDB(t)
	s2 := sess("S2", "alice", "u2", base.Add(time.Minute), 1, false)
	s2.Cluster, s2.Gateway = "mulan", "b300"
	mustInsert(t, c, Batch{Sessions: []SessionRow{sess("S1", "alice", "u1", base, 1, false), s2}}, "v1")
	rows, _, err := c.ListSessions(context.Background(), day())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].SessionID != "S2" || rows[0].Cluster != "mulan" || rows[0].Gateway != "b300" || rows[1].Cluster != "" || rows[1].Gateway != "" {
		t.Fatalf("got %+v", rows)
	}
}

func TestListSessions_HasFilesHasAlerts(t *testing.T) {
	c := freshDB(t)
	mustInsert(t, c, Batch{
		Sessions: []SessionRow{
			sess("F", "alice", "u1", base, 1, false),
			sess("A", "alice", "u1", base.Add(time.Second), 1, false),
			sess("P", "alice", "u1", base.Add(2*time.Second), 1, false),
			sess("N", "alice", "u1", base.Add(3*time.Second), 1, false),
		},
		FileEvents:   []FileEventRow{{EventID: "f1", TS: base, SessionID: "F", User: "alice", DevPodUID: "u1", Protocol: "sftp", Op: "upload", Path: "/x"}},
		Alerts:       []AlertRow{{TS: base, DevPodUID: "u1", SessionID: "A", Kind: "gap"}},
		PolicyEvents: []PolicyEventRow{{TS: base, SessionID: "P", User: "alice", DevPodUID: "u1", Rule: "download", Action: "deny"}},
		Commands:     []CommandRow{{EventID: "c1", TS: base, SessionID: "F", DevPodUID: "u1", User: "alice", Cmdline: "ls", Version: 1}},
	}, "seed")

	ids := func(f SessionFilter) []string {
		rows, _, err := c.ListSessions(context.Background(), f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.SessionID)
			if r.SessionID == "F" && (r.Files != 1 || r.Commands != 1) {
				t.Errorf("F counts: %+v", r)
			}
			if r.SessionID == "P" && r.PolicyHits != 1 {
				t.Errorf("P counts: %+v", r)
			}
		}
		return out
	}
	f := day()
	f.HasFiles = true
	if got := fmt.Sprint(ids(f)); got != "[F]" {
		t.Fatalf("hasFiles: %s", got)
	}
	f = day()
	f.HasAlerts = true
	if got := fmt.Sprint(ids(f)); got != "[P A]" {
		t.Fatalf("hasAlerts (alerts or policy hits): %s", got)
	}
}

func TestGetSession_DetailAndNotFound(t *testing.T) {
	c := freshDB(t)
	sid := ulidAt(base) // session ids are ULIDs of the open time
	b := sampleBatch(sid)
	b.Sessions[0].OpenedAt = base
	mustInsert(t, c, b, "seed")
	// The channel's close is a second version of its row.
	v2 := b.Channels[0]
	closed := base.Add(time.Minute)
	v2.ClosedAt, v2.BytesIn, v2.Version = &closed, 42, 2
	mustInsert(t, c, Batch{Channels: []ChannelRow{v2}}, "close")
	d, err := c.GetSession(context.Background(), sid)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Channels) != 1 || d.Channels[0].BytesIn != 42 || d.Channels[0].ClosedAt == nil {
		t.Fatalf("want only the latest channel version, got %+v", d.Channels)
	}
	if d.Session.SessionID != sid || len(d.Channels) != 1 || len(d.Commands) != 1 || len(d.Files) != 1 ||
		len(d.Policy) != 1 || len(d.Alerts) != 1 || len(d.Segments) != 1 {
		t.Fatalf("detail %+v", d)
	}
	for _, id := range []string{"nope", ulidAt(base.Add(time.Minute))} {
		if _, err := c.GetSession(context.Background(), id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s: want ErrNotFound, got %v", id, err)
		}
	}
}

func TestSearchCommands_Substring(t *testing.T) {
	c := freshDB(t)
	mustInsert(t, c, Batch{Commands: []CommandRow{
		{EventID: "1", TS: base, User: "alice", DevPodUID: "u1", Cmdline: "rm -rf /tmp/build", Version: 1},
		{EventID: "2", TS: base, User: "alice", DevPodUID: "u1", Cmdline: "ls -la", Version: 1},
		{EventID: "3", TS: base, User: "bob", DevPodUID: "u2", Cmdline: "sudo rm -rf /", Version: 1},
		{EventID: "4", TS: base, User: "alice", DevPodUID: "u1", Cmdline: "echo 100%_done", Version: 1},
	}}, "seed")
	rows, _, err := c.SearchCommands(context.Background(), CommandFilter{User: "alice", Q: "rm -rf", From: base.Add(-time.Hour), To: base.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].EventID != "1" {
		t.Fatalf("got %+v", rows)
	}
	// LIKE metacharacters in the query are literal.
	rows, _, _ = c.SearchCommands(context.Background(), CommandFilter{Q: "%_", From: base.Add(-time.Hour), To: base.Add(time.Hour)})
	if len(rows) != 1 || rows[0].EventID != "4" {
		t.Fatalf("metachar search got %+v", rows)
	}
}

func TestSearchFiles_BySHA(t *testing.T) {
	c := freshDB(t)
	a, bID := ulidAt(base), ulidAt(base) // file event ids are ULIDs of their ts
	mustInsert(t, c, Batch{FileEvents: []FileEventRow{
		{EventID: a, TS: base, User: "alice", DevPodUID: "u1", Path: "/data/a.csv", SHA256: "aaa"},
		{EventID: bID, TS: base, User: "alice", DevPodUID: "u1", Path: "/data/b.csv", SHA256: "bbb"},
	}}, "seed")
	r := TimeFilter{From: base.Add(-time.Hour), To: base.Add(time.Hour)}
	rows, _, err := c.SearchFiles(context.Background(), FileFilter{SHA256: "bbb", From: r.From, To: r.To})
	if err != nil || len(rows) != 1 || rows[0].EventID != bID {
		t.Fatalf("by sha: %+v %v", rows, err)
	}
	rows, _, _ = c.SearchFiles(context.Background(), FileFilter{Path: "a.csv", From: r.From, To: r.To})
	if len(rows) != 1 || rows[0].EventID != a {
		t.Fatalf("by path: %+v", rows)
	}
	fe, err := c.GetFileEvent(context.Background(), a)
	if err != nil || fe.Path != "/data/a.csv" {
		t.Fatalf("GetFileEvent: %+v %v", fe, err)
	}
	for _, id := range []string{"zz", ulidAt(base.Add(time.Minute))} {
		if _, err := c.GetFileEvent(context.Background(), id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s: want ErrNotFound, got %v", id, err)
		}
	}
}

func TestAccessLogAndAlerts(t *testing.T) {
	c := freshDB(t)
	ctx := context.Background()
	for i := 0; i < 2; i++ { // identical rows must both be kept
		if err := c.InsertAccessLog(ctx, AccessLogRow{TS: base, Viewer: "admin", Action: "replay", TargetSession: "S1"}); err != nil {
			t.Fatal(err)
		}
	}
	tf := TimeFilter{From: base.Add(-time.Hour), To: base.Add(time.Hour)}
	rows, _, err := c.ListAccessLog(ctx, tf)
	if err != nil || len(rows) != 2 {
		t.Fatalf("access log %+v %v", rows, err)
	}
	mustInsert(t, c, Batch{Alerts: []AlertRow{{TS: base, Kind: "gap", SessionID: "S1"}, {TS: base.Add(time.Second), Kind: "decoder_error"}}}, "a")
	al, _, err := c.ListAlerts(ctx, tf)
	if err != nil || len(al) != 2 || al[0].Kind != "decoder_error" {
		t.Fatalf("alerts %+v %v", al, err)
	}
}

func TestPresence_OnlyOpenSessions(t *testing.T) {
	c := freshDB(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	mustInsert(t, c, Batch{Sessions: []SessionRow{
		sess("O1", "alice", "u1", now, 1, false),
		sess("O2", "bob", "u1", now, 1, false),
		sess("C1", "carol", "u1", now, 2, true),
		sess("X", "dave", "u9", now, 1, false),
	}}, "seed")
	got, err := c.Presence(context.Background(), []string{"u1", "u2"})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != "map[u1:[alice bob]]" {
		t.Fatalf("presence %v", got)
	}
}

func TestRangeRequired(t *testing.T) {
	c := freshDB(t)
	if _, _, err := c.ListSessions(context.Background(), SessionFilter{}); !errors.Is(err, ErrRangeRequired) {
		t.Fatalf("ListSessions: %v", err)
	}
	if _, _, err := c.SearchCommands(context.Background(), CommandFilter{}); !errors.Is(err, ErrRangeRequired) {
		t.Fatalf("SearchCommands: %v", err)
	}
}

func ulidAt(t time.Time) string { return ulid.MustNew(ulid.Timestamp(t), rand.Reader).String() }

// §9.3: every audit read must be bounded by time. With
// force_index_by_date ClickHouse refuses any query that cannot prune
// partitions by date, i.e. one that would scan all retained months.
func TestReadQueries_UseDateIndex(t *testing.T) {
	c := freshDB(t)
	sid := ulidAt(base)
	b := sampleBatch(sid)
	b.Sessions[0].OpenedAt = base
	for i := range b.Channels {
		b.Channels[i].OpenedAt = base
	}
	at := base.Add(time.Second)
	b.Commands[0].TS, b.PolicyEvents[0].TS, b.Alerts[0].TS = at, at, at
	b.FileEvents[0].TS, b.FileEvents[0].EventID = at, ulidAt(at)
	b.RawSegments[0].FirstTS, b.RawSegments[0].LastTS = at, at
	mustInsert(t, c, b, "seed")
	if err := c.InsertAccessLog(context.Background(), AccessLogRow{TS: at, Viewer: "root", Action: "replay", TargetSession: sid}); err != nil {
		t.Fatal(err)
	}
	c.readExtra = clickhouse.Settings{"force_index_by_date": 1}
	ctx := context.Background()
	f := day()

	check := func(name string, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, _, err := c.ListSessions(ctx, f)
	check("ListSessions", err)
	f.HasFiles, f.HasAlerts = true, true
	_, _, err = c.ListSessions(ctx, f)
	check("ListSessions(has files, alerts)", err)
	d, err := c.GetSession(ctx, sid)
	check("GetSession", err)
	if err == nil && (len(d.Channels) != 1 || len(d.Commands) != 1 || len(d.Files) != 1 || len(d.Policy) != 1 || len(d.Alerts) != 1 || len(d.Segments) != 1) {
		t.Errorf("GetSession detail incomplete: %+v", d)
	}
	_, err = c.GetFileEvent(ctx, b.FileEvents[0].EventID)
	check("GetFileEvent", err)
	_, _, err = c.SearchCommands(ctx, CommandFilter{From: f.From, To: f.To, Q: "make"})
	check("SearchCommands", err)
	_, _, err = c.SearchFiles(ctx, FileFilter{From: f.From, To: f.To, SHA256: "abc"})
	check("SearchFiles", err)
	_, _, err = c.ListAlerts(ctx, TimeFilter{From: f.From, To: f.To})
	check("ListAlerts", err)
	_, _, err = c.ListAccessLog(ctx, TimeFilter{From: f.From, To: f.To})
	check("ListAccessLog", err)
	_, err = c.Presence(ctx, []string{"uid-1"})
	check("Presence", err)
	_, err = c.MetricsRange(ctx, "uid-1", time.Now().Add(-30*time.Minute), time.Now(), 0)
	check("MetricsRange 1s", err)
	_, err = c.MetricsRange(ctx, "uid-1", time.Now().Add(-3*time.Hour), time.Now(), 0)
	check("MetricsRange 1m", err)
	_, _, err = c.LatestInfo(ctx, "uid-1", time.Now().Add(-time.Hour))
	if !errors.Is(err, ErrNotFound) {
		check("LatestInfo", err)
	}
	_, err = c.IdleCandidates(ctx, time.Now(), 5, 5)
	check("IdleCandidates", err)
	_, err = c.PendingAttributions(ctx, time.Now().Add(-time.Hour))
	check("PendingAttributions", err)
	_, err = c.OpenSessionsByBackend(ctx, time.Now().Add(-time.Hour), time.Now().Add(-10*time.Minute))
	check("OpenSessionsByBackend", err)
	_, err = c.HookMissing(ctx, time.Now().Add(-time.Hour), time.Now())
	check("HookMissing", err)
	_, err = c.LastSessionByUser(ctx, time.Now().Add(-24*time.Hour))
	check("LastSessionByUser", err)
	_, err = c.PendingProcesses(ctx, time.Now().Add(-time.Hour))
	check("PendingProcesses", err)
	_, err = c.PendingCommands(ctx, time.Now().Add(-time.Hour), time.Now().Add(-7*24*time.Hour))
	check("PendingCommands", err)
	_, err = c.BackendSessions(ctx, time.Now().Add(-24*time.Hour))
	check("BackendSessions", err)
	_, err = c.InfoSeen(ctx, time.Now().Add(-time.Hour))
	check("InfoSeen", err)
	_, err = c.HooksSince(ctx, time.Now().Add(-time.Hour))
	check("HooksSince", err)
	_, err = c.UnattributedCounts(ctx, time.Now().Add(-time.Minute), time.Now())
	check("UnattributedCounts", err)
}

// Rows say their DevPod's cluster as written; the lists, and the
// minute rollups, keep it.
func TestCluster_Written(t *testing.T) {
	c := freshDB(t)
	ctx := context.Background()
	b := Batch{
		Sessions: []SessionRow{sess("S1", "alice", "u1", base, 1, false)},
		Commands: []CommandRow{{EventID: "c1", TS: base, SessionID: "S1", DevPodUID: "u1", User: "alice", Cmdline: "ls", Version: 1}},
		Alerts:   []AlertRow{{TS: base, DevPodUID: "u1", SessionID: "S1", Kind: "gap"}},
	}
	b.SetCluster("a")
	mustInsert(t, c, b, "a")
	other := Batch{Sessions: []SessionRow{sess("S2", "alice", "u2", base.Add(time.Minute), 1, false)},
		Commands: []CommandRow{{EventID: "c2", TS: base.Add(time.Minute), SessionID: "S2", DevPodUID: "u2", User: "alice", Cmdline: "pwd", Version: 1}}}
	other.SetCluster("b")
	mustInsert(t, c, other, "b")
	tb := TelemetryBatch{Containers: []ContainerMetricRow{{TS: base, DevPodUID: "u2", CPU: 1}}}
	tb.SetCluster("b")
	if err := c.InsertTelemetry(ctx, tb, "t"); err != nil {
		t.Fatal(err)
	}
	f := day()
	f.Cluster = "b"
	if rows, _, err := c.ListSessions(ctx, f); err != nil || len(rows) != 1 || rows[0].SessionID != "S2" || rows[0].Cluster != "b" {
		t.Fatalf("b's sessions %+v %v", rows, err)
	}
	if rows, _, err := c.SearchCommands(ctx, CommandFilter{From: f.From, To: f.To, Cluster: "a"}); err != nil || len(rows) != 1 || rows[0].EventID != "c1" || rows[0].Cluster != "a" {
		t.Fatalf("a's commands %+v %v", rows, err)
	}
	if rows, _, err := c.ListAlerts(ctx, TimeFilter{From: f.From, To: f.To, Cluster: "a"}); err != nil || len(rows) != 1 {
		t.Fatalf("a's alerts %+v %v", rows, err)
	}
	var cl string
	if err := c.conn.QueryRow(ctx, fmt.Sprintf("SELECT any(cluster) FROM %s.metrics_container_1m WHERE devpod_uid = 'u2'", c.db)).Scan(&cl); err != nil || cl != "b" {
		t.Fatalf("the minute rollup's cluster %q %v", cl, err)
	}
}

// What was recorded before rows said their cluster takes it from the
// session it was recorded in (or its DevPod's sessions), as the gateway
// of several clusters wrote it into session_origin, which then goes.
func TestCluster_OldRecords(t *testing.T) {
	ctx := context.Background()
	db := fmt.Sprintf("q_%d", time.Now().UnixNano())
	c := openTestCH(t, db)
	t.Cleanup(func() { _ = c.conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db) })
	if err := migrate(ctx, c, DefaultRetention(30), 3); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"INSERT INTO %s.sessions (session_id, user, devpod, devpod_uid, opened_at, version) VALUES ('S1', 'alice', 'alice-x', 'u1', ?, 1), ('S2', 'alice', 'alice-y', 'u2', ?, 1)",
		"INSERT INTO %s.session_origin (session_id, cluster, gateway, opened_at, version) VALUES ('S1', 'a', 'g', ?, 1)",
		"INSERT INTO %s.commands (event_id, ts, session_id, devpod_uid, user, cmdline, version) VALUES ('c1', ?, 'S1', 'u1', 'alice', 'ls', 1), ('c2', ?, 'S2', 'u2', 'alice', 'pwd', 1)",
		"INSERT INTO %s.alerts (ts, devpod_uid, session_id, kind) VALUES (?, 'u1', '', 'agent_silent'), (?, 'u2', '', 'agent_silent')",
	} {
		args := []any{base}
		if strings.Count(q, "?") == 2 {
			args = append(args, base.Add(time.Minute))
		}
		if err := c.conn.Exec(ctx, fmt.Sprintf(q, db), args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(ctx, c, DefaultRetention(30)); err != nil {
		t.Fatal(err)
	}
	f := day()
	f.Cluster = "a"
	if rows, _, err := c.ListSessions(ctx, f); err != nil || len(rows) != 1 || rows[0].SessionID != "S1" || rows[0].Gateway != "g" {
		t.Fatalf("a's sessions %+v %v", rows, err)
	}
	if rows, _, err := c.SearchCommands(ctx, CommandFilter{From: f.From, To: f.To, Cluster: "a"}); err != nil || len(rows) != 1 || rows[0].EventID != "c1" {
		t.Fatalf("a's commands %+v %v", rows, err)
	}
	if rows, _, err := c.ListAlerts(ctx, TimeFilter{From: f.From, To: f.To, Cluster: "a"}); err != nil || len(rows) != 1 || rows[0].DevPodUID != "u1" {
		t.Fatalf("a's alerts (by their DevPod's sessions) %+v %v", rows, err)
	}
	var gone uint8
	if err := c.conn.QueryRow(ctx, fmt.Sprintf("EXISTS TABLE %s.session_origin", db)).Scan(&gone); err != nil || gone != 0 {
		t.Fatalf("session_origin still there: %d %v", gone, err)
	}
}

// A gateway or console newer than the schema (b300 runs the migration
// after the Deployments roll) reads and writes the columns there are,
// and the new one once the migration adds it.
func TestNewerThanTheSchema(t *testing.T) {
	ctx := context.Background()
	db := fmt.Sprintf("q_%d", time.Now().UnixNano())
	c := openTestCH(t, db)
	t.Cleanup(func() { _ = c.conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db) })
	if err := migrate(ctx, c, DefaultRetention(30), 5); err != nil { // before sessions.pubkey and last_active
		t.Fatal(err)
	}
	old := colsFresh
	colsFresh = 0 // read the columns afresh every time
	t.Cleanup(func() { colsFresh = old })
	at := time.Now().UTC().Truncate(time.Millisecond)
	row := SessionRow{SessionID: "S1", User: "alice", DevPod: "alice-x", DevPodUID: "u1", PubkeyFP: "SHA256:x", Pubkey: "ssh-ed25519 AAAA", OpenedAt: at, Version: 1}
	if err := c.Insert(ctx, Batch{Sessions: []SessionRow{row}}, "t1"); err != nil {
		t.Fatalf("a row with a column the table lacks: %v", err)
	}
	f := SessionFilter{From: at.Add(-time.Hour), To: at.Add(time.Hour)}
	if rows, _, err := c.ListSessions(ctx, f); err != nil || len(rows) != 1 || rows[0].PubkeyFP != "SHA256:x" || rows[0].Pubkey != "" {
		t.Fatalf("read before the migration: %+v %v", rows, err)
	}
	if err := Migrate(ctx, c, DefaultRetention(30)); err != nil {
		t.Fatal(err)
	}
	// a row of before has its opening (here: no close) as last activity
	if rows, _, err := c.ListSessions(ctx, f); err != nil || len(rows) != 1 || !rows[0].LastActive.Equal(at) {
		t.Fatalf("an old row's last activity: %+v %v", rows, err)
	}
	row.SessionID, row.Version = ulidAt(at), 1
	if err := c.Insert(ctx, Batch{Sessions: []SessionRow{row}}, "t2"); err != nil {
		t.Fatal(err)
	}
	if d, err := c.GetSession(ctx, row.SessionID); err != nil || d.Session.Pubkey != "ssh-ed25519 AAAA" {
		t.Fatalf("after the migration the key is kept: %+v %v", d, err)
	}
}

// 进行中: not closed and alive — a session whose gateway died before it
// could close it (its row not rewritten for minutes) is not open.
func TestListSessions_Open(t *testing.T) {
	ctx := context.Background()
	db := fmt.Sprintf("q_%d", time.Now().UnixNano())
	c := openTestCH(t, db)
	t.Cleanup(func() { _ = c.conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db) })
	if err := Migrate(ctx, c, DefaultRetention(30)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	hourAgo := now.Add(-time.Hour)
	closed := now.Add(-time.Minute)
	rows := []SessionRow{
		{SessionID: "live", User: "a", OpenedAt: hourAgo, LastActive: now.Add(-30 * time.Second), Version: 60},
		{SessionID: "new", User: "a", OpenedAt: now.Add(-20 * time.Second), LastActive: now.Add(-20 * time.Second), Version: 1},
		{SessionID: "dead", User: "a", OpenedAt: hourAgo, LastActive: now.Add(-30 * time.Minute), Version: 31},
		{SessionID: "done", User: "a", OpenedAt: hourAgo, ClosedAt: &closed, LastActive: closed, Version: 61},
	}
	if err := c.Insert(ctx, Batch{Sessions: rows}, "open"); err != nil {
		t.Fatal(err)
	}
	got, _, err := c.ListSessions(ctx, SessionFilter{From: now.Add(-2 * time.Hour), To: now.Add(time.Minute), Open: true})
	ids := []string{}
	for _, r := range got {
		ids = append(ids, r.SessionID)
	}
	slices.Sort(ids)
	if err != nil || !slices.Equal(ids, []string{"live", "new"}) {
		t.Fatalf("open sessions %v %v", ids, err)
	}
}

// A Scope as ClickHouse reads it (management grants): one's own rows, a
// whole cluster's, a machine's — sessions by their own user/cluster/node,
// commands through their session's machine, alerts never as one's own.
func TestScope_ReadByClickHouse(t *testing.T) {
	c := freshDB(t)
	ctx := context.Background()
	at := func(id, user, node string, i int) SessionRow {
		s := sess(id, user, "u-"+id, base.Add(time.Duration(i)*time.Minute), 1, false)
		s.Node = node
		return s
	}
	cmd := func(id, session, user string, i int) CommandRow {
		return CommandRow{EventID: id, TS: base.Add(time.Duration(i) * time.Minute), SessionID: session, DevPodUID: "u-" + session, User: user, Cmdline: "ls", Version: 1}
	}
	a := Batch{
		Sessions: []SessionRow{at("S1", "alice", "n1", 0), at("S2", "bob", "n2", 1)},
		Commands: []CommandRow{cmd("c1", "S1", "alice", 0), cmd("c2", "S2", "bob", 1)},
		Alerts:   []AlertRow{{TS: base, SessionID: "S1", Kind: "gap"}, {TS: base.Add(time.Minute), SessionID: "S2", Kind: "gap"}},
	}
	a.SetCluster("a")
	mustInsert(t, c, a, "a")
	b := Batch{
		Sessions: []SessionRow{at("S3", "carol", "n1", 2)},
		Commands: []CommandRow{cmd("c3", "S3", "carol", 2)},
		Alerts:   []AlertRow{{TS: base.Add(2 * time.Minute), SessionID: "S3", Kind: "gap"}},
	}
	b.SetCluster("b")
	mustInsert(t, c, b, "b")

	f := day()
	ids := func(sc *Scope) (sessions, commands, alerts []string) {
		t.Helper()
		sf := f
		sf.Scope = sc
		ss, _, err := c.ListSessions(ctx, sf)
		if err != nil {
			t.Fatalf("sessions %+v: %v", sc, err)
		}
		for _, s := range ss {
			sessions = append(sessions, s.SessionID)
		}
		cs, _, err := c.SearchCommands(ctx, CommandFilter{From: f.From, To: f.To, Scope: sc})
		if err != nil {
			t.Fatalf("commands %+v: %v", sc, err)
		}
		for _, x := range cs {
			commands = append(commands, x.EventID)
		}
		as, _, err := c.ListAlerts(ctx, TimeFilter{From: f.From, To: f.To, Scope: sc})
		if err != nil {
			t.Fatalf("alerts %+v: %v", sc, err)
		}
		for _, x := range as {
			alerts = append(alerts, x.SessionID)
		}
		sort.Strings(sessions)
		sort.Strings(commands)
		sort.Strings(alerts)
		return
	}
	for _, tc := range []struct {
		name                       string
		sc                         *Scope
		sessions, commands, alerts []string
	}{
		{"own only", &Scope{User: "alice"}, []string{"S1"}, []string{"c1"}, nil},
		{"a whole cluster", &Scope{User: "zed", Clusters: []string{"b"}}, []string{"S3"}, []string{"c3"}, []string{"S3"}},
		{"a machine", &Scope{User: "zed", Machines: []ClusterNode{{"a", "n2"}}}, []string{"S2"}, []string{"c2"}, []string{"S2"}},
		{"own and a machine of another cluster's name", &Scope{User: "alice", Machines: []ClusterNode{{"b", "n1"}}}, []string{"S1", "S3"}, []string{"c1", "c3"}, []string{"S3"}},
		{"nothing", &Scope{}, nil, nil, nil},
	} {
		s, cm, al := ids(tc.sc)
		if !reflect.DeepEqual(s, tc.sessions) || !reflect.DeepEqual(cm, tc.commands) || !reflect.DeepEqual(al, tc.alerts) {
			t.Errorf("%s: sessions %v commands %v alerts %v; want %v %v %v", tc.name, s, cm, al, tc.sessions, tc.commands, tc.alerts)
		}
	}
}

// Kept jobs are found by state, partition, text and the clusters a caller
// is shown, page by page, and counted by state under the same filter.
func TestJobsFilterAndCount(t *testing.T) {
	c := freshDB(t)
	ctx := context.Background()
	job := func(id, owner, cluster, partition, title, phase string, n int) JobRow {
		return JobRow{ID: id, UID: "u-" + id, Cluster: cluster, Owner: owner, Partition: partition, Title: title, Phase: phase,
			SubmittedAt: base, FinishedAt: base.Add(time.Duration(n) * time.Minute), Spec: "{}", Status: "{}"}
	}
	for i, r := range []JobRow{
		job("aaa01", "alice", "st", "", "Train-SFT", "Succeeded", 1),
		job("aaa02", "alice", "st", "gpu", "eval", "Failed", 2),
		job("aaa03", "alice", "mulan", "gpu", "train-big", "Succeeded", 3),
		job("bbb01", "bob", "st", "", "sweep", "Cancelled", 4),
		job("bbb02", "bob", "mulan", "", "train", "Succeeded", 5),
		job("bbb03", "bob", "mulan", "gpu", "x", "TimedOut", 6),
	} {
		if err := c.InsertJob(ctx, r, fmt.Sprintf("t%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(f JobFilter) []string {
		t.Helper()
		rows, _, err := c.SearchJobs(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.ID)
		}
		return out
	}
	for name, tc := range map[string]struct {
		f    JobFilter
		want []string
	}{
		"states":               {JobFilter{Phases: []string{"Failed", "TimedOut"}}, []string{"bbb03", "aaa02"}},
		"one state, as before": {JobFilter{Phase: "Cancelled"}, []string{"bbb01"}},
		"partition":            {JobFilter{Partition: "gpu"}, []string{"bbb03", "aaa03", "aaa02"}},
		"title, any case":      {JobFilter{Query: "TRAIN"}, []string{"bbb02", "aaa03", "aaa01"}},
		"id":                   {JobFilter{Query: "bb0"}, []string{"bbb03", "bbb02", "bbb01"}},
		"shown clusters":       {JobFilter{Clusters: []string{"st"}}, []string{"bbb01", "aaa02", "aaa01"}},
		"shown none":           {JobFilter{Clusters: []string{}}, nil},
		"together":             {JobFilter{Owner: "alice", Phases: []string{"Succeeded"}, Query: "train", Clusters: []string{"st", "mulan"}}, []string{"aaa03", "aaa01"}},
	} {
		if got := ids(tc.f); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	// page by page
	rows, next, err := c.SearchJobs(ctx, JobFilter{Owner: "bob", Limit: 2})
	if err != nil || len(rows) != 2 || next == "" || rows[0].ID != "bbb03" {
		t.Fatalf("first page: %v %q %v", rows, next, err)
	}
	if rows, next, err = c.SearchJobs(ctx, JobFilter{Owner: "bob", Limit: 2, Cursor: next}); err != nil || len(rows) != 1 || next != "" || rows[0].ID != "bbb01" {
		t.Fatalf("second page: %v %q %v", rows, next, err)
	}
	if rows[0].Partition != "" || ids(JobFilter{Partition: "gpu", Owner: "bob"})[0] != "bbb03" {
		t.Fatalf("partition kept: %+v", rows[0])
	}
	// counted by state, whatever states the filter names
	n, err := c.CountJobs(ctx, JobFilter{Owner: "alice", Phases: []string{"Failed"}, Limit: 1})
	if err != nil || !reflect.DeepEqual(n, map[string]int{"Succeeded": 2, "Failed": 1}) {
		t.Fatalf("alice's counts: %v %v", n, err)
	}
	if n, err = c.CountJobs(ctx, JobFilter{Clusters: []string{"mulan"}, Query: "train"}); err != nil || !reflect.DeepEqual(n, map[string]int{"Succeeded": 2}) {
		t.Fatalf("counts in mulan: %v %v", n, err)
	}
}
