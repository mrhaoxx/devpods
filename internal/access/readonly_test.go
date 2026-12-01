// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package access

import (
	"reflect"
	"testing"

	v1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// Allowed, read-only (design 2026-12-01): the machine is seen, not used.
var readOnly = v1.AccessEffect{Allow: true, ReadOnly: true}

func TestAdmitsReadOnly(t *testing.T) {
	r := (Decision{AccessEffect: readOnly}).Admits(Needs{})
	if r == nil || r.Code != "READ_ONLY" {
		t.Fatalf("a read-only machine admits a pod: %+v", r)
	}
	// with all the privileges written beside it, still not
	all := v1.DefaultAccessEffect()
	all.ReadOnly = true
	if r := (Decision{AccessEffect: all}).Admits(Needs{}); r == nil || r.Code != "READ_ONLY" {
		t.Fatalf("read-only with privileges: %+v", r)
	}
	if r := (Decision{AccessEffect: v1.AccessEffect{Allow: true}}).Admits(Needs{}); r != nil {
		t.Fatalf("a plain allow: %+v", r)
	}
	// a deny says deny, read-only written on it or not
	if r := (Decision{AccessEffect: v1.AccessEffect{ReadOnly: true}}).Admits(Needs{}); r == nil || r.Code != "ACL_DENIED" {
		t.Fatalf("a deny: %+v", r)
	}
}

func TestNormalizeReadOnly(t *testing.T) {
	all := v1.DefaultAccessEffect()
	all.ReadOnly, all.NeedsReservation = true, true
	if got := NormalizeEffect(all); !reflect.DeepEqual(got, readOnly) {
		t.Fatalf("a read-only allow keeps nothing else: %+v", got)
	}
	if got := NormalizeEffect(v1.AccessEffect{ReadOnly: true}); !reflect.DeepEqual(got, v1.AccessEffect{}) {
		t.Fatalf("a deny is a deny: %+v", got)
	}
}

func TestUnrestrictedReadOnly(t *testing.T) {
	open := v1.DefaultAccessEffect()
	p := Compile(&v1.AccessPolicySpec{Rules: []v1.AccessRule{{Match: "machine = g1 and user = bob", Effect: readOnly}}, Default: open}, nil)
	if p.Unrestricted("bob", nil, "", Needs{}) {
		t.Fatal("bob, with a machine read-only to him, is unrestricted")
	}
	if !p.Unrestricted("alice", nil, "", Needs{}) {
		t.Fatal("alice, whom the rule is not about, is restricted")
	}
	if d := p.Decide("bob", nil, "", Node{Name: "g1"}); !d.Allow || !d.ReadOnly {
		t.Fatalf("bob on g1: %+v", d)
	}
	if d := p.Decide("bob", nil, "", Node{Name: "g2"}); !d.Allow || d.ReadOnly {
		t.Fatalf("bob on g2: %+v", d)
	}
}

// A cluster where all one has is read-only machines is still one's to see.
func TestClusterOpenReadOnly(t *testing.T) {
	p := Compile(&v1.AccessPolicySpec{Rules: []v1.AccessRule{{Match: "cluster = st and user = bob", Effect: readOnly}}, Default: v1.AccessEffect{}}, nil)
	if !p.ClusterOpen("bob", nil, "st") {
		t.Fatal("a cluster of read-only machines is closed to bob")
	}
	if p.ClusterOpen("alice", nil, "st") {
		t.Fatal("open to alice, whom the default denies")
	}
}
