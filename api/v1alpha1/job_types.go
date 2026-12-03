// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// JobPhase is where a queue job is.
//
// +kubebuilder:validation:Enum=Queued;Starting;Running;Succeeded;Failed;TimedOut;Cancelled
type JobPhase string

const (
	JobQueued    JobPhase = "Queued"
	JobStarting  JobPhase = "Starting"
	JobRunning   JobPhase = "Running"
	JobSucceeded JobPhase = "Succeeded"
	JobFailed    JobPhase = "Failed"
	JobTimedOut  JobPhase = "TimedOut"
	JobCancelled JobPhase = "Cancelled"
)

// JobSource is what a job's ranks were made from — for showing and for
// submitting it again; the ranks themselves are made from the Template.
type JobSource struct {
	// DevPod: a DevPod of the owner's whose spec the ranks copy.
	//
	// +optional
	DevPod string `json:"devpod,omitempty"`
	// Config: a config (DevPodConfig) rendered with Vars.
	//
	// +optional
	Config string `json:"config,omitempty"`
	// +optional
	Vars map[string]string `json:"vars,omitempty"`
}

// JobSpec is one queue job (design 2026-11-26, the job queue): what to
// run, on how many machines with how much each, for how long at most, how
// urgently, and whether it may be stopped for others. The console keeps
// it in its own cluster and runs it in Cluster as run-to-completion
// DevPods (one per rank).
type JobSpec struct {
	// Cluster: where it runs ("" in a console of one cluster; and for a
	// job of a partition, which runs where its start finds room —
	// status.cluster).
	//
	// +optional
	Cluster string `json:"cluster,omitempty"`
	// Partition: the partition (clusters) it was submitted to: it starts
	// in whichever of them has room first.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=63
	Partition string `json:"partition,omitempty"`
	// AllowCrossCluster: its ranks may span the partition's clusters, when
	// no one of them can take it (its ranks on the host network).
	//
	// +optional
	AllowCrossCluster bool `json:"allowCrossCluster,omitempty"`
	// +kubebuilder:validation:MinLength=1
	Owner string `json:"owner"`
	// Title: what it is called, as its owner says.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=63
	Title string `json:"title,omitempty"`
	// +optional
	Source JobSource `json:"source,omitempty"`
	// Template: the ranks' Pod, resolved at submission from the source.
	Template PodWorkloadSpec `json:"template"`
	// Shell: the ranks' DevPod shell, as the source's.
	//
	// +optional
	Shell string `json:"shell,omitempty"`
	// Home: "none" — the ranks decline the cluster's shared home, as what
	// they are made from does (a DevPod's spec.home). A job of roles:
	// each role's own.
	//
	// +optional
	// +kubebuilder:validation:Enum=none
	Home string `json:"home,omitempty"`

	// ClusterEnv: "none" declines the cluster's environment for the ranks
	// (as a DevPod's spec.clusterEnv).
	//
	// +optional
	// +kubebuilder:validation:Enum=none
	ClusterEnv string `json:"clusterEnv,omitempty"`
	// Command: what each rank runs, in a login bash (bash -lc); Args
	// follow it ($1 …).
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=65536
	Command string `json:"command"`
	// +optional
	Args []string `json:"args,omitempty"`
	// Workdir: where it runs (the source's working directory when empty).
	//
	// +optional
	Workdir string `json:"workdir,omitempty"`
	// +optional
	Env []corev1.EnvVar `json:"env,omitempty"`
	// Nodes: how many machines — TasksPerNode ranks on each (one when
	// unset). 0: as many as Tasks needs, the ranks packed on as few as
	// fit (srun -n).
	//
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=64
	Nodes int32 `json:"nodes"`
	// Tasks: how many ranks in all (Nodes × TasksPerNode on fixed
	// machines; packed, with Nodes 0). Unset: Nodes.
	//
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=256
	Tasks int32 `json:"tasks,omitempty"`
	// TasksPerNode: with Nodes, the ranks on each machine; packed, the
	// most on one (unset: as many as fit).
	//
	// +optional
	// +kubebuilder:validation:Minimum=0
	TasksPerNode int32 `json:"tasksPerNode,omitempty"`
	// GPUsPerNode and CPUsPerNode: what each rank takes (the names are
	// from when a machine had one rank).
	//
	// +kubebuilder:validation:Minimum=0
	GPUsPerNode int32             `json:"gpusPerNode"`
	CPUsPerNode resource.Quantity `json:"cpusPerNode"`
	// GPUModel: the cards' model its ranks run on (as people write it:
	// a100, rtx-4090, s5000 — gpures.ModelMatches); unset: any.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=63
	GPUModel string `json:"gpuModel,omitempty"`
	// TimeLimit: it is ended when it has run this long.
	TimeLimit metav1.Duration `json:"timeLimit"`
	// Priority: higher runs first (ties: submitted first); at most the
	// owner's cap (JobPriorityRule) when it was submitted.
	Priority int32 `json:"priority"`
	// Preemptible: it may be stopped (and queued again) for a job of
	// higher priority or a reservation's start.
	//
	// +optional
	Preemptible bool `json:"preemptible,omitempty"`
	// Keep: its ranks outlive their command — each command's end leaves its
	// DevPod running (sshd up, to look round in), holding its machine,
	// until the job is cancelled or its time limit ends it. Its commands'
	// exit codes are not the job's then (each is in its rank's output).
	//
	// +optional
	Keep bool `json:"keep,omitempty"`
	// Requeue: stopped by the system through no doing of its own — for a
	// job of higher priority, a reservation's start, its machine closed —
	// it waits in line again (unset or true), or ends (false).
	//
	// +optional
	Requeue *bool `json:"requeue,omitempty"`
	// Cancelled: asked to end — by whom, when.
	//
	// +optional
	Cancelled *ReservationCancel `json:"cancelled,omitempty"`
	// Attach: how its submitter is attached to its ranks while they run
	// (srun's way): stdin — each rank waits for the attach to start its
	// command, rank 0's stdin the submitter's; tty — rank 0 waits for it
	// and runs on a terminal (srun --pty). Empty: nobody attaches (its
	// output is followed, and kept).
	//
	// +kubebuilder:validation:Enum=stdin;tty
	// +optional
	Attach string `json:"attach,omitempty"`
	// Held: its owner (or an admin) holds it back — while it waits, it is
	// out of the queue's order and holds no machine; released, it waits in
	// its place again (by its submission). Only a waiting job is held.
	//
	// +optional
	Held bool `json:"held,omitempty"`

	// Roles: a job of roles — replicas that differ in what they are (image,
	// cards, cores, command), queued, started and stopped as one. Its
	// ranks are the roles' replicas, in this order. Set, the fields above
	// that say one template and one size (Template, Command, Tasks,
	// GPUsPerNode, CPUsPerNode) are a summary: Tasks all the replicas, the
	// per-rank amounts the largest any role asks.
	//
	// +optional
	// +kubebuilder:validation:MaxItems=64
	Roles []JobRole `json:"roles,omitempty"`
}

