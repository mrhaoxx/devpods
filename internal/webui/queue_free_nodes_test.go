// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui_test

import (
	"encoding/json"
	"net/http"
	"testing"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// Each model's free cards are also told by machine: one free card or
// four on one machine is not four spread over several.
func TestJobsFreeNodes(t *testing.T) {
	p, _ := queueRig(t, "rn", "rn-alice")
	labelMachine(t, p.n1, map[string]string{"nvidia.com/gpu.product": "NVIDIA-A100-80GB-PCIe"}, "", 0)
	startedJob(t, p, "rn-alice", 4, false)
	var free struct {
		Items []struct {
			Models []struct {
				Model string
				Nodes []struct {
					Name       string
					GPU, Total int64
				}
			}
		}
	}
	rec := doJSON(t, p.s.Routes().ServeHTTP, "GET", "/api/jobs/free", nil, p.as("rn-alice"), "")
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &free) != nil || len(free.Items) != 1 || len(free.Items[0].Models) != 1 {
		t.Fatalf("free: %d %s", rec.Code, rec.Body)
	}
	ns := free.Items[0].Models[0].Nodes
	if len(ns) != 1 || ns[0].Name != p.n1 || ns[0].GPU != 4 || ns[0].Total != 8 {
		t.Fatalf("nodes %+v", ns)
	}
}

// What is free counts only the machines one may use: one the access rules
// keep the caller off is in no count, no model and no list (an admin's
// counts have it).
func TestJobsFreeHidesMachinesNotAllowed(t *testing.T) {
	p, _ := queueRig(t, "rh", "rh-alice")
	labelMachine(t, p.n1, map[string]string{"nvidia.com/gpu.product": "NVIDIA-A100-80GB-PCIe"}, "", 0)
	setRules(t, devpodv1alpha1.AccessRule{Machines: []string{p.n1}, Subject: &devpodv1alpha1.AccessSubject{Kind: "some", Users: []string{"rh-carol"}}})
	type freeView struct {
		Items []struct {
			Machines int
			GPU      int64
			Models   []struct{ Model string }
		}
	}
	get := func(c *http.Cookie) freeView {
		var free freeView
		rec := doJSON(t, p.s.Routes().ServeHTTP, "GET", "/api/jobs/free", nil, c, "")
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &free) != nil || len(free.Items) != 1 {
			t.Fatalf("free: %d %s", rec.Code, rec.Body)
		}
		return free
	}
	if f := get(p.as("rh-carol")).Items[0]; f.Machines != 0 || f.GPU != 0 || len(f.Models) != 0 {
		t.Fatalf("carol, kept off n1, is told of it: %+v", f)
	}
	if f := get(forge(p.sm, "rh-root", true)).Items[0]; f.Machines != 1 || f.GPU != 8 || len(f.Models) != 1 {
		t.Fatalf("an admin's counts: %+v", f)
	}
}
