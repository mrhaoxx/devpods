// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"fmt"
	"net/http"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/gpures"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
)

type shareMode interface {
	reservemode.Mode
	CPUOnlyNodes([]api.NodeReservation, string, string, time.Time) map[string]bool
	IsPartial(*api.NodeReservation) bool
	PartialMemoryMiB(*corev1.Node, *api.NodeReservation) int64
	LockShares(context.Context) (func(), error)
}

func (s *Server) partialMode(r *api.NodeReservation) shareMode {
	if sm, ok := s.rowMode(r).(shareMode); ok && sm.IsPartial(r) {
		return sm
	}
	return nil
}

func cpuOnlyError(node string) *serverErr {
	return &serverErr{http.StatusConflict, "RESERVATION_TOO_SMALL",
		fmt.Sprintf("当前在 %s 仅预约了 CPU，不能申请 GPU", node), map[string]any{"node": node}}
}

// holdShares is called after placement. Hold the lease through the actual
// write, including all members of a config launch. Non-partial starts do
// not take a lease. Queue rounds use the index for the initial lookup.
func (s *Server) holdShares(ctx context.Context, queued bool, dps ...*api.DevPod) (func(), *serverErr) {
	done := func() {}
	if s.Reservations == nil {
		return done, nil
	}
	cc := s.kc(ctx)
	mode, paused := s.modeOf(ctx, cc.Name)
	m, _ := s.modes().all.Get(mode)
	sm, ok := m.(shareMode)
	if paused || !ok {
		return done, nil
	}
	unavailable := func(err error) *serverErr { return &serverErr{503, "RESERVATION_UNAVAILABLE", err.Error(), nil} }
	find := func(dp *api.DevPod, cached bool) (*api.NodeReservation, *serverErr) {
		var rows []api.NodeReservation
		var err error
		if cached {
			rows, err = sm.Live(ctx)
		} else {
			rows, err = sm.Mine(ctx, dp.Spec.Owner)
		}
		if err != nil {
			return nil, unavailable(err)
		}
		now := s.Reservations.Clock()
		// The queue starts a placed DevPod without calling placeDevPod.
		if queued && gpures.Count(QuotaCompute(&dp.Spec.Pod.Spec)) > 0 && sm.CPUOnlyNodes(rows, cc.Name, dp.Spec.Owner, now)[pinnedNode(dp)] {
			return nil, cpuOnlyError(pinnedNode(dp))
		}
		for i := range rows {
			r := &rows[i]
			if r.Spec.Cluster == cc.Name && r.Spec.User == dp.Spec.Owner && r.Spec.Node == pinnedNode(dp) && sm.IsPartial(r) && inForce(r, now) {
				return r, nil
			}
		}
		return nil, nil
	}
	nodes := make(map[string]*corev1.Node)
	var existing []api.DevPod
	locked := false
	for i, dp := range dps {
		if dp == nil || !dp.Spec.Running || dp.Spec.Job != nil || pinnedNode(dp) == "" {
			continue
		}
		r, refusal := find(dp, queued && !locked)
		if refusal != nil {
			return done, refusal
		}
		if r == nil {
			continue
		}
		if !locked {
			unlock, err := sm.LockShares(ctx)
			if err != nil {
				return done, unavailable(err)
			}
			done = unlock
			locked = true
			var list api.DevPodList
			if err := cc.Reader.List(ctx, &list, client.InNamespace(s.NS)); err != nil {
				return done, unavailable(err)
			}
			existing = list.Items
			r, refusal = find(dp, false)
			if refusal != nil {
				return done, refusal
			}
			if r == nil {
				return done, shareError("部分预约已变化，请重新提交")
			}
		}
		var others []api.DevPod
		for j := range existing {
			other := &existing[j]
			if other.Spec.Owner == dp.Spec.Owner && other.Name != dp.Name && other.DeletionTimestamp == nil {
				others = append(others, *other)
			}
		}
		for _, other := range dps[:i] {
			if other != nil && other.Spec.Owner == dp.Spec.Owner {
				others = append(others, *other)
			}
		}
		var quota api.UserQuota
		if !s.ownerIsAdmin(ctx, dp.Spec.Owner) {
			quota = s.quotaOf(ctx, cc, dp.Spec.Owner)
		}
		node := nodes[r.Spec.Node]
		if node == nil {
			node = &corev1.Node{}
			if err := cc.Reader.Get(ctx, client.ObjectKey{Name: r.Spec.Node}, node); err != nil {
				return done, unavailable(err)
			}
			nodes[r.Spec.Node] = node
		}
		if e := limitToShare(&r.Spec, sm.PartialMemoryMiB(node, r), dp, others, quota.Compute); e != nil {
			return done, e
		}
		if e := CheckQuota(quota, others, dp); e != nil {
			return done, &serverErr{409, "QUOTA_EXCEEDED", e.Error(), e.Violations}
		}
	}
	return done, nil
}

