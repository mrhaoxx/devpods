// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

// Package roles reads a config of several YAML documents as roles — each
// document a DevPod manifest named by its role, with how many of it and
// whether it is the master — and says what each replica of the set is
// told of itself and its peers (design 2026-11-29).
package roles

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"
)

const (
	// MaxRoleName: a role's name is a DNS label of at most so many characters.
	MaxRoleName = 12
	// MaxReplicas: the most replicas a role may have.
	MaxReplicas = 64
	// ReplicasAnnotation on a document: how many of this role (default 1).
	ReplicasAnnotation = "devpod.io/replicas"
	// MasterAnnotation "true" on a document: the role whose end ends a job.
	MasterAnnotation = "devpod.io/master"
)

var (
	label = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	// a document marker: three dashes at the start of a line, then the
	// line's end, a blank or a comment. (YAML allows none inside a quoted
	// or block scalar of a mapping: those lines are indented.)
	marker = regexp.MustCompile(`^---([ \t].*)?\r?$`)
)

// Split: the YAML documents of content, each as its own text (comments
// and variables as written). One with nothing but blanks and comments is
// none.
func Split(content string) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		doc := cur.String()
		cur.Reset()
		for _, l := range strings.Split(doc, "\n") {
			if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "#") {
				out = append(out, doc)
				return
			}
		}
	}
	for _, line := range strings.SplitAfter(content, "\n") {
		if marker.MatchString(strings.TrimSuffix(line, "\n")) {
			flush()
			continue
		}
		cur.WriteString(line)
	}
	flush()
	return out
}

// Role: one document of a config of roles.
type Role struct {
	Name     string
	Replicas int
	Master   bool
	// Doc: the document's text as written (its variables not given).
	Doc string
}

// Error: why a config's documents are not roles. Doc is the document's
// number, from 0.
type Error struct {
	Doc                 int
	Role, Code, Message string
}

func (e *Error) Error() string { return e.Message }

// fixed: the variables every replica is told whatever the roles are — a
// role's own (<ROLE>_ADDR, _ADDRS, _SIZE) must not be one of them.
// (a job's among them: MASTER_ADDR, WORLD_SIZE — the same roles may run as one)
var fixed = map[string]bool{"ROLE": true, "ROLE_INDEX": true, "ROLE_SIZE": true, "ROLES": true, "DEVPOD_PREFIX": true,
	"MASTER_ADDR": true, "MASTER_PORT": true, "WORLD_SIZE": true}

// EnvName: a role's name as it stands in a variable's (upper case, - as _).
func EnvName(role string) string {
	return strings.ToUpper(strings.ReplaceAll(role, "-", "_"))
}

// Parse: the roles of a config's documents. rendered are the documents
// with their variables given (what is read); raw the same documents as
// written (what each Role keeps).
func Parse(rendered, raw []string) ([]Role, error) {
	var out []Role
	seen := map[string]bool{}
	master := false
	for i, text := range rendered {
		var m struct {
			Metadata struct {
				Name        string            `json:"name"`
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
		}
		fail := func(code, format string, args ...any) ([]Role, error) {
			return nil, &Error{Doc: i, Role: m.Metadata.Name, Code: code, Message: fmt.Sprintf(format, args...)}
		}
		if err := yaml.Unmarshal([]byte(text), &m); err != nil {
			return fail("BAD_YAML", "document %d is not YAML: %v", i+1, err)
		}
		name := m.Metadata.Name
		switch {
		case name == "":
			return fail("BAD_ROLE", "document %d has no metadata.name: with several documents, it is the role's name", i+1)
		case len(name) > MaxRoleName || !label.MatchString(name):
			return fail("BAD_ROLE", "role %q: a role's name is at most %d lower-case letters, digits and hyphens", name, MaxRoleName)
		case seen[name]:
			return fail("DUP_ROLE", "two documents are named %q: each role has its own name", name)
		}
		for _, suffix := range []string{"_ADDR", "_ADDRS", "_SIZE"} {
			if fixed[EnvName(name)+suffix] {
				return fail("ENV_CLASH", "a role cannot be named %q: its %s would be the variable every replica has of itself", name, EnvName(name)+suffix)
			}
		}
		seen[name] = true
		r := Role{Name: name, Replicas: 1, Doc: raw[i]}
		if v, ok := m.Metadata.Annotations[ReplicasAnnotation]; ok {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil || n < 1 || n > MaxReplicas {
				return fail("BAD_REPLICAS", "role %q: %s is 1 to %d, not %q", name, ReplicasAnnotation, MaxReplicas, v)
			}
			r.Replicas = n
		}
		if m.Metadata.Annotations[MasterAnnotation] == "true" {
			if master {
				return fail("TWO_MASTERS", "role %q: only one role may be the master (%s)", name, MasterAnnotation)
			}
			master, r.Master = true, true
		}
		out = append(out, r)
	}
	return out, nil
}

// Replica: one member of a set — the Index-th of its role's Size, reached
// at Name (its DevPod's name).
type Replica struct {
	Role        string
	Index, Size int
	Name        string
}

// Replicas: every replica of rs, in the documents' order and then by
// index; name says what the i-th of size of a role is called.
func Replicas(rs []Role, name func(role string, i, size int) string) []Replica {
	var out []Replica
	for _, r := range rs {
		for i := 0; i < r.Replicas; i++ {
			out = append(out, Replica{Role: r.Name, Index: i, Size: r.Replicas, Name: name(r.Name, i, r.Replicas)})
		}
	}
	return out
}

// Env: what replica r of the set all is told of itself and its peers, in
// the variables' order. prefix: the launch's prefix (a job: its id).
func Env(all []Replica, r Replica, prefix string) []corev1.EnvVar {
	vars := map[string]string{
		"ROLE": r.Role, "ROLE_INDEX": strconv.Itoa(r.Index), "ROLE_SIZE": strconv.Itoa(r.Size), "DEVPOD_PREFIX": prefix,
	}
	var names []string
	addrs := map[string][]string{}
	for _, p := range all {
		if _, ok := addrs[p.Role]; !ok {
			names = append(names, p.Role)
		}
		addrs[p.Role] = append(addrs[p.Role], p.Name)
	}
	vars["ROLES"] = strings.Join(names, ",")
	for role, a := range addrs {
		e := EnvName(role)
		vars[e+"_ADDR"], vars[e+"_ADDRS"], vars[e+"_SIZE"] = a[0], strings.Join(a, ","), strconv.Itoa(len(a))
	}
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]corev1.EnvVar, 0, len(keys))
	for _, k := range keys {
		out = append(out, corev1.EnvVar{Name: k, Value: vars[k]})
	}
	return out
}
