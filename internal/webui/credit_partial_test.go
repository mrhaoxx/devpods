// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
)

func TestCreditPartial(t *testing.T) {
	p, clock := clearRig(t, "partial")
	ctx := context.Background()
	creditOn(t, p.s)
	setMemory := func(size string) {
		t.Helper()
		var n corev1.Node
		if err := p.s.Reader.Get(ctx, client_key_cluster(p.n1), &n); err != nil {
			t.Fatal(err)
		}
		n.Status.Allocatable[corev1.ResourceMemory] = resource.MustParse(size)
		n.Status.Capacity = n.Status.Allocatable
		if err := k8sClient.Status().Update(ctx, &n); err != nil {
			t.Fatal(err)
		}
	}
	setMemory("768Gi")
	setRules(t, onNode(p.n1, needsReservation))
	const user = "partial-test"
	const base = "/api/reservations/credit/"
	for _, u := range []string{user, "partial-other"} {
		t.Cleanup(func() { _ = k8sClient.Delete(ctx, &api.UserCredit{ObjectMeta: metav1.ObjectMeta{Name: u}}) })
	}
	call := func(want int, method, path, body string) map[string]any {
		t.Helper()
		status, out := creditCall(t, p.s, p.as(user), method, base+path, body)
		if status != want {
			t.Fatalf("%s %s: %d %+v", method, body, status, out)
		}
		return out
	}
	order := func(qty int, node string) string {
		return fmt.Sprintf(`{"targets":[{"node":%q}],"purpose":"test","resourceType":"partial-cpu","quantity":%d,"start":"2026-11-12T05:00:00Z","end":"2026-11-12T06:00:00Z","requestId":"test"}`, node, qty)
	}
	for _, q := range []int{0, 1, 3, 33} {
		call(400, "POST", "quote", order(q, ""))
	}
	call(400, "POST", "quote", order(4, p.n1))
	q := call(200, "POST", "quote", order(4, ""))
	if q["costUnits"] != float64(4) {
		t.Fatal(q)
	}
	body := order(4, "")
	body = fmt.Sprintf(`%s,"quoteId":%q}`, body[:len(body)-1], q["quoteId"])
	out := call(201, "POST", "book", body)
	call(201, "POST", "book", body)
	b := out["items"].([]any)[0].(map[string]any)
	if b["node"] != p.n1 || b["memoryMiB"] != float64(16384) || b["quantity"] != float64(4) {
		t.Fatal(b)
	}
	call(409, "POST", "quote", order(4, ""))
	id := b["id"].(string)
	path := "bookings/" + id
	call(400, "PATCH", path, `{"quantity":3}`)
	call(400, "PATCH", path, `{"resourceType":"whole"}`)
	call(200, "PATCH", path, `{"quantity":12}`)
	storedCreditUsage(t, p.s, user, 12)
	call(200, "PATCH", path, `{"quantity":4}`)
	storedCreditUsage(t, p.s, user, 4)
	gpu := call(200, "PATCH", path, `{"resourceType":"partial-gpu","quantity":2}`)
	if gpu["cpu"] != float64(39) || gpu["memoryMiB"] != float64(157287) {
		t.Fatal(gpu)
	}
	storedCreditUsage(t, p.s, user, 128)
	*clock = p.slot.Add(3 * time.Hour)
	call(409, "PATCH", path, `{"quantity":1}`)
	call(409, "PATCH", path, `{"purpose":"test2"}`)
	if code, _ := creditBook(t, p.s, p.as("partial-other"), p.n1, *clock, clock.Add(time.Hour), map[string]any{"resourceType": "cpu", "requestId": "full", "purpose": "test"}); code != 409 {
		t.Fatalf("mixed orders: %d", code)
	}
	// The same booking now grants 40 GiB * 80% * 2/8 = 8 GiB.
	// The calendar and DevPod admission should both see the change.
	setMemory("40Gi")
	waitFor(t, func() bool {
		status, calendar := creditCall(t, p.s, p.as(user), "GET", "/api/reservations?mode=credit", "")
		items, _ := calendar["items"].([]any)
		return status == 200 && len(items) == 1 && items[0].(map[string]any)["memoryMiB"] == float64(8192)
	})
	p.createGPU(user, "one", 1, p.n1, 201)
	p.createGPU(user, "two", 2, p.n1, 409)
	create := func(name string, want int) {
		t.Helper()
		rec := doJSON(t, p.s.HandleCreateDevPodForTest(), "POST", "/api/devpods", nil, p.as(user), fmt.Sprintf(`{"name":%q,"image":"ubuntu","node":%q}`, name, p.n1))
		if rec.Code != want {
			t.Fatalf("start: %d %s", rec.Code, rec.Body)
		}
	}
	create("auto", 201)
	create("overflow", 409)
	waitDevPod(t, user+"-auto")
	dp := p.get(user + "-auto")
	limits := dp.Spec.Pod.Spec.Containers[0].Resources.Limits
	if limits.Cpu().Value() != 6 || limits.Memory().Value() != 4<<30 {
		t.Fatal(limits)
	}
	// The next CPU booking alone cannot keep GPU or oversized pods running.
	next := `{"targets":[{}],"resourceType":"partial-cpu","quantity":4,"start":"2026-11-12T06:00:00Z","end":"2026-11-12T07:00:00Z","purpose":"cpu","requestId":"next"}`
	nextRow := call(201, "POST", "book", next)["items"].([]any)[0].(map[string]any)
	// Restore the node after booking. Four cores now grant 16 GiB.
	setMemory("768Gi")
	*clock = clock.Add(time.Hour)
	enforceKeepingAccounts(ctx, p.s)
	for _, suffix := range []string{"-one", "-auto"} {
		devPodWhen(t, p, user+suffix, "stopped at smaller booking", func(dp *api.DevPod) bool { return !dp.Spec.Running })
	}
	p.createGPU(user, "blocked", 1, p.n1, 409)
	// 4 cores is an order minimum. Two 2-core DevPods may share it.
	p.createGPU(user, "small", 0, p.n1, 201)
	p.createGPU(user, "small2", 0, p.n1, 201)
	p.createGPU(user, "overflow2", 0, p.n1, 409)
	call(204, "DELETE", "bookings/"+nextRow["id"].(string), "")
}
