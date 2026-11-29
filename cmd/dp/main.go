// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

// dp is the DevPod CLI as a program of its own: inside a DevPod as the
// DevPod's (the supervisor links its own copy there), or anywhere — a CI
// pipeline — with a personal access token:
//
//	DEVPOD_URL=https://devpod.example.com DEVPOD_TOKEN=dpt_… dp job submit -f job.yaml
//
// The console serves this program for download at /dp/download/<os>/<arch>.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/mrhaoxx/devpod/internal/dpclient"
)

// version is what dp says it is (-ldflags "-X main.version=…").
var version = "dev"

func main() {
	name := filepath.Base(os.Args[0])
	if !slices.Contains(dpclient.Names, name) {
		name = "dp" // installed under another name
	}
	args := os.Args[1:]
	if name == "dp" && len(args) == 1 && (args[0] == "--version" || args[0] == "version") {
		fmt.Println("dp", version)
		return
	}
	os.Exit(dpclient.Run(name, args))
}
