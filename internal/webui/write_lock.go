// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"log/slog"
	"time"

	coordination "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
)

func (s *Server) leaseKey(name string) types.NamespacedName {
	ns := s.LeaseNamespace
	if ns == "" {
		ns = s.NS
	}
	return types.NamespacedName{Namespace: ns, Name: name}
}

// One writer per named Lease across all WebUI replicas. Acquiring and releasing
// use resourceVersion, so an old holder cannot release a successor's lease.
// Request deadlines are shorter than orphan recovery.
func (s *Server) lockWrites(ctx context.Context, name string) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	key := s.leaseKey(name)
	for {
		var lease coordination.Lease
		err := s.Reader.Get(ctx, key, &lease)
		fresh := apierrors.IsNotFound(err)
		if err != nil && !fresh {
			return nil, err
		}
		now := time.Now()
		if lease.Spec.HolderIdentity == nil || lease.Spec.RenewTime == nil || now.Sub(lease.Spec.RenewTime.Time) > time.Minute {
			lease.Name, lease.Namespace = key.Name, key.Namespace
			lease.Spec = coordination.LeaseSpec{HolderIdentity: ptr.To(randSuffix(24)), LeaseDurationSeconds: ptr.To(int32(60)), RenewTime: &metav1.MicroTime{Time: now}}
			if fresh {
				err = s.Client.Create(ctx, &lease)
			} else {
				err = s.Client.Update(ctx, &lease)
			}
			if err == nil {
				return func() {
					release, done := context.WithTimeout(context.Background(), 3*time.Second)
					defer done()
					lease.Spec.HolderIdentity = nil
					if err := s.Client.Update(release, &lease); err != nil {
						slog.Warn("release write lock", "lease", name, "err", err)
					}
				}, nil
			}
			if !apierrors.IsConflict(err) && !apierrors.IsAlreadyExists(err) {
				return nil, err
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(45 * time.Millisecond):
		}
	}
}