func shareError(message string) *serverErr {
	return &serverErr{http.StatusConflict, "PARTIAL_QUOTA_EXCEEDED", message, nil}
}

// Count resource declarations, not instantaneous utilization. A wake or
// resize replaces the DevPod's prior contribution (excluded by the caller).
func limitToShare(r *api.NodeReservationSpec, memoryMiB int64, dp *api.DevPod, others []api.DevPod, compute corev1.ResourceList) *serverErr {
	if r.CPU == nil || r.GPU == nil || memoryMiB <= 0 {
		return shareError("部分预约资源信息不完整")
	}
	cpu, mem, gpu := r.CPU.MilliValue(), memoryMiB<<20, int64(*r.GPU)
	// Auto-filled limits must also fit the owner's cluster-wide quota.
	remaining := compute.DeepCopy()
	for i := range others {
		d := &others[i]
		if !d.Spec.Running || d.Spec.Pod == nil {
			continue
		}
		q := QuotaCompute(&d.Spec.Pod.Spec)
		for k, v := range remaining {
			v.Sub(q[k])
			remaining[k] = v
		}
		if pinnedNode(d) != r.Node {
			continue
		}
		cpu -= q.Cpu().MilliValue()
		mem -= q.Memory().Value()
		gpu -= int64(gpures.Count(q))
	}
	if v, ok := remaining[corev1.ResourceCPU]; ok {
		cpu = min(cpu, v.MilliValue())
	}
	if v, ok := remaining[corev1.ResourceMemory]; ok {
		mem = min(mem, v.Value())
	}
	spec := &dp.Spec.Pod.Spec
	if !fillLimit(spec, corev1.ResourceCPU, cpu) || !fillLimit(spec, corev1.ResourceMemory, mem) {
		return shareError(fmt.Sprintf("超出部分预约额度，剩余 %s 核 CPU、%d MiB 内存", coresOf(max(cpu, 0)), max(mem, 0)>>20))
	}
	q := QuotaCompute(spec)
	if int64(gpures.Count(q)) > gpu {
		return shareError(fmt.Sprintf("超出部分预约额度，剩余 %d 张 GPU", max(gpu, 0)))
	}
	return nil
}

// Keep explicit limits. Reserve each missing container's request first,
// then divide the remaining budget across them, including init containers.
func fillLimit(spec *corev1.PodSpec, name corev1.ResourceName, budget int64) bool {
	value := func(list corev1.ResourceList) int64 {
		if name == corev1.ResourceCPU {
			return list.Cpu().MilliValue()
		}
		return list.Memory().Value()
	}
	if spec.Resources != nil {
		if limit := value(spec.Resources.Limits); limit > 0 {
			budget = min(budget, limit)
		}
	}
	left := budget
	var missing []*corev1.ResourceRequirements
	for _, cs := range [][]corev1.Container{spec.Containers, spec.InitContainers} {
		for i := range cs {
			r := &cs[i].Resources
			limit, request := value(r.Limits), value(r.Requests)
			if limit <= 0 {
				missing = append(missing, r)
				limit = request
			}
			if request > limit || limit < 0 || limit > left {
				return false
			}
			left -= limit
		}
	}
	for i, r := range missing {
		extra := left / int64(len(missing)-i)
		n := value(r.Requests) + extra
		if n <= 0 {
			return false
		}
		if r.Limits == nil {
			r.Limits = corev1.ResourceList{}
		}
		if name == corev1.ResourceCPU {
			r.Limits[name] = *resource.NewMilliQuantity(n, resource.DecimalSI)
		} else {
			r.Limits[name] = *resource.NewQuantity(n, resource.BinarySI)
		}
		left -= extra
	}
	return value(QuotaCompute(spec)) <= budget
}
