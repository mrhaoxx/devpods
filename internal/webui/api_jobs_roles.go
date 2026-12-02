// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"context"
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/access"
	"github.com/mrhaoxx/devpod/internal/configvars"
	"github.com/mrhaoxx/devpod/internal/roles"
)

// A job of roles (design 2026-11-29): the documents of a config of roles
// — or YAML given with the submission — run as one job, each role its own
// image, cards, cores and command.

// maxJobReplicas: the most ranks a job of roles has (as any job's).
const maxJobReplicas = 256

// rolesDocs: the documents req's job is made of, when it is one of roles
// — the YAML given with it, or its config of several documents (nil: a
// job as before).
func (s *Server) rolesDocs(ctx context.Context, sess Session, req JobRequest) ([]string, *serverErr) {
	if req.YAML != "" {
		if req.From.DevPod != "" || req.From.Config != "" {
			return nil, badRequest("the YAML says what runs: not a DevPod or a config too (from)")
		}
		if len(req.YAML) > maxConfigContent {
			return nil, badRequest("the YAML is at most %d KiB", maxConfigContent>>10)
		}
		docs := roles.Split(req.YAML)
		if len(docs) == 0 {
			return nil, badRequest("the YAML has no document")
		}
		return docs, nil
	}
	if req.From.Config == "" || req.From.DevPod != "" {
		return nil, nil
	}
	c, apiErr := s.visibleConfig(ctx, sess, req.From.Config)
	if apiErr != nil {
		return nil, apiErr
	}
	if docs := roles.Split(c.Spec.Content); len(docs) > 1 {
		return docs, nil
	}
	return nil, nil
}

// jobRoleDocs renders docs for a job of user's: its roles, and each
// role's document with its variables given. A replica's own variables
// (INDEX, LEADER, NODE) have no one value for a role: refused.
func jobRoleDocs(docs []string, user string, given map[string]string) ([]roles.Role, []string, *serverErr) {
	for k := range given {
		if roleFilled(k) || k == configvars.Node {
			return nil, nil, badRequest("%s is filled by the server", k)
		}
	}
	used := map[string]bool{}
	render := func(i int, role string, count int) (string, error) {
		v := map[string]string{}
		for k, val := range given {
			if configvars.Uses(docs[i], k) {
				v[k], used[k] = val, true
			}
		}
		for k, val := range map[string]string{configvars.Owner: user, configvars.Name: user + "-job-" + role, varPrefix: "job", varRole: role, configvars.Count: fmt.Sprint(count)} {
			if configvars.Uses(docs[i], k) {
				v[k] = val
			}
		}
		return configvars.Render(docs[i], v)
	}
	first := make([]string, len(docs))
	for i, doc := range docs {
		for _, k := range []string{configvars.Index, configvars.Leader, configvars.Node} {
			if configvars.Uses(doc, k) {
				return nil, nil, badRequest("document %d uses ${%s}: in a job a role's replicas share one template — say it at run time instead ($ROLE_INDEX, $<ROLE>_ADDR, …)", i+1, k)
			}
		}
		text, err := render(i, "x", 1)
		if err != nil {
			return nil, nil, &serverErr{400, "BAD_VARIABLES", err.Error(), nil}
		}
		first[i] = text
	}
	for k := range given {
		if !used[k] {
			return nil, nil, &serverErr{400, "BAD_VARIABLES", fmt.Sprintf("unknown variables: %s", k), []string{k}}
		}
	}
	// one document alone need not be named as a role: it is "main" then
	if len(docs) == 1 {
		if _, err := roles.Parse(first, docs); err != nil {
			var e *roles.Error
			if errors.As(err, &e) && e.Code == "BAD_ROLE" {
				if named, nerr := setDocName(first[0], "main"); nerr == nil {
					first[0] = named
				}
			}
		}
	}
	rs, err := roles.Parse(first, docs)
	if err != nil {
		return nil, nil, badRequest("%s", err.Error())
	}
	out := make([]string, len(rs))
	for i, r := range rs {
		text, err := render(i, r.Name, r.Replicas)
		if err != nil {
			return nil, nil, &serverErr{400, "BAD_VARIABLES", err.Error(), nil}
		}
		out[i] = text
	}
	return rs, out, nil
}

