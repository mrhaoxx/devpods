// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/access"
	"github.com/mrhaoxx/devpod/internal/agent"
	"github.com/mrhaoxx/devpod/internal/audit/store"
	"github.com/mrhaoxx/devpod/internal/configvars"
	"github.com/mrhaoxx/devpod/internal/gpures"
)

// The queue's API (design 2026-11-26): submit a job, list the queue, see
// one, cancel it, submit it again; the caller's limits; the priority caps
// (admins). Jobs live in the console's own cluster; each names the
// cluster it runs in.

// JobRequest is POST /api/jobs.
type JobRequest struct {
	// home: what the job is made from says of the shared home (not in the
	// request: a judge of where it may run needs it)
	home    string
	Title   string   `json:"title"`
	Command string   `json:"command"`
	Args    []string `json:"args"`
	// Script: a script to run instead of Command (its title is its $0).
	Script            string                   `json:"script"`
	Workdir           string                   `json:"workdir"`
	From              devpodv1alpha1.JobSource `json:"from"`
	Nodes             int32                    `json:"nodes"`
	Tasks             int32                    `json:"tasks"`        // ranks in all (nodes 0: packed)
	TasksPerNode      int32                    `json:"tasksPerNode"` // on each machine (packed: the most on one)
	GPUs              int32                    `json:"gpus"`         // each rank's
	GPUModel          string                   `json:"gpuModel"`
	Partition         string                   `json:"partition"`         // a partition (its clusters) rather than the request's cluster
	AllowCrossCluster bool                     `json:"allowCrossCluster"` // its ranks may span the partition's clusters (host network)
	CPUs              *float64                 `json:"cpus"`
	TimeLimitSeconds  int64                    `json:"timeLimitSeconds"`
	Priority          int32                    `json:"priority"`
	Preemptible       bool                     `json:"preemptible"`
	Keep              bool                     `json:"keep"` // its ranks outlive their command
	Requeue           *bool                    `json:"requeue"`
	Privileges        *JobPrivileges           `json:"privileges"`
	Env               map[string]string        `json:"env"`
	// Attach: its submitter attaches to its ranks (stdin, or tty: rank 0
	// on a terminal); they wait for the attach to start (job_attach.go)
	Attach string `json:"attach"`
	// ClusterEnv: "none" declines the cluster's environment for the ranks
	// (else as what the job is made from says)
	ClusterEnv string `json:"clusterEnv"`
	DryRun     bool   `json:"dryRun"`
	// YAML: a job of roles — DevPod manifests, one document a role
	// (metadata.name: its name; devpod.io/replicas, devpod.io/master), in
	// place of from; the sizes are the YAML's.
	YAML string `json:"yaml"`
	// RoleCommands: a role's command, in place of its YAML's (command is
	// the master role's).
	RoleCommands map[string]string `json:"roleCommands"`

	// a job of roles' common part: the template it is judged with (and
	// home, its home)
	tmpl  *devpodv1alpha1.PodWorkloadSpec
	shell string
}

// JobPrivileges: what of the host a job's ranks ask, over their source's.
type JobPrivileges struct {
	HostNetwork *bool    `json:"hostNetwork"`
	Privileged  *bool    `json:"privileged"`
	HostPID     *bool    `json:"hostPID"`
	HostIPC     *bool    `json:"hostIPC"`
	CapAdd      []string `json:"capAdd"`
}

// jobView is a job as the API shows it; what it runs only to its owner
// and admins.
type jobView struct {
	Cluster          string                  `json:"cluster,omitempty"` // where it runs
	Partition        string                  `json:"partition,omitempty"`
	CrossCluster     bool                    `json:"allowCrossCluster,omitempty"`
	ID               string                  `json:"id"`
	Title            string                  `json:"title,omitempty"`
	Owner            string                  `json:"owner"`
	Phase            devpodv1alpha1.JobPhase `json:"phase"`
	Reason           string                  `json:"reason,omitempty"`
	Detail           map[string]string       `json:"detail,omitempty"`
	Position         int32                   `json:"position,omitempty"`
	Nodes            int32                   `json:"nodes"`
	Tasks            int32                   `json:"tasks"`                  // its ranks in all
	TasksPerNode     int32                   `json:"tasksPerNode,omitempty"` // as asked: on each machine (packed: the most)
	GPUModel         string                  `json:"gpuModel,omitempty"`
	GPUs             int32                   `json:"gpus"`
	CPUs             float64                 `json:"cpus"`
	TimeLimitSeconds int64                   `json:"timeLimitSeconds"`
	Priority         int32                   `json:"priority"`
	Preemptible      bool                    `json:"preemptible,omitempty"`
	Keep             bool                    `json:"keep,omitempty"`
	Requeue          bool                    `json:"requeue"`
	Held             bool                    `json:"held,omitempty"`
	// Warnings: what the submitter should know of what they submitted (a
	// working directory the machines may not share) — said, not refused
	Warnings      []string                  `json:"warnings,omitempty"`
	Mine          bool                      `json:"mine"`
	CanManage     bool                      `json:"canManage"`
	Submitted     time.Time                 `json:"submitted"`
	ExpectedStart *time.Time                `json:"expectedStart,omitempty"`
	AttemptAt     *time.Time                `json:"attemptAt,omitempty"` // its start made: its time limit counts from it
	StartedAt     *time.Time                `json:"startedAt,omitempty"`
	FinishedAt    *time.Time                `json:"finishedAt,omitempty"`
	Attempts      int32                     `json:"attempts,omitempty"`
	Preemptions   int32                     `json:"preemptions,omitempty"`
	Ranks         []devpodv1alpha1.JobRank  `json:"ranks,omitempty"`
	Command       string                    `json:"command,omitempty"`
	Args          []string                  `json:"args,omitempty"`
	Workdir       string                    `json:"workdir,omitempty"`
	Source        *devpodv1alpha1.JobSource `json:"source,omitempty"`
	// Roles: of a job of roles, each role (its command for those who may
	// see the job's own).
	Roles []jobRoleView `json:"roles,omitempty"`
}

// jobRoleView: a role of a job as the API shows it.
type jobRoleView struct {
	Name     string  `json:"name"`
	Replicas int32   `json:"replicas"`
	Master   bool    `json:"master,omitempty"`
	Image    string  `json:"image,omitempty"`
	GPUs     int32   `json:"gpus,omitempty"`
	CPUs     float64 `json:"cpus"`
	Command  string  `json:"command,omitempty"`
}

func timeOf(t *metav1.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := t.Time.UTC()
	return &v
}

// viewOfJob: j as me sees it — one who may not manage it is not told what
// it keeps (its command, its logs), nor where it runs on a machine sees
// says they may not know of (nil: all), nor the free cards its wait counts
// over its owner's machines.
func viewOfJob(j *devpodv1alpha1.Job, me string, admin bool, sees func(cluster, node string) bool) jobView {
	v := jobView{
		ID: j.Name, Title: j.Spec.Title, Owner: j.Spec.Owner, Phase: j.Status.Phase, Reason: j.Status.Reason, Detail: j.Status.Detail,
		Position: j.Status.Position, Nodes: j.Spec.Nodes, Tasks: j.Spec.Ranks(), TasksPerNode: j.Spec.TasksPerNode, GPUModel: j.Spec.GPUModel, GPUs: j.Spec.GPUsPerNode, CPUs: float64(j.Spec.CPUsPerNode.MilliValue()) / 1000,
		TimeLimitSeconds: int64(j.Spec.TimeLimit.Duration / time.Second), Priority: j.Spec.Priority, Preemptible: j.Spec.Preemptible, Keep: j.Spec.Keep,
		Requeue: j.Spec.Requeues(), Held: j.Spec.Held, Mine: j.Spec.Owner == me, Submitted: j.CreationTimestamp.Time.UTC(), ExpectedStart: timeOf(j.Status.ExpectedStart),
		AttemptAt: timeOf(j.Status.AttemptAt), StartedAt: timeOf(j.Status.StartedAt), FinishedAt: timeOf(j.Status.FinishedAt), Attempts: j.Status.Attempts,
		Preemptions: j.Status.Preemptions, Ranks: j.Status.Ranks, Partition: j.Spec.Partition, CrossCluster: j.Spec.AllowCrossCluster,
	}
	if v.Phase == "" {
		v.Phase = devpodv1alpha1.JobQueued
	}
	v.CanManage = v.Mine || admin
	for i := range j.Spec.Roles {
		r := &j.Spec.Roles[i]
		rv := jobRoleView{Name: r.Name, Replicas: r.Replicas, Master: r.Master, GPUs: r.GPUs, CPUs: float64(r.CPUs.MilliValue()) / 1000}
		if cs := r.Template.Spec.Containers; len(cs) > 0 {
			rv.Image = cs[0].Image
			if v.CanManage {
				if rv.Command = r.Command; rv.Command == "" {
					rv.Command = strings.Join(append(append([]string{}, cs[0].Command...), cs[0].Args...), " ")
				}
			}
		}
		v.Roles = append(v.Roles, rv)
	}
	if v.CanManage {
		v.Command, v.Args, v.Workdir = j.Spec.Command, j.Spec.Args, j.Spec.Workdir
		src := j.Spec.Source
		v.Source = &src
	} else {
		// others see where it runs, if they may know of the machine — not
		// what it keeps there (a copy: the job's own ranks are the cache's)
		v.Ranks = slices.Clone(v.Ranks)
		for i := range v.Ranks {
			r := &v.Ranks[i]
			r.Log = ""
			if c := r.Cluster; r.Node != "" && sees != nil && !sees(cmp.Or(c, jobCluster(j)), r.Node) {
				r.Node = ""
			}
		}
		v.Detail = othersDetail(v.Detail)
	}
	return v
}

