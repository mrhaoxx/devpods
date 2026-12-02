// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/gpures"
)

// QuotaViolation names one exceeded resource with the
// requested/used/limit triple, pre-formatted for the JSON error body.
type QuotaViolation struct {
	Resource  string `json:"resource"`
	Requested string `json:"requested"`
	Used      string `json:"used"`
	Limit     string `json:"limit"`
}

// QuotaError aggregates all violations of one check so the UI can
// show every exceeded bar at once.
type QuotaError struct {
	Violations []QuotaViolation `json:"violations"`
}

func (e *QuotaError) Error() string {
	parts := make([]string, len(e.Violations))
	for i, v := range e.Violations {
		parts[i] = fmt.Sprintf("%s: requested %s, used %s, limit %s", v.Resource, v.Requested, v.Used, v.Limit)
	}
	return "quota exceeded: " + strings.Join(parts, "; ")
}

// EffectiveQuota resolves a user's quota in a cluster, field-wise: the
// user's entry for that cluster, else the user's own quota, else def (the
// cluster's default, or the console's). cluster is empty in a console of
// one cluster.
func EffectiveQuota(u *devpodv1alpha1.User, cluster string, def devpodv1alpha1.UserQuota) devpodv1alpha1.UserQuota {
	out := def
	if u == nil {
		out.Compute = gpuTotalLimit(out.Compute)
		return out
	}
	over := func(q *devpodv1alpha1.UserQuota) {
		if q == nil {
			return
		}
		if q.MaxDevPods != nil {
			out.MaxDevPods = q.MaxDevPods
		}
		if q.Compute != nil {
			out.Compute = q.Compute
		}
		if q.Storage != nil {
			out.Storage = q.Storage
		}
	}
	over(u.Spec.Quota)
	if q, ok := u.Spec.Quotas[cluster]; ok && cluster != "" {
		over(&q)
	}
	out.Compute = gpuTotalLimit(out.Compute)
	return out
}

// gpuTotalLimit reads a quota's GPU limit as one over every type of GPU.
// A quota from before there were several types has it under NVIDIA's
// resource: read as the total, unless a total is set beside it (then it
// limits NVIDIA's cards alone, as any type's own resource does).
func gpuTotalLimit(compute corev1.ResourceList) corev1.ResourceList {
	old, has := compute[gpures.NVIDIA]
	if _, total := compute[gpures.Total]; !has || total {
		return compute
	}
	out := corev1.ResourceList{}
	for k, v := range compute {
		out[k] = v
	}
	delete(out, gpures.NVIDIA)
	out[gpures.Total] = old
	return out
}

// PodLimits sums resource limits over containers + initContainers.
// Deliberately conservative: no max(init, main) refinement (spec §4.1).
func PodLimits(spec *corev1.PodSpec) corev1.ResourceList {
	sum := corev1.ResourceList{}
	add := func(cs []corev1.Container) {
		for _, c := range cs {
			for name, qty := range c.Resources.Limits {
				cur := sum[name]
				cur.Add(qty)
				sum[name] = cur
			}
		}
	}
	add(spec.Containers)
	add(spec.InitContainers)
	return sum
}

// QuotaCompute is what a Pod counts toward the compute quota: each
// container's (init containers too) larger of request and limit — what
// is requested is reserved on the machine, limits or none — and the
// Pod's own resources where they say more than its containers. A
// container that declares neither counts as nothing.
func QuotaCompute(spec *corev1.PodSpec) corev1.ResourceList {
	sum := corev1.ResourceList{}
	add := func(cs []corev1.Container) {
		for _, c := range cs {
			for name, qty := range larger(c.Resources) {
				cur := sum[name]
				cur.Add(qty)
				sum[name] = cur
			}
		}
	}
	add(spec.Containers)
	add(spec.InitContainers)
	if spec.Resources != nil {
		for name, qty := range larger(*spec.Resources) {
			if cur, ok := sum[name]; !ok || qty.Cmp(cur) > 0 {
				sum[name] = qty
			}
		}
	}
	return sum
}

