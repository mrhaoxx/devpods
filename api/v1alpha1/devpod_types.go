// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// DevPodPhase enumerates lifecycle states observable on a DevPod.
//
// +kubebuilder:validation:Enum=Pending;Running;Stopped;Failed;Succeeded
type DevPodPhase string

const (
	DevPodPending DevPodPhase = "Pending"
	DevPodRunning DevPodPhase = "Running"
	DevPodStopped DevPodPhase = "Stopped"
	DevPodFailed  DevPodPhase = "Failed"
	// DevPodSucceeded: a job rank whose command ended with 0.
	DevPodSucceeded DevPodPhase = "Succeeded"
)

// DevPodJob makes a DevPod one rank of a queue job: its command runs
// once, the DevPod records how it ended (Succeeded or Failed, and the
// exit code), and it is never started again — unless its job keeps its
// ranks (Keep): then its command's end leaves it running, to look round
// in, until the job ends.
type DevPodJob struct {
	// Name: the job (the console's Job object).
	//
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// Rank: this DevPod's place in the job, from 0.
	//
	// +kubebuilder:validation:Minimum=0
	Rank int32 `json:"rank"`
	// Keep: its command's end does not end it (its job's Keep).
	//
	// +optional
	Keep bool `json:"keep,omitempty"`
}

// HomeNone: spec.home's "none".
const HomeNone = "none"

// ClusterEnvNone: spec.clusterEnv's "none".
const ClusterEnvNone = "none"

// ClusterEnvAnnotation: the variables of its cluster's environment the
// console put into the DevPod's containers when it last placed it, as a
// JSON object name → value — what to take out when they are put in anew.
const ClusterEnvAnnotation = "devpod.io/cluster-env"

// PersistenceSpec opts a DevPod into a persistent home volume.
type PersistenceSpec struct {
	// Size of the home PVC.
	Size resource.Quantity `json:"size"`

	// StorageClassName for the home PVC. Empty string uses the cluster default.
	//
	// +optional
	StorageClassName string `json:"storageClassName,omitempty"`

	// AccessModes for the home PVC. Defaults to [ReadWriteOnce]. The
	// chosen StorageClass must support every mode listed here; otherwise
	// PVC binding fails and the DevPod stays in Pending.
	//
	// +optional
	// +kubebuilder:default={ReadWriteOnce}
	// +listType=set
	AccessModes []corev1.PersistentVolumeAccessMode `json:"accessModes,omitempty"`

	// MountPath is where the PVC is mounted inside the target container.
	// Required when persistence is set. Must be absolute and must not
	// collide with any user-supplied volumeMount.mountPath on the target
	// container — the validating webhook enforces this.
	//
	// +kubebuilder:validation:Pattern=`^/[^\s]*$`
	MountPath string `json:"mountPath"`

	// TargetContainer names which container in spec.pod.spec.containers
	// receives the home mount. Defaults to
	// spec.pod.spec.containers[0].name. Must reference an existing
	// container; the webhook enforces this.
	//
	// +optional
	TargetContainer string `json:"targetContainer,omitempty"`
}

