// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func syncServer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request)) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(handle))
	t.Cleanup(srv.Close)
	c, err := NewClient(srv.URL, "", WithAccessToken("session-token"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func collectSync(c *Client, types []SyncRequestType, opts *SyncStreamOptions) ([]SyncEvent, error) {
	var out []SyncEvent
	for ev, err := range c.SyncStream(context.Background(), types, opts) {
		if err != nil {
			return out, err
		}
		out = append(out, ev)
	}
	return out, nil
}

func TestSyncStreamReadsLinesAndStopsAtComplete(t *testing.T) {
	var gotBody map[string]any
	c := syncServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/sync/stream" {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer session-token" {
			t.Errorf("Authorization = %q", got)
		}
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/jsonlines+json")
		io.WriteString(w, `{"type":"AuthUserV1","data":{"id":"u1"},"ack":"AuthUserV1|1"}`+"\n")
		io.WriteString(w, "\n")
		io.WriteString(w, `{"type":"AssetV2","data":{"id":"a1","originalFileName":"x.jpg"},"ack":"AssetV2|2"}`+"\r\n")
		io.WriteString(w, `{"type":"SyncCompleteV1","data":{},"ack":"SyncCompleteV1|3"}`+"\n")
		io.WriteString(w, `{"type":"AssetV2","data":{},"ack":"AssetV2|after"}`+"\n")
	})
	evs, err := collectSync(c, []SyncRequestType{SyncRequestTypeAuthUsersV1, SyncRequestTypeAssetsV2}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 3 {
		t.Fatalf("got %d events: %+v", len(evs), evs)
	}
	if evs[1].Type != SyncEntityTypeAssetV2 || evs[1].Ack != "AssetV2|2" {
		t.Fatalf("event 1 = %+v", evs[1])
	}
	var a struct {
		ID   string `json:"id"`
		Name string `json:"originalFileName"`
	}
	if err := evs[1].Decode(&a); err != nil || a.ID != "a1" || a.Name != "x.jpg" {
		t.Fatalf("Decode = %+v, %v", a, err)
	}
	if evs[2].Type != SyncEntityTypeSyncCompleteV1 {
		t.Fatalf("last event = %s", evs[2].Type)
	}
	want := map[string]any{"types": []any{"AuthUsersV1", "AssetsV2"}}
	if !reflect.DeepEqual(gotBody, want) {
		t.Fatalf("request body = %v", gotBody)
	}
}

func TestSyncStreamReset(t *testing.T) {
	var gotBody map[string]any
	c := syncServer(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		io.WriteString(w, `{"type":"SyncResetV1","data":{},"ack":"SyncResetV1|reset"}`)
	})
	evs, err := collectSync(c, nil, &SyncStreamOptions{Reset: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Type != SyncEntityTypeSyncResetV1 {
		t.Fatalf("events = %+v", evs)
	}
	if gotBody["reset"] != true || !reflect.DeepEqual(gotBody["types"], []any{}) {
		t.Fatalf("request body = %v", gotBody)
	}
}

func TestSyncStreamIncomplete(t *testing.T) {
	for name, body := range map[string]string{
		"no complete":  `{"type":"AssetV2","data":{},"ack":"AssetV2|1"}` + "\n",
		"cut mid line": `{"type":"AssetV2","data":{},"ack":"AssetV2|1"}` + "\n" + `{"type":"Asse`,
		"empty":        "",
	} {
		t.Run(name, func(t *testing.T) {
			c := syncServer(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) })
			evs, err := collectSync(c, []SyncRequestType{SyncRequestTypeAssetsV2}, nil)
			if !errors.Is(err, ErrSyncIncomplete) {
				t.Fatalf("err = %v", err)
			}
			if name != "empty" && len(evs) != 1 {
				t.Fatalf("events before the error = %d", len(evs))
			}
		})
	}
}