// buildRolesJob is buildJob for a job of roles (docs: its documents).
func (s *Server) buildRolesJob(ctx context.Context, sess Session, req JobRequest, docs []string) (*devpodv1alpha1.Job, *serverErr) {
	switch {
	// (one machine and nothing else is what a client says when it says no size)
	case req.Nodes > 1 || req.Tasks != 0 || req.TasksPerNode != 0 || req.GPUs != 0 || req.CPUs != nil || req.GPUModel != "":
		return nil, badRequest("a job of roles takes its sizes from the YAML (each role's replicas, cards and cores): not from nodes, tasks, gpus or cpus")
	case req.AllowCrossCluster:
		return nil, badRequest("a job of roles runs in one cluster: it does not cross clusters")
	case len(req.Args) > 0:
		return nil, badRequest("a job of roles takes each role's command whole (command, roleCommands): not args")
	}
	// nobody is attached to a job of roles (its submitter follows its
	// output): a client that asks to be, not knowing what the config is,
	// is not refused for it
	req.Attach = ""
	rs, texts, apiErr := jobRoleDocs(docs, sess.User, req.From.Vars)
	if apiErr != nil {
		return nil, apiErr
	}
	total := 0
	for _, r := range rs {
		total += r.Replicas
	}
	if total > maxJobReplicas {
		return nil, badRequest("a job has at most %d replicas: these roles have %d", maxJobReplicas, total)
	}
	// the command given with the submission is the master's (the only role's)
	command := req.Command
	if req.Script != "" {
		if command != "" {
			return nil, badRequest("a command or a script, not both")
		}
		command = req.Script
	}
	overrides := map[string]string{}
	for name, cmd := range req.RoleCommands {
		if !containsRole(rs, name) {
			return nil, badRequest("no role %q in this job (roleCommands)", name)
		}
		if strings.TrimSpace(cmd) == "" || len(cmd) > 65536 {
			return nil, badRequest("role %q: its command is empty or longer than 64 KiB", name)
		}
		overrides[name] = cmd
	}
	if strings.TrimSpace(command) != "" {
		target := ""
		for _, r := range rs {
			if r.Master || len(rs) == 1 {
				target = r.Name
			}
		}
		if target == "" {
			return nil, badRequest("these roles have no master: say whose command it is (roleCommands, --role-command ROLE=…)")
		}
		if _, twice := overrides[target]; twice {
			return nil, badRequest("role %q is given a command twice (command and roleCommands)", target)
		}
		if len(command) > 65536 {
			return nil, badRequest("the command is longer than 64 KiB")
		}
		overrides[target] = command
	}

	owner := sess.User
	out := make([]devpodv1alpha1.JobRole, len(rs))
	shell, summary := "", ""
	for i, r := range rs {
		named, err := setDocName(texts[i], owner+"-job-"+r.Name)
		if err != nil {
			return nil, badRequest("role %q: %v", r.Name, err)
		}
		dp, apiErr := s.buildDevPod(sess, CreateRequest{YAML: named})
		if apiErr != nil {
			apiErr.Message = fmt.Sprintf("role %q: %s", r.Name, apiErr.Message)
			return nil, apiErr
		}
		switch {
		case dp.Spec.Pod == nil:
			return nil, badRequest("role %q: a job's ranks are Pods, not a VM", r.Name)
		case dp.Spec.Persistence != nil:
			return nil, badRequest("role %q: a job runs on the shared home, not a disk of its own (spec.persistence)", r.Name)
		case len(dp.Spec.Pod.Spec.Containers) == 0:
			return nil, badRequest("role %q has no container", r.Name)
		}
		// the same guards as a DevPod of the submitter's
		if apiErr := s.checkWriting(sess, dp); apiErr != nil {
			apiErr.Message = fmt.Sprintf("role %q: %s", r.Name, apiErr.Message)
			return nil, apiErr
		}
		tmp := dp.DeepCopy()
		access.SetAllowed(tmp, nil)
		delete(tmp.Spec.Pod.Spec.NodeSelector, hostnameLabel)
		tmp.Spec.Pod.Spec.NodeName = ""
		tmpl := *tmp.Spec.Pod
		applyPrivileges(&tmpl.Spec, req.Privileges)
		c := &tmpl.Spec.Containers[0]
		cmd := overrides[r.Name]
		if cmd == "" && len(c.Command)+len(c.Args) == 0 {
			return nil, badRequest("say what role %q runs: a command in its YAML, or one with the submission", r.Name)
		}
		// what each replica asks: its cards and cores as the YAML says them
		// (cards without cores: the machine's share for them, as any job's)
		q := c.Resources.Limits[gpuKindOf(c)]
		gpus := int32(q.Value())
		var cpus *float64
		for _, l := range []corev1.ResourceList{c.Resources.Requests, c.Resources.Limits} {
			if v, ok := l[corev1.ResourceCPU]; ok && cpus == nil {
				f := float64(v.MilliValue()) / 1000
				cpus = &f
			}
		}
		milli, apiErr := s.rolesFit(ctx, sess, req, owner, &tmpl, JobRequest{GPUs: gpus, CPUs: cpus, home: dp.Spec.Home, ClusterEnv: dp.Spec.ClusterEnv}, int32(r.Replicas))
		if apiErr != nil {
			apiErr.Message = fmt.Sprintf("role %q: %s", r.Name, apiErr.Message)
			return nil, apiErr
		}
		out[i] = devpodv1alpha1.JobRole{Name: r.Name, Replicas: int32(r.Replicas), Master: r.Master, Template: tmpl, Home: dp.Spec.Home, ClusterEnv: dp.Spec.ClusterEnv, Command: cmd,
			GPUs: gpus, CPUs: *resource.NewMilliQuantity(milli, resource.DecimalSI)}
		if i == 0 || r.Master {
			shell = dp.Spec.Shell
			if summary = cmd; summary == "" {
				summary = strings.Join(append(append([]string{}, c.Command...), c.Args...), " ")
			}
		}
		if n := len(owner + "-xxxxx-" + r.Name + "-" + fmt.Sprint(r.Replicas-1)); n > MaxDevPodNameLen {
			return nil, badRequest("role %q: its replicas' names (%s-<job>-%s-<i>) would be %d characters: at most %d", r.Name, owner, r.Name, n, MaxDevPodNameLen)
		}
	}

	// what every job is held to (title, time limit, priority, partition,
	// environment): as a job of one small rank of the first role
	tiny := 0.001
	base := req
	base.YAML, base.RoleCommands, base.Script = "", nil, ""
	base.Command, base.Tasks, base.CPUs = summary, 1, &tiny
	base.tmpl, base.shell, base.home = &out[0].Template, shell, out[0].Home
	job, apiErr := s.buildJob(ctx, sess, base)
	if apiErr != nil {
		return nil, apiErr
	}
	// its summary: all the replicas, the largest any role asks
	var gpus int32
	var cpus resource.Quantity
	for _, r := range out {
		gpus = max(gpus, r.GPUs)
		if r.CPUs.Cmp(cpus) > 0 {
			cpus = r.CPUs
		}
	}
	job.Spec.Roles, job.Spec.Template = out, out[0].Template
	job.Spec.Nodes, job.Spec.Tasks, job.Spec.TasksPerNode = 0, int32(total), 0
	job.Spec.GPUsPerNode, job.Spec.CPUsPerNode, job.Spec.GPUModel = gpus, cpus, ""
	// its owner's quota, all its replicas together
	if req.Partition == "" {
		if apiErr := s.jobQuota(ctx, job); apiErr != nil {
			return nil, apiErr
		}
		return job, nil
	}
	var last *serverErr
	for _, c := range s.partitionClusters(ctx)[req.Partition] {
		if cctx := s.inCluster(ctx, c); cctx != nil {
			if last = s.jobQuota(cctx, job); last == nil {
				return job, nil
			}
		}
	}
	return job, last
}

