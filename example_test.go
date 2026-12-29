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
	"os"
	"time"

	immich "github.com/happyx94/immich-sdk-go"
)

// A fake server stands in for Immich here so the example can run.
func Example() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"res":"pong"}`)
	}))
	defer srv.Close()

	c, err := immich.NewClient(srv.URL, "your-api-key")
	if err != nil {
		log.Fatal(err)
	}
	resp, err := c.PingServerWithResponse(context.Background())
	if err := immich.CheckResponse(resp, err); err != nil {
		log.Fatal(err)
	}
	fmt.Println(resp.JSON200.Res)
	// Output: pong
}

func ExampleNewClient() {
	c, err := immich.NewClient("https://photos.example.com", os.Getenv("IMMICH_API_KEY"),
		immich.WithClient(&http.Client{Timeout: 30 * time.Second}))
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()

	albums, err := c.GetAllAlbumsWithResponse(ctx, nil)
	if err := immich.CheckResponse(albums, err); err != nil {
		log.Fatal(err)
	}
	for _, a := range *albums.JSON200 {
		fmt.Println(a.AlbumName, a.AssetCount)
	}
}

func ExampleClient_UploadFile() {
	c, err := immich.NewClient("https://photos.example.com", os.Getenv("IMMICH_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.UploadFile(context.Background(), "IMG_0001.jpg")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Id, res.Status) // status is "created" or "duplicate"
}

// Preview a folder with a dry run, then upload what is missing and print
// progress as it goes.
func ExampleClient_UploadDir() {
	c, err := immich.NewClient("https://photos.example.com", os.Getenv("IMMICH_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	walk := &immich.WalkOptions{Recursive: true, Exclude: []string{"Thumbs/**"}}

	preview, err := c.UploadDir(ctx, "Camera", walk, &immich.UploadMissingOptions{DryRun: true})
	if err != nil {
		log.Fatal(err)
	}
	counts := map[immich.UploadMissingStatus]int{}
	for _, r := range preview {
		counts[r.Status]++
	}
	fmt.Printf("%d files: %d to send, %d already there, %d failed\n", len(preview),
		counts[immich.UploadMissingWouldUpload], counts[immich.UploadMissingSkipped], counts[immich.UploadMissingFailed])

	res, err := c.UploadDir(ctx, "Camera", walk, &immich.UploadMissingOptions{
		OnProgress: func(p immich.UploadMissingProgress) {
			fmt.Printf("\r%d/%d bytes", p.AllSent, p.AllQueued)
		},
		OnResult: func(r immich.UploadMissingResult) {
			if r.Status == immich.UploadMissingFailed {
				fmt.Printf("\n%s: %v\n", r.Path, r.Err)
			}
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("\ndone, %d files\n", len(res))
}

func ExampleClient_SearchSmartWithResponse() {
	c, err := immich.NewClient("https://photos.example.com", os.Getenv("IMMICH_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}
	query := "dog on the beach"
	resp, err := c.SearchSmartWithResponse(context.Background(), immich.SmartSearchDto{Query: &query})
	if err := immich.CheckResponse(resp, err); err != nil {
		log.Fatal(err)
	}
	for _, a := range resp.JSON200.Assets.Items {
		fmt.Println(a.Id, a.OriginalFileName)
	}
}

func ExampleClient_Download() {
	c, err := immich.NewClient("https://photos.example.com", os.Getenv("IMMICH_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}
	var asset immich.AssetResponseDto // from a search or album listing
	body, err := c.Download(context.Background(), asset.Id)
	if err != nil {
		log.Fatal(err)
	}
	defer body.Close()
	f, err := os.Create(asset.OriginalFileName)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	if _, err := io.Copy(f, body); err != nil {
		log.Fatal(err)
	}
}