// JobRole is one role of a job of roles.
type JobRole struct {
	// Name: a DNS label, unique in the job.
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=12
	Name string `json:"name"`
	// Replicas: how many ranks of this role.
	//
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=64
	Replicas int32 `json:"replicas"`
	// Master: the role whose end is the job's — when all its replicas
	// have ended the job has, and the other roles are stopped. At most
	// one role; none: the job ends when every replica has.
	//
	// +optional
	Master bool `json:"master,omitempty"`
	// Template: what each replica runs in.
	Template PodWorkloadSpec `json:"template"`
	// Home: "none" — its replicas decline the cluster's shared home (a
	// DevPod's spec.home).
	//
	// +optional
	// +kubebuilder:validation:Enum=none
	Home string `json:"home,omitempty"`

	// ClusterEnv: "none" declines the cluster's environment for the ranks
	// (as a DevPod's spec.clusterEnv).
	//
	// +optional
	// +kubebuilder:validation:Enum=none
	ClusterEnv string `json:"clusterEnv,omitempty"`
	// Command: run in the login bash, as a job's is — in place of the
	// template's own command and args (kept as written when this is empty).
	//
	// +optional
	Command string `json:"command,omitempty"`
	// GPUs and CPUs: what each replica asks.
	//
	// +optional
	GPUs int32 `json:"gpus,omitempty"`
	// +optional
	CPUs resource.Quantity `json:"cpus,omitempty"`
}

// JobRank is one rank of a job that has been started.
type JobRank struct {
	Rank int32  `json:"rank"`
	Node string `json:"node,omitempty"`
	// Cluster: its cluster, of a job spanning clusters ("": the job's).
	//
	// +optional
	Cluster string `json:"cluster,omitempty"`
	DevPod  string `json:"devpod,omitempty"`
	// Phase: its DevPod's.
	//
	// +optional
	Phase string `json:"phase,omitempty"`
	// +optional
	ExitCode *int32 `json:"exitCode,omitempty"`
	// Log: where its output was kept (the audit object store).
	//
	// +optional
	Log string `json:"log,omitempty"`

	// Role and RoleIndex: of a job of roles, the role this rank is and
	// its number in it.
	//
	// +optional
	Role string `json:"role,omitempty"`
	// +optional
	RoleIndex int32 `json:"roleIndex,omitempty"`
	// Restarts: how many times it was started again (dp job restart).
	//
	// +optional
	Restarts int32 `json:"restarts,omitempty"`
	// Want: asked of it and not done yet — "stop" (its DevPod is to go;
	// done, its Phase is Stopped) or "restart" (to go, and be made again).
	//
	// +optional
	// +kubebuilder:validation:Enum=stop;restart
	Want string `json:"want,omitempty"`
}