// jobEnded: the job has ended, one way or another.
func jobEnded(p devpodv1alpha1.JobPhase) bool {
	switch p {
	case devpodv1alpha1.JobSucceeded, devpodv1alpha1.JobFailed, devpodv1alpha1.JobTimedOut, devpodv1alpha1.JobCancelled:
		return true
	}
	return false
}

// queueOK: the queue is on, and ctx's cluster takes jobs.
func (s *Server) queueOK(ctx context.Context, w http.ResponseWriter) bool {
	if s.Queue == nil {
		s.writeErr(w, http.StatusNotFound, "QUEUE_OFF", "the queue is not on in this console", nil)
		return false
	}
	if !s.takesJobs(ctx, s.resCluster(ctx)) {
		s.writeErr(w, http.StatusNotFound, "QUEUE_OFF", "this cluster takes no jobs (its controller does not run them)", nil)
		return false
	}
	return true
}

// takesJobs: cluster runs job ranks — its agent says "jobs"; in a console
// of one cluster, always.
func (s *Server) takesJobs(ctx context.Context, cluster string) bool {
	jobs, _ := s.controllerSays(ctx, cluster)
	return jobs
}

// controllerSays: what cluster's controller says it can do — run job
// ranks (and the cluster was given jobs) — and where owners' homes are
// shared ("" not). A console of several clusters hears it from their
// agents; a console of one reads its controller's word itself.
func (s *Server) controllerSays(ctx context.Context, cluster string) (jobs bool, sharedHomes string) {
	caps, homes := s.controllerCaps(ctx, cluster)
	return slices.Contains(caps, agent.CapJobs), homes
}

// localControllerWord: this cluster's controller's devpod-controller
// ConfigMap (nil: none), read at most every 10 s.
func (s *Server) localControllerWord(ctx context.Context) *corev1.ConfigMap {
	s.ctrlWordMu.Lock()
	defer s.ctrlWordMu.Unlock()
	if time.Since(s.ctrlWordAt) < 10*time.Second {
		return s.ctrlWord
	}
	var cm corev1.ConfigMap
	s.ctrlWord, s.ctrlWordAt = nil, time.Now()
	if err := s.Reader.Get(ctx, types.NamespacedName{Namespace: s.NS, Name: devpodv1alpha1.ControllerFeaturesConfigMap}, &cm); err == nil {
		s.ctrlWord = &cm
	} else if !apierrors.IsNotFound(err) {
		slog.Warn("controller_word", "err", err)
	}
	return s.ctrlWord
}

// sharedDir: dir is on storage every machine has — under owner's shared
// home (sharedHomes/<owner>), or under a mount of the ranks' container
// of a volume that is not the Pod's own (a host directory, NFS, a
// claim, CephFS, GlusterFS, CSI).
func sharedDir(dir, owner, sharedHomes string, spec *corev1.PodSpec) bool {
	under := func(root string) bool {
		root = strings.TrimRight(root, "/")
		return root != "" && (dir == root || strings.HasPrefix(dir, root+"/"))
	}
	if sharedHomes != "" && under(path.Join(sharedHomes, owner)) {
		return true
	}
	if len(spec.Containers) == 0 {
		return false
	}
	vols := map[string]corev1.Volume{}
	for _, v := range spec.Volumes {
		vols[v.Name] = v
	}
	for _, m := range spec.Containers[0].VolumeMounts {
		v, ok := vols[m.Name]
		if !ok {
			continue
		}
		if (v.HostPath != nil || v.NFS != nil || v.PersistentVolumeClaim != nil || v.CephFS != nil || v.Glusterfs != nil || v.CSI != nil) && under(m.MountPath) {
			return true
		}
	}
	return false
}

func validTitle(t string) (string, error) {
	t = strings.TrimSpace(t)
	if utf8.RuneCountInString(t) > 63 {
		return "", fmt.Errorf("the title is longer than 63 characters")
	}
	if strings.IndexFunc(t, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("the title is one line, without control characters")
	}
	return t, nil
}

// resolveTemplate: the Pod a job's ranks are made from — a DevPod of the
// caller's (any, for an admin), or a config rendered with its variables
// — and the DevPod shell that goes with it. Machine pins and the
// console's allow-list go (the scheduler places ranks); a source with
// its own disk is refused (ranks run on the shared home).
func (s *Server) resolveTemplate(ctx context.Context, sess Session, from devpodv1alpha1.JobSource) (tmpl devpodv1alpha1.PodWorkloadSpec, shell, home, clusterEnv string, apiErr *serverErr) {
	var src *devpodv1alpha1.DevPod
	switch {
	case from.DevPod != "" && from.Config != "":
		return devpodv1alpha1.PodWorkloadSpec{}, "", "", "", badRequest("a job comes from a DevPod or from a config, not both")
	case from.DevPod != "":
		var dp devpodv1alpha1.DevPod
		err := s.kc(ctx).Client.Get(ctx, types.NamespacedName{Namespace: s.NS, Name: from.DevPod}, &dp)
		if apierrors.IsNotFound(err) && !strings.HasPrefix(from.DevPod, sess.User+"-") {
			err = s.kc(ctx).Client.Get(ctx, types.NamespacedName{Namespace: s.NS, Name: sess.User + "-" + from.DevPod}, &dp)
		}
		if err != nil {
			return devpodv1alpha1.PodWorkloadSpec{}, "", "", "", &serverErr{http.StatusNotFound, "NOT_FOUND", fmt.Sprintf("no DevPod %q", from.DevPod), nil}
		}
		if dp.Spec.Owner != sess.User && !sess.Admin {
			return devpodv1alpha1.PodWorkloadSpec{}, "", "", "", &serverErr{http.StatusForbidden, "FORBIDDEN", "a job is made from a DevPod of your own", nil}
		}
		src = &dp
	case from.Config != "":
		c, apiErr := s.visibleConfig(ctx, sess, from.Config)
		if apiErr != nil {
			return devpodv1alpha1.PodWorkloadSpec{}, "", "", "", apiErr
		}
		vars := map[string]string{}
		for k, v := range from.Vars {
			vars[k] = v
		}
		for k, v := range map[string]string{configvars.Owner: sess.User, configvars.Name: sess.User + "-job", configvars.Index: "0", configvars.Count: "1", configvars.Leader: "", configvars.Node: "job"} {
			if configvars.Uses(c.Spec.Content, k) {
				vars[k] = v
			}
		}
		text, err := configvars.Render(c.Spec.Content, vars)
		if err != nil {
			return devpodv1alpha1.PodWorkloadSpec{}, "", "", "", &serverErr{http.StatusBadRequest, "BAD_VARIABLES", err.Error(), nil}
		}
		dp, apiErr := s.buildDevPod(sess, CreateRequest{YAML: text})
		if apiErr != nil {
			return devpodv1alpha1.PodWorkloadSpec{}, "", "", "", apiErr
		}
		src = dp
	default:
		return devpodv1alpha1.PodWorkloadSpec{}, "", "", "", badRequest("say where the ranks come from: a DevPod (from.devpod) or a config (from.config)")
	}
	if src.Spec.Pod == nil {
		return devpodv1alpha1.PodWorkloadSpec{}, "", "", "", badRequest("a job's ranks are Pods: %s is a VM", src.Name)
	}
	if len(src.Spec.Pod.Spec.Containers) == 0 {
		return devpodv1alpha1.PodWorkloadSpec{}, "", "", "", badRequest("%s has no container to run the job in", src.Name)
	}
	// the ranks are the console's writing of what the submitter wrote:
	// the same guards as a DevPod of theirs (no Secrets, no service
	// account, no admin's annotations)
	if apiErr := s.checkWriting(sess, src); apiErr != nil {
		return devpodv1alpha1.PodWorkloadSpec{}, "", "", "", apiErr
	}
	if src.Spec.Persistence != nil {
		return devpodv1alpha1.PodWorkloadSpec{}, "", "", "", badRequest("a job runs on the shared home: %s has a disk of its own (spec.persistence)", src.Name)
	}
	tmp := src.DeepCopy()
	access.SetAllowed(tmp, nil) // the console's allow-list
	delete(tmp.Spec.Pod.Spec.NodeSelector, hostnameLabel)
	tmp.Spec.Pod.Spec.NodeName = ""
	// what the console put into it of its own cluster is not the job's:
	// its ranks get the environment of the cluster they run in
	dropClusterEnv(&tmp.Spec.Pod.Spec, putOf(src))
	return *tmp.Spec.Pod, src.Spec.Shell, src.Spec.Home, src.Spec.ClusterEnv, nil
}

