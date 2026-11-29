// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import "testing"

// A job's ranks and how many go on each machine, in each of its shapes —
// an old job (nodes alone) keeping one rank on each of its machines.
func TestJobSpecRanks(t *testing.T) {
	for _, c := range []struct {
		s          JobSpec
		ranks, per int32
	}{
		{JobSpec{Nodes: 2}, 2, 1},                            // an old job
		{JobSpec{Nodes: 2, TasksPerNode: 3, Tasks: 6}, 6, 3}, // -N 2 --ntasks-per-node 3
		{JobSpec{Tasks: 5}, 5, 0},                            // -n 5, packed
		{JobSpec{Tasks: 5, TasksPerNode: 2}, 5, 2},           // -n 5 --ntasks-per-node 2
	} {
		if c.s.Ranks() != c.ranks || c.s.PerMachine() != c.per {
			t.Errorf("%+v: ranks %d, per machine %d", c.s, c.s.Ranks(), c.s.PerMachine())
		}
	}
}

// A job of roles: its ranks are its roles' replicas, in the roles' order.
func TestJobRoles(t *testing.T) {
	s := JobSpec{Tasks: 4, Roles: []JobRole{{Name: "ps", Replicas: 1}, {Name: "worker", Replicas: 3, Master: true}}}
	for rank, want := range []struct {
		role  string
		index int32
	}{{"ps", 0}, {"worker", 0}, {"worker", 1}, {"worker", 2}} {
		r, i := s.RoleOf(int32(rank))
		if r == nil || r.Name != want.role || i != want.index {
			t.Errorf("rank %d: %v %d", rank, r, i)
		}
	}
	if r, _ := s.RoleOf(4); r != nil {
		t.Errorf("rank 4 of 4: %v", r)
	}
	if m := s.MasterRole(); m == nil || m.Name != "worker" {
		t.Errorf("master: %v", m)
	}
	if first, n := s.RoleRanks("worker"); first != 1 || n != 3 {
		t.Errorf("worker's ranks: %d %d", first, n)
	}
	if _, n := s.RoleRanks("none"); n != 0 {
		t.Errorf("no such role: %d", n)
	}
	// a job without roles has none
	plain := JobSpec{Nodes: 2}
	if r, _ := plain.RoleOf(0); r != nil || plain.MasterRole() != nil || plain.HasRoles() {
		t.Errorf("a plain job has roles")
	}
}
