// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package webui

import (
	"bytes"
	"net/http"
	"time"

	"github.com/mrhaoxx/devpod/skills"
)

func (s *Server) handleCreditSkillDownload(w http.ResponseWriter, r *http.Request) {
	data, err := skills.CreditBookingZIP()
	if err != nil {
		s.writeErr(w, http.StatusInternalServerError, "INTERNAL", "could not package the booking skill", err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="devpods-credit-booking.zip"`)
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, "devpods-credit-booking.zip", time.Time{}, bytes.NewReader(data))
}
