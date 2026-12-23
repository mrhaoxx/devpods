// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package reservemode

import (
	"crypto/rand"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"

	v1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/gpures"
)

// What a reservation row holds and until when — the same for every mode
// and for the console, which counts rows of all of them.

// Amount: cards and millicores.
type Amount struct{ GPU, CPU int64 }

// CapacityOf: what a machine has to reserve — its allocatable.
func CapacityOf(n *corev1.Node) Amount {
	return Amount{int64(gpures.Count(n.Status.Allocatable)), n.Status.Allocatable.Cpu().MilliValue()}
}

// IsWhole: the row is of the whole machine (neither amount said).
func IsWhole(nr *v1alpha1.NodeReservation) bool {
	return nr.Spec.GPU == nil && nr.Spec.CPU == nil
}

// ReservedOf: what nr holds of a machine with capacity c — all of it when
// whole; else what it says (an amount it does not say: none).
func ReservedOf(nr *v1alpha1.NodeReservation, c Amount) Amount {
	if IsWhole(nr) {
		return c
	}
	var a Amount
	if nr.Spec.GPU != nil {
		a.GPU = int64(*nr.Spec.GPU)
	}
	if nr.Spec.CPU != nil {
		a.CPU = nr.Spec.CPU.MilliValue()
	}
	return a
}

// OverAt: when nr stops holding its share — its end, or when it was
// cancelled before that.
func OverAt(nr *v1alpha1.NodeReservation) time.Time {
	if c := nr.Spec.Cancelled; c != nil && c.At.Time.Before(nr.Spec.End.Time) {
		return c.At.Time
	}
	return nr.Spec.End.Time
}

// Overlaps: nr holds its share at some time in [start, end).
func Overlaps(nr *v1alpha1.NodeReservation, start, end time.Time) bool {
	over := OverAt(nr)
	return nr.Spec.Start.Time.Before(over) && nr.Spec.Start.Time.Before(end) && start.Before(over)
}

// KeptFor: how long an ended row's record is kept.
const KeptFor = 90 * 24 * time.Hour

// Later: the later of a and b.
func Later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// ValidPurpose: a reservation's purpose — one line of at most 200
// characters, trimmed.
func ValidPurpose(p string) (string, error) {
	p = strings.TrimSpace(p)
	if utf8.RuneCountInString(p) > 200 {
		return "", fmt.Errorf("the purpose is longer than 200 characters")
	}
	if strings.IndexFunc(p, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("the purpose is one line, without control characters")
	}
	return p, nil
}

// RandSuffix: n random characters of [a-z0-9], for object names.
func RandSuffix(n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}