// applyPrivileges asks of the host what p says, over the template's.
func applyPrivileges(spec *corev1.PodSpec, p *JobPrivileges) {
	if p == nil {
		return
	}
	if p.HostNetwork != nil {
		spec.HostNetwork = *p.HostNetwork
	}
	if p.HostPID != nil {
		spec.HostPID = *p.HostPID
	}
	if p.HostIPC != nil {
		spec.HostIPC = *p.HostIPC
	}
	c := &spec.Containers[0]
	if p.Privileged != nil || len(p.CapAdd) > 0 {
		if c.SecurityContext == nil {
			c.SecurityContext = &corev1.SecurityContext{}
		}
	}
	if p.Privileged != nil {
		c.SecurityContext.Privileged = p.Privileged
	}
	if len(p.CapAdd) > 0 {
		if c.SecurityContext.Capabilities == nil {
			c.SecurityContext.Capabilities = &corev1.Capabilities{}
		}
		for _, cap := range p.CapAdd {
			c.SecurityContext.Capabilities.Add = append(c.SecurityContext.Capabilities.Add, corev1.Capability(cap))
		}
	}
}

// jobMachines: the reservable machines of ctx's cluster (the queue's)
// the access rules let owner run a rank with needs on; and how many of
// them the rules let owner use at all.
// why: what refused the first of those usable that the ranks may not run on.
func (s *Server) jobMachines(ctx context.Context, owner string, needs access.Needs) (ok []corev1.Node, usable int, why *access.Refusal, err error) {
	var nodes corev1.NodeList
	if err := s.kc(ctx).Client.List(ctx, &nodes); err != nil {
		return nil, 0, nil, err
	}
	cluster := s.resCluster(ctx)
	oa, err := s.ownerAccess(ctx, owner) // read once for every machine
	if err != nil {
		return nil, 0, nil, err
	}
	for i := range nodes.Items {
		n := &nodes.Items[i]
		if n.Labels[devpodv1alpha1.ReservableNodeLabel] != "true" {
			continue
		}
		d, admin := oa.decide(cluster, access.Node{Name: n.Name, Labels: n.Labels})
		if !admin && (!d.Allow || d.ReadOnly) {
			continue // not theirs to use (denied, or to see only)
		}
		usable++
		if admin {
			ok = append(ok, *n)
		} else if r := d.Admits(needs); r == nil {
			ok = append(ok, *n)
		} else if why == nil {
			why = r
		}
	}
	return ok, usable, why, nil
}

// newJobID: a free job id — five letters and digits, a letter first.
func (s *Server) newJobID(ctx context.Context) (string, error) {
	for range 20 {
		id := randSuffix(5)
		if id[0] < 'a' || id[0] > 'z' {
			continue
		}
		var j devpodv1alpha1.Job
		if err := s.Reader.Get(ctx, types.NamespacedName{Name: id}, &j); apierrors.IsNotFound(err) {
			return id, nil
		}
	}
	return "", fmt.Errorf("no free job id")
}

// handleSubmitJob serves POST /api/jobs (the request's cluster).
func (s *Server) handleSubmitJob(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if !s.queueOK(ctx, w) {
		return
	}
	var req JobRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "malformed request body: "+err.Error(), nil)
		return
	}
	job, apiErr := s.buildJob(ctx, sess, req)
	if apiErr == nil {
		apiErr = s.controllerTooOldErr(ctx, jobClustersOf(job, s.partitionClusters(ctx)), jobSpecs(job)...)
	}
	if apiErr != nil {
		s.writeServerErr(w, apiErr)
		return
	}
	warnings := s.workdirWarnings(ctx, job)
	if req.DryRun {
		est := s.estimate(ctx, job)
		if len(warnings) > 0 {
			est["warnings"] = warnings
		}
		s.writeJSON(w, http.StatusOK, est)
		return
	}
	if apiErr := s.createJob(ctx, job); apiErr != nil {
		s.writeServerErr(w, apiErr)
		return
	}
	s.recordJob(ctx, eventFrom(r, sess), job, "submit", jobSummary(job))
	v := viewOfJob(job, sess.User, sess.Admin, nil)
	v.Cluster = s.clusterLabel(s.kc(ctx))
	v.Warnings = warnings
	s.writeJSON(w, http.StatusCreated, v)
}

// workdirWarnings: what to tell the submitter of where job runs — a
// working directory the machines may not share (its ranks, on other
// machines than the DevPod's, may not find it). Said, never refused: the
// submitter knows their storage.
func (s *Server) workdirWarnings(ctx context.Context, job *devpodv1alpha1.Job) []string {
	wd, owner := job.Spec.Workdir, job.Spec.Owner
	if wd == "" {
		return nil
	}
	_, homes := s.controllerSays(ctx, s.resCluster(ctx))
	if sharedDir(path.Clean(wd), owner, homes, &job.Spec.Template.Spec) {
		return nil
	}
	where := "this cluster's homes are not shared: a shared volume of the DevPod (a host directory, NFS, a claim) is"
	if homes != "" {
		where = fmt.Sprintf("%s (your shared home) or a shared volume of the DevPod is", path.Join(homes, owner))
	}
	return []string{fmt.Sprintf("the job runs in %s, which the machines may not share: its ranks, on other machines than the DevPod's, may not find it there — %s", wd, where)}
}

