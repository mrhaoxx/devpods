// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/configvars"
	"github.com/mrhaoxx/devpod/internal/roles"
)

// A config of several documents is a config of roles (design 2026-11-29):
// each document a DevPod manifest named by its role. One document is a
// config as it always was: nothing here applies to it.

// The variables a launch of roles fills besides configvars' own.
const (
	varPrefix = "PREFIX" // the launch's prefix
	varRole   = "ROLE"   // the document's role
)

// roleFilled: in a config of roles the server gives these, never the
// person launching.
func roleFilled(name string) bool {
	return name == varPrefix || name == varRole || name == configvars.Name || configvars.ServerFilled(name)
}

// RoleView is a role of a config as the API shows it.
type RoleView struct {
	Name     string `json:"name"`
	Replicas int    `json:"replicas"`
	Master   bool   `json:"master,omitempty"`
	Image    string `json:"image,omitempty"`
	GPUs     int64  `json:"gpus,omitempty"`
}

// exampleOf: a value of d's type that needs no cluster to choose.
func exampleOf(d VarDecl) string {
	switch {
	case d.Type == VarInt:
		return "1"
	case d.Type == VarChoice && len(d.Options) > 0:
		return d.Options[0]
	}
	return "x"
}

// renderRoleDoc gives doc's variables values: fixed's as they are, a
// given one's, a default's own, else example's.
func renderRoleDoc(doc string, decls []VarDecl, fixed, given map[string]string, example func(VarDecl) string) (string, error) {
	values := map[string]string{}
	for _, v := range configvars.Parse(doc) {
		if f, ok := fixed[v.Name]; ok {
			values[v.Name] = f
		} else if g, ok := given[v.Name]; ok {
			values[v.Name] = g
		} else if v.Default == "" {
			values[v.Name] = example(declOf(decls, v.Name))
		}
	}
	return configvars.Render(doc, values)
}

// configRoles reads content as roles for a check: its documents rendered
// with examples (given's values where there are) and the roles they are.
// One document: nil, nil, nil.
func configRoles(content string, decls []VarDecl, user string, given map[string]string, example func(VarDecl) string) ([]roles.Role, []string, error) {
	docs := roles.Split(content)
	if len(docs) < 2 {
		return nil, nil, nil
	}
	for i, doc := range docs {
		// a role's name is written: what a launch fills would name it
		// one thing here and another there
		if name := docName(doc); name != "" {
			for _, v := range configvars.Parse(name) {
				if roleFilled(v.Name) {
					return nil, nil, &roles.Error{Doc: i, Code: "BAD_ROLE", Message: fmt.Sprintf("document %d: its metadata.name is the role's name — write it out, not ${%s} (the DevPods are named <you>-<prefix>-<role>)", i+1, v.Name)}
				}
			}
		}
		if configvars.Uses(doc, configvars.Node) {
			return nil, nil, &roles.Error{Doc: i, Code: "BAD_VARIABLES", Message: fmt.Sprintf("document %d uses ${NODE}: a config of roles is not launched per node — pin a role with its own nodeSelector, or a variable of your own", i+1)}
		}
	}
	render := func(i int, role string, count int) (string, error) {
		name := user + "-x-" + role
		text, err := renderRoleDoc(docs[i], decls, map[string]string{
			configvars.Owner: user, configvars.Name: name, configvars.Leader: name, configvars.Index: "0",
			configvars.Count: strconv.Itoa(count), varPrefix: "x", varRole: role,
		}, given, example)
		if err != nil {
			return "", &roles.Error{Doc: i, Role: role, Code: "BAD_VARIABLES", Message: err.Error()}
		}
		return text, nil
	}
	// the roles first (their names and sizes), then each document as its
	// own role would have it
	rendered := make([]string, len(docs))
	for i := range docs {
		text, err := render(i, "x", 1)
		if err != nil {
			return nil, nil, err
		}
		rendered[i] = text
	}
	rs, err := roles.Parse(rendered, docs)
	if err != nil {
		return nil, nil, err
	}
	for i, r := range rs {
		if rendered[i], err = render(i, r.Name, r.Replicas); err != nil {
			return nil, nil, err
		}
	}
	return rs, rendered, nil
}

var docNameRE = regexp.MustCompile(`(?m)^metadata:\s*\n(?:[ \t]+.*\n|\s*\n)*?[ \t]+name:[ \t]*(.*)$|^metadata:\s*\{[^}\n]*?\bname:[ \t]*([^,}\n]*)`)

// docName: what a document's text says its metadata.name is, as written
// ("" when it cannot be told).
func docName(doc string) string {
	m := docNameRE.FindStringSubmatch(doc)
	if m == nil {
		return ""
	}
	return strings.TrimSpace(m[1] + m[2])
}

// rolesErr: why content cannot be saved as a config of roles (nil: it
// can, or it is one document).
func rolesErr(content string, decls []VarDecl, user string) *serverErr {
	_, _, err := configRoles(content, decls, user, nil, exampleOf)
	if err != nil {
		return badRequest("%s", err.Error())
	}
	return nil
}

// roleViews: the roles of a saved config (nil for one document).
func roleViews(c *devpodv1alpha1.DevPodConfig) []RoleView {
	rs, rendered, err := configRoles(c.Spec.Content, readDecls(c), c.Spec.Owner, nil, exampleOf)
	if err != nil || rs == nil {
		return nil
	}
	out := make([]RoleView, 0, len(rs))
	for i, r := range rs {
		v := RoleView{Name: r.Name, Replicas: r.Replicas, Master: r.Master}
		var dp devpodv1alpha1.DevPod
		if yaml.Unmarshal([]byte(rendered[i]), &dp) == nil && dp.Spec.Pod != nil && len(dp.Spec.Pod.Spec.Containers) > 0 {
			v.Image = dp.Spec.Pod.Spec.Containers[0].Image
			for _, ct := range dp.Spec.Pod.Spec.Containers {
				for name, q := range ct.Resources.Limits {
					if strings.Contains(string(name), "gpu") {
						v.GPUs += q.Value()
					}
				}
			}
		}
		out = append(out, v)
	}
	return out
}

// setDocName: a rendered document with its metadata.name put to name.
func setDocName(text, name string) (string, error) {
	var m map[string]any
	if err := yaml.Unmarshal([]byte(text), &m); err != nil {
		return "", err
	}
	meta, _ := m["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
		m["metadata"] = meta
	}
	meta["name"] = name
	out, err := yaml.Marshal(m)
	return string(out), err
}

// roleProblem: err as a check's problem.
func roleProblem(err error) CheckProblem {
	var e *roles.Error
	if errors.As(err, &e) {
		return CheckProblem{Code: e.Code, Message: e.Message, Role: e.Role}
	}
	return CheckProblem{Code: "BAD_YAML", Message: err.Error()}
}
