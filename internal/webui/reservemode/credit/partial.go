// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"context"
	"math"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
)

const (
	partialCPU = "partial-cpu"
	partialGPU = "partial-gpu"
)

func partial(kind string) bool { return kind == partialCPU || kind == partialGPU }

func quantity(kind string, r *api.NodeReservationSpec) int64 {
	if kind == partialCPU && r.CPU != nil {
		return r.CPU.Value()
	}
	if kind == partialGPU && r.GPU != nil {
		return int64(*r.GPU)
	}
	return 0
}

type share struct{ cpu, gpu int64 }

// PartialMemoryMiB derives the allowance from the current node. Zero
// means the booking cannot be served with the reported resources.
func (s *Mode) PartialMemoryMiB(n *corev1.Node, r *api.NodeReservation) int64 {
	kind := r.Annotations[creditResourceKey]
	qty := quantity(kind, &r.Spec)
	cap := capacityOf(n)
	mem := float64(n.Status.Allocatable.Memory().Value()) / (1 << 20)
	if qty <= 0 || mem <= 0 || cap.CPU <= 0 {
		return 0
	}
	switch kind {
	case partialCPU:
		if qty <= cap.CPU/1000 {
			return int64(math.Ceil(mem * float64(qty*1000) / float64(cap.CPU)))
		}
	case partialGPU:
		if qty <= cap.GPU {
			return int64(math.Ceil(mem * s.rules.PartialRatio * float64(qty) / float64(cap.GPU)))
		}
	}
	return 0
}

// A calendar can contain many bookings on the same node. Share the
// lookup within one request and never persist the computed allowance.
func (s *Mode) displayMemoryMiB(ctx context.Context, r *api.NodeReservation) int64 {
	type nodeKey struct{ cluster, name string }
	key := nodeKey{r.Spec.Cluster, r.Spec.Node}
	node, err := reservemode.Once(ctx, key, func() (*corev1.Node, error) {
		rd, ok := s.h.ClusterReader(key.cluster)
		if !ok {
			return nil, nil
		}
		var n corev1.Node
		err := rd.Get(ctx, client.ObjectKey{Name: key.name}, &n)
		return &n, err
	})
	if err != nil || node == nil {
		return 0
	}
	return s.PartialMemoryMiB(node, r)
}

// fitsPartial checks each hour independently, using exact GPU fractions for
// admission. Round up only the limits granted to the individual holder.
func (c CreditRules) fitsPartial(n *corev1.Node, req creditOrder, rows []api.NodeReservation, now time.Time) (share, bool) {
	cap := capacityOf(n)
	cores := scaled(cap.CPU, c.PartialRatio) / 1000
	if cores <= 0 || n.Status.Allocatable.Memory().Sign() <= 0 {
		return share{}, false
	}
	var ask struct{ CPU, GPU int64 } // whole cores and cards
	if req.ResourceType == partialCPU {
		ask.CPU = *req.Quantity
	} else {
		ask.GPU = *req.Quantity
	}
	for h := req.Start; h.Before(req.End); h = h.Add(time.Hour) {
		used := ask
		for i := range rows {
			r := &rows[i]
			if !overlaps(r, later(h, now), h.Add(time.Hour)) {
				continue
			}
			kind := r.Annotations[creditResourceKey]
			switch kind {
			case partialCPU:
				used.CPU += quantity(kind, &r.Spec)
			case partialGPU:
				used.GPU += quantity(kind, &r.Spec)
			default:
				return share{}, false
			}
		}
		if used.GPU > cap.GPU || used.CPU > cores || used.GPU*cores > (cores-used.CPU)*cap.GPU {
			return share{}, false
		}
	}
	if ask.GPU == 0 {
		return share{cpu: ask.CPU}, true
	}
	return share{gpu: ask.GPU, cpu: (cores*ask.GPU + cap.GPU - 1) / cap.GPU}, true
}

