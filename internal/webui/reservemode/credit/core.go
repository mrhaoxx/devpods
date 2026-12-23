// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"crypto/rand"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/gpures"
	"github.com/mrhaoxx/devpod/internal/webui/reservemode"
)

// The console's small helpers, as the console has them (internal/webui):
// a mode does not import the console.

// Session is who asks (reservemode.Session).
type Session = reservemode.Session

// serverErr is an API error: status, code, message, detail.
type serverErr struct {
	status  int
	code    string
	message string
	detail  any
}

func badRequest(format string, args ...any) *serverErr {
	return &serverErr{http.StatusBadRequest, "BAD_REQUEST", fmt.Sprintf(format, args...), nil}
}

func noSuchNode(node string) *serverErr {
	return &serverErr{http.StatusBadRequest, "BAD_REQUEST", fmt.Sprintf("node %q not found", node), nil}
}

// reservationTZ is the console's reservation time zone (Host.Location):
// credit's hours are whole hours of it.
var reservationTZ = time.FixedZone("Asia/Shanghai", 8*3600)

// keptFor: how long the console keeps an ended reservation's record.
const keptFor = 90 * 24 * time.Hour

// amount: cards and millicores.
type amount struct{ GPU, CPU int64 }

func capacityOf(n *corev1.Node) amount {
	return amount{int64(gpures.Count(n.Status.Allocatable)), n.Status.Allocatable.Cpu().MilliValue()}
}

// overAt: when nr stops holding its share — its end, or when it was
// cancelled before that.
func overAt(nr *api.NodeReservation) time.Time {
	if c := nr.Spec.Cancelled; c != nil && c.At.Time.Before(nr.Spec.End.Time) {
		return c.At.Time
	}
	return nr.Spec.End.Time
}

// overlaps: nr holds its share at some time in [start, end).
func overlaps(nr *api.NodeReservation, start, end time.Time) bool {
	over := overAt(nr)
	return nr.Spec.Start.Time.Before(over) && nr.Spec.Start.Time.Before(end) && start.Before(over)
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// validPurpose: a reservation's purpose — one line of at most 200
// characters, trimmed.
func validPurpose(p string) (string, error) {
	p = strings.TrimSpace(p)
	if utf8.RuneCountInString(p) > 200 {
		return "", fmt.Errorf("the purpose is longer than 200 characters")
	}
	if strings.IndexFunc(p, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("the purpose is one line, without control characters")
	}
	return p, nil
}

func randSuffix(n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

func trimmed(s string) string { return strings.TrimSpace(s) }

// paidOf: what a booking row's holder paid, in units.
func paidOf(nr *api.NodeReservation) int64 {
	paid, _ := strconv.ParseInt(nr.Annotations[creditPaidKey], 10, 64)
	return paid
}
