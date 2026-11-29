// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/mrhaoxx/devpod/internal/webui"
)

// The console serves the dp program it was built with, for download —
// to anyone (it is no secret), for the systems it has.
func TestDPDownload(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "linux-amd64"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "linux-amd64", "dp"), []byte("ELF dp"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := &webui.Server{DPDir: dir}
	srv := httptest.NewServer(s.Routes())
	defer srv.Close()
	get := func(path string) (int, string, http.Header) {
		t.Helper()
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}
	code, body, h := get("/dp/download/linux/amd64")
	if code != http.StatusOK || body != "ELF dp" || h.Get("Content-Disposition") != `attachment; filename="dp"` {
		t.Fatalf("linux/amd64: %d %q %v", code, body, h)
	}
	// (a URL not quite right is a 404 too, not the web app's page: curl -f fails)
	for _, p := range []string{"/dp/download/linux/arm64", "/dp/download/windows/amd64", "/dp/download/..%2F..%2Fetc/passwd", "/dp/download/linux", "/dp/download/linux/amd64/", "/dp/download/"} {
		if code, _, _ := get(p); code != http.StatusNotFound {
			t.Errorf("%s: %d", p, code)
		}
	}
	// a console built without them says so
	srv2 := httptest.NewServer((&webui.Server{}).Routes())
	defer srv2.Close()
	resp, err := http.Get(srv2.URL + "/dp/download/linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("no dp here: %d", resp.StatusCode)
	}
}
