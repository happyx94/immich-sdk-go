// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// APIError is a non-2xx response from the server.
type APIError struct {
	// StatusCode is the HTTP status code.
	StatusCode int
	// Message is Immich's error message. Validation errors list each problem,
	// joined with "; ".
	Message string
	// Err is the short error name Immich sends, such as "Bad Request".
	Err string
	// CorrelationID identifies the request in the server log, if sent.
	CorrelationID string
	// Body is the raw response body (at most 64 KiB of it).
	Body []byte
}

func (e *APIError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = e.Err
	}
	if msg == "" {
		msg = http.StatusText(e.StatusCode)
	}
	return fmt.Sprintf("immich: %d: %s", e.StatusCode, msg)
}

// Response is implemented by every generated ...Response type.
type Response interface {
	StatusCode() int
	GetBody() []byte
}

// CheckResponse returns err if it is not nil, an [*APIError] if resp has a
// non-2xx status, and nil otherwise. It is meant to wrap a generated call:
//
//	resp, err := c.GetMyUserWithResponse(ctx)
//	if err := immich.CheckResponse(resp, err); err != nil {
//		return err
//	}
func CheckResponse(resp Response, err error) error {
	if err != nil {
		return err
	}
	if resp == nil {
		return fmt.Errorf("immich: nil response")
	}
	code := resp.StatusCode()
	if code >= 200 && code < 300 {
		return nil
	}
	return newAPIError(code, resp.GetBody())
}

const maxErrorBody = 64 << 10

func newAPIError(code int, body []byte) *APIError {
	if len(body) > maxErrorBody {
		body = body[:maxErrorBody]
	}
	e := &APIError{StatusCode: code, Body: body}
	var v struct {
		Message       json.RawMessage `json:"message"`
		Error         string          `json:"error"`
		CorrelationID string          `json:"correlationId"`
	}
	if json.Unmarshal(body, &v) != nil {
		return e
	}
	e.Err = v.Error
	e.CorrelationID = v.CorrelationID
	var one string
	var many []string
	switch {
	case json.Unmarshal(v.Message, &one) == nil:
		e.Message = one
	case json.Unmarshal(v.Message, &many) == nil:
		e.Message = strings.Join(many, "; ")
	}
	return e
}
