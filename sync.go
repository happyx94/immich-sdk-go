// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"strings"
)

// SyncEvent is one line of the sync stream (POST /sync/stream).
type SyncEvent struct {
	// Type says what Data holds, such as SyncEntityTypeAssetV2 or
	// SyncEntityTypeAssetDeleteV1.
	Type SyncEntityType `json:"type"`
	// Data is the entity as JSON. Its shapes (SyncAssetV2 and so on) are not
	// in Immich's OpenAPI spec, so decode it into your own struct with
	// [SyncEvent.Decode].
	Data json.RawMessage `json:"data"`
	// Ack is the checkpoint to send back once the event is stored. Pass it to
	// [SyncAcks.Add].
	Ack string `json:"ack"`
}

// Decode unmarshals e.Data into v.
func (e SyncEvent) Decode(v any) error {
	if err := json.Unmarshal(e.Data, v); err != nil {
		return fmt.Errorf("immich: decoding %s: %w", e.Type, err)
	}
	return nil
}

// SyncStreamOptions configures [Client.SyncStream].
type SyncStreamOptions struct {
	// Reset clears this session's sync progress first, so everything is sent
	// again from the start.
	Reset bool
	// MaxLineSize is the longest single line accepted, in bytes. The
	// default is 16 MiB. A longer line stops the stream with [ErrSyncLineTooLong].
	MaxLineSize int
}

// ErrSyncIncomplete means the sync stream ended without a SyncCompleteV1 or
// SyncResetV1 line, for example because the server hit an error partway or the
// connection dropped. When the read failed, the error wraps the cause too.
// Events received before it are still valid and their acks can be sent; open
// the stream again to get the rest.
var ErrSyncIncomplete = errors.New("immich: sync stream ended before SyncCompleteV1")

// ErrSyncLineTooLong means a line of the sync stream was longer than
// [SyncStreamOptions.MaxLineSize].
var ErrSyncLineTooLong = errors.New("immich: sync stream line too long")

const defaultSyncMaxLine = 16 << 20

// SyncStream opens the sync stream that Immich's mobile app uses to stay up to
// date, and yields one event per line. It asks for the given types; the
// server sends them in its own fixed order. Each range over the result opens a
// new stream.
//
// The sync endpoints need a session, so the client must be created with
// [WithAccessToken]. With an API key the server answers 403 ("Sync endpoints
// cannot be used with API keys").
//
// The last event of a full stream is SyncCompleteV1. When the server wants the
// client to start over, the only event is SyncResetV1: clear what you stored,
// send its ack, and open the stream again. If the body ends without either,
// SyncStream yields [ErrSyncIncomplete]. A non-2xx answer is an [*APIError].
// On an error SyncStream yields it once with a zero event and stops; breaking
// out of the loop closes the response.
//
// The server only moves its checkpoints when you send acks, so store each
// event, add its ack to a [SyncAcks], and pass that to [Client.AckSync] after
// the loop (or every so often during it). Add the ack of every event, including
// SyncAckV1 and SyncCompleteV1 lines and types you don't store: SyncAckV1 lines
// carry no data and only move another type's checkpoint.
//
//	var acks immich.SyncAcks
//	for ev, err := range c.SyncStream(ctx, []immich.SyncRequestType{immich.SyncRequestTypeAssetsV2}, nil) {
//		if err != nil {
//			return err
//		}
//		store(ev)
//		acks.Add(ev.Ack)
//	}
//	return c.AckSync(ctx, &acks)
func (c *Client) SyncStream(ctx context.Context, types []SyncRequestType, opts *SyncStreamOptions, reqEditors ...RequestEditorFn) iter.Seq2[SyncEvent, error] {
	var o SyncStreamOptions
	if opts != nil {
		o = *opts
	}
	if o.MaxLineSize <= 0 {
		o.MaxLineSize = defaultSyncMaxLine
	}
	return func(yield func(SyncEvent, error) bool) {
		body := SyncStreamDto{Types: types}
		if body.Types == nil {
			body.Types = []SyncRequestType{}
		}
		if o.Reset {
			body.Reset = &o.Reset
		}
		resp, err := c.GetSyncStream(ctx, body, reqEditors...)
		if err != nil {
			yield(SyncEvent{}, err)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
			yield(SyncEvent{}, newAPIError(resp.StatusCode, b))
			return
		}
		r := bufio.NewReaderSize(resp.Body, 64<<10)
		for {
			line, err := readSyncLine(r, o.MaxLineSize)
			if err != nil {
				if errors.Is(err, ErrSyncLineTooLong) {
					yield(SyncEvent{}, err)
					return
				}
				// The body ended. A last line without a newline is still an
				// event if it parses; any other cut-off line is dropped.
				if errors.Is(err, io.EOF) && len(line) > 0 && ctx.Err() == nil {
					if ev, perr := parseSyncLine(line); perr == nil {
						if !yield(ev, nil) || isSyncEnd(ev.Type) {
							return
						}
					}
				}
				yield(SyncEvent{}, syncIncomplete(ctx, err))
				return
			}
			if len(line) == 0 {
				continue
			}
			ev, perr := parseSyncLine(line)
			if perr != nil {
				yield(SyncEvent{}, perr)
				return
			}
			if !yield(ev, nil) {
				return
			}
			if isSyncEnd(ev.Type) {
				// The server ends the response here. Reading the rest lets the
				// connection be reused.
				_, _ = io.CopyN(io.Discard, resp.Body, 4<<10)
				return
			}
		}
	}
}

