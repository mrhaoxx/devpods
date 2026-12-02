// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"encoding/json"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// applyPatch: obj as a server-side apply patch (obj carries its
// apiVersion and kind) — what client.Apply was, before controller-runtime
// moved apply to apply configurations.
func applyPatch(obj client.Object) (client.Patch, error) {
	b, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	return client.RawPatch(types.ApplyPatchType, b), nil
}