// buildJob checks a request and makes the job it asks for (not yet kept).
func (s *Server) buildJob(ctx context.Context, sess Session, req JobRequest) (*devpodv1alpha1.Job, *serverErr) {
	if req.tmpl == nil {
		// several documents (a config of roles, or YAML given): a job of roles
		docs, apiErr := s.rolesDocs(ctx, sess, req)
		if apiErr != nil {
			return nil, apiErr
		}
		if docs != nil {
			return s.buildRolesJob(ctx, sess, req, docs)
		}
		if len(req.RoleCommands) > 0 {
			return nil, badRequest("roleCommands are for a job of roles (a config of several documents, or yaml)")
		}
	}
	title, err := validTitle(req.Title)
	if err != nil {
		return nil, badRequest("%s", err.Error())
	}
	command := req.Command
	if req.Script != "" {
		if command != "" {
			return nil, badRequest("a command or a script, not both")
		}
		command = req.Script
	}
	switch {
	case strings.TrimSpace(command) == "":
		return nil, badRequest("say what to run (command or script)")
	case len(command) > 65536:
		return nil, badRequest("the command is longer than 64 KiB")
	case req.GPUs < 0:
		return nil, badRequest("gpus must be 0 or more")
	case req.CPUs != nil && !(*req.CPUs > 0):
		return nil, badRequest("cpus must be more than 0")
	}
	nodes, tasks, per, shapeErr := jobShape(req.Nodes, req.Tasks, req.TasksPerNode)
	if shapeErr != nil {
		return nil, shapeErr
	}
	model := strings.TrimSpace(req.GPUModel)
	switch {
	case len(model) > 63:
		return nil, badRequest("a GPU model is at most 63 characters")
	case model != "" && req.GPUs == 0:
		return nil, badRequest("a GPU model is for ranks that take cards (gpus)")
	}
	// a partition: its clusters (those the caller is shown)
	var members []string
	if req.Partition != "" {
		shown := s.clusterGate(ctx, sess)
		for _, c := range s.partitionClusters(ctx)[req.Partition] {
			if shown(c) {
				members = append(members, c)
			}
		}
		if len(members) == 0 {
			return nil, badRequest("no partition %q here", req.Partition)
		}
	}
	if req.AllowCrossCluster && req.Partition == "" {
		return nil, badRequest("crossing clusters is within a partition: say one (-p)")
	}
	limit := s.Queue.DefaultTimeLimit
	if req.TimeLimitSeconds < 0 {
		return nil, badRequest("the time limit must be more than 0")
	}
	if req.TimeLimitSeconds > 0 {
		limit = time.Duration(req.TimeLimitSeconds) * time.Second
	}
	cluster := s.resCluster(ctx)
	judged := []string{cluster} // where its limits are judged: its cluster, or each of its partition's
	if req.Partition != "" {
		judged = members
	}
	for _, c := range judged {
		if max := s.maxTimeLimit(ctx, c); limit > max {
			return nil, badRequest("a job runs at most %s in %s", max, c)
		}
	}
	_, groups, err := s.accessFor(ctx, sess.User)
	if err != nil {
		return nil, &serverErr{http.StatusInternalServerError, "INTERNAL", err.Error(), nil}
	}
	for _, c := range judged {
		priorityCap, unlimited, err := s.priorityCap(ctx, sess.User, groups, c)
		if err != nil {
			return nil, &serverErr{http.StatusInternalServerError, "INTERNAL", err.Error(), nil}
		}
		if !unlimited && req.Priority > priorityCap {
			return nil, &serverErr{http.StatusForbidden, "PRIORITY_TOO_HIGH", fmt.Sprintf("you may give at most priority %d here", priorityCap), map[string]any{"max": priorityCap}}
		}
	}
	var tmpl devpodv1alpha1.PodWorkloadSpec
	var shell, home, clusterEnv string
	if req.tmpl != nil {
		tmpl, shell, home = *req.tmpl.DeepCopy(), req.shell, req.home // its home too: a judge of where it may run needs it
	} else {
		var apiErr *serverErr
		if tmpl, shell, home, clusterEnv, apiErr = s.resolveTemplate(ctx, sess, req.From); apiErr != nil {
			return nil, apiErr
		}
	}
	switch req.ClusterEnv {
	case "":
	case devpodv1alpha1.ClusterEnvNone:
		clusterEnv = req.ClusterEnv
	default:
		return nil, badRequest("clusterEnv is \"none\" or absent")
	}
	// submitted from a DevPod, its shell's environment comes along: what
	// that shell has only of its own cluster stays behind
	if cl, _, ok := strings.Cut(sess.Origin, "/"); ok && len(req.Env) > 0 {
		req.Env = notOfCluster(req.Env, s.clusterEnvOf(ctx, cl))
	}
	applyPrivileges(&tmpl.Spec, req.Privileges)
	if req.AllowCrossCluster && !tmpl.Spec.HostNetwork {
		return nil, badRequest("ranks in other clusters reach rank 0 at its machine's address: crossing clusters needs the host network (--host-network)")
	}
	owner := sess.User
	// where the ranks run (whether the machines share it is the
	// submitter's to judge: workdirWarnings says, nothing refuses)
	if wd := req.Workdir; wd != "" && !path.IsAbs(wd) {
		return nil, badRequest("the working directory is a full path (it is %q)", wd)
	}
	if a := req.Attach; a != "" && a != "stdin" && a != "tty" {
		return nil, badRequest("attach is stdin or tty (it is %q)", a)
	}
	// where it could run: its cluster — or, of a partition, any of its
	// clusters (each judged as one; the cores the least share among those
	// that could hold it)
	var cpuMilli int64
	req.home = home
	if req.Partition == "" {
		m, apiErr := s.fitIn(ctx, owner, &tmpl, req, nodes, tasks, per, model, nil)
		if apiErr != nil {
			return nil, apiErr
		}
		cpuMilli = m
	} else {
		var why []string
		var total *fitTotal // crossing clusters: what they hold between them
		if req.AllowCrossCluster {
			total = &fitTotal{}
		}
		for _, c := range members {
			cctx := s.inCluster(ctx, c)
			if cctx == nil {
				why = append(why, c+": away")
				continue
			}
			if !s.takesJobs(cctx, c) {
				why = append(why, c+": takes no jobs")
				continue
			}
			m, apiErr := s.fitIn(cctx, owner, &tmpl, req, nodes, tasks, per, model, total)
			if apiErr != nil {
				why = append(why, c+": "+apiErr.Message)
				continue
			}
			if cpuMilli == 0 || m < cpuMilli {
				cpuMilli = m
			}
		}
		if total != nil && cpuMilli > 0 && ((nodes > 0 && total.machines < int(nodes)) || (nodes == 0 && total.ranks < int64(tasks))) {
			why = append(why, fmt.Sprintf("between them %d machine(s), %d rank(s) could ever hold its ranks", total.machines, total.ranks))
			cpuMilli = 0
		}
		if cpuMilli == 0 {
			return nil, &serverErr{http.StatusConflict, "NO_MACHINE", fmt.Sprintf("no cluster of partition %s could ever hold it — %s", req.Partition, strings.Join(why, "; ")), nil}
		}
	}
	if len(rankName(owner, "xxxxx", max(tasks, nodes)-1)) > MaxDevPodNameLen {
		return nil, badRequest("the user name is too long for job DevPod names (%s-<job>-<rank>: at most %d characters)", owner, MaxDevPodNameLen)
	}
	// the environment it takes along (a submitting shell's, often): bounded
	size := 0
	for k, v := range req.Env {
		size += len(k) + len(v)
	}
	if len(req.Env) > maxJobEnvVars || size > maxJobEnvBytes {
		return nil, badRequest("the job's environment is %d variables, %d bytes: at most %d variables, %d bytes (submit with --export NONE and give what it needs with --env)",
			len(req.Env), size, maxJobEnvVars, maxJobEnvBytes)
	}
	env := make([]corev1.EnvVar, 0, len(req.Env))
	for k, v := range req.Env {
		env = append(env, corev1.EnvVar{Name: k, Value: v})
	}
	sort.Slice(env, func(i, j int) bool { return env[i].Name < env[j].Name })
	job := &devpodv1alpha1.Job{
		Spec: devpodv1alpha1.JobSpec{
			Cluster: cluster, Partition: req.Partition, AllowCrossCluster: req.AllowCrossCluster,
			Owner: owner, Title: title, Source: req.From, Template: tmpl, Shell: shell, Home: home, ClusterEnv: clusterEnv, Attach: req.Attach,
			Command: command, Args: req.Args, Workdir: req.Workdir, Env: env, Nodes: nodes, Tasks: tasks, TasksPerNode: per, GPUsPerNode: req.GPUs, GPUModel: model,
			CPUsPerNode: *resource.NewMilliQuantity(cpuMilli, resource.DecimalSI), TimeLimit: metav1.Duration{Duration: limit},
			Priority: req.Priority, Preemptible: req.Preemptible, Keep: req.Keep, Requeue: req.Requeue,
		},
	}
	if req.Partition != "" {
		job.Spec.Cluster = "" // where it runs is its start's (status.cluster)
		// its owner's quota: in one of its clusters at least
		var last *serverErr
		for _, c := range members {
			if cctx := s.inCluster(ctx, c); cctx != nil {
				if last = s.jobQuota(cctx, job); last == nil {
					return job, nil
				}
			}
		}
		if last != nil {
			return nil, last
		}
		return job, nil
	}
	if apiErr := s.jobQuota(ctx, job); apiErr != nil {
		return nil, apiErr
	}
	return job, nil
}

// jobQuota: the job's ranks fit its owner's quota when nothing else of
// theirs runs (more than that, it waits in the queue).
func (s *Server) jobQuota(ctx context.Context, job *devpodv1alpha1.Job) *serverErr {
	if s.ownerIsAdmin(ctx, job.Spec.Owner) {
		return nil
	}
	if qErr := s.ranksWithinQuota(s.quotaOf(ctx, s.kc(ctx), job.Spec.Owner), nil, job); qErr != nil {
		return &serverErr{http.StatusConflict, "QUOTA_EXCEEDED", "the job's ranks together are over your quota: " + qErr.Error(), qErr.Violations}
	}
	return nil
}

// createJob keeps job, Queued.
func (s *Server) createJob(ctx context.Context, job *devpodv1alpha1.Job) *serverErr {
	if apiErr := s.jobCountErr(ctx, job.Spec.Owner, job.Spec.Cluster); apiErr != nil {
		return apiErr
	}
	id, err := s.newJobID(ctx)
	if err != nil {
		return &serverErr{http.StatusInternalServerError, "INTERNAL", err.Error(), nil}
	}
	job.Name = id
	// made with a token with rules: it stays inside them
	if ids := boundIDs(ctx, job.Spec.Owner); len(ids) > 0 {
		if job.Annotations == nil {
			job.Annotations = map[string]string{}
		}
		job.Annotations[devpodv1alpha1.BoundTokenAnnotation] = ids[0]
	}
	if err := s.Client.Create(ctx, job); err != nil {
		return &serverErr{http.StatusBadRequest, "BAD_REQUEST", rejected("submit the job", err), nil}
	}
	job.Status.Phase = devpodv1alpha1.JobQueued
	if err := s.Client.Status().Update(ctx, job); err != nil {
		return &serverErr{http.StatusInternalServerError, "INTERNAL", err.Error(), nil}
	}
	return nil
}

