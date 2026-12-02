// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/configvars"
	"github.com/mrhaoxx/devpod/internal/roles"
)

// Launching a config of roles (design 2026-11-29): one DevPod for each
// replica of each role, named <user>-<prefix>-<role>[-<i>], from its
// role's document, told of itself and its peers.

const (
	// on a DevPod launched as a role: the role, and the launch's prefix
	annConfigRole   = "devpod.io/config-role"
	annConfigPrefix = "devpod.io/config-prefix"
)

// roleSet: a config of roles as one launch (or one rebuild) has it.
type roleSet struct {
	roles    []roles.Role
	replicas []roles.Replica
	texts    []string            // by replica: its DevPod's YAML
	vars     []map[string]string // by replica: the values its document was given
}

// roleReplicaName: what the i-th of size replicas of role is called.
func roleReplicaName(user, prefix, role string, i, size int) string {
	name := user + "-" + prefix + "-" + role
	if size > 1 {
		name += "-" + strconv.Itoa(i)
	}
	return name
}

// buildRoleSet renders docs (a config's documents, two or more) for user
// under prefix with the values given: the roles, their replicas, and each
// replica's YAML — its name set, and what it is told of its peers added
// to every container that does not say the same variable itself.
func buildRoleSet(docs []string, user, prefix string, given map[string]string) (*roleSet, error) {
	used := map[string]bool{}
	render := func(i int, role string, index, count int, name, leader string) (string, map[string]string, error) {
		v := map[string]string{}
		for k, val := range given {
			if configvars.Uses(docs[i], k) {
				v[k], used[k] = val, true
			}
		}
		for k, val := range map[string]string{
			configvars.Owner: user, configvars.Name: name, configvars.Leader: leader, configvars.Index: strconv.Itoa(index),
			configvars.Count: strconv.Itoa(count), varPrefix: prefix, varRole: role,
		} {
			if configvars.Uses(docs[i], k) {
				v[k] = val
			}
		}
		text, err := configvars.Render(docs[i], v)
		return text, v, err
	}
	// the roles first: their names and how many of each
	first := make([]string, len(docs))
	for i := range docs {
		x := roleReplicaName(user, prefix, "x", 0, 1)
		text, _, err := render(i, "x", 0, 1, x, x)
		if err != nil {
			return nil, err
		}
		first[i] = text
	}
	var unknown []string
	for k := range given {
		if !used[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, &configvars.UnknownError{Names: unknown}
	}
	rs, err := roles.Parse(first, docs)
	if err != nil {
		return nil, err
	}
	set := &roleSet{roles: rs}
	set.replicas = roles.Replicas(rs, func(role string, i, size int) string { return roleReplicaName(user, prefix, role, i, size) })
	n := 0
	for i, r := range rs {
		leader := roleReplicaName(user, prefix, r.Name, 0, r.Replicas)
		for k := 0; k < r.Replicas; k++ {
			rep := set.replicas[n]
			n++
			text, v, err := render(i, r.Name, k, r.Replicas, rep.Name, leader)
			if err != nil {
				return nil, err
			}
			if text, err = asReplica(text, rep.Name, roles.Env(set.replicas, rep, prefix)); err != nil {
				return nil, &roles.Error{Doc: i, Role: r.Name, Code: "BAD_YAML", Message: fmt.Sprintf("role %q: %v", r.Name, err)}
			}
			set.texts = append(set.texts, text)
			set.vars = append(set.vars, v)
		}
	}
	return set, nil
}

// asReplica: a rendered document as one replica's DevPod — named name,
// env added to each of its containers (a variable the container says
// itself stands).
func asReplica(text, name string, env []corev1.EnvVar) (string, error) {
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
	at := func(v any, keys ...string) any {
		for _, k := range keys {
			mm, _ := v.(map[string]any)
			if mm == nil {
				return nil
			}
			v = mm[k]
		}
		return v
	}
	containers, _ := at(m, "spec", "pod", "spec", "containers").([]any)
	for _, c := range containers {
		cm, _ := c.(map[string]any)
		if cm == nil {
			continue
		}
		have, _ := cm["env"].([]any)
		said := map[string]bool{}
		for _, e := range have {
			if em, _ := e.(map[string]any); em != nil {
				if n, _ := em["name"].(string); n != "" {
					said[n] = true
				}
			}
		}
		// before the container's own: a $(VAR) in one of those is filled
		// in from what stands earlier in the list
		told := make([]any, 0, len(env)+len(have))
		for _, e := range env {
			if !said[e.Name] {
				told = append(told, map[string]any{"name": e.Name, "value": e.Value})
			}
		}
		cm["env"] = append(told, have...)
	}
	out, err := yaml.Marshal(m)
	return string(out), err
}

// longestPrefix: how long a prefix may be for every replica of rs to be
// named within the limit.
func longestPrefix(user string, rs []roles.Role) (int, string) {
	most, tightest := MaxDevPodNameLen, ""
	for _, r := range rs {
		room := MaxDevPodNameLen - len(roleReplicaName(user, "", r.Name, r.Replicas-1, r.Replicas))
		if room < most {
			most, tightest = room, r.Name
		}
	}
	return most, tightest
}

// planRolesLaunch is planLaunch for a config of roles (docs: its
// documents, two or more).
func (s *Server) planRolesLaunch(r *http.Request, sess Session, c *devpodv1alpha1.DevPodConfig, req LaunchRequest, docs []string) (*LaunchPlan, *serverErr) {
	if req.Count != 0 || len(req.Nodes) > 0 {
		return nil, badRequest("a config of roles says how many of each itself (%s): \"count\" and \"nodes\" are not used", roles.ReplicasAnnotation)
	}
	for k := range req.Vars {
		if roleFilled(k) {
			return nil, badRequest("%s is filled by the server", k)
		}
		if k == configvars.Node {
			return nil, badRequest("a config of roles is not pinned with NODE: a role pins itself with a nodeSelector")
		}
	}
	if req.Prefix == "" {
		return nil, &serverErr{http.StatusBadRequest, "BAD_VARIABLES", "missing: PREFIX — a config of roles is launched under a prefix (its DevPods are named <you>-<prefix>-<role>)", []string{varPrefix}}
	}
	if !dns1123Label.MatchString(req.Prefix) {
		return nil, badRequest("the prefix %q is not a name: lower-case letters, digits and hyphens", req.Prefix)
	}
	set, err := buildRoleSet(docs, sess.User, req.Prefix, req.Vars)
	if err != nil {
		var missing *configvars.MissingError
		var unknown *configvars.UnknownError
		var role *roles.Error
		switch {
		case errors.As(err, &missing):
			return nil, &serverErr{http.StatusBadRequest, "BAD_VARIABLES", err.Error(), missing.Names}
		case errors.As(err, &unknown):
			return nil, &serverErr{http.StatusBadRequest, "BAD_VARIABLES", err.Error(), unknown.Names}
		case errors.As(err, &role):
			return nil, &serverErr{http.StatusBadRequest, role.Code, err.Error(), nil}
		}
		return nil, &serverErr{http.StatusBadRequest, "BAD_VARIABLES", err.Error(), nil}
	}
	n := len(set.replicas)
	if n > MaxLaunch {
		return nil, badRequest("a launch creates at most %d DevPods: these roles have %d", MaxLaunch, n)
	}
	if most, role := longestPrefix(sess.User, set.roles); len(req.Prefix) > most {
		if most < 1 {
			return nil, badRequest("the role %q leaves no room for a prefix: a DevPod's name is at most %d characters, your user name included", role, MaxDevPodNameLen)
		}
		return nil, badRequest("the prefix %q is too long for the role %q: at most %d characters (a DevPod's name is at most %d, your user name included)", req.Prefix, role, most, MaxDevPodNameLen)
	}
	group := sess.User + "-" + req.Prefix
	valueErr := s.checkValues(r, sess, c, req.Vars)
	groupErr := ""
	taken, terr := s.groupTaken(r, sess.User, group)
	if terr != nil {
		return nil, &serverErr{http.StatusInternalServerError, "INTERNAL", terr.Error(), nil}
	}
	if taken {
		groupErr = fmt.Sprintf("you already have DevPods of the group %q: delete them first, or launch under another prefix", group)
	}
	plan := &LaunchPlan{Items: make([]LaunchItem, n), devpods: make([]*devpodv1alpha1.DevPod, n), Group: group}
	plan.order = s.launchOrder(sess, set.texts)
	var pending []*devpodv1alpha1.DevPod
	for _, i := range plan.order {
		rep := set.replicas[i]
		it := &plan.Items[i]
		it.Index, it.OK, it.Name, it.Role, it.YAML = i, true, rep.Name, rep.Role, set.texts[i]
		if valueErr != nil {
			it.fail("BAD_VALUE", valueErr.Error())
			continue
		}
		if groupErr != "" {
			it.fail("GROUP_TAKEN", groupErr)
			continue
		}
		dp, apiErr := s.prepareDevPod(r, sess, CreateRequest{YAML: set.texts[i]}, pending)
		if apiErr != nil {
			it.fail(apiErr.Code, apiErr.Message)
			continue
		}
		if node := pinnedNode(dp); node != "" {
			it.Node = node
		}
		stampProvenance(dp, c, req.Vars, nil, group, i, n, set.replicas[0].Name)
		dp.Annotations[annConfigRole], dp.Annotations[annConfigPrefix] = rep.Role, req.Prefix
		plan.devpods[i] = dp
		pending = append(pending, dp)
	}
	if apiErr := s.checkLaunchNames(r, plan); apiErr != nil {
		return nil, apiErr
	}
	return plan, nil
}

// renderRoleFromConfig is renderFromConfig for a DevPod launched as a
// role of c: its role's document as it is now, with the prefix, values
// and peers of its launch.
func renderRoleFromConfig(c *devpodv1alpha1.DevPodConfig, dp *devpodv1alpha1.DevPod, recorded map[string]string) (string, string, *serverErr) {
	role, prefix := dp.Annotations[annConfigRole], dp.Annotations[annConfigPrefix]
	docs := roles.Split(c.Spec.Content)
	if len(docs) < 2 {
		return "", "", configConflict("CONFIG_ROLES", fmt.Sprintf("the config is no longer one of roles: this DevPod was launched as its role %q", role), nil)
	}
	given := map[string]string{}
	// the values of its launch, but for those the config no longer has
	for k, v := range recorded {
		if !roleFilled(k) && configvars.Uses(c.Spec.Content, k) {
			given[k] = v
		}
	}
	set, err := buildRoleSet(docs, dp.Spec.Owner, prefix, given)
	if err != nil {
		return "", "", configConflict("CONFIG_VARS", err.Error(), nil)
	}
	for i, rep := range set.replicas {
		if rep.Name == dp.Name {
			return set.texts[i], contentHash(c.Spec.Content), nil
		}
	}
	return "", "", configConflict("CONFIG_ROLES", fmt.Sprintf("the config no longer has this DevPod's place: role %q (of the launch %q)", role, prefix), nil)
}
