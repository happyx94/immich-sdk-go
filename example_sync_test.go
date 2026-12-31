// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich_test

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"

	immich "github.com/happyx94/immich-sdk-go"
)

// Keep a local copy of a user's assets up to date. A fake server stands in for
// Immich so the example can run; with a real server, log in first and use the
// session token, since the sync endpoints refuse API keys.
func ExampleClient_SyncStream() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/sync/ack" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		io.WriteString(w, `{"type":"AssetV2","data":{"id":"7a3e33f2-1e4c-4b1a-9a5e-2f5a0f1d3c11","originalFileName":"beach.jpg"},"ack":"AssetV2|a1"}`+"\n")
		io.WriteString(w, `{"type":"AssetDeleteV1","data":{"assetId":"0b9b8f0e-6c51-4d2a-8f43-9d0f5d2b7e20"},"ack":"AssetDeleteV1|a2"}`+"\n")
		io.WriteString(w, `{"type":"SyncCompleteV1","data":{},"ack":"SyncCompleteV1|a3"}`+"\n")
	}))
	defer srv.Close()

	c, err := immich.NewClient(srv.URL, "", immich.WithAccessToken("session-token"))
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()

	var acks immich.SyncAcks
	types := []immich.SyncRequestType{immich.SyncRequestTypeAssetsV2}
	for ev, err := range c.SyncStream(ctx, types, nil) {
		if err != nil {
			_ = c.AckSync(context.WithoutCancel(ctx), &acks) // what was stored before the error still counts
			log.Fatal(err)
		}
		switch ev.Type {
		case immich.SyncEntityTypeAssetV2:
			var a struct {
				OriginalFileName string `json:"originalFileName"`
			}
			if err := ev.Decode(&a); err != nil {
				log.Fatal(err)
			}
			fmt.Println("store", a.OriginalFileName)
		case immich.SyncEntityTypeAssetDeleteV1:
			var d struct {
				AssetID string `json:"assetId"`
			}
			if err := ev.Decode(&d); err != nil {
				log.Fatal(err)
			}
			fmt.Println("remove", d.AssetID)
		case immich.SyncEntityTypeSyncCompleteV1:
			fmt.Println("up to date")
		}
		acks.Add(ev.Ack)
	}
	if err := c.AckSync(ctx, &acks); err != nil {
		log.Fatal(err)
	}
	// Output:
	// store beach.jpg
	// remove 0b9b8f0e-6c51-4d2a-8f43-9d0f5d2b7e20
	// up to date
}