// jobCountErr: owner may not have another job in cluster — they have as
// many waiting or running there as they may (jobCap; nil: they may). Two
// submitted at once may both pass: the cap is a guard, not an account.
func (s *Server) jobCountErr(ctx context.Context, owner, cluster string) *serverErr {
	if s.Queue == nil {
		return nil
	}
	_, groups, err := s.accessFor(ctx, owner)
	if err != nil {
		return &serverErr{http.StatusInternalServerError, "INTERNAL", err.Error(), nil}
	}
	max, err := s.jobCap(ctx, owner, groups, cluster)
	if err != nil {
		return &serverErr{http.StatusInternalServerError, "INTERNAL", err.Error(), nil}
	}
	if max <= 0 {
		return nil
	}
	var all devpodv1alpha1.JobList
	if err := s.Reader.List(ctx, &all); err != nil {
		return &serverErr{http.StatusInternalServerError, "INTERNAL", err.Error(), nil}
	}
	n := 0
	for i := range all.Items {
		if j := &all.Items[i]; j.Spec.Owner == owner && j.Spec.Cluster == cluster && !jobEnded(j.Status.Phase) && j.DeletionTimestamp == nil {
			n++
		}
	}
	if n >= max {
		return &serverErr{http.StatusTooManyRequests, "JOB_LIMIT",
			fmt.Sprintf("you have %d jobs waiting or running here, and may have at most %d: wait for one to end, or cancel one", n, max),
			map[string]any{"jobs": n, "max": max}}
	}
	return nil
}

// estimate: where job would stand if submitted now (a dry run) — the
// planner run over its cluster's queue with it in; of a partition, over
// each of its clusters', the soonest start said (and where).
func (s *Server) estimate(ctx context.Context, job *devpodv1alpha1.Job) map[string]any {
	if job.Spec.Partition == "" {
		return s.estimateIn(ctx, job)
	}
	var best map[string]any
	for _, c := range s.judgedIn(ctx, job) {
		probe := job.DeepCopy()
		probe.Spec.Cluster, probe.Spec.Partition = c, ""
		e := s.estimateIn(s.inCluster(ctx, c), probe)
		e["cluster"] = c
		if best == nil || sooner(e, best) {
			best = e
		}
	}
	if best == nil {
		return map[string]any{"cpus": float64(job.Spec.CPUsPerNode.MilliValue()) / 1000}
	}
	return best
}

// sooner: whether estimate a says a sooner start than b — at once, else
// the earlier time said, else the nearer place in line.
func sooner(a, b map[string]any) bool {
	if a["startsNow"] == true || b["startsNow"] == true {
		return a["startsNow"] == true && b["startsNow"] != true
	}
	ta, aok := a["expectedStart"].(time.Time)
	tb, bok := b["expectedStart"].(time.Time)
	if aok != bok {
		return aok
	}
	if aok && !ta.Equal(tb) {
		return ta.Before(tb)
	}
	pa, _ := a["position"].(int32)
	pb, _ := b["position"].(int32)
	return pa < pb
}

// judgedIn: the clusters j's limits are judged in — its own, or each of
// its partition's here (none: all away).
func (s *Server) judgedIn(ctx context.Context, j *devpodv1alpha1.Job) []string {
	if j.Spec.Partition == "" {
		if s.inCluster(ctx, j.Spec.Cluster) == nil {
			return nil
		}
		return []string{j.Spec.Cluster}
	}
	var out []string
	for _, c := range s.partitionClusters(ctx)[j.Spec.Partition] {
		if s.inCluster(ctx, c) != nil {
			out = append(out, c)
		}
	}
	return out
}

// estimateIn: estimate in job's cluster (ctx in it).
func (s *Server) estimateIn(ctx context.Context, job *devpodv1alpha1.Job) map[string]any {
	out := map[string]any{"cpus": float64(job.Spec.CPUsPerNode.MilliValue()) / 1000}
	var all devpodv1alpha1.JobList
	if err := s.Reader.List(ctx, &all); err != nil {
		return out
	}
	var active, queued []*devpodv1alpha1.Job
	for i := range all.Items {
		o := &all.Items[i]
		switch {
		case o.DeletionTimestamp != nil || jobEnded(o.Status.Phase):
		case o.Status.Phase == devpodv1alpha1.JobStarting || o.Status.Phase == devpodv1alpha1.JobRunning:
			if jobIn(o, job.Spec.Cluster) {
				active = append(active, o)
			}
		case jobCluster(o) != job.Spec.Cluster:
		case o.Spec.Held: // out of the order while held
		default:
			queued = append(queued, o)
		}
	}
	now := s.Queue.now()
	probe := job.DeepCopy()
	probe.Name, probe.CreationTimestamp = "(new)", metav1.NewTime(now)
	entries := make([]qEntry, 0, len(queued)+1)
	for _, j := range append(queued, probe) {
		entries = append(entries, jobEntry(j))
	}
	// and the DevPods waiting in line there, as a round would see them
	kc := s.kc(ctx)
	var dps devpodv1alpha1.DevPodList
	if err := kc.Client.List(ctx, &dps, client.InNamespace(s.NS)); err == nil {
		for i := range dps.Items {
			dp := &dps.Items[i]
			since, inLine := queuedAt(dp)
			if !inLine || dp.Spec.Running || dp.DeletionTimestamp != nil || dp.Spec.Pod == nil {
				continue
			}
			if e, ok := s.lineEntry(ctx, kc, dp, since, now); ok {
				entries = append(entries, e)
			}
		}
	}
	v, _, err := s.queueViewFor(ctx, kc, active, entries, now)
	if err != nil {
		return out
	}
	plan := planQueue(v)
	for _, st := range plan.Starts {
		if st.Entry.Key == probe.Name {
			out["position"], out["startsNow"] = 0, true
			return out
		}
	}
	if w, ok := plan.Waits[probe.Name]; ok {
		out["position"], out["reason"], out["detail"] = w.Position, w.Reason, w.Detail
		if w.Expected != nil {
			out["expectedStart"] = w.Expected.UTC()
		}
	}
	return out
}

// handleListJobs serves GET /api/jobs[?mine=1][&ended=1]: the queues of
// the clusters the caller may see (ended jobs only when asked).
func (s *Server) handleListJobs(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	if s.Queue == nil {
		s.writeErr(w, http.StatusNotFound, "QUEUE_OFF", "the queue is not on in this console", nil)
		return
	}
	if s.topicSeen != nil {
		s.topicSeen(r.Header.Get(topicHeader))
	}
	if jobListAsked(r) {
		s.listJobsFiltered(w, r, sess)
		return
	}
	sees := s.nodeSight(r.Context(), sess)
	q := r.URL.Query()
	mine, ended := q.Get("mine") == "1" || q.Get("mine") == "true", q.Get("ended") == "1" || q.Get("ended") == "true"
	var all devpodv1alpha1.JobList
	if err := s.Reader.List(r.Context(), &all); err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	shown := s.clusterGate(r.Context(), sess)
	partitions := s.partitionClusters(r.Context())
	items := []jobView{}
	listed := map[string]bool{}
	for _, cc := range s.ks(r) {
		cluster := s.resCluster(s.in(r.Context(), cc))
		for i := range all.Items {
			j := &all.Items[i]
			// where it runs; of a partition, not started: in the first of its
			// clusters listed
			unplaced := jobCluster(j) == "" && j.Spec.Partition != ""
			if (jobCluster(j) != cluster && (!unplaced || !slices.Contains(partitions[j.Spec.Partition], cluster))) || listed[j.Name] || j.DeletionTimestamp != nil {
				continue
			}
			v := viewOfJob(j, sess.User, sess.Admin, sees)
			if (mine && !v.Mine) || (!v.CanManage && !shown(cc.Name)) || jobEnded(v.Phase) != ended {
				continue
			}
			if !unplaced {
				v.Cluster = s.clusterLabel(cc)
			}
			listed[j.Name] = true
			items = append(items, v)
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Submitted.Before(items[j].Submitted) })
	devpods := []queuedDevPodView{}
	next := ""
	if !ended {
		devpods = s.queuedDevPods(r, sess, mine, shown)
	} else if s.Audit != nil && s.Audit.Store != nil {
		// and those kept, the last to end first, page by page (the ones
		// still in the cluster on the first page)
		cursor := q.Get("cursor")
		if cursor != "" {
			items = items[:0]
		}
		f := store.JobFilter{Cursor: cursor, Limit: queryLimit(r), Clusters: s.tokenOnly(r.Context(), nil)}
		if mine {
			f.Owner = sess.User
		}
		rows, n, err := s.Audit.Store.SearchJobs(r.Context(), f)
		if err != nil {
			s.auditStoreErr(w, err)
			return
		}
		next = n
		seen := map[string]bool{}
		for _, it := range items {
			seen[it.ID] = true
		}
		for i := range rows {
			if seen[rows[i].ID] {
				continue
			}
			j, err := jobOfRow(&rows[i])
			if err != nil {
				continue
			}
			v := viewOfJob(j, sess.User, sess.Admin, sees)
			if (mine && !v.Mine) || (!v.CanManage && !slices.ContainsFunc(jobClustersOf(j, partitions), shown)) {
				continue
			}
			v.Cluster = jobCluster(j)
			items = append(items, v)
		}
		sort.SliceStable(items, func(i, j int) bool { return finishedOf(items[i]).After(finishedOf(items[j])) })
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"items": items, "devpods": devpods, "next": next})
}

