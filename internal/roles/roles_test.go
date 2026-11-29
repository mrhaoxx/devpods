// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package roles

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func doc(name, extra string) string {
	return "kind: DevPod\nmetadata:\n  name: " + name + "\n" + extra + "spec: {}\n"
}

func TestSplit(t *testing.T) {
	one := doc("a", "")
	for name, c := range map[string]struct {
		in   string
		want []string
	}{
		"one":                      {one, []string{one}},
		"two":                      {one + "---\n" + doc("b", ""), []string{one, doc("b", "")}},
		"a leading marker":         {"---\n" + one, []string{one}},
		"an empty last document":   {one + "---\n", []string{one}},
		"comments alone are none":  {one + "---\n# nothing here\n\n---\n" + doc("b", ""), []string{one, doc("b", "")}},
		"a marker with a comment":  {one + "--- # next\n" + doc("b", ""), []string{one, doc("b", "")}},
		"dashes in a block scalar": {"a: |\n  ---\n  text\nb: 1\n", []string{"a: |\n  ---\n  text\nb: 1\n"}},
		"dashes in a list or text": {"a:\n- ---x\n----\nb: '---'\n", []string{"a:\n- ---x\n----\nb: '---'\n"}},
		"windows line ends":        {"a: 1\r\n---\r\nb: 2\r\n", []string{"a: 1\r\n", "b: 2\r\n"}},
	} {
		if got := Split(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestParse(t *testing.T) {
	ann := func(kv ...string) string {
		s := "  annotations:\n"
		for i := 0; i < len(kv); i += 2 {
			s += "    " + kv[i] + ": \"" + kv[i+1] + "\"\n"
		}
		return s
	}
	docs := []string{doc("ps", ""), doc("worker", ann(ReplicasAnnotation, "4", MasterAnnotation, "true"))}
	got, err := Parse(docs, docs)
	want := []Role{{Name: "ps", Replicas: 1, Doc: docs[0]}, {Name: "worker", Replicas: 4, Master: true, Doc: docs[1]}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v %v", got, err)
	}
	for name, c := range map[string]struct {
		docs []string
		code string
		doc  int
	}{
		"no replicas":        {[]string{doc("a", ann(ReplicasAnnotation, "0")), doc("b", "")}, "BAD_REPLICAS", 0},
		"too many":           {[]string{doc("a", ""), doc("b", ann(ReplicasAnnotation, "65"))}, "BAD_REPLICAS", 1},
		"not a number":       {[]string{doc("a", ann(ReplicasAnnotation, "x")), doc("b", "")}, "BAD_REPLICAS", 0},
		"a name too long":    {[]string{doc("a", ""), doc("thirteenchars", "")}, "BAD_ROLE", 1},
		"not a label":        {[]string{doc("Worker", ""), doc("b", "")}, "BAD_ROLE", 0},
		"no name":            {[]string{"kind: DevPod\nspec: {}\n", doc("b", "")}, "BAD_ROLE", 0},
		"the same twice":     {[]string{doc("a", ""), doc("a", "")}, "DUP_ROLE", 1},
		"two masters":        {[]string{doc("a", ann(MasterAnnotation, "true")), doc("b", ann(MasterAnnotation, "true"))}, "TWO_MASTERS", 1},
		"a fixed variable's": {[]string{doc("role", ""), doc("b", "")}, "ENV_CLASH", 0},
		"not YAML":           {[]string{doc("a", ""), "a: [\n"}, "BAD_YAML", 1},
		"a job's variable's": {[]string{doc("a", ""), doc("master", "")}, "ENV_CLASH", 1}, // MASTER_ADDR is a job's
		"another of a job's": {[]string{doc("world", ""), doc("b", "")}, "ENV_CLASH", 0},  // WORLD_SIZE
		"the prefix's":       {[]string{doc("devpod", ""), doc("b", "")}, "", -1},         // DEVPOD_ADDR: no clash
		"master said false":  {[]string{doc("a", ann(MasterAnnotation, "false")), doc("b", ann(MasterAnnotation, "true"))}, "", -1},
		"64 is the most":     {[]string{doc("a", ann(ReplicasAnnotation, "64")), doc("b", "")}, "", -1},
		"twelve characters":  {[]string{doc("twelve-chars", ""), doc("b", "")}, "", -1},
	} {
		_, err := Parse(c.docs, c.docs)
		var e *Error
		switch {
		case c.code == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.code != "" && (!errors.As(err, &e) || e.Code != c.code || e.Doc != c.doc):
			t.Errorf("%s: %v, want %s in document %d", name, err, c.code, c.doc)
		}
	}
	// the text kept is the raw one
	raw := []string{strings.Replace(docs[0], "spec: {}", "spec: {x: ${V}}", 1), docs[1]}
	if got, err := Parse(docs, raw); err != nil || got[0].Doc != raw[0] {
		t.Fatalf("raw kept: %+v %v", got, err)
	}
}

func TestReplicasAndEnv(t *testing.T) {
	rs := []Role{{Name: "ps", Replicas: 1}, {Name: "gpu-worker", Replicas: 2}}
	name := func(role string, i, size int) string {
		if size == 1 {
			return "u-p-" + role
		}
		return "u-p-" + role + "-" + string(rune('0'+i))
	}
	all := Replicas(rs, name)
	want := []Replica{{"ps", 0, 1, "u-p-ps"}, {"gpu-worker", 0, 2, "u-p-gpu-worker-0"}, {"gpu-worker", 1, 2, "u-p-gpu-worker-1"}}
	if !reflect.DeepEqual(all, want) {
		t.Fatalf("%+v", all)
	}
	if EnvName("gpu-worker") != "GPU_WORKER" {
		t.Fatal(EnvName("gpu-worker"))
	}
	got := map[string]string{}
	var order []string
	for _, e := range Env(all, all[2], "p") {
		got[e.Name] = e.Value
		order = append(order, e.Name)
	}
	wantEnv := map[string]string{
		"ROLE": "gpu-worker", "ROLE_INDEX": "1", "ROLE_SIZE": "2", "ROLES": "ps,gpu-worker", "DEVPOD_PREFIX": "p",
		"PS_ADDR": "u-p-ps", "PS_ADDRS": "u-p-ps", "PS_SIZE": "1",
		"GPU_WORKER_ADDR": "u-p-gpu-worker-0", "GPU_WORKER_ADDRS": "u-p-gpu-worker-0,u-p-gpu-worker-1", "GPU_WORKER_SIZE": "2",
	}
	if !reflect.DeepEqual(got, wantEnv) {
		t.Fatalf("%v", got)
	}
	if !sortedStrings(order) {
		t.Fatalf("not in order: %v", order)
	}
}

func sortedStrings(s []string) bool {
	for i := 1; i < len(s); i++ {
		if s[i-1] > s[i] {
			return false
		}
	}
	return true
}
