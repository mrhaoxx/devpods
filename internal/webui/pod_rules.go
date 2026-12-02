// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/podrules"
)

// markRulesAsWritten says on dp whether its rules about other Pods stay as
// written (an admin's, not bound by a token's rules) or are narrowed to
// its owner's Pods when its Pod is made (podrules).
func (s *Server) markRulesAsWritten(ctx context.Context, dp *devpodv1alpha1.DevPod) {
	if s.ownerIsAdmin(ctx, dp.Spec.Owner) {
		if dp.Annotations == nil {
			dp.Annotations = map[string]string{}
		}
		dp.Annotations[podrules.AsWrittenAnnotation] = "true"
		return
	}
	delete(dp.Annotations, podrules.AsWrittenAnnotation)
}