// finishedOf: when a job's view says it ended (its submission, if not).
func finishedOf(v jobView) time.Time {
	if v.FinishedAt != nil {
		return *v.FinishedAt
	}
	return v.Submitted
}

// queuedDevPodView is a DevPod waiting in the queue's line as the queue
// list shows it; its name only to its owner and admins.
type queuedDevPodView struct {
	Name          string            `json:"name,omitempty"`
	Cluster       string            `json:"cluster,omitempty"`
	Owner         string            `json:"owner"`
	Mine          bool              `json:"mine"`
	Priority      int32             `json:"priority"`
	Position      int32             `json:"position,omitempty"`
	Reason        string            `json:"reason,omitempty"`
	Detail        map[string]string `json:"detail,omitempty"`
	ExpectedStart *time.Time        `json:"expectedStart,omitempty"`
	QueuedAt      time.Time         `json:"queuedAt"`
	GPUs          int64             `json:"gpus"`
	CPUs          float64           `json:"cpus"`
	Node          string            `json:"node,omitempty"` // the machine its user pinned it to
}

// queuedDevPods: the DevPods waiting in line in the clusters sess may see
// (mine: theirs only), by place.
func (s *Server) queuedDevPods(r *http.Request, sess Session, mine bool, shown func(string) bool) []queuedDevPodView {
	out := []queuedDevPodView{}
	sees := s.nodeSight(r.Context(), sess)
	for _, cc := range s.ks(r) {
		var dps devpodv1alpha1.DevPodList
		if err := cc.Client.List(r.Context(), &dps, client.InNamespace(s.NS)); err != nil {
			continue
		}
		for i := range dps.Items {
			dp := &dps.Items[i]
			since, inLine := queuedAt(dp)
			if !inLine || dp.Spec.Running || dp.DeletionTimestamp != nil {
				continue
			}
			own := dp.Spec.Owner == sess.User
			if (mine && !own) || (!own && !sess.Admin && !shown(cc.Name)) {
				continue
			}
			st := queueStateOf(dp)
			v := queuedDevPodView{Cluster: s.clusterLabel(cc), Owner: dp.Spec.Owner, Mine: own, Priority: queuePriority(dp),
				Position: st.Position, Reason: st.Reason, Detail: st.Detail, ExpectedStart: timeUTC(st.Expected), QueuedAt: since.UTC()}
			if own || sess.Admin {
				v.Name = dp.Name
			} else {
				v.Detail = othersDetail(v.Detail) // counted over its owner's machines
			}
			if dp.Spec.Pod != nil {
				a := askOfPod(&dp.Spec.Pod.Spec)
				v.GPUs, v.CPUs = a.GPU, float64(a.CPU)/1000
			}
			if _, _, auto := autoPin(dp); !auto {
				if n := pinnedNode(dp); own || sess.Admin || (n != "" && sees(cc.Name, n)) {
					v.Node = n
				}
			}
			out = append(out, v)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Position != out[j].Position {
			return out[i].Position != 0 && (out[j].Position == 0 || out[i].Position < out[j].Position)
		}
		return out[i].QueuedAt.Before(out[j].QueuedAt)
	})
	return out
}

// jobFor loads job id for the caller: their own, an admin's, or one of a
// cluster they may see (manage: their own or an admin's only).
func (s *Server) jobFor(w http.ResponseWriter, r *http.Request, sess Session, manage bool) (*devpodv1alpha1.Job, bool) {
	if s.Queue == nil {
		s.writeErr(w, http.StatusNotFound, "QUEUE_OFF", "the queue is not on in this console", nil)
		return nil, false
	}
	j, err := s.jobByID(r.Context(), r.PathValue("id"))
	if err != nil {
		if !apierrors.IsNotFound(err) {
			s.writeErr(w, http.StatusServiceUnavailable, "UNAVAILABLE", "the job cannot be read now: "+err.Error(), nil)
			return nil, false
		}
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "no such job", nil)
		return nil, false
	}
	// a token that names its clusters: a job of none of them is not there
	if !s.reaches(r.Context(), jobClustersOf(j, s.partitionClusters(r.Context()))...) {
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "no such job", nil)
		return nil, false
	}
	own := j.Spec.Owner == sess.User || sess.Admin
	if manage && !own {
		s.writeErr(w, http.StatusForbidden, "FORBIDDEN", "this is someone else's job", nil)
		return nil, false
	}
	if !own && !slices.ContainsFunc(jobClustersOf(j, s.partitionClusters(r.Context())), s.clusterGate(r.Context(), sess)) {
		s.writeErr(w, http.StatusNotFound, "NOT_FOUND", "no such job", nil)
		return nil, false
	}
	return j, true
}

// handleGetJob serves GET /api/jobs/{id}.
func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	j, ok := s.jobFor(w, r, sess, false)
	if !ok {
		return
	}
	v := viewOfJob(j, sess.User, sess.Admin, s.nodeSight(r.Context(), sess))
	v.Cluster = jobCluster(j)
	s.writeJSON(w, http.StatusOK, v)
}

// handleCancelJob serves DELETE /api/jobs/{id}: one waiting ends at once;
// one under way is asked to end (the scheduler stops its ranks).
func (s *Server) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	j, ok := s.jobFor(w, r, sess, true)
	if !ok {
		return
	}
	if e := boundMayChange(sess, j, "change"); e != nil {
		s.writeServerErr(w, e)
		return
	}
	if jobEnded(j.Status.Phase) {
		s.writeErr(w, http.StatusConflict, "JOB_ENDED", "this job has ended already", nil)
		return
	}
	now := metav1.NewTime(time.Now().UTC().Truncate(time.Second))
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur devpodv1alpha1.Job
		if err := s.Reader.Get(r.Context(), types.NamespacedName{Name: j.Name}, &cur); err != nil {
			return err
		}
		if cur.Status.Phase == devpodv1alpha1.JobQueued || cur.Status.Phase == "" {
			cur.Status.Phase, cur.Status.Reason, cur.Status.FinishedAt = devpodv1alpha1.JobCancelled, reasonCancelled, &now
			cur.Status.Position, cur.Status.ExpectedStart = 0, nil
			return s.Client.Status().Update(r.Context(), &cur)
		}
		cur.Spec.Cancelled = &devpodv1alpha1.ReservationCancel{By: sess.User, At: now}
		return s.Client.Update(r.Context(), &cur)
	})
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	s.recordJob(r.Context(), eventFrom(r, sess), j, "cancel", "")
	w.WriteHeader(http.StatusNoContent)
}

// handleResubmitJob serves POST /api/jobs/{id}/resubmit: the same job,
// anew (its owner's cap and the time limits checked again).
func (s *Server) handleResubmitJob(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	j, ok := s.jobFor(w, r, sess, true)
	if !ok {
		return
	}
	if e := boundMayChange(sess, j, "change"); e != nil {
		s.writeServerErr(w, e)
		return
	}
	judged := s.judgedIn(r.Context(), j)
	if len(judged) == 0 {
		s.writeErr(w, http.StatusServiceUnavailable, "CLUSTER_OFFLINE", "the job's cluster is away", nil)
		return
	}
	ctx := s.inCluster(r.Context(), judged[0])
	if !s.queueOK(ctx, w) {
		return
	}
	_, groups, err := s.accessFor(ctx, j.Spec.Owner)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	for _, c := range judged {
		if pc, unlimited, err := s.priorityCap(ctx, j.Spec.Owner, groups, c); err == nil && !unlimited && j.Spec.Priority > pc {
			s.writeErr(w, http.StatusForbidden, "PRIORITY_TOO_HIGH", fmt.Sprintf("its owner may give at most priority %d here now", pc), map[string]any{"max": pc})
			return
		}
		if max := s.maxTimeLimit(ctx, c); j.Spec.TimeLimit.Duration > max {
			s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", fmt.Sprintf("a job runs at most %s here now", max), nil)
			return
		}
	}
	again := &devpodv1alpha1.Job{Spec: *j.Spec.DeepCopy()}
	again.Spec.Cancelled, again.Spec.Held, again.Spec.Attach = nil, false, "" // nobody is attached to it
	if apiErr := s.createJob(ctx, again); apiErr != nil {
		s.writeServerErr(w, apiErr)
		return
	}
	s.recordJob(ctx, eventFrom(r, sess), again, "resubmit", "again of "+j.Name+"; "+jobSummary(again))
	v := viewOfJob(again, sess.User, sess.Admin, nil)
	v.Cluster = again.Spec.Cluster
	s.writeJSON(w, http.StatusCreated, v)
}

// jobPatch: what PATCH /api/jobs/{id} changes.
type jobPatch struct {
	Priority *int32 `json:"priority"`
	Held     *bool  `json:"held"`
}

