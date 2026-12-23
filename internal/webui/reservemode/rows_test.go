// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package reservemode_test

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	v1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/gpures"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
)

// TestRowHelpers: what a row holds, and until when.
func TestRowHelpers(t *testing.T) {
	t0 := time.Date(2026, 11, 12, 2, 0, 0, 0, time.UTC)
	row := func(gpu *int32, cpu string) *v1alpha1.NodeReservation {
		nr := &v1alpha1.NodeReservation{Spec: v1alpha1.NodeReservationSpec{Start: metav1.NewTime(t0), End: metav1.NewTime(t0.Add(2 * time.Hour)), GPU: gpu}}
		if cpu != "" {
			q := resource.MustParse(cpu)
			nr.Spec.CPU = &q
		}
		return nr
	}
	n := &corev1.Node{Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("64"), gpures.NVIDIA: resource.MustParse("8")}}}
	c := reservemode.CapacityOf(n)
	if c != (reservemode.Amount{GPU: 8, CPU: 64000}) {
		t.Fatalf("CapacityOf = %+v", c)
	}
	whole, part := row(nil, ""), row(ptr.To(int32(2)), "16")
	if !reservemode.IsWhole(whole) || reservemode.IsWhole(part) {
		t.Fatal("IsWhole")
	}
	if got := reservemode.ReservedOf(whole, c); got != c {
		t.Errorf("ReservedOf(whole) = %+v", got)
	}
	if got := reservemode.ReservedOf(part, c); got != (reservemode.Amount{GPU: 2, CPU: 16000}) {
		t.Errorf("ReservedOf(part) = %+v", got)
	}
	if got := reservemode.ReservedOf(row(ptr.To(int32(4)), ""), c); got != (reservemode.Amount{GPU: 4}) {
		t.Errorf("ReservedOf(cards only) = %+v", got)
	}
	if !reservemode.OverAt(whole).Equal(t0.Add(2 * time.Hour)) {
		t.Errorf("OverAt = %s", reservemode.OverAt(whole))
	}
	whole.Spec.Cancelled = &v1alpha1.ReservationCancel{At: metav1.NewTime(t0.Add(time.Hour))}
	if !reservemode.OverAt(whole).Equal(t0.Add(time.Hour)) {
		t.Errorf("OverAt cancelled = %s", reservemode.OverAt(whole))
	}
	whole.Spec.Cancelled.At = metav1.NewTime(t0.Add(3 * time.Hour)) // after its end: the end stands
	if !reservemode.OverAt(whole).Equal(t0.Add(2 * time.Hour)) {
		t.Errorf("OverAt cancelled late = %s", reservemode.OverAt(whole))
	}
	if !reservemode.Overlaps(part, t0.Add(time.Hour), t0.Add(3*time.Hour)) || reservemode.Overlaps(part, t0.Add(2*time.Hour), t0.Add(3*time.Hour)) {
		t.Error("Overlaps")
	}
}

// TestRules: the console's reservation rules (main's validate and validateEnd).
func TestRules(t *testing.T) {
	now := time.Date(2026, 11, 12, 2, 10, 0, 0, time.UTC) // 10:10 in the zone
	ru := &reservemode.Rules{Granularity: 30 * time.Minute, MaxDuration: 4 * time.Hour, MaxAdvance: 24 * time.Hour, Now: func() time.Time { return now }}
	if !ru.Clock().Equal(now) {
		t.Fatal("Clock")
	}
	slot := now.Truncate(30 * time.Minute) // 10:00 local, an aligned slot
	for _, c := range []struct {
		start, end time.Time
		ok         bool
	}{
		{slot, slot.Add(time.Hour), true},
		{slot.Add(10 * time.Minute), slot.Add(time.Hour), false}, // not aligned
		{slot, slot, false},
		{slot, slot.Add(5 * time.Hour), false},                      // too long
		{slot.Add(-30 * time.Minute), slot.Add(time.Hour), false},   // past
		{slot.Add(25 * time.Hour), slot.Add(26 * time.Hour), false}, // too far ahead
	} {
		if err := ru.Validate(c.start, c.end); (err == nil) != c.ok {
			t.Errorf("Validate(%s, %s) = %v", c.start, c.end, err)
		}
	}
	if err := ru.ValidateEnd(slot.Add(-time.Hour), slot.Add(time.Hour)); err != nil {
		t.Errorf("ValidateEnd: %v", err)
	}
	if err := ru.ValidateEnd(slot.Add(-time.Hour), slot); err == nil {
		t.Error("ValidateEnd in the past accepted")
	}
	if !ru.SlotStart(now).Equal(slot) || !ru.Aligned(slot) || ru.Aligned(now) {
		t.Error("SlotStart / Aligned")
	}
	var zero reservemode.Rules
	if zero.Clock().IsZero() {
		t.Error("a zero rules' clock is the wall clock")
	}
}
