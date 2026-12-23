// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ClusterSpec registers a cluster with the console that manages it. The
// cluster's agent dials out to the console and proves itself with the
// key recorded here; the console never dials a cluster.
type ClusterSpec struct {
	// DisplayName shown in the console.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=80
	DisplayName string `json:"displayName,omitempty"`

	// AgentPublicKey is the agent's identity, an authorized_keys line. It
	// is recorded when the agent joins with a one-time token; empty until
	// then.
	//
	// +optional
	AgentPublicKey string `json:"agentPublicKey,omitempty"`

	// Gateway names the Gateway whose SSH address and port-link domain
	// are shown for this cluster's DevPods. Empty: the console's own.
	//
	// +optional
	Gateway string `json:"gateway,omitempty"`

	// DefaultQuota applies in this cluster to users without an entry of
	// their own for it.
	//
	// +optional
	DefaultQuota *UserQuota `json:"defaultQuota,omitempty"`

	// Paused: the agent's connections are refused and dropped.
	//
	// +optional
	Paused bool `json:"paused,omitempty"`

	// JobMaxTimeLimit: the longest time limit a queue job may have here
	// (the console's --job-max-time-limit when unset).
	//
	// +optional
	JobMaxTimeLimit *metav1.Duration `json:"jobMaxTimeLimit,omitempty"`

	// PartialReservations: a reservation here may be of part of a machine
	// (cards and cores), guaranteed. Off: a reservation is the whole
	// machine, a machine's never overlapping.
	//
	// +optional
	PartialReservations bool `json:"partialReservations,omitempty"`

	// ReservationMode: how this cluster's reservable machines are
	// allocated — "basic" (the console's own reservations) or the name of
	// another reservation mode the console has enabled ("credit"); "" is
	// the console's default. A cluster naming a mode the console has not
	// enabled has its reservations paused.
	//
	// +optional
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^([a-z]([a-z0-9-]*[a-z0-9])?)?$`
	ReservationMode string `json:"reservationMode,omitempty"`

	// Partitions: the partitions this cluster is in. A partition is the
	// clusters that name it; a job submitted to one starts in whichever of
	// them has room first.
	//
	// +optional
	Partitions []string `json:"partitions,omitempty"`

	// Env: what a DevPod or a job's rank here is told of this cluster by
	// its environment — where the models are, which network card to use —
	// unless it declines (spec.clusterEnv: none). Its own variables of the
	// same names stand. Not for secrets: every user may read it.
	//
	// +optional
	// +kubebuilder:validation:MaxItems=100
	Env []ClusterEnvVar `json:"env,omitempty"`
}

// ClusterEnvVar is one variable of a cluster's environment.
type ClusterEnvVar struct {
	// +kubebuilder:validation:Pattern=`^[A-Za-z_][A-Za-z0-9_]*$`
	// +kubebuilder:validation:MaxLength=128
	Name string `json:"name"`
	// +kubebuilder:validation:MaxLength=4096
	// +optional
	Value string `json:"value,omitempty"`
}

// ClusterStatus is what the console last heard from the cluster's agent.
type ClusterStatus struct {
	Connected bool `json:"connected"`

	// +optional
	LastSeen *metav1.Time `json:"lastSeen,omitempty"`
	// +optional
	AgentVersion string `json:"agentVersion,omitempty"`
	// +optional
	ControllerVersion string `json:"controllerVersion,omitempty"`
	// +optional
	KubernetesVersion string `json:"kubernetesVersion,omitempty"`
	// Gateways the cluster's agent is connected to.
	//
	// +optional
	// +listType=set
	Gateways []string `json:"gateways,omitempty"`
	// Capabilities the cluster offers: snapshots, reservations, telemetry…
	//
	// +optional
	// +listType=set
	Capabilities []string `json:"capabilities,omitempty"`
}

// Cluster is a cluster of DevPods managed by this console. Its name is
// what users write after a DevPod's name when two clusters hold one of
// the same name, so it cannot be "devpod" (the CLI's login name).
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=dpcl
// +kubebuilder:printcolumn:name="Connected",type=boolean,JSONPath=`.status.connected`
// +kubebuilder:printcolumn:name="Agent",type=string,JSONPath=`.status.agentVersion`
// +kubebuilder:printcolumn:name="Last seen",type=date,JSONPath=`.status.lastSeen`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="self.metadata.name != 'devpod' && size(self.metadata.name) <= 32",message="a cluster name is at most 32 characters and cannot be 'devpod'"
type Cluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ClusterSpec   `json:"spec,omitempty"`
	Status ClusterStatus `json:"status,omitempty"`
}

// ClusterList is a list of Cluster.
//
// +kubebuilder:object:root=true
type ClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Cluster `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Cluster{}, &ClusterList{})
}