func containsRole(rs []roles.Role, name string) bool {
	for _, r := range rs {
		if r.Name == name {
			return true
		}
	}
	return false
}

// rolesFit: a role's replicas could ever run — in the request's cluster
// or, of a partition, in one of its clusters the caller is shown — and
// the cores each takes there.
func (s *Server) rolesFit(ctx context.Context, sess Session, req JobRequest, owner string, tmpl *devpodv1alpha1.PodWorkloadSpec, ask JobRequest, replicas int32) (int64, *serverErr) {
	if req.Partition == "" {
		return s.fitIn(ctx, owner, tmpl, ask, 0, replicas, 0, "", nil)
	}
	shown := s.clusterGate(ctx, sess)
	var why []string
	for _, c := range s.partitionClusters(ctx)[req.Partition] {
		cctx := s.inCluster(ctx, c)
		if !shown(c) || cctx == nil || !s.takesJobs(cctx, c) {
			continue
		}
		m, apiErr := s.fitIn(cctx, owner, tmpl, ask, 0, replicas, 0, "", nil)
		if apiErr == nil {
			return m, nil
		}
		why = append(why, c+": "+apiErr.Message)
	}
	return 0, &serverErr{409, "NO_MACHINE", fmt.Sprintf("no cluster of partition %s could ever hold it — %s", req.Partition, strings.Join(why, "; ")), nil}
}
