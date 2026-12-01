// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package agent

import (
	"os"
	"path/filepath"
	"testing"
)

// The hook directory is made where it is first wanted; the one to fall
// back to (in /tmp, the container's own filesystem) only when that cannot
// be had — it is not left in every DevPod, and in images made of them.
func TestHookDirsMadeInOrder(t *testing.T) {
	root := t.TempDir()
	first, second := filepath.Join(root, "run", "hooks"), filepath.Join(root, "tmp", "hooks")
	if got := makeHookDirs([]string{first, second}); len(got) != 1 || got[0] != first {
		t.Fatalf("made %v, want the first alone", got)
	}
	if _, err := os.Stat(second); err == nil {
		t.Fatal("the fallback was made though the first was")
	}
	// the first cannot be had (a file stands where its parent would be)
	blocked := filepath.Join(root, "file")
	_ = os.WriteFile(blocked, nil, 0o600)
	if got := makeHookDirs([]string{filepath.Join(blocked, "hooks"), second}); len(got) != 1 || got[0] != second {
		t.Fatalf("made %v, want the fallback", got)
	}
}
