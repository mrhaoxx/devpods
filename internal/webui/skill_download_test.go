// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/mrhaoxx/devpod/internal/webui"
)

func TestCreditSkillDownload(t *testing.T) {
	handler := (&webui.Server{}).Routes()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/skills/download/devpods-credit-booking.zip", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/zip" ||
		rec.Header().Get("Content-Disposition") != `attachment; filename="devpods-credit-booking.zip"` {
		t.Fatalf("unexpected download response: %d %v", rec.Code, rec.Header())
	}
	archive, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	files := []string{"SKILL.md", "agents/openai.yaml", "references/api.md", "scripts/devpods_credit.py"}
	if len(archive.File) != len(files) {
		t.Fatalf("got %d files, want %d", len(archive.File), len(files))
	}
	for _, entry := range archive.File {
		if entry.Modified.After(time.Now()) {
			t.Errorf("%s has a future timestamp: %v", entry.Name, entry.Modified)
		}
	}
	for _, file := range files {
		path := "devpods-credit-booking/" + file
		want, err := os.ReadFile("../../skills/" + path)
		if err != nil {
			t.Fatal(err)
		}
		got, err := fs.ReadFile(archive, path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs from its source", path)
		}
	}
}
