// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package gatewaycli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// KeyPrefix marks the gateway's shared key in the Authorization header,
// so the console can tell it from a user's API token.
const KeyPrefix = "gwk_"

// UserHeader names the user the gateway authenticated by SSH key.
const UserHeader = "X-DevPod-User"

// DropAdminHeader ("1") asks the console to treat the user as no admin:
// a command from inside a DevPod (dp) acts with its owner's own rights,
// never an admin's — anyone using the DevPod could otherwise use them.
const DropAdminHeader = "X-DevPod-Drop-Admin"

// OriginHeader names the DevPod (<cluster>/<name>) a command from inside a
// DevPod (dp) came from, for the console's record of what was done; the
// console hears it only with the shared key.
const OriginHeader = "X-DevPod-Origin"

// BoundHeader, beside OriginHeader: the id of the token with rules that
// DevPod was made with — the command is bound by its rules as the token is.
const BoundHeader = "X-DevPod-Bound"

// API calls the console's REST API on a user's behalf.
type API struct {
	BaseURL string // e.g. http://devpod-webui.devpod-system.svc:80
	Key     string // shared with the console
	HTTP    *http.Client
	MaxBody int64 // response size cap; default 8 MiB
	// DropAdmin: every request asks to be no admin (DropAdminHeader)
	DropAdmin bool
	// Origin: the DevPod every request comes from (OriginHeader; "" none)
	Origin string
	// Bound: the token whose rules bind every request (BoundHeader; "" none)
	Bound string
	// Token: Key is a personal access token (dpt_…), sent as it is — the
	// console knows whose it is, and holds every call to its scopes
	Token bool
}

// NewTokenAPI returns an API that calls as the personal access token.
func NewTokenAPI(baseURL, token string) *API {
	a := NewAPI(baseURL, token)
	a.Token = true
	return a
}

// authorize sets who req is from.
func (a *API) authorize(req *http.Request, user string) {
	if a.Token {
		req.Header.Set("Authorization", "Bearer "+a.Key)
		return
	}
	req.Header.Set("Authorization", "Bearer "+KeyPrefix+a.Key)
	req.Header.Set(UserHeader, user)
}

// NewAPI returns an API with a 10 s request timeout.
func NewAPI(baseURL, key string) *API {
	return &API{BaseURL: strings.TrimRight(baseURL, "/"), Key: key, HTTP: &http.Client{Timeout: 10 * time.Second}}
}

// APIError is the console's {code, message, detail} error.
type APIError struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Detail  any    `json:"detail,omitempty"`
	// Body is the answer as sent: some refusals carry more than the
	// three fields above (a rejected launch lists every DevPod).
	Body []byte `json:"-"`
}

func (e *APIError) Error() string {
	msg := e.Message
	if d, ok := e.Detail.(string); ok && d != "" {
		msg += ": " + d
	}
	if e.Code == "" {
		return msg
	}
	return fmt.Sprintf("%s (%s)", msg, e.Code)
}

// newRequest: a request to path as user, with who it is from and what it
// is made on behalf of.
func (a *API) newRequest(ctx context.Context, user, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, a.BaseURL+path, body)
	if err != nil {
		return nil, err
	}
	a.authorize(req, user)
	if a.DropAdmin {
		req.Header.Set(DropAdminHeader, "1")
	}
	if a.Origin != "" {
		req.Header.Set(OriginHeader, a.Origin)
		if a.Bound != "" {
			req.Header.Set(BoundHeader, a.Bound)
		}
	}
	return req, nil
}

// untimed: a.HTTP without its total time limit, for answers that stream.
func (a *API) untimed() *http.Client {
	hc := &http.Client{}
	if a.HTTP != nil {
		hc.Transport = a.HTTP.Transport
	}
	return hc
}

// apiError: a non-2xx answer (b: its body) as the API's error.
func apiError(resp *http.Response, b []byte) *APIError {
	e := &APIError{Status: resp.StatusCode, Body: b}
	if json.Unmarshal(b, e) != nil || e.Message == "" {
		e.Code, e.Message = "HTTP_"+fmt.Sprint(resp.StatusCode), strings.TrimSpace(string(b))
		if e.Message == "" {
			e.Message = resp.Status
		}
	}
	return e
}

// Do sends one request as user and returns the response body; a non-2xx
// answer comes back as *APIError.
func (a *API) Do(ctx context.Context, user, method, path string, body any) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := a.newRequest(ctx, user, method, path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return nil, &APIError{Code: "UNAVAILABLE", Message: "the DevPod API cannot be reached: " + err.Error()}
	}
	defer resp.Body.Close()
	max := a.MaxBody
	if max <= 0 {
		max = 8 << 20
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, &APIError{Status: resp.StatusCode, Code: "UNAVAILABLE", Message: "reading the API response: " + err.Error()}
	}
	if int64(len(b)) > max {
		return nil, &APIError{Status: resp.StatusCode, Code: "TOO_LARGE", Message: "the API response is too large for the CLI"}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, apiError(resp, b)
	}
	return b, nil
}

// ErrStreamIdle: a stream sent nothing for the idle period.
var ErrStreamIdle = errors.New("the stream went quiet")

// errStreamStop is how a Stream callback ends the stream without an error.
var errStreamStop = errors.New("stop")

const maxEventLine = 1 << 20

// Stream follows a server-sent-events endpoint as user and hands each
// event's data to fn. It returns nil when the server ends the stream or
// fn returns errStreamStop, ErrStreamIdle when nothing (not even a
// comment line) arrived for idle, ctx's error when ctx ends, and a
// non-2xx answer as *APIError. Unlike Do it has no total time limit.
func (a *API) Stream(ctx context.Context, user, path string, idle time.Duration, fn func(data []byte) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := a.newRequest(ctx, user, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := a.untimed().Do(req) // a.HTTP's total timeout would cut the stream
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &APIError{Code: "UNAVAILABLE", Message: "the DevPod API cannot be reached: " + err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return apiError(resp, b)
	}
	type lineOrErr struct {
		line []byte
		err  error
	}
	lines := make(chan lineOrErr)
	go func() { // the reader; it ends when the body is closed
		br := bufio.NewReaderSize(resp.Body, 64<<10)
		for {
			line, err := br.ReadBytes('\n')
			if len(line) > maxEventLine {
				err = errors.New("an event line is too long")
			}
			select {
			case lines <- lineOrErr{line, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	timer := time.NewTimer(idle)
	defer timer.Stop()
	var data []byte
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return ErrStreamIdle
		case l := <-lines:
			if l.err != nil {
				if errors.Is(l.err, io.EOF) {
					return nil
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return &APIError{Code: "UNAVAILABLE", Message: "reading the stream: " + l.err.Error()}
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(idle)
			line := bytes.TrimRight(l.line, "\r\n")
			switch {
			case len(line) == 0: // the event is complete
				if len(data) > 0 {
					err := fn(data)
					data = nil
					if errors.Is(err, errStreamStop) {
						return nil
					}
					if err != nil {
						return err
					}
				}
			case bytes.HasPrefix(line, []byte("data:")):
				if len(data) > 0 {
					data = append(data, '\n')
				}
				data = append(data, bytes.TrimPrefix(bytes.TrimPrefix(line, []byte("data:")), []byte(" "))...)
			}
		}
	}
}
