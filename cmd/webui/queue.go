// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/mrhaoxx/devpod/internal/kattach"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/mrhaoxx/devpod/internal/webui"
	"github.com/mrhaoxx/devpod/internal/webui/clusters"
)

// queueFlags: the job queue (design 2026-11-26), which the console keeps
// (Job, JobPriorityRule, in its own cluster) and schedules.
type queueFlags struct {
	enabled                bool
	defaultLimit, maxLimit time.Duration
	maxJobsPerUser         int
}

func addQueueFlags(fs *flag.FlagSet) *queueFlags {
	f := &queueFlags{}
	fs.BoolVar(&f.enabled, "queue", false, "enable the job queue (needs the Job and JobPriorityRule CRDs in the console's cluster; clusters take jobs when their agent says \"jobs\")")
	fs.DurationVar(&f.defaultLimit, "job-default-time-limit", 24*time.Hour, "a job's time limit when it says none")
	fs.DurationVar(&f.maxLimit, "job-max-time-limit", 72*time.Hour, "the longest time limit a job may ask (a Cluster's spec.jobMaxTimeLimit may say less)")
	fs.IntVar(&f.maxJobsPerUser, "job-max-per-user", 20, "jobs one person may have waiting or running in a cluster at once, where no job rule says (0: no cap; admins are not held to it)")
	return f
}

// build returns nil when the queue is off.
func (f *queueFlags) build() (*webui.QueueRules, error) {
	if !f.enabled {
		return nil, nil
	}
	if f.defaultLimit <= 0 || f.maxLimit < f.defaultLimit {
		return nil, fmt.Errorf("invalid job time limits: default %s, max %s", f.defaultLimit, f.maxLimit)
	}
	return &webui.QueueRules{DefaultTimeLimit: f.defaultLimit, MaxTimeLimit: f.maxLimit, GangTimeout: 5 * time.Minute,
		PreemptGrace: 2 * time.Minute, Tick: 5 * time.Second, KeepEnded: 30 * 24 * time.Hour, MaxJobsPerUser: f.maxJobsPerUser}, nil
}

// podAttach attaches to a Pod's container: in the console's own cluster
// ("") through its own config, in another through that cluster's agent.
func podAttach(local *rest.Config, reg func() *clusters.Registry) webui.PodAttacher {
	return func(ctx context.Context, cluster, ns, pod, container string, tty bool) (*kattach.Conn, error) {
		return kattach.Dial(ctx, clusterConfig(local, reg, cluster), ns, pod, container, tty)
	}
}

// clusterConfig: how cluster's API server is reached for what the cached
// clients cannot do (a Pod's log, attach) — the console's own ("", or a
// console of one) through local, another through its agent. reg says the
// registry as it is when asked: it is made after these readers are.
func clusterConfig(local *rest.Config, reg func() *clusters.Registry, cluster string) *rest.Config {
	if r := reg(); cluster != "" && r != nil {
		return r.RESTConfig(cluster)
	}
	return local
}

// podLogs reads a Pod's log: in the console's own cluster ("") through
// its own config, in another through that cluster's agent.
func podLogs(local *rest.Config, reg func() *clusters.Registry) func(ctx context.Context, cluster, ns, pod, container string, follow bool) (io.ReadCloser, error) {
	return func(ctx context.Context, cluster, ns, pod, container string, follow bool) (io.ReadCloser, error) {
		cs, err := kubernetes.NewForConfig(clusterConfig(local, reg, cluster))
		if err != nil {
			return nil, err
		}
		opts := &corev1.PodLogOptions{Container: container, Follow: follow}
		if n := webui.TailLines(ctx); n > 0 { // its last lines only
			opts.TailLines = &n
		}
		return cs.CoreV1().Pods(ns).GetLogs(pod, opts).Stream(ctx)
	}
}
