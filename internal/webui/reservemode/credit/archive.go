// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
)

const historyBudget = 512 << 10

// reservationTick: how often settled bookings are archived (as often as
// the console carries reservations out).
const reservationTick = 15 * time.Second

// Only the account is watched. History is read directly, by name. A stale
// informer can delay a retry but cannot select the records to remove.
func (s *Mode) runCreditArchive(ctx context.Context, leads func() bool) {
	tick := time.NewTicker(reservationTick)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if leads == nil || leads() {
				s.ensureCreditEpoch(ctx) // the first cluster in credit starts the grants
				if s.creditEpochReady.Load() {
					s.archiveCredits(ctx)
				}
			}
		}
	}
}

func (s *Mode) archiveCredits(ctx context.Context) {
	var accounts api.UserCreditList
	if err := s.h.Client().List(ctx, &accounts); err != nil {
		slog.Warn("credit archive scan", "err", err)
		return
	}
	for i := range accounts.Items {
		a := &accounts.Items[i]
		if a.Spec.Pending == nil && !slices.ContainsFunc(a.Spec.Bookings, func(b api.CreditBooking) bool { return b.Status.Ended }) && len(orphanEntries(a)) == 0 {
			continue
		}
		if err := s.archiveAccount(ctx, a.Name); err != nil {
			slog.Warn("credit archive will retry", "user", a.Name, "err", err)
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// The account resourceVersion fences all three stages, including a leader
// change or ambiguous response. A persisted plan fixes the exact shard,
// append offset and payload across retries, including across month boundaries.
func (s *Mode) archiveAccount(ctx context.Context, user string) error {
	ctx, unlock, err := s.bookingWriter(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	var a api.UserCredit
	if err := s.h.Reader().Get(ctx, types.NamespacedName{Name: user}, &a); err != nil {
		return err
	}
	now := s.now()
	if a.Spec.Pending == nil {
		plan, err := s.planArchive(ctx, &a, now)
		if err != nil || plan == nil {
			return err
		}
		a.Spec.Pending = plan
		if err := s.h.Client().Update(ctx, &a); err != nil {
			return err
		}
		// Read into an empty object. A server with the old schema can
		// silently prune fields that a client pre-populated before Update.
		a = api.UserCredit{}
		if err := s.h.Reader().Get(ctx, types.NamespacedName{Name: user}, &a); err != nil {
			return err
		}
		if a.Spec.Pending == nil || a.Spec.Pending.Target != plan.Target || a.Spec.Pending.Digest != plan.Digest {
			return fmt.Errorf("UserCredit archive plan was not persisted")
		}
	}
	p := a.Spec.Pending
	rows, err := plannedRecords(&a, p)
	if err != nil {
		return err
	}
	if err := s.appendArchive(ctx, &a, p, rows); err != nil {
		return err
	}
	// Publish the new readable prefix and remove exactly its source rows in
	// one CAS. Readers with the older prefix still see the rows in Bookings.
	finishArchive(&a, p, rows, now)
	return s.h.Client().Update(ctx, &a)
}

type ledgerKey struct{ order, cluster, node string }

func bookingKey(b *api.CreditBooking) ledgerKey {
	return ledgerKey{b.BookingID, b.Reservation.Cluster, b.Reservation.Node}
}

func entryKey(e api.CreditEntry) ledgerKey { return ledgerKey{e.BookingID, e.Cluster, e.Node} }

// Earlier versions could trim settled bookings before their ledger entries.
func orphanEntries(a *api.UserCredit) []api.CreditEntry {
	if len(a.Spec.Entries) == 0 {
		return nil
	}
	known := make(map[ledgerKey]bool, len(a.Spec.Bookings))
	for i := range a.Spec.Bookings {
		known[bookingKey(&a.Spec.Bookings[i])] = true
	}
	var out []api.CreditEntry
	for _, e := range a.Spec.Entries {
		if !known[entryKey(e)] {
			out = append(out, e)
		}
	}
	return out
}

func entriesByBooking(a *api.UserCredit) map[ledgerKey][]api.CreditEntry {
	entries := map[ledgerKey][]api.CreditEntry{}
	for _, e := range a.Spec.Entries {
		k := entryKey(e)
		entries[k] = append(entries[k], e)
	}
	return entries
}

func archiveCandidates(a *api.UserCredit) map[string]api.CreditHistoryRecord {
	entries := entriesByBooking(a)
	out := map[string]api.CreditHistoryRecord{}
	for i := range a.Spec.Bookings {
		b := &a.Spec.Bookings[i]
		if b.Status.Ended {
			out[b.ID] = api.CreditHistoryRecord{Booking: b, Entries: entries[bookingKey(b)]}
		}
	}
	return out
}

func recordDigest(rows []api.CreditHistoryRecord) (string, error) {
	raw, err := json.Marshal(rows)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw)), nil
}

func plannedRecords(a *api.UserCredit, p *api.CreditArchivePlan) ([]api.CreditHistoryRecord, error) {
	candidates := archiveCandidates(a)
	var rows []api.CreditHistoryRecord
	seen := map[string]bool{}
	for _, b := range a.Spec.Bookings {
		if b.ID == "" || seen[b.ID] {
			return nil, fmt.Errorf("missing or duplicate credit booking ID %q", b.ID)
		}
		seen[b.ID] = true
	}
	for _, id := range p.IDs {
		row, ok := candidates[id]
		delete(candidates, id)
		if !ok {
			return nil, fmt.Errorf("missing settled reservation %q", id)
		}
		rows = append(rows, row)
	}
	if p.Orphans > 0 {
		entries := orphanEntries(a)
		if len(entries) < int(p.Orphans) {
			return nil, fmt.Errorf("missing ledger entries")
		}
		rows = append(rows, api.CreditHistoryRecord{Entries: entries[:p.Orphans]})
	}
	digest, err := recordDigest(rows)
	if err != nil || len(rows) == 0 || digest != p.Digest {
		return nil, fmt.Errorf("credit archive source changed")
	}
	return rows, nil
}

func (s *Mode) historyShard(ctx context.Context, a *api.UserCredit, ref api.CreditHistoryRef) (*api.UserCreditHistory, error) {
	var h api.UserCreditHistory
	if err := s.h.Reader().Get(ctx, types.NamespacedName{Name: ref.Name}, &h); err != nil {
		return nil, err
	}
	if h.Spec.User != a.Name || h.Spec.AccountUID != string(a.UID) || ref.Count < 0 || int(ref.Count) > len(h.Spec.Records) || h.DeletionTimestamp != nil {
		return nil, fmt.Errorf("invalid credit history shard %q", ref.Name)
	}
	return &h, nil
}

func (s *Mode) planArchive(ctx context.Context, a *api.UserCredit, now time.Time) (*api.CreditArchivePlan, error) {
	ready := archiveCandidates(a)
	orphans := orphanEntries(a)
	if len(ready) == 0 && len(orphans) == 0 {
		return nil, nil
	}
	month := now.In(reservationTZ).Format("200601")
	// Include the account UID so recreating the same username cannot
	// accidentally adopt another account's shards.
	prefix := fmt.Sprintf("credit-%s-%s-", a.UID, month)
	seq := 1
	var target api.CreditHistoryRef
	size := 0
	if head := a.Spec.History; head != nil {
		// A monotonic sequence also prevents reusing a sealed shard if
		// a clock adjustment crosses back over a month boundary.
		var lastMonth string
		var last int
		if _, err := fmt.Sscanf(head.Name, "credit-"+string(a.UID)+"-%6s-%d", &lastMonth, &last); err != nil {
			return nil, fmt.Errorf("invalid credit archive name %q", head.Name)
		}
		seq = last + 1
		if lastMonth == month {
			h, err := s.historyShard(ctx, a, *head)
			if err != nil {
				return nil, err
			}
			if len(h.Spec.Records) != int(head.Count) {
				return nil, fmt.Errorf("unexpected uncommitted records in %s", head.Name)
			}
			raw, err := json.Marshal(h.Spec)
			if err != nil {
				return nil, err
			}
			size = len(raw)
			target = *head
		}
	}
	empty, err := json.Marshal(newHistorySpec(a))
	if err != nil {
		return nil, err
	}
	p := &api.CreditArchivePlan{}
	var rows []api.CreditHistoryRecord
	add := func(row api.CreditHistoryRecord) bool {
		raw, err := json.Marshal(row)
		if err != nil {
			return false
		}
		if len(rows) == 0 && (target.Name == "" || size+1+len(raw) > historyBudget) {
			target = api.CreditHistoryRef{Name: fmt.Sprintf("%s%06d", prefix, seq)}
			size = len(empty) - 1 // no comma before the first record
		}
		// A single indivisible large record occupies its own shard.
		if len(rows) > 0 && size+1+len(raw) > historyBudget {
			return false
		}
		rows = append(rows, row)
		size += 1 + len(raw)
		return true
	}
	for i := range a.Spec.Bookings {
		b := &a.Spec.Bookings[i]
		if !b.Status.Ended {
			continue
		}
		if !add(ready[b.ID]) {
			break
		}
		p.IDs = append(p.IDs, b.ID)
	}
	if len(orphans) > 0 {
		orphans = orphans[:min(256, len(orphans))]
		if add(api.CreditHistoryRecord{Entries: orphans}) {
			p.Orphans = int32(len(orphans))
		}
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("cannot serialize credit history")
	}
	p.Target = target
	digest, err := recordDigest(rows)
	p.Digest = digest
	return p, err
}

func newHistorySpec(a *api.UserCredit) api.UserCreditHistorySpec {
	return api.UserCreditHistorySpec{User: a.Name, AccountUID: string(a.UID), Previous: a.Spec.History, Records: []api.CreditHistoryRecord{}}
}

func sameHistoryRef(x, y *api.CreditHistoryRef) bool {
	return x == y || x != nil && y != nil && *x == *y
}

func (s *Mode) appendArchive(ctx context.Context, a *api.UserCredit, p *api.CreditArchivePlan, rows []api.CreditHistoryRecord) error {
	ref := p.Target
	h, err := s.historyShard(ctx, a, ref)
	create := apierrors.IsNotFound(err) && ref.Count == 0
	if create {
		h = &api.UserCreditHistory{ObjectMeta: metav1.ObjectMeta{Name: ref.Name},
			Spec: newHistorySpec(a)}
	} else if err != nil {
		return err
	}
	if ref.Count > 0 && !sameHistoryRef(a.Spec.History, &ref) {
		return fmt.Errorf("archive predecessor mismatch in %s", ref.Name)
	}
	if len(h.Spec.Records) == int(ref.Count) {
		if create {
			h.Spec.Records = rows
			err = s.h.Client().Create(ctx, h)
		} else {
			// Append only. The resourceVersion test and all additions are
			// one atomic JSON Patch. Never rewrite a previous record.
			ops := []map[string]any{{"op": "test", "path": "/metadata/resourceVersion", "value": h.ResourceVersion}}
			for _, row := range rows {
				ops = append(ops, map[string]any{"op": "add", "path": "/spec/records/-", "value": row})
			}
			patch, encodeErr := json.Marshal(ops)
			if encodeErr != nil {
				return encodeErr
			}
			err = s.h.Client().Patch(ctx, h, client.RawPatch(types.JSONPatchType, patch))
		}
		if err != nil {
			return err
		}
		// Verify the persisted representation, including any CRD pruning.
		h, err = s.historyShard(ctx, a, ref)
		if err != nil {
			return err
		}
	}
	// A prior attempt may already have written this exact suffix.
	if ref.Count == 0 && !sameHistoryRef(h.Spec.Previous, a.Spec.History) {
		return fmt.Errorf("archive predecessor missing from %s", ref.Name)
	}
	digest, err := recordDigest(h.Spec.Records[ref.Count:])
	if err != nil || digest != p.Digest {
		return fmt.Errorf("archive suffix mismatch in %s at %d", ref.Name, ref.Count)
	}
	return nil
}

func finishArchive(a *api.UserCredit, p *api.CreditArchivePlan, rows []api.CreditHistoryRecord, now time.Time) {
	spec := &a.Spec
	ids := map[string]bool{}
	archived := map[ledgerKey]bool{}
	remaining := map[ledgerKey]bool{}
	for i := range spec.Bookings {
		remaining[bookingKey(&spec.Bookings[i])] = true
	}
	spec.Replays = slices.DeleteFunc(spec.Replays, func(r api.CreditReplay) bool { return r.Until <= now.Unix() })
	head := p.Target
	for _, row := range rows {
		head.Count++
		if b := row.Booking; b != nil {
			ids[b.ID] = true
			archived[bookingKey(b)] = true
			if b.RequestUntil > now.Unix() {
				spec.Replays = append(spec.Replays, api.CreditReplay{BookingID: b.BookingID, Until: b.RequestUntil, Location: head})
			}
		}
	}
	spec.Bookings = slices.DeleteFunc(spec.Bookings, func(b api.CreditBooking) bool { return ids[b.ID] })
	week := monday(now).Unix()
	if spec.ArchivedWeek != week {
		spec.ArchivedWeek = week
		spec.ArchivedUsage = 0
	}
	orphans := p.Orphans
	spec.Entries = slices.DeleteFunc(spec.Entries, func(e api.CreditEntry) bool {
		key := entryKey(e)
		if !archived[key] {
			if remaining[key] || orphans == 0 {
				return false
			}
			orphans--
		}
		if e.At.Unix() >= week {
			spec.ArchivedUsage -= e.DeltaUnits
		}
		spec.Recent = append(spec.Recent, e)
		return true
	})
	sort.SliceStable(spec.Recent, func(i, j int) bool { return spec.Recent[i].At.Time.Before(spec.Recent[j].At.Time) })
	if n := len(spec.Recent); n > 50 {
		spec.Recent = spec.Recent[n-50:]
	}
	spec.Pending = nil
	spec.History = &head
}