// PodMetadata is the whitelisted metadata that may be set on the
// rendered Pod. Using a small struct instead of metav1.ObjectMeta
// because controller-gen strips the schema of an embedded ObjectMeta
// to an empty object, causing strict field validation (k8s 1.25+) to
// reject labels/annotations as unknown fields.
type PodMetadata struct {
	// +optional
	Labels map[string]string `json:"labels,omitempty"`
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`
}

// PodWorkloadSpec carries a passthrough PodTemplateSpec. The controller
// renders a Pod from this, overlaying the supervisor and sshd entry point.
type PodWorkloadSpec struct {
	// +optional
	Metadata PodMetadata `json:"metadata,omitempty"`

	Spec corev1.PodSpec `json:"spec"`
}

// VMWorkloadSpec carries a passthrough KubeVirt VirtualMachine.spec. The
// controller renders a VirtualMachine from this, overlaying a cloud-init
// disk with the gateway pubkey.
//
// The body is held as a RawExtension so this API package does not have a
// hard build-time dependency on the KubeVirt types. The controller decodes
// it on demand and rejects when KubeVirt is not present in the cluster.
type VMWorkloadSpec struct {
	// +kubebuilder:pruning:PreserveUnknownFields
	Raw runtime.RawExtension `json:",inline"`
}

// DevPodSpec defines the desired state of a DevPod.
//
// Exactly one of Pod or VM must be set.
//
// The single XValidation below replaces the cheap branch of what
// used to be a dedicated validating-admission webhook. Iteration-
// based rules (devpod- name prefix, mountPath collision, target
// container existence) were dropped because the apiserver's CEL
// cost-estimator forbids unbounded list traversals on
// corev1.PodSpec.containers/volumes. The render layer enforces
// those invariants at apply time with hard errors, so a malformed
// DevPod fails fast on the operator's first reconcile rather than
// at admission, which is an acceptable downgrade.
//
// +kubebuilder:validation:XValidation:rule="!has(self.pod) || size(self.pod.spec.containers) > 0",message="spec.pod.spec.containers must contain at least one container"
type DevPodSpec struct {
	// Owner names the User that owns this DevPod. Immutable. A user's
	// name (a DNS-1123 label), never a path: it names a directory on the
	// machines too (the shared home, <prefix>/<owner>).
	//
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="owner is immutable"
	Owner string `json:"owner"`

	// Collaborators lists additional Users (by name) who may SSH into
	// this DevPod. The owner is always implicitly authorized; collaborators
	// only gain SSH access — they cannot mutate spec (the webhook will
	// enforce this in a follow-up plan).
	//
	// +optional
	// +listType=set
	Collaborators []string `json:"collaborators,omitempty"`

	// Running governs the workload lifecycle. true creates / preserves the
	// workload; false hibernates (deletes Pod/VM, preserves PVC).
	//
	// +kubebuilder:default=true
	Running bool `json:"running"`

	// IdleTimeoutSeconds enables auto-hibernation. 0 disables.
	//
	// +optional
	// +kubebuilder:validation:Minimum=0
	IdleTimeoutSeconds int32 `json:"idleTimeoutSeconds,omitempty"`

	// Persistence opts in to a per-DevPod home volume.
	//
	// +optional
	Persistence *PersistenceSpec `json:"persistence,omitempty"`

	// Home: "none" declines the cluster's shared home — where a cluster
	// mounts each owner's home into their DevPods and points HOME at it,
	// this one gets neither (the image's own HOME stands). What it writes
	// is then the container's own: a snapshot keeps it. Persistence, a
	// volume the DevPod asks for itself, is not touched by it.
	//
	// +optional
	// +kubebuilder:validation:Enum=none
	Home string `json:"home,omitempty"`

	// ClusterEnv: "none" declines the cluster's environment (Cluster
	// spec.env), which is otherwise put into every container when the
	// DevPod is placed. Absent: taken.
	//
	// +optional
	// +kubebuilder:validation:Enum=none
	ClusterEnv string `json:"clusterEnv,omitempty"`

	// ExitOnUserCommandExit controls the in-container supervisor's
	// behavior when the user's main command process exits. Default
	// false: the supervisor keeps the in-container sshd alive so an
	// operator can ssh in to debug — `kubectl get pod` continues to
	// show Running. Set true for service-oriented workloads where
	// the user command IS the application and its death should
	// trigger a kubelet-driven container restart.
	//
	// Only meaningful when spec.pod.spec.containers[<target>] has a
	// command/args (otherwise the supervisor runs sshd alone and
	// this flag is moot).
	//
	// +optional
	ExitOnUserCommandExit bool `json:"exitOnUserCommandExit,omitempty"`

	// Shell is the interactive login: bash, zsh or fish (the supervisor
	// bundle's, /opt/devpod/bin/); host — the node's own shell, entered
	// through its PID 1 (it needs a privileged DevPod sharing the host's
	// PID; failing that chroot into /host, failing that a shell in the
	// container); or a login command of the user's (e.g. /usr/bin/zsh,
	// tmux new -A -s main), run in a login bash for interactive logins —
	// `ssh … cmd`, scp and sftp keep a plain shell, and a command that
	// cannot start falls back to bash. When empty, the supervisor uses the
	// user image's /etc/passwd shell if it exists and is executable, else
	// /opt/devpod/bin/bash.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=512
	// +kubebuilder:validation:Pattern=`^[^\x00-\x1f\x7f]*$`
	Shell string `json:"shell,omitempty"`

	// Job, if set, makes this DevPod one rank of a queue job (see
	// DevPodJob). It never changes.
	//
	// +optional
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="job is immutable"
	Job *DevPodJob `json:"job,omitempty"`

	// Pod, if set, materializes the workload as a Pod.
	//
	// +optional
	Pod *PodWorkloadSpec `json:"pod,omitempty"`

	// VM, if set, materializes the workload as a KubeVirt VirtualMachine.
	//
	// +optional
	VM *VMWorkloadSpec `json:"vm,omitempty"`
}

// WorkloadRef points to the resource currently materializing this DevPod.
type WorkloadRef struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
}

// LocalObjectRef names an object in the same namespace.
type LocalObjectRef struct {
	Name string `json:"name"`
}

// DevPodStatus reports observed state.
type DevPodStatus struct {
	// +optional
	Phase DevPodPhase `json:"phase,omitempty"`

	// Endpoint is the in-cluster address (ip:port) at which the gateway
	// should dial backend sshd.
	//
	// +optional
	Endpoint string `json:"endpoint,omitempty"`

	// WorkloadRef points to the Pod or VirtualMachine the controller created.
	//
	// +optional
	WorkloadRef *WorkloadRef `json:"workloadRef,omitempty"`

	// PersistentVolumeClaimRef is set when Persistence is enabled.
	//
	// +optional
	PersistentVolumeClaimRef *LocalObjectRef `json:"persistentVolumeClaimRef,omitempty"`

	// LastActivityTime is patched by the gateway on every session
	// open / close / heartbeat. The controller reads it to drive
	// idle hibernation.
	//
	// +optional
	LastActivityTime *metav1.Time `json:"lastActivityTime,omitempty"`

	// HibernatedAt records when Running last transitioned to false.
	//
	// +optional
	HibernatedAt *metav1.Time `json:"hibernatedAt,omitempty"`

	// RetryCount tracks consecutive Pod failures for backoff. Reset to
	// zero when the Pod reaches Running.
	//
	// +optional
	RetryCount int32 `json:"retryCount,omitempty"`

	// LastFailureAt records when the last Pod failure was observed.
	//
	// +optional
	LastFailureAt *metav1.Time `json:"lastFailureAt,omitempty"`

	// Message surfaces the last failure reason (e.g. Pod termination
	// message) so the gateway/user can see why the DevPod is down.
	//
	// +optional
	Message string `json:"message,omitempty"`

	// ExitCode: a job rank's command's exit code once it ended (128 +
	// the signal when one killed it).
	//
	// +optional
	ExitCode *int32 `json:"exitCode,omitempty"`

	// FinishedAt: when a job rank's command ended.
	//
	// +optional
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`

	// +optional
	// +patchStrategy=merge
	// +patchMergeKey=type
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type"`
}