func TestSyncStreamAPIError(t *testing.T) {
	c := syncServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"message":"Sync endpoints cannot be used with API keys","error":"Forbidden","statusCode":403}`)
	})
	_, err := collectSync(c, []SyncRequestType{SyncRequestTypeAssetsV2}, nil)
	var aerr *APIError
	if !errors.As(err, &aerr) || aerr.StatusCode != http.StatusForbidden || !strings.Contains(aerr.Message, "API keys") {
		t.Fatalf("err = %v", err)
	}
}

func TestSyncStreamLineTooLong(t *testing.T) {
	long := `{"type":"AssetV2","data":{"x":"` + strings.Repeat("a", 200<<10) + `"},"ack":"AssetV2|1"}` + "\n"
	c := syncServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, long)
		io.WriteString(w, `{"type":"SyncCompleteV1","data":{},"ack":"SyncCompleteV1|2"}`+"\n")
	})
	if _, err := collectSync(c, nil, &SyncStreamOptions{MaxLineSize: 100 << 10}); !errors.Is(err, ErrSyncLineTooLong) {
		t.Fatalf("err = %v", err)
	}
	// A CRLF line of exactly MaxLineSize bytes fits.
	exact := `{"type":"SyncCompleteV1","data":{},"ack":"x"}`
	c2 := syncServer(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, exact+"\r\n") })
	if evs, err := collectSync(c2, nil, &SyncStreamOptions{MaxLineSize: len(exact)}); err != nil || len(evs) != 1 {
		t.Fatalf("line of exactly MaxLineSize: %d events, err %v", len(evs), err)
	}
	// The default limit takes it, across several buffer fills.
	evs, err := collectSync(c, nil, nil)
	if err != nil || len(evs) != 2 || len(evs[0].Data) < 200<<10 {
		t.Fatalf("default limit: %d events, err %v", len(evs), err)
	}
}

func TestSyncStreamBadLines(t *testing.T) {
	for name, line := range map[string]string{
		"not json": "hello\n",
		"no type":  `{"data":{},"ack":"x"}` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			c := syncServer(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, line) })
			_, err := collectSync(c, nil, nil)
			if err == nil || errors.Is(err, ErrSyncIncomplete) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestSyncStreamBreakClosesBody(t *testing.T) {
	closed := make(chan struct{})
	c := syncServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"type":"AssetV2","data":{},"ack":"AssetV2|1"}`+"\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(closed)
	})
	for _, err := range c.SyncStream(context.Background(), nil, nil) {
		if err != nil {
			t.Fatal(err)
		}
		break
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("breaking out of the loop did not close the response")
	}
}

// A real server streams chunked. When the connection drops, the body read
// fails with io.ErrUnexpectedEOF, and the half line read so far is dropped.
func TestSyncStreamConnectionDropped(t *testing.T) {
	c := syncServer(t, func(w http.ResponseWriter, r *http.Request) {
		conn, bw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		chunk := `{"type":"AssetV2","data":{},"ack":"AssetV2|1"}` + "\n" + `{"type":"AssetV2","da`
		fmt.Fprintf(bw, "HTTP/1.1 200 OK\r\nContent-Type: application/jsonlines+json\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n", len(chunk), chunk)
		bw.Flush()
	})
	evs, err := collectSync(c, nil, nil)
	if !errors.Is(err, ErrSyncIncomplete) || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v", err)
	}
	if len(evs) != 1 {
		t.Fatalf("events before the drop = %d", len(evs))
	}
}

func TestSyncStreamAckOfAnotherType(t *testing.T) {
	c := syncServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"type":"AlbumAssetCreateV2","data":{"id":"a"},"ack":"AlbumAssetBackfillV2|c1|u1"}`+"\n")
		io.WriteString(w, `{"type":"SyncAckV1","data":{},"ack":"AlbumAssetBackfillV2|c1|complete"}`+"\n")
		io.WriteString(w, `{"type":"SyncCompleteV1","data":{},"ack":"SyncCompleteV1|9"}`)
	})
	var acks SyncAcks
	for ev, err := range c.SyncStream(context.Background(), nil, nil) {
		if err != nil {
			t.Fatal(err)
		}
		acks.Add(ev.Ack)
	}
	want := []string{"AlbumAssetBackfillV2|c1|complete", "SyncCompleteV1|9"}
	if got := acks.List(); !reflect.DeepEqual(got, want) {
		t.Fatalf("acks = %q", got)
	}
}

func TestSyncStreamContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := syncServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"type":"AssetV2","data":{},"ack":"AssetV2|1"}`+"\n"+`{"type":"Asse`)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	var gotErr error
	for _, err := range c.SyncStream(ctx, nil, nil) {
		if err != nil {
			gotErr = err
			break
		}
		cancel()
	}
	if !errors.Is(gotErr, context.Canceled) {
		t.Fatalf("err = %v", gotErr)
	}
}