func isSyncEnd(t SyncEntityType) bool {
	return t == SyncEntityTypeSyncCompleteV1 || t == SyncEntityTypeSyncResetV1
}

func parseSyncLine(line []byte) (SyncEvent, error) {
	var ev SyncEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return SyncEvent{}, fmt.Errorf("immich: decoding sync stream line: %w", err)
	}
	if ev.Type == "" {
		return SyncEvent{}, errors.New("immich: sync stream line has no type")
	}
	return ev, nil
}

// syncIncomplete turns a read error into the error SyncStream yields: the
// context's error if it is done, else ErrSyncIncomplete wrapping the cause.
func syncIncomplete(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if err == io.EOF {
		return ErrSyncIncomplete
	}
	return fmt.Errorf("%w: %w", ErrSyncIncomplete, err)
}

// readSyncLine returns the next complete line, trimmed of spaces, or an empty
// slice for a blank line. When the body ends or fails before a newline it
// returns what it read of the line together with the error.
func readSyncLine(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		// Room for "\r\n" on top of the limit.
		if len(buf)+len(chunk) > limit+2 {
			return nil, ErrSyncLineTooLong
		}
		buf = append(buf, chunk...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return bytes.TrimSpace(buf), err
	}
}

// SyncAcks collects the acks of received sync events and keeps what the server
// would keep from them: the last one added for each ack type. That keeps a
// request well under the server's limit of 1000 acks.
//
// Two kinds are special, following Immich's own handling. Every
// SyncPendingResetV1 ack is kept, since each one clears a different type. A
// SyncResetV1 ack replaces everything else, pending resets included, because
// the server stops at it and resets all sync progress.
//
// The zero value is ready to use. A SyncAcks is not safe for concurrent use.
type SyncAcks struct {
	keys  []string
	acks  map[string]string
	reset string
}

// Add records ack. Empty strings are ignored.
func (a *SyncAcks) Add(ack string) {
	if ack == "" {
		return
	}
	typ, rest, _ := strings.Cut(ack, "|")
	if SyncEntityType(typ) == SyncEntityTypeSyncResetV1 {
		a.reset = ack
		return
	}
	key := typ
	if SyncEntityType(typ) == SyncEntityTypeSyncPendingResetV1 {
		id, _, _ := strings.Cut(rest, "|")
		key = typ + "|" + id
	}
	if a.acks == nil {
		a.acks = make(map[string]string)
	}
	if _, ok := a.acks[key]; !ok {
		a.keys = append(a.keys, key)
	}
	a.acks[key] = ack
}

// Len returns the number of acks List would return.
func (a *SyncAcks) Len() int {
	if a.reset != "" {
		return 1
	}
	return len(a.keys)
}

// List returns the acks to send, in the order their types first appeared.
func (a *SyncAcks) List() []string {
	if a.reset != "" {
		return []string{a.reset}
	}
	out := make([]string, 0, len(a.keys))
	for _, k := range a.keys {
		out = append(out, a.acks[k])
	}
	return out
}

// Clear empties a.
func (a *SyncAcks) Clear() {
	a.keys = nil
	a.acks = nil
	a.reset = ""
}

// AckSync sends the acks in a (POST /sync/ack) and clears a on success. It
// does nothing when a is empty. Like the stream, it needs a session token.
// On error a is left unchanged; if the server rejects an ack (a 400 such as
// "Invalid ack type"), every later call fails the same way until you call
// [SyncAcks.Clear].
func (c *Client) AckSync(ctx context.Context, a *SyncAcks, reqEditors ...RequestEditorFn) error {
	if a == nil || a.Len() == 0 {
		return nil
	}
	resp, err := c.SendSyncAckWithResponse(ctx, SyncAckSetDto{Acks: a.List()}, reqEditors...)
	if err := CheckResponse(resp, err); err != nil {
		return err
	}
	a.Clear()
	return nil
}
