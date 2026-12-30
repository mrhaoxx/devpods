// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/gpures"
)

func TestCreditPartialCapacity(t *testing.T) {
	c := CreditRules{}.withDefaults()
	n := corev1.Node{}
	n.Status.Allocatable = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("128"), corev1.ResourceMemory: resource.MustParse("1Ti"), gpures.NVIDIA: resource.MustParse("8")}
	h := time.Date(2026, 12, 20, 21, 0, 0, 0, reservationTZ)
	row := func(kind string, cpu int64, gpu int32, start time.Time) api.NodeReservation {
		return creditReservation(&api.CreditBooking{ResourceType: kind, Reservation: api.NodeReservationSpec{
			Start: metav1.NewTime(start), End: metav1.NewTime(start.Add(time.Hour)), CPU: resource.NewQuantity(cpu, resource.DecimalSI), GPU: &gpu}})
	}
	req := creditOrder{Start: h, End: h.Add(2 * time.Hour), ResourceType: partialGPU, Quantity: ptr.To(int64(1))}
	// 102 cores in the pool. Each GPU accounts for 12.75 cores, even
	// though the holder gets a 13-core limit. Adjacent orders don't add.
	rows := []api.NodeReservation{row(partialGPU, 39, 3, h), row(partialGPU, 51, 4, h), row(partialGPU, 51, 4, h.Add(time.Hour))}
	if got, ok := c.fitsPartial(&n, req, rows, h); !ok || got != (share{13, 1}) {
		t.Fatalf("limits: %+v %v", got, ok)
	}
	for _, other := range []api.NodeReservation{row("gpu", 0, 8, h.Add(time.Hour)), row("cpu", 128, 0, h), row("whole", 0, 0, h), row(partialCPU, 4, 0, h), row(partialGPU, 13, 1, h)} {
		if _, ok := c.fitsPartial(&n, req, append(rows, other), h); ok {
			t.Errorf("should conflict: %+v", other)
		}
	}
	mode := New(c)
	gpu := row(partialGPU, 13, 1, h)
	if got := mode.PartialMemoryMiB(&n, &gpu); got != 104858 {
		t.Fatalf("GPU memory: %d MiB", got)
	}
	n.Status.Allocatable[gpures.NVIDIA] = resource.MustParse("4")
	if got := mode.PartialMemoryMiB(&n, &gpu); got != 209716 {
		t.Fatalf("after GPU count changed: %d MiB", got)
	}
	delete(n.Status.Allocatable, gpures.NVIDIA)
	if got := mode.PartialMemoryMiB(&n, &gpu); got != 0 {
		t.Fatalf("missing GPUs: %d MiB", got)
	}
	if _, ok := c.fitsPartial(&n, req, nil, h); ok {
		t.Fatal("CPU node allocated for GPU")
	}
	req.ResourceType = partialCPU
	req.Quantity = ptr.To(int64(4))
	if got, ok := c.fitsPartial(&n, req, nil, h); !ok || got != (share{4, 0}) {
		t.Fatalf("CPU-only node: %+v %v", got, ok)
	}
	cpu := row(partialCPU, 4, 0, h)
	if got := mode.PartialMemoryMiB(&n, &cpu); got != 32768 {
		t.Fatalf("CPU memory: %d MiB", got)
	}
	n.Status.Allocatable[corev1.ResourceCPU] = resource.MustParse("96")
	if got := mode.PartialMemoryMiB(&n, &cpu); got != 43691 {
		t.Fatalf("after CPU count changed: %d MiB", got)
	}
	delete(n.Status.Allocatable, corev1.ResourceMemory)
	if got := mode.PartialMemoryMiB(&n, &cpu); got != 0 {
		t.Fatalf("missing memory: %d MiB", got)
	}
}

func TestCreditPartialPrice(t *testing.T) {
	c := CreditRules{}.withDefaults()
	h := time.Date(2026, 12, 20, 21, 0, 0, 0, reservationTZ)
	for _, tc := range []struct {
		kind                    string
		elapsed                 time.Duration
		available, price, debit int64
	}{
		{partialCPU, 0, 20, 4, 4}, {partialCPU, 30 * time.Minute, 20, 2, 2}, {partialCPU, time.Hour - time.Second, 20, 1, 1},
		{partialGPU, 0, 500, 256, 256}, {partialGPU, 30 * time.Minute, 10, 128, 10}, {partialGPU, time.Hour - time.Second, 0, 1, 0},
	} {
		b := api.CreditBooking{ResourceType: tc.kind, Reservation: api.NodeReservationSpec{Start: metav1.NewTime(h), End: metav1.NewTime(h.Add(time.Hour)), CPU: resource.NewQuantity(4, resource.DecimalSI), GPU: ptr.To(int32(4))}}
		a := api.UserCreditSpec{Grants: []api.CreditGrant{{RemainingUnits: tc.available}}, Bookings: []api.CreditBooking{b}}
		var q creditQuote
		if err := c.charge(&a, c.additions(0, &b, nil), h.Add(tc.elapsed), &q); err != nil || q.CostUnits != tc.price || q.ChargeUnits != tc.debit {
			t.Errorf("%+v: %+v %v", tc, q, err)
		}
	}
}

func TestCreditPartialAvailability(t *testing.T) {
	c := CreditRules{}.withDefaults()
	h := time.Date(2026, 12, 22, 10, 0, 0, 0, reservationTZ)
	now := h.Add(30 * time.Minute)
	req := creditOrder{Start: h, End: h.Add(4 * time.Hour), ResourceType: partialGPU, Quantity: ptr.To(int64(2))}
	open := c.partialWindows(req, 2, now, 0)
	if len(open) != 2 || open[0].Channel != "open" || open[0].Charge != 0 || open[0].Cost != 192 || open[1].Cost != 256 {
		t.Fatalf("open: %+v", open)
	}
	windows := c.partialWindows(req, 2, now, 192)
	if len(windows) != 2 || windows[0].Channel != "priority" || windows[0].Charge != 192 || windows[1].Channel != "open" || windows[1].Charge != 192 {
		t.Fatalf("balance: %+v", windows)
	}
	n := &corev1.Node{}
	n.Status.Allocatable = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("128"), corev1.ResourceMemory: resource.MustParse("1Ti"), gpures.NVIDIA: resource.MustParse("8")}
	busy := func(start time.Time) []api.NodeReservation {
		return []api.NodeReservation{{Spec: api.NodeReservationSpec{Start: metav1.NewTime(start), End: metav1.NewTime(start.Add(time.Hour))}}}
	}
	found := make([]bool, len(windows))
	c.markAvailable(found, windows, n, req, busy(h), now)
	c.markAvailable(found, windows, n, req, busy(h.Add(time.Hour)), now)
	if found[0] || !found[1] {
		t.Fatalf("two different nodes cannot cover the first window: %v", found)
	}
	req.ResourceType, req.Quantity = partialCPU, ptr.To(int64(4))
	lastSecond := c.partialWindows(req, 1, h.Add(time.Hour-time.Second), 1)
	if len(lastSecond) == 0 || lastSecond[0].Charge != 1 || lastSecond[0].Channel != "priority" {
		t.Fatalf("minimum: %+v", lastSecond)
	}
}
