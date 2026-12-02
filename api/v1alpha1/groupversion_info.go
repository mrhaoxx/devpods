// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// GroupVersion is the API group / version this package serves.
var GroupVersion = schema.GroupVersion{Group: "devpod.io", Version: "v1alpha1"}

// SchemeBuilder collects the types for registration (each types file
// registers its own in init) — an api package with no dependency beyond
// apimachinery.
var SchemeBuilder = &schemeBuilder{}

type schemeBuilder struct{ objs []runtime.Object }

// Register adds objs to what AddToScheme registers.
func (b *schemeBuilder) Register(objs ...runtime.Object) { b.objs = append(b.objs, objs...) }

// AddToScheme registers the types under GroupVersion.
func (b *schemeBuilder) AddToScheme(s *runtime.Scheme) error {
	s.AddKnownTypes(GroupVersion, b.objs...)
	metav1.AddToGroupVersion(s, GroupVersion)
	return nil
}

// AddToScheme registers DevPod types with a runtime.Scheme.
var AddToScheme = SchemeBuilder.AddToScheme