// larger: of each resource r says, the larger of its request and limit.
func larger(r corev1.ResourceRequirements) corev1.ResourceList {
	out := corev1.ResourceList{}
	for name, qty := range r.Requests {
		out[name] = qty
	}
	for name, qty := range r.Limits {
		if cur, ok := out[name]; !ok || qty.Cmp(cur) > 0 {
			out[name] = qty
		}
	}
	return out
}

// CheckQuota validates proposed against q given the user's other
// DevPods. existing MUST exclude the DevPod being updated. Compute
// counts running DevPods only (waking therefore re-checks); storage
// counts everything. Returns nil when within quota.
func CheckQuota(q devpodv1alpha1.UserQuota, existing []devpodv1alpha1.DevPod, proposed *devpodv1alpha1.DevPod) *QuotaError {
	return CheckQuotaDetached(q, existing, proposed, resource.Quantity{})
}

// CheckQuotaDetached is CheckQuota with detached, the owner's disks kept
// after their DevPods were deleted (a home survives its DevPod), counted
// toward storage.
func CheckQuotaDetached(q devpodv1alpha1.UserQuota, existing []devpodv1alpha1.DevPod, proposed *devpodv1alpha1.DevPod, detached resource.Quantity) *QuotaError {
	var violations []QuotaViolation

	// a queue job's ranks are not DevPods of one's own to count: what
	// they run counts (compute), not how many there are
	own := 0
	for i := range existing {
		if existing[i].Spec.Job == nil {
			own++
		}
	}
	if q.MaxDevPods != nil && proposed.Spec.Job == nil && int32(own)+1 > *q.MaxDevPods {
		violations = append(violations, QuotaViolation{
			Resource:  "devpods",
			Requested: "1",
			Used:      fmt.Sprintf("%d", own),
			Limit:     fmt.Sprintf("%d", *q.MaxDevPods),
		})
	}

	if compute := gpuTotalLimit(q.Compute); len(compute) > 0 && proposed.Spec.Running && proposed.Spec.Pod != nil {
		used := corev1.ResourceList{}
		for _, dp := range existing {
			if !dp.Spec.Running || dp.Spec.Pod == nil {
				continue
			}
			for name, qty := range QuotaCompute(&dp.Spec.Pod.Spec) {
				cur := used[name]
				cur.Add(qty)
				used[name] = cur
			}
		}
		requested := QuotaCompute(&proposed.Spec.Pod.Spec)
		// GPUs of every type together, under the name a total limit has
		used[gpures.Total] = *resource.NewQuantity(int64(gpures.Count(used)), resource.DecimalSI)
		requested[gpures.Total] = *resource.NewQuantity(int64(gpures.Count(requested)), resource.DecimalSI)
		names := make([]string, 0, len(compute))
		for name := range compute {
			names = append(names, string(name))
		}
		sort.Strings(names)
		for _, name := range names {
			rn := corev1.ResourceName(name)
			limit := compute[rn]
			req := requested[rn]
			u := used[rn]
			total := u.DeepCopy()
			total.Add(req)
			if total.Cmp(limit) > 0 {
				violations = append(violations, QuotaViolation{
					Resource:  name,
					Requested: req.String(),
					Used:      u.String(),
					Limit:     limit.String(),
				})
			}
		}
	}

	if q.Storage != nil {
		used := detached.DeepCopy()
		for _, dp := range existing {
			if dp.Spec.Persistence != nil {
				used.Add(dp.Spec.Persistence.Size)
			}
		}
		req := resource.Quantity{}
		if proposed.Spec.Persistence != nil {
			req = proposed.Spec.Persistence.Size
		}
		total := used.DeepCopy()
		total.Add(req)
		if total.Cmp(*q.Storage) > 0 {
			violations = append(violations, QuotaViolation{
				Resource:  "storage",
				Requested: req.String(),
				Used:      used.String(),
				Limit:     q.Storage.String(),
			})
		}
	}

	if len(violations) > 0 {
		return &QuotaError{Violations: violations}
	}
	return nil
}