func (s *Mode) partialNodes(ctx context.Context, cluster string) ([]corev1.Node, *serverErr) {
	enabled, err := s.inCredit(ctx, cluster)
	if err != nil {
		return nil, creditUnavailable(err)
	}
	rd, ok := s.h.ClusterReader(cluster)
	if !ok || !enabled {
		return nil, nil
	}
	var nodes corev1.NodeList
	if err := rd.List(ctx, &nodes, client.MatchingLabels{api.ReservableNodeLabel: "true"}); err != nil {
		return nil, creditUnavailable(err)
	}
	slices.SortFunc(nodes.Items, func(a, b corev1.Node) int { return strings.Compare(a.Name, b.Name) })
	return nodes.Items, nil
}

func (s *Mode) mayBookPartial(ctx context.Context, sess Session, user, cluster string, n *corev1.Node) (bool, *serverErr) {
	if !sess.Admin && (user != sess.User || s.h.Unseen(ctx, sess, cluster, n.Name)) && !s.h.MayManage(ctx, sess, cluster, n.Name) {
		return false, nil
	}
	d, admin, err := s.h.Decide(ctx, user, cluster, n)
	if err != nil {
		return false, creditUnavailable(err)
	}
	return admin || d.Allow && !d.ReadOnly, nil
}

// Node capacity is local to the selected cluster. The user's own partial
// bookings block the same hours in every cluster.
func partialConflicts(req creditOrder, all []api.NodeReservation, now time.Time) (map[string][]api.NodeReservation, []api.NodeReservation) {
	var mine []api.NodeReservation
	byNode := map[string][]api.NodeReservation{}
	for i := range all {
		r := &all[i]
		if r.Name == req.ID || !overlaps(r, later(now, req.Start), req.End) {
			continue
		}
		if r.Spec.User == req.User && partial(r.Annotations[creditResourceKey]) {
			mine = append(mine, *r)
		}
		if r.Spec.Cluster == req.Targets[0].Cluster {
			byNode[r.Spec.Node] = append(byNode[r.Spec.Node], *r)
		}
	}
	return byNode, mine
}

// A quote uses the index, a submission re-runs first fit under the writer
// lease. The caller's request key is independent of the assigned machine.
func (s *Mode) assignPartial(ctx context.Context, sess Session, req *creditOrder, all []api.NodeReservation, now time.Time) *serverErr {
	target := req.Targets[0]
	cluster := target.Cluster

	nodes, err := s.partialNodes(ctx, cluster)
	if err != nil {
		return err
	}
	if nodes == nil {
		return bookingConflict("目标集群不可用")
	}
	byNode, mine := partialConflicts(*req, all, now)
	for i := range nodes {
		n := &nodes[i]
		if target.Node != "" && n.Name != target.Node {
			continue
		}
		allowed, err := s.mayBookPartial(ctx, sess, req.User, cluster, n)
		if err != nil {
			return err
		}
		if !allowed {
			continue
		}
		if len(mine) > 0 {
			return bookingConflict("同一时段在所有 Credit 集群只能有一个部分预约")
		}
		limits, fits := s.rules.fitsPartial(n, *req, byNode[n.Name], now)
		if !fits {
			continue
		}
		req.Targets = []creditTarget{{Cluster: cluster, Node: n.Name}}
		req.limits = limits
		return nil
	}
	if req.ID != "" {
		return bookingConflict("原节点无法满足修改后的部分预约")
	}
	return bookingConflict("所选时段没有满足部分预约要求的节点")
}

// IsPartial identifies partial bookings by the resource type in the ledger.
func (s *Mode) IsPartial(r *api.NodeReservation) bool {
	return partial(r.Annotations[creditResourceKey])
}

// LockShares serializes a partial holder's DevPod admission and write with
// concurrent starts on other replicas, booking changes and early release.
func (s *Mode) LockShares(ctx context.Context) (func(), error) {
	return s.lockWrites(ctx, writeLock)
}
