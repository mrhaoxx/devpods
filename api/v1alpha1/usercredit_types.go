// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// UserCredit stores the complete state of one user's credit reservations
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
	Grants   []CreditGrant   `json:"grants,omitempty"`
	Bookings []CreditBooking `json:"bookings,omitempty"`
	Entries  []CreditEntry   `json:"entries,omitempty"`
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
	RemainingUnits int64       `json:"remainingUnits"`
}

// CreditBooking is one independently releasable node of an order.
type CreditBooking struct {
	ID          string `json:"id"`
	BookingID   string `json:"bookingId"`
	RequestHash string `json:"requestHash"`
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

func init() { SchemeBuilder.Register(&UserCredit{}, &UserCreditList{}) }