// DevPod is the schema for development environments.
//
// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced,shortName=dp
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Owner",type=string,JSONPath=`.spec.owner`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Endpoint",type=string,JSONPath=`.status.endpoint`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="(has(self.spec.pod) ? 1 : 0) + (has(self.spec.vm) ? 1 : 0) == 1",message="exactly one of spec.pod or spec.vm must be set"
// +kubebuilder:validation:XValidation:rule="size(self.metadata.name) <= 40",message="DevPod name must be at most 40 characters (length budget for derived Pod/PVC/Service names)"
// A DevPod's name is free: the console names what it creates
// <owner>-<name> (so that two users can each have a "day2"), but that is
// its convention, not a rule of the cluster — DevPods made with kubectl,
// or before that convention, keep whatever name they have and are
// started, stopped and edited like any other.
type DevPod struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   DevPodSpec   `json:"spec,omitempty"`
	Status DevPodStatus `json:"status,omitempty"`
}

// DevPodList is a list of DevPod.
//
// +kubebuilder:object:root=true
type DevPodList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []DevPod `json:"items"`
}

func init() {
	SchemeBuilder.Register(&DevPod{}, &DevPodList{})
}

// RankDeadlineMessage begins a job rank's status.message when Kubernetes
// ended its Pod at its deadline (activeDeadlineSeconds: its job's time
// limit, with some slack): the job is out of time, not failed.
const RankDeadlineMessage = "DeadlineExceeded"

// The console's queue keeps these on a DevPod (design 2026-11-27); the
// controller reads none of them.
const (
	// QueuedAtAnnotation: in the queue's line since (RFC 3339, ns): a
	// start asked for, the DevPod stopped until the queue starts it
	QueuedAtAnnotation = "devpod.io/queued-at"
	// QueuePriorityAnnotation: its priority in the line
	QueuePriorityAnnotation = "devpod.io/queue-priority"
	// QueueStateAnnotation: where it stands (JSON: position, reason,
	// detail, expected), the queue leader's
	QueueStateAnnotation = "devpod.io/queue-state"
	// AutoPinAnnotation: the queue pinned it — "<node>@<queued-at>", the
	// node it was given and since when it was in line
	AutoPinAnnotation = "devpod.io/auto-pin"
	// QueueAvoidAnnotation: a machine it is not given until a time —
	// "<node> <RFC 3339>" (it would not schedule there)
	QueueAvoidAnnotation = "devpod.io/queue-avoid"
	// ExpectClearAnnotation: a reservation will want its room then
	// (RFC 3339): it was started where nothing kept clear of one
	ExpectClearAnnotation = "devpod.io/expect-clear"
)
