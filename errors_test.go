// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestCheckResponse(t *testing.T) {
	ok := &PingServerResponse{HTTPResponse: &http.Response{StatusCode: 200}}
	if err := CheckResponse(ok, nil); err != nil {
		t.Errorf("2xx: %v", err)
	}
	sentinel := errors.New("boom")
	if err := CheckResponse(nil, sentinel); err != sentinel {
		t.Errorf("err passthrough = %v", err)
	}
	if err := CheckResponse(nil, nil); err == nil {
		t.Error("nil response accepted")
	}
}

func TestAPIErrorParsing(t *testing.T) {
	tests := []struct {
		name, body                  string
		code                        int
		msg, errName, corr, errText string
	}{
		{"validation", string(fixtureNoT("error_validation.json")), 400,
			"albumName must be a string; albumName should not be empty", "Bad Request", "x8k2m1q9",
			"immich: 400: albumName must be a string; albumName should not be empty"},
		{"unauthorized", string(fixtureNoT("error_unauthorized.json")), 401,
			"Invalid API key", "Unauthorized", "p3n7v5c2", "immich: 401: Invalid API key"},
		{"error only", `{"error":"Not Found","statusCode":404}`, 404, "", "Not Found", "", "immich: 404: Not Found"},
		{"not json", "<html>bad gateway</html>", 502, "", "", "", "immich: 502: Bad Gateway"},
		{"empty", "", 500, "", "", "", "immich: 500: Internal Server Error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := &GetMyUserResponse{Body: []byte(tt.body), HTTPResponse: &http.Response{StatusCode: tt.code}}
			err := CheckResponse(resp, nil)
			var e *APIError
			if !errors.As(err, &e) {
				t.Fatalf("err = %v", err)
			}
			if e.StatusCode != tt.code || e.Message != tt.msg || e.Err != tt.errName || e.CorrelationID != tt.corr {
				t.Errorf("got %+v", e)
			}
			if e.Error() != tt.errText {
				t.Errorf("Error() = %q, want %q", e.Error(), tt.errText)
			}
		})
	}
}

func TestAPIErrorBodyLimit(t *testing.T) {
	e := newAPIError(500, []byte(strings.Repeat("x", maxErrorBody+10)))
	if len(e.Body) != maxErrorBody {
		t.Errorf("Body length = %d", len(e.Body))
	}
}

func TestCheckResponseFromServer(t *testing.T) {
	srv, _ := newServer(t, jsonHandler(401, fixtureNoT("error_unauthorized.json")))
	c := mustClient(t, srv.URL, "bad-key")
	resp, err := c.GetMyUserWithResponse(context.Background())
	err = CheckResponse(resp, err)
	var e *APIError
	if !errors.As(err, &e) || e.StatusCode != 401 {
		t.Fatalf("err = %v", err)
	}
	if resp.JSON200 != nil {
		t.Error("JSON200 set on 401")
	}
}
