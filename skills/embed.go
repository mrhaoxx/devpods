// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

// Package skills bundles the agent skills distributed by the console.
package skills

import (
	"archive/zip"
	"bytes"
	"embed"
	"io/fs"
	"sync"
	"time"
)

// Only ship the files intended for public download.
//
//go:embed devpods-credit-booking/SKILL.md devpods-credit-booking/agents/openai.yaml
//go:embed devpods-credit-booking/references/api.md devpods-credit-booking/scripts/devpods_credit.py
var creditFiles embed.FS

// CreditBookingZIP returns the shared, read-only archive for this build.
var CreditBookingZIP = sync.OnceValues(func() ([]byte, error) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	// embed.FS has zero modification times, outside ZIP's supported date range.
	packedAt := time.Now().UTC()
	err := fs.WalkDir(creditFiles, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := creditFiles.ReadFile(path)
		if err != nil {
			return err
		}
		file, err := w.CreateHeader(&zip.FileHeader{Name: path, Method: zip.Deflate, Modified: packedAt})
		if err != nil {
			return err
		}
		_, err = file.Write(data)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
})
