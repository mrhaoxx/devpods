// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/agent"
	"github.com/mrhaoxx/devpod/internal/podrules"
	"github.com/mrhaoxx/devpod/internal/schedsim"
)

// What the scheduler's simulation asks of what is written, and the starts
// it judges (design 2026-12-02).

// schedWritingErr: what a DevPod's or rank's Pod may say for the console
// to judge where it goes — no claims of dynamic resources nor another
// scheduler (the simulation cannot judge those); a user's rules about
// other Pods name no namespace but the DevPods' (an admin's are theirs).
func (s *Server) schedWritingErr(spec *corev1.PodSpec, admin bool) *serverErr {
	switch {
	case len(spec.ResourceClaims) > 0:
		return &serverErr{http.StatusBadRequest, "UNJUDGEABLE",
			"resourceClaims: claims of dynamic resources cannot be placed by the console; ask for the devices as resources (limits)", nil}
	case spec.SchedulerName != "" && spec.SchedulerName != corev1.DefaultSchedulerName:
		return &serverErr{http.StatusBadRequest, "UNJUDGEABLE",
			fmt.Sprintf("schedulerName %q: DevPods and ranks are placed by the cluster's default scheduler", spec.SchedulerName), nil}
	}
	if admin {
		return nil
	}
	if where := podrules.OtherNamespaces(spec, s.NS); where != "" {
		return &serverErr{http.StatusBadRequest, "NAMESPACE_RULES",
			fmt.Sprintf("%s names other namespaces: a rule about other Pods may name only %q, where DevPods are", where, s.NS), nil}
	}
	return nil
}

// controllerCaps: what cluster's controller says it can do, as its agent
// passes it on (a console of one: its controller's word), and where
// owners' homes are shared.
func (s *Server) controllerCaps(ctx context.Context, cluster string) ([]string, string) {
	if s.Clusters != nil {
		in, _ := s.Clusters.Info(cluster)
		return in.Capabilities, in.SharedHomes
	}
	return agent.ControllerCaps([]string{agent.CapJobs}, s.localControllerWord(ctx))
}

// narrowsRules: cluster's controller narrows a user's rules about other
// Pods to their own (and its agent says so).
func (s *Server) narrowsRules(ctx context.Context, cluster string) bool {
	caps, _ := s.controllerCaps(ctx, cluster)
	return slices.Contains(caps, agent.CapPodRules)
}

// controllerTooOldErr: one of specs has rules about other Pods and none of
// clusters' controllers narrows them: there they would see everyone's Pods.
func (s *Server) controllerTooOldErr(ctx context.Context, clusters []string, specs ...*corev1.PodSpec) *serverErr {
	if !slices.ContainsFunc(specs, podrules.HasInterPodRules) {
		return nil
	}
	if slices.ContainsFunc(clusters, func(c string) bool { return s.narrowsRules(ctx, c) }) {
		return nil
	}
	return &serverErr{http.StatusConflict, "CONTROLLER_TOO_OLD",
		"rules about other Pods (pod affinity, anti-affinity, topology spread) need this cluster's controller and agent updated first", nil}
}

// jobSpecs: the Pods' specs of job's ranks, a role's each.
func jobSpecs(job *devpodv1alpha1.Job) []*corev1.PodSpec {
	if len(job.Spec.Roles) == 0 {
		return []*corev1.PodSpec{&job.Spec.Template.Spec}
	}
	out := make([]*corev1.PodSpec, len(job.Spec.Roles))
	for i := range job.Spec.Roles {
		out[i] = &job.Spec.Roles[i].Template.Spec
	}
	return out
}

// besidePods: the Pods of dps — accepted with the one judged, not made
// yet — where they are pinned, as the cluster of version will see them.
func besidePods(dps []*devpodv1alpha1.DevPod, version string) []*corev1.Pod {
	var out []*corev1.Pod
	for i, dp := range dps {
		node := pinnedNode(dp)
		if node == "" || !dp.Spec.Running || dp.Spec.Pod == nil {
			continue
		}
		p := schedPodOf(dp)
		p.Spec.NodeName = node
		if p.UID == "" {
			p.UID = types.UID(fmt.Sprintf("beside/%d/%s", i, dp.Name))
		}
		out = append(out, schedsim.AsSeenBy(p, version))
	}
	return out
}

// pinnedRulesErr: the scheduler would not take dp on node, its pin, beside
// what runs there and beside — for anything but room, which the queue (or
// the kubelet) waits for. Refused at once, with the scheduler's reason,
// instead of a Pod that never schedules. A cluster not judged now, or a
// kind its agent cannot read yet: as before.
func (s *Server) pinnedRulesErr(ctx context.Context, dp *devpodv1alpha1.DevPod, node string, beside []*devpodv1alpha1.DevPod) *serverErr {
	sim, ok := s.simOf(ctx, s.resCluster(ctx))
	if !ok || dp.Spec.Pod == nil {
		return nil
	}
	pod := schedsim.AsSeenBy(schedPodOf(dp), sim.Version())
	if len(sim.Blind(pod)) > 0 {
		return nil
	}
	var gone []types.UID
	if dp.UID != "" {
		gone = append(gone, dp.UID) // its own Pod, running before
	}
	if add := besidePods(beside, sim.Version()); len(add) > 0 || len(gone) > 0 {
		sim = sim.With(add, gone)
	}
	v := sim.Judge(pod, []string{node})[0]
	if v.Fits || v.ByRoom() {
		return nil
	}
	why := strings.Join(v.Reasons, ", ")
	return &serverErr{http.StatusConflict, "SCHEDULING_RULES",
		fmt.Sprintf("the scheduler would not take this DevPod on %s: %s", node, why), map[string]any{"node": node, "scheduler": why}}
}