// JobStatus is the scheduler's record of a job.
type JobStatus struct {
	// +optional
	Phase JobPhase `json:"phase,omitempty"`
	// Cluster: where its start runs, of a job of a partition (rank 0's,
	// for one spanning clusters); cleared when it waits again.
	//
	// +optional
	Cluster string `json:"cluster,omitempty"`
	// Reason: why it waits (capacity, behind, quota, preempting) or how
	// it ended; Detail the numbers and names that go with it.
	//
	// +optional
	Reason string `json:"reason,omitempty"`
	// +optional
	Detail map[string]string `json:"detail,omitempty"`
	// Position: its place among the waiting jobs, from 1.
	//
	// +optional
	Position int32 `json:"position,omitempty"`
	// ExpectedStart: when it is expected to start (the queue's head only).
	//
	// +optional
	ExpectedStart *metav1.Time `json:"expectedStart,omitempty"`
	// AttemptAt: when its ranks were last made; StartedAt: when they all ran.
	//
	// +optional
	AttemptAt *metav1.Time `json:"attemptAt,omitempty"`
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`
	// +optional
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`
	// +optional
	Attempts int32 `json:"attempts,omitempty"`
	// +optional
	Preemptions int32 `json:"preemptions,omitempty"`
	// GangTimeouts: how many times its ranks did not all start in time.
	// After a few it fails (it is not going to start); after one it no
	// longer has others stopped for it.
	// +optional
	GangTimeouts int32 `json:"gangTimeouts,omitempty"`
	// PortBase: the first of the 16 ports its ranks may listen on
	// (MASTER_PORT), chosen when it starts so that no job running on the
	// same machines has them.
	// +optional
	PortBase int32 `json:"portBase,omitempty"`
	// +optional
	Ranks []JobRank `json:"ranks,omitempty"`
}

// Job is one queue job, kept by the console in its own cluster.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Cluster",type=string,JSONPath=`.spec.cluster`
// +kubebuilder:printcolumn:name="Owner",type=string,JSONPath=`.spec.owner`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Priority",type=integer,JSONPath=`.spec.priority`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type Job struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   JobSpec   `json:"spec,omitempty"`
	Status JobStatus `json:"status,omitempty"`
}

// JobList is a list of Job.
//
// +kubebuilder:object:root=true
type JobList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Job `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Job{}, &JobList{})
}

// HasRoles: a job of roles.
func (s JobSpec) HasRoles() bool { return len(s.Roles) > 0 }

// RoleOf: the role rank is of, and its number in it (nil: the job has no
// roles, or no such rank).
func (s JobSpec) RoleOf(rank int32) (*JobRole, int32) {
	for i := range s.Roles {
		if rank < s.Roles[i].Replicas {
			return &s.Roles[i], rank
		}
		rank -= s.Roles[i].Replicas
	}
	return nil, 0
}

// JobUIDAnnotation, on a job's rank: the UID of its job (the console
// writes it) — its job's SSH key is of that job, not of its id alone,
// which is used again once a job is gone (jobkey.Key).
const JobUIDAnnotation = "devpod.io/job-uid"

// MasterRole: the role whose end ends the job (nil: none is).
func (s JobSpec) MasterRole() *JobRole {
	for i := range s.Roles {
		if s.Roles[i].Master {
			return &s.Roles[i]
		}
	}
	return nil
}

// RoleRanks: the ranks of the role name — the first, and how many (0:
// no such role).
func (s JobSpec) RoleRanks(name string) (first, n int32) {
	for i := range s.Roles {
		if s.Roles[i].Name == name {
			return first, s.Roles[i].Replicas
		}
		first += s.Roles[i].Replicas
	}
	return 0, 0
}

// Ranks: how many ranks the job has — Tasks, or (a job of before, one
// rank on each machine) Nodes.
func (s JobSpec) Ranks() int32 {
	if s.Tasks > 0 {
		return s.Tasks
	}
	return s.Nodes
}

// PerMachine: on fixed machines (Nodes set) the ranks on each; packed,
// the most on one (0: as many as fit).
func (s JobSpec) PerMachine() int32 {
	if s.Nodes > 0 {
		return max(s.Ranks()/s.Nodes, 1)
	}
	return s.TasksPerNode
}

// Requeues: a job stopped by the system waits in line again (its
// Requeue unset or true).
func (s JobSpec) Requeues() bool { return s.Requeue == nil || *s.Requeue }
