// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package credit

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	api "github.com/mrhaoxx/devpod/api/v1alpha1"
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

// reservationTZ is the console's reservation time zone: credit's hours
// are whole hours of it.
var reservationTZ = reservemode.Location

// What a row holds and until when, as every mode has it (reservemode).
type amount = reservemode.Amount

const keptFor = reservemode.KeptFor

var (
	capacityOf   = reservemode.CapacityOf
	overAt       = reservemode.OverAt
	overlaps     = reservemode.Overlaps
	later        = reservemode.Later
	validPurpose = reservemode.ValidPurpose
	randSuffix   = reservemode.RandSuffix
)

func trimmed(s string) string { return strings.TrimSpace(s) }

// paidOf: what a booking row's holder paid, in units.
func paidOf(nr *api.NodeReservation) int64 {
	paid, _ := strconv.ParseInt(nr.Annotations[creditPaidKey], 10, 64)
	return paid
}