// errJobEnded, errJobNotWaiting: a change the job, as it is now, does not
// take.
var (
	errJobEnded      = errors.New("this job has ended already")
	errJobNotWaiting = errors.New("only a waiting job is held")
)

// handlePatchJob serves PATCH /api/jobs/{id} {priority?, held?} for its
// owner or an admin: its priority, waiting or running (raised, within its
// owner's cap — an admin's, past it); held back while it waits, or
// released.
func (s *Server) handlePatchJob(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	j, ok := s.jobFor(w, r, sess, true)
	if !ok {
		return
	}
	if e := boundMayChange(sess, j, "change"); e != nil {
		s.writeServerErr(w, e)
		return
	}
	var req jobPatch
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || (req.Priority == nil && req.Held == nil) {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "say a priority, or held", nil)
		return
	}
	if jobEnded(j.Status.Phase) {
		s.writeErr(w, http.StatusConflict, "JOB_ENDED", errJobEnded.Error(), nil)
		return
	}
	judged := s.judgedIn(r.Context(), j)
	if len(judged) == 0 {
		s.writeErr(w, http.StatusServiceUnavailable, "CLUSTER_OFFLINE", "the job's cluster is away", nil)
		return
	}
	ctx := s.inCluster(r.Context(), judged[0])
	if req.Priority != nil {
		for _, c := range judged {
			if apiErr := s.priorityOK(ctx, sess, j.Spec.Owner, c, *req.Priority, j.Spec.Priority); apiErr != nil {
				s.writeServerErr(w, apiErr)
				return
			}
		}
	}
	var before devpodv1alpha1.Job
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur devpodv1alpha1.Job
		if err := s.Reader.Get(r.Context(), types.NamespacedName{Name: j.Name}, &cur); err != nil {
			return err
		}
		if jobEnded(cur.Status.Phase) {
			return errJobEnded
		}
		waiting := cur.Status.Phase == "" || cur.Status.Phase == devpodv1alpha1.JobQueued
		if req.Held != nil && *req.Held && !waiting {
			return errJobNotWaiting
		}
		before = *cur.DeepCopy()
		if req.Priority != nil {
			cur.Spec.Priority = *req.Priority
		}
		if req.Held != nil {
			cur.Spec.Held = *req.Held
		}
		if cur.Spec.Priority != before.Spec.Priority || cur.Spec.Held != before.Spec.Held {
			if err := s.Client.Update(r.Context(), &cur); err != nil {
				return err
			}
		}
		*j = cur
		return nil
	})
	switch {
	case errors.Is(err, errJobEnded):
		s.writeErr(w, http.StatusConflict, "JOB_ENDED", err.Error(), nil)
		return
	case errors.Is(err, errJobNotWaiting):
		s.writeErr(w, http.StatusConflict, "JOB_NOT_WAITING", err.Error()+": this one has started", nil)
		return
	case err != nil:
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	ev := eventFrom(r, sess)
	if j.Spec.Priority != before.Spec.Priority {
		s.recordJob(ctx, ev, j, "priority", fmt.Sprintf("%d→%d", before.Spec.Priority, j.Spec.Priority))
	}
	switch {
	case j.Spec.Held && !before.Spec.Held:
		s.recordJob(ctx, ev, j, "hold", "")
	case !j.Spec.Held && before.Spec.Held:
		s.recordJob(ctx, ev, j, "release", "")
	}
	s.nudgeQueue() // planned anew soon
	v := viewOfJob(j, sess.User, sess.Admin, nil)
	v.Cluster = jobCluster(j)
	s.writeJSON(w, http.StatusOK, v)
}

// priorityOK: may sess give owner's entry (a job, a DevPod in line) in
// cluster priority p, it having now? Lowered always; raised within its
// owner's cap — by an admin, past it.
func (s *Server) priorityOK(ctx context.Context, sess Session, owner, cluster string, p, now int32) *serverErr {
	if p < 0 {
		return badRequest("a priority is 0 or more")
	}
	if sess.Admin || p <= now {
		return nil
	}
	_, groups, err := s.accessFor(ctx, owner)
	if err != nil {
		return &serverErr{http.StatusInternalServerError, "INTERNAL", err.Error(), nil}
	}
	c, unlimited, err := s.priorityCap(ctx, owner, groups, cluster)
	if err != nil {
		return &serverErr{http.StatusInternalServerError, "INTERNAL", err.Error(), nil}
	}
	if !unlimited && p > c {
		return &serverErr{http.StatusForbidden, "PRIORITY_TOO_HIGH", fmt.Sprintf("%s may give at most priority %d here", owner, c), map[string]any{"max": c}}
	}
	return nil
}

// inCluster: ctx scoped to the cluster jobs name ("" the console's own);
// nil when it is away.
func (s *Server) inCluster(ctx context.Context, cluster string) context.Context {
	cc := s.clientsOf(cluster)
	if cc == nil {
		return nil
	}
	return s.in(ctx, cc)
}

// handleJobLimits serves GET /api/jobs/limits: what the caller may ask in
// the request's cluster.
func (s *Server) handleJobLimits(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFrom(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if !s.queueOK(ctx, w) {
		return
	}
	_, groups, err := s.accessFor(ctx, sess.User)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	cluster := s.resCluster(ctx)
	c, unlimited, err := s.priorityCap(ctx, sess.User, groups, cluster)
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"maxPriority": c, "unlimitedPriority": unlimited,
		"defaultTimeLimitSeconds": int64(s.Queue.DefaultTimeLimit / time.Second),
		"maxTimeLimitSeconds":     int64(s.maxTimeLimit(ctx, cluster) / time.Second),
	})
}

type priorityRuleView struct {
	Condition   string `json:"condition"`
	MaxPriority int32  `json:"maxPriority"`
	MaxJobs     *int32 `json:"maxJobs"` // null: the rule says nothing of it
}

