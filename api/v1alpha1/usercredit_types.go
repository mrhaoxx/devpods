// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// UserCredit stores one user's live bookings and credit balance
// across clusters. A single versioned write commits a multi-node booking
// together with its payments. The name is the DevPods username.
//
// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster
type UserCredit struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              UserCreditSpec `json:"spec"`
}

// +kubebuilder:object:root=true
type UserCreditList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []UserCredit `json:"items"`
}

type UserCreditSpec struct {
	// History marks the committed prefix of the latest shard. Pending
	// records stay in this account until the append is verified.
	History *CreditHistoryRef  `json:"history,omitempty"`
	Pending *CreditArchivePlan `json:"pending,omitempty"`
	Replays []CreditReplay     `json:"replays,omitempty"`
	// Bounded projection for balance reads. Original entries live in history.
	Recent        []CreditEntry   `json:"recent,omitempty"`
	ArchivedWeek  int64           `json:"archivedWeek,omitempty"`
	ArchivedUsage int64           `json:"archivedUsage,omitempty"`
	Grants        []CreditGrant   `json:"grants,omitempty"`
	Bookings      []CreditBooking `json:"bookings,omitempty"`
	Entries       []CreditEntry   `json:"entries,omitempty"`
	// TotalUsedUnits tracks booking charges minus actual refunds across
	// all credit clusters. One Credit is 512 units.
	// +optional
	// +kubebuilder:validation:Minimum=0
	TotalUsedUnits int64 `json:"totalUsedUnits"`
}

// CreditGrant is a weekly grant, 512 units per credit.
type CreditGrant struct {
	IssuedAt       metav1.Time `json:"issuedAt"`
	ExpiresAt      metav1.Time `json:"expiresAt"`
	IssuedUnits    int64       `json:"issuedUnits,omitempty"`
	RemainingUnits int64       `json:"remainingUnits"`
}

// CreditBooking is one independently releasable node of an order.
type CreditBooking struct {
	UserUID     string               `json:"userUID,omitempty"`
	DisplayName string               `json:"displayName,omitempty"`
	Events      []CreditBookingEvent `json:"events,omitempty"`
	ID          string               `json:"id"`
	BookingID   string               `json:"bookingId"`
	RequestHash string               `json:"requestHash"`
	// RequestUntil is the original order end in Unix seconds. Keep the
	// retry key until then, even when moved, shortened or cancelled.
	RequestUntil int64                 `json:"requestUntil,omitempty"`
	ResourceType string                `json:"resourceType"`
	Channel      string                `json:"channel"`
	Reservation  NodeReservationSpec   `json:"reservation"`
	Status       NodeReservationStatus `json:"status,omitempty"`
	Payments     []CreditPayment       `json:"payments,omitempty"`
	PaidUnits    int64                 `json:"paidUnits"`
}

// CreditPayment records the part of one resource-hour paid from a grant.
// Slot and grant identify their start times in Unix seconds.
type CreditPayment struct {
	Slot     int64  `json:"slot"`
	Grant    int64  `json:"grant"`
	Resource string `json:"resource"`
	Units    int64  `json:"units"`
}

type CreditEntry struct {
	At         metav1.Time `json:"at"`
	BookingID  string      `json:"bookingId"`
	Cluster    string      `json:"cluster"`
	Node       string      `json:"node"`
	Reason     string      `json:"reason"`
	DeltaUnits int64       `json:"deltaUnits"`
}

// Each event snapshots the resulting reservation and its payment allocations.
// The previous event supplies the before-image, including after a release.
type CreditBookingEvent struct {
	At            metav1.Time         `json:"at"`
	Action        string              `json:"action"`
	Actor         string              `json:"actor"`
	ActorUID      string              `json:"actorUID,omitempty"`
	Reservation   NodeReservationSpec `json:"reservation"`
	ResourceType  string              `json:"resourceType"`
	Channel       string              `json:"channel"`
	PaidUnits     int64               `json:"paidUnits"`
	ChargedUnits  int64               `json:"chargedUnits,omitempty"`
	RefundedUnits int64               `json:"refundedUnits,omitempty"`
	Payments      []CreditPayment     `json:"payments,omitempty"`
}

// UserCreditHistory is a user-scoped, append-only archive shard.
// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster
type UserCreditHistory struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              UserCreditHistorySpec `json:"spec"`
}

// +kubebuilder:object:root=true
type UserCreditHistoryList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []UserCreditHistory `json:"items"`
}

type UserCreditHistorySpec struct {
	User       string                `json:"user"`
	AccountUID string                `json:"accountUID"`
	Previous   *CreditHistoryRef     `json:"previous,omitempty"`
	Records    []CreditHistoryRecord `json:"records"`
}

type CreditHistoryRecord struct {
	// Missing only for surviving transactions of previously pruned bookings.
	Booking *CreditBooking `json:"booking,omitempty"`
	Entries []CreditEntry  `json:"entries,omitempty"`
}

type CreditHistoryRef struct {
	Name  string `json:"name"`
	Count int32  `json:"count"`
}

type CreditArchivePlan struct {
	Target  CreditHistoryRef `json:"target"`
	IDs     []string         `json:"ids,omitempty"`
	Orphans int32            `json:"orphans,omitempty"`
	Digest  string           `json:"digest"`
}

type CreditReplay struct {
	BookingID string           `json:"bookingId"`
	Until     int64            `json:"until"`
	Location  CreditHistoryRef `json:"location"`
}

func init() {
	SchemeBuilder.Register(&UserCredit{}, &UserCreditList{}, &UserCreditHistory{}, &UserCreditHistoryList{})
}
