// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package access

import (
	"reflect"
	"testing"

	v1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

func rule(match string, e v1.AccessEffect) v1.AccessRule {
	return v1.AccessRule{Match: match, Effect: e}
}

// A condition may test the partitions the cluster is in.
func TestPartitionCondition(t *testing.T) {
	p := Compile(&v1.AccessPolicySpec{Rules: []v1.AccessRule{rule("partition = gpu and machine != n9", v1.AccessEffect{Allow: true})}}, nil)
	p.Partitions = map[string][]string{"a": {"gpu", "all"}, "b": {"cpu"}}
	if len(p.Problems()) != 0 {
		t.Fatalf("problems: %+v", p.Problems())
	}
	for _, c := range []struct {
		cluster, node string
		want          bool
	}{{"a", "n1", true}, {"a", "n9", false}, {"b", "n1", false}, {"c", "n1", false}} {
		if got := p.Decide("u", nil, c.cluster, Node{Name: c.node}).Allow; got != c.want {
			t.Errorf("%s/%s: allow %v, want %v", c.cluster, c.node, got, c.want)
		}
	}
	// a cluster in no partition of the rule is not open; one in it is
	if p.ClusterOpen("u", nil, "b") || !p.ClusterOpen("u", nil, "a") {
		t.Errorf("ClusterOpen: b %v a %v", p.ClusterOpen("u", nil, "b"), p.ClusterOpen("u", nil, "a"))
	}
}

// Both: never more than either gives.
func TestBoth(t *testing.T) {
	all := v1.DefaultAccessEffect()
	plain := v1.AccessEffect{Allow: true}
	if got := Both(all, plain); !reflect.DeepEqual(got, plain) {
		t.Errorf("all ∩ plain = %+v", got)
	}
	if got := Both(all, v1.AccessEffect{}); got.Allow {
		t.Errorf("all ∩ deny allows: %+v", got)
	}
	if got := Both(all, v1.AccessEffect{Allow: true, ReadOnly: true}); !got.ReadOnly || !got.Allow {
		t.Errorf("all ∩ read-only = %+v", got)
	}
	a := v1.AccessEffect{Allow: true, NeedsReservation: true,
		Privileges: &v1.AccessPrivileges{Capabilities: []string{"NET_ADMIN", "SYS_PTRACE"}, HostNetwork: true},
		HostPaths:  []v1.HostPathGrant{{Path: "/data", Writable: true}, {Path: "/opt"}}}
	b := v1.AccessEffect{Allow: true, NoHome: true,
		Privileges: &v1.AccessPrivileges{Capabilities: []string{"sys_ptrace"}, HostPID: true, HostNetwork: true},
		HostPaths:  []v1.HostPathGrant{{Path: "/data/ci"}, {Path: "/", Writable: true}}}
	got := Both(a, b)
	want := v1.AccessEffect{Allow: true, NeedsReservation: true, NoHome: true,
		Privileges: &v1.AccessPrivileges{Capabilities: []string{"SYS_PTRACE"}, HostNetwork: true},
		HostPaths:  []v1.HostPathGrant{{Path: "/data/ci"}, {Path: "/data", Writable: true}, {Path: "/opt"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("a ∩ b =\n %+v (privileges %+v), want\n %+v (privileges %+v)", got, got.Privileges, want, want.Privileges)
	}
	// any capability on one side: the other's list
	c := Both(all, v1.AccessEffect{Allow: true, Privileges: &v1.AccessPrivileges{Capabilities: []string{"NET_ADMIN"}}})
	if c.Privileges == nil || !reflect.DeepEqual(c.Privileges.Capabilities, []string{"NET_ADMIN"}) || c.Privileges.Privileged {
		t.Errorf("all ∩ NET_ADMIN = %+v", c.Privileges)
	}
}

// A policy narrowed by another: the decision is both's, and so are the
// answers judged with the machine not known.
func TestWithin(t *testing.T) {
	owner := Compile(&v1.AccessPolicySpec{
		Rules:   []v1.AccessRule{rule("machine = n3", v1.AccessEffect{})},
		Default: v1.DefaultAccessEffect(),
	}, nil)
	tok := Compile(&v1.AccessPolicySpec{Rules: []v1.AccessRule{
		rule("cluster = a and machine in (n1, n3)", v1.AccessEffect{Allow: true, NoHome: true}),
	}}, nil)
	p := owner.Within(tok)
	d := p.Decide("u", nil, "a", Node{Name: "n1"})
	if r := d.Admits(Needs{}); r != nil {
		t.Errorf("n1, a plain pod: %+v", r)
	}
	if r := d.Admits(Needs{Home: true}); r == nil || r.Code != "HOME_DENIED" {
		t.Errorf("n1, with the home: %+v — want HOME_DENIED", r)
	}
	if r := d.Admits(Needs{PrivilegedContainer: true}); r == nil || r.Code != "PRIVILEGE_DENIED" {
		t.Errorf("n1, privileged: %+v — want PRIVILEGE_DENIED", r)
	}
	for _, c := range []struct{ cluster, node string }{{"a", "n2"}, {"a", "n3"}, {"b", "n1"}} {
		if p.Decide("u", nil, c.cluster, Node{Name: c.node}).Allow {
			t.Errorf("%s/%s allowed", c.cluster, c.node)
		}
	}
	if p.Unrestricted("u", nil, "a", Needs{}) {
		t.Error("unrestricted in a: the token names machines")
	}
	if p.ClusterOpen("u", nil, "b") || !p.ClusterOpen("u", nil, "a") {
		t.Error("ClusterOpen: want a open, b not")
	}
	// the owner's own policy is not changed by narrowing it
	if !owner.Decide("u", nil, "b", Node{Name: "n1"}).Allow {
		t.Error("the owner's policy was narrowed in place")
	}
}