// handleGetPriorityRules serves GET /api/admin/job-priority-rules.
func (s *Server) handleGetPriorityRules(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var l devpodv1alpha1.JobPriorityRuleList
	if err := s.Reader.List(r.Context(), &l); err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
		return
	}
	sort.Slice(l.Items, func(i, j int) bool { return l.Items[i].Name < l.Items[j].Name })
	items := []priorityRuleView{}
	for _, it := range l.Items {
		items = append(items, priorityRuleView{it.Spec.Condition, it.Spec.MaxPriority, it.Spec.MaxJobs})
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handlePutPriorityRules serves PUT /api/admin/job-priority-rules {items}:
// the caps become these, in this order (rule-000, rule-001, …).
func (s *Server) handlePutPriorityRules(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var req struct {
		Items []priorityRuleView `json:"items"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "send {items: [{condition, maxPriority, maxJobs}]}", nil)
		return
	}
	// a condition is read as an access rule's: groups, clusters and
	// partitions that are not there are refused
	mc, apiErr := s.matchChecker(r.Context())
	if apiErr != nil {
		s.writeServerErr(w, apiErr)
		return
	}
	for i, it := range req.Items {
		if _, err := access.Parse(it.Condition); err != nil {
			s.writeErr(w, http.StatusBadRequest, "BAD_CONDITION", fmt.Sprintf("rule %d: %v", i+1, err), map[string]any{"index": i})
			return
		}
		if apiErr := mc.check(fmt.Sprintf("rule %d", i+1), it.Condition); apiErr != nil {
			apiErr.Code, apiErr.Detail = "BAD_CONDITION", map[string]any{"index": i}
			s.writeServerErr(w, apiErr)
			return
		}
		if it.MaxJobs != nil && *it.MaxJobs < 1 {
			s.writeErr(w, http.StatusBadRequest, "BAD_REQUEST", fmt.Sprintf("rule %d: the most jobs is at least 1 (leave it empty for the default)", i+1), map[string]any{"index": i})
			return
		}
	}
	ctx := r.Context()
	keep := map[string]bool{}
	for i, it := range req.Items {
		name := fmt.Sprintf("rule-%03d", i)
		keep[name] = true
		var cur devpodv1alpha1.JobPriorityRule
		err := s.Reader.Get(ctx, types.NamespacedName{Name: name}, &cur)
		switch {
		case apierrors.IsNotFound(err):
			err = s.Client.Create(ctx, &devpodv1alpha1.JobPriorityRule{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: devpodv1alpha1.JobPriorityRuleSpec{Condition: it.Condition, MaxPriority: it.MaxPriority, MaxJobs: it.MaxJobs}})
		case err == nil:
			cur.Spec = devpodv1alpha1.JobPriorityRuleSpec{Condition: it.Condition, MaxPriority: it.MaxPriority, MaxJobs: it.MaxJobs}
			err = s.Client.Update(ctx, &cur)
		}
		if err != nil {
			s.writeErr(w, http.StatusInternalServerError, "INTERNAL", err.Error(), nil)
			return
		}
	}
	var l devpodv1alpha1.JobPriorityRuleList
	if err := s.Reader.List(ctx, &l); err == nil {
		for i := range l.Items {
			if !keep[l.Items[i].Name] {
				_ = s.Client.Delete(ctx, &l.Items[i])
			}
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"items": req.Items})
}

// maxJobEnvVars / maxJobEnvBytes bound a job's environment.
const (
	maxJobEnvVars  = 512
	maxJobEnvBytes = 64 << 10
)

// maxJobRanks: the most ranks a job has.
const maxJobRanks = 256

// jobShape: a job's rank shape as asked (machines, ranks in all, ranks
// on each machine) in its stored form — machines alone (one rank on each:
// tasks and per 0), machines × per (tasks = nodes × per), or ranks packed
// (nodes 0, per the most on one) — or why it does not add up.
func jobShape(nodes, tasks, per int32) (int32, int32, int32, *serverErr) {
	switch {
	case nodes < 0 || nodes > 64:
		return 0, 0, 0, badRequest("a job runs on 1 to 64 machines")
	case tasks < 0 || per < 0:
		return 0, 0, 0, badRequest("the ranks (tasks) and the ranks on each machine are 0 or more")
	case nodes == 0 && tasks == 0:
		return 0, 0, 0, badRequest("say on how many machines (nodes), or how many ranks (tasks) to pack on as few machines as fit")
	case nodes > 0 && tasks > 0 && tasks%nodes != 0:
		return 0, 0, 0, badRequest("%d ranks do not split over %d machines: the ranks (-n) must be a multiple of the machines (-N)", tasks, nodes)
	case nodes > 0 && tasks > 0 && per > 0 && per != tasks/nodes:
		return 0, 0, 0, badRequest("%d ranks on %d machines are %d on each, not %d", tasks, nodes, tasks/nodes, per)
	}
	if nodes > 0 {
		if tasks > 0 {
			per = tasks / nodes
		}
		if per <= 1 {
			return nodes, 0, 0, nil
		}
		tasks = nodes * per
	}
	if tasks > maxJobRanks {
		return 0, 0, 0, badRequest("a job has at most %d ranks (this one %d)", maxJobRanks, tasks)
	}
	return nodes, tasks, per, nil
}

// modelMachines: of machines, those whose cards are model and of kind
// (the ranks' source's) — or NO_GPU_MODEL, saying the models there (with
// their cards), or that model is another vendor's cards.
func modelMachines(machines []corev1.Node, model string, kind corev1.ResourceName) ([]corev1.Node, *serverErr) {
	var kept []corev1.Node
	cards := map[string]int{}
	other := ""
	for _, n := range machines {
		ms := gpures.Models(&n)
		if len(ms) == 0 {
			continue
		}
		cards[strings.Join(ms, " / ")] += gpures.Count(n.Status.Capacity)
		if !gpures.ModelMatches(model, ms) {
			continue
		}
		if q := n.Status.Capacity[kind]; q.IsZero() {
			other = gpures.Vendor(n.Status.Capacity)
			continue
		}
		kept = append(kept, n)
	}
	if len(kept) > 0 {
		return kept, nil
	}
	if other != "" {
		return nil, &serverErr{http.StatusConflict, "NO_GPU_MODEL", fmt.Sprintf("%s cards here are %s's; the ranks take %s's (as their source does)", model, other, vendorOf(kind)), map[string]any{"models": cards}}
	}
	var list []string
	for m, n := range cards {
		list = append(list, fmt.Sprintf("%s (%d cards)", m, n))
	}
	sort.Strings(list)
	there := "none"
	if len(list) > 0 {
		there = strings.Join(list, ", ")
	}
	return nil, &serverErr{http.StatusConflict, "NO_GPU_MODEL", fmt.Sprintf("no machine you may use here has %s cards; their models: %s", model, there), map[string]any{"models": cards}}
}

// vendorOf: the label of the GPU type whose resource is kind.
func vendorOf(kind corev1.ResourceName) string {
	for _, t := range gpures.Types() {
		if t.Resource == kind {
			return t.Label
		}
	}
	return string(kind)
}

// fitIn: whether the cluster ctx is in could ever hold the job req asks
// for — machines its owner may use, of its model, with the room for its
// ranks — and each rank's cores there (as asked, or the least share of
// the cards).
func (s *Server) fitIn(ctx context.Context, owner string, tmpl *devpodv1alpha1.PodWorkloadSpec, req JobRequest, nodes, tasks, per int32, model string, total *fitTotal) (int64, *serverErr) {
	machines, usable, why, err := s.jobMachines(ctx, owner, needsOfRank(tmpl, req.home, s.jobClusterVars(ctx, req.ClusterEnv)))
	if err != nil {
		return 0, &serverErr{http.StatusServiceUnavailable, "CLUSTER_UNAVAILABLE", err.Error(), nil}
	}
	switch {
	case usable == 0:
		return 0, &serverErr{http.StatusForbidden, "ACL_DENIED", "the access rules let you use none of this cluster's reservable machines (the queue's)", nil}
	case len(machines) == 0 && why != nil:
		// what refused them, as it says it: privileges, the shared home, a host path
		return 0, &serverErr{http.StatusForbidden, why.Code, "the access rules let none of this cluster's reservable machines run these ranks: " + why.Message, nil}
	case len(machines) == 0:
		return 0, &serverErr{http.StatusForbidden, "PRIVILEGE_DENIED", "the access rules let none of this cluster's reservable machines run these ranks (their privileges)", nil}
	}
	// cards: of the kind the ranks ask for (a machine of another kind is
	// none of theirs)
	kind := corev1.ResourceName(gpures.NVIDIA)
	if len(tmpl.Spec.Containers) > 0 {
		kind = gpuKindOf(&tmpl.Spec.Containers[0])
	}
	capFor := func(n *corev1.Node) amount {
		c := capacityOf(n)
		q := n.Status.Allocatable[kind]
		c.GPU = q.Value()
		return c
	}
	if model != "" {
		var apiErr *serverErr
		if machines, apiErr = modelMachines(machines, model, kind); apiErr != nil {
			return 0, apiErr
		}
	}
	// cores: as asked, else each machine's share for the cards, the least
	var cpuMilli int64
	if req.CPUs != nil {
		cpuMilli = int64(math.Round(*req.CPUs * 1000))
	} else {
		if req.GPUs == 0 {
			return 0, badRequest("say how many cores (cpus) each rank takes")
		}
		for _, n := range machines {
			c := capFor(&n)
			if c.GPU < int64(req.GPUs) {
				continue
			}
			share := c.CPU * int64(req.GPUs) / c.GPU / 1000 * 1000
			if cpuMilli == 0 || share < cpuMilli {
				cpuMilli = share
			}
		}
	}
	ask := amount{GPU: int64(req.GPUs), CPU: cpuMilli}
	// the machines that could ever hold its share (fixed), the ranks they
	// could hold between them (packed): its own placement and taints let it
	// on, with the room
	fitMachines, fitRanks := 0, int64(0)
	for _, n := range machines {
		if ask.CPU <= 0 || !placementAdmits(&tmpl.Spec, &n) || !taintsTolerated(&tmpl.Spec, req.GPUs > 0, &n) {
			continue
		}
		k := slots(capFor(&n), ask)
		if nodes == 0 && per > 0 {
			k = min(k, int64(per))
		}
		if nodes > 0 && k >= int64(max(per, 1)) {
			fitMachines++
		}
		fitRanks += k
	}
	if total != nil { // judged with others' (a job across clusters)
		if fitRanks == 0 {
			return 0, &serverErr{http.StatusConflict, "NO_MACHINE", "no machine here could ever hold one of its ranks", nil}
		}
		total.machines, total.ranks = total.machines+fitMachines, total.ranks+fitRanks
		return cpuMilli, nil
	}
	switch {
	case nodes > 0 && per <= 1 && fitMachines < int(nodes):
		return 0, &serverErr{http.StatusConflict, "NO_MACHINE", fmt.Sprintf("only %d machine(s) here could ever hold one rank of %s", fitMachines, ask), map[string]any{"machines": fitMachines}}
	case nodes > 0 && fitMachines < int(nodes):
		return 0, &serverErr{http.StatusConflict, "NO_MACHINE", fmt.Sprintf("only %d machine(s) here could ever hold %d ranks of %s", fitMachines, per, ask), map[string]any{"machines": fitMachines}}
	case nodes == 0 && fitRanks < int64(tasks):
		return 0, &serverErr{http.StatusConflict, "NO_MACHINE", fmt.Sprintf("the machines here could ever hold %d ranks of %s, not %d", fitRanks, ask, tasks), map[string]any{"ranks": fitRanks}}
	}
	return cpuMilli, nil
}

// fitTotal: what clusters could ever hold of a job between them (one
// that may cross them): machines with room for its share, ranks.
type fitTotal struct {
	machines int
	ranks    int64
}