func TestSyncAcks(t *testing.T) {
	var a SyncAcks
	if a.Len() != 0 || len(a.List()) != 0 {
		t.Fatal("zero value not empty")
	}
	for _, ack := range []string{
		"AuthUserV1|1",
		"AssetV2|2",
		"",
		"AssetV2|3",
		"AlbumAssetBackfillV1|c1|a9",
		"AlbumAssetBackfillV1|c1|complete",
		"SyncPendingResetV1|AssetOcrV1",
		"SyncPendingResetV1|PeopleV1",
		"SyncPendingResetV1|AssetOcrV1",
		"AssetV2|4",
		"SyncCompleteV1|5",
	} {
		a.Add(ack)
	}
	want := []string{
		"AuthUserV1|1",
		"AssetV2|4",
		"AlbumAssetBackfillV1|c1|complete",
		"SyncPendingResetV1|AssetOcrV1",
		"SyncPendingResetV1|PeopleV1",
		"SyncCompleteV1|5",
	}
	if got := a.List(); !reflect.DeepEqual(got, want) || a.Len() != len(want) {
		t.Fatalf("List = %q (Len %d)", got, a.Len())
	}
	if a.Len() != len(want) {
		t.Fatal("Len changed")
	}
	// A reset also drops pending resets added before it.
	a.Add("SyncResetV1|reset")
	if got := a.List(); !reflect.DeepEqual(got, []string{"SyncResetV1|reset"}) || a.Len() != 1 {
		t.Fatalf("after reset: %q", got)
	}
	a.Clear()
	if a.Len() != 0 {
		t.Fatal("Clear left acks")
	}
	a.Add("AssetV2|9")
	if got := a.List(); !reflect.DeepEqual(got, []string{"AssetV2|9"}) {
		t.Fatalf("after Clear: %q", got)
	}
}

func TestAckSync(t *testing.T) {
	var calls int
	var got SyncAckSetDto
	status := http.StatusNoContent
	c := syncServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodPost || r.URL.Path != "/api/sync/ack" {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(status)
		if status != http.StatusNoContent {
			io.WriteString(w, `{"message":"Invalid ack type: Nope","error":"Bad Request"}`)
		}
	})
	ctx := context.Background()
	var a SyncAcks
	if err := c.AckSync(ctx, &a); err != nil || calls != 0 {
		t.Fatalf("empty: err %v, calls %d", err, calls)
	}
	if err := c.AckSync(ctx, nil); err != nil || calls != 0 {
		t.Fatalf("nil: err %v, calls %d", err, calls)
	}
	a.Add("AssetV2|1")
	a.Add("AssetV2|2")
	if err := c.AckSync(ctx, &a); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !reflect.DeepEqual(got.Acks, []string{"AssetV2|2"}) || a.Len() != 0 {
		t.Fatalf("calls %d, sent %q, left %d", calls, got.Acks, a.Len())
	}
	a.Add("SyncPendingResetV1|AssetOcrV1")
	a.Add("SyncResetV1|reset")
	if err := c.AckSync(ctx, &a); err != nil || !reflect.DeepEqual(got.Acks, []string{"SyncResetV1|reset"}) {
		t.Fatalf("reset ack: sent %q, err %v", got.Acks, err)
	}
	status = http.StatusBadRequest
	a.Add("Nope|1")
	var aerr *APIError
	if err := c.AckSync(ctx, &a); !errors.As(err, &aerr) || aerr.StatusCode != http.StatusBadRequest {
		t.Fatalf("err = %v", err)
	}
	if a.Len() != 1 {
		t.Fatal("failed AckSync cleared the acks")
	}
}
