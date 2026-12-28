// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package immich_test

// Runs against a real, empty Immich server:
//
//	IMMICH_TEST_URL=http://127.0.0.1:2283 go test -tags integration -run Integration -v
//
// It signs up the admin user if the server has none, so never point it at a
// server you care about. .github/workflows/integration.yml starts one with
// Immich's docker compose file.

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	immich "github.com/happyx94/immich-sdk-go"
	"github.com/oapi-codegen/nullable"
)

const (
	testEmail    = "admin@example.com"
	testPassword = "integration-test-password"
)

func must(t *testing.T, resp immich.Response, err error) {
	t.Helper()
	if err := immich.CheckResponse(resp, err); err != nil {
		t.Fatal(err)
	}
}

// testJPEG returns a small JPEG with random pixels, so each run uploads a new file.
func testJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	noise := make([]byte, 64*48*3)
	if _, err := rand.Read(noise); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 64*48; i++ {
		img.Set(i%64, i/64, color.RGBA{noise[3*i], noise[3*i+1], noise[3*i+2], 255})
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestIntegration(t *testing.T) {
	url := os.Getenv("IMMICH_TEST_URL")
	if url == "" {
		t.Skip("IMMICH_TEST_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	public, err := immich.NewClient(url, "")
	if err != nil {
		t.Fatal(err)
	}
	ping, err := public.PingServerWithResponse(ctx)
	must(t, ping, err)
	if ping.JSON200.Res != "pong" {
		t.Fatalf("ping = %q", ping.JSON200.Res)
	}

	// First admin. A 400 means it already exists, which is fine on a rerun.
	signup, err := public.SignUpAdminWithResponse(ctx, immich.SignUpDto{
		Email:    testEmail,
		Password: testPassword,
		Name:     nullable.NewNullableWithValue("Admin"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if signup.StatusCode() != http.StatusCreated && signup.StatusCode() != http.StatusBadRequest {
		t.Fatalf("admin sign-up: %v", immich.CheckResponse(signup, nil))
	}

	login, err := public.LoginWithResponse(ctx, immich.LoginCredentialDto{Email: testEmail, Password: testPassword})
	must(t, login, err)

	session, err := immich.NewClient(url, "", immich.WithAccessToken(login.JSON201.AccessToken))
	if err != nil {
		t.Fatal(err)
	}
	keyName := "integration test"
	key, err := session.CreateApiKeyWithResponse(ctx, immich.ApiKeyCreateDto{
		Name:        &keyName,
		Permissions: []immich.Permission{immich.PermissionAll},
	})
	must(t, key, err)

	c, err := immich.NewClient(url, key.JSON201.Secret)
	if err != nil {
		t.Fatal(err)
	}

	version, err := c.GetServerVersionWithResponse(ctx)
	must(t, version, err)
	got := fmt.Sprintf("v%d.%d.%d", version.JSON200.Major, version.JSON200.Minor, version.JSON200.Patch)
	t.Logf("server %s, client generated from %s", got, immich.ImmichVersion)

	me, err := c.GetMyUserWithResponse(ctx)
	must(t, me, err)
	if me.JSON200.Email != testEmail {
		t.Fatalf("my user = %q", me.JSON200.Email)
	}

	// Upload, then upload again to get a duplicate.
	data := testJPEG(t)
	path := t.TempDir() + "/integration.jpg"
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	up, err := c.UploadFile(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if up.Status != immich.AssetMediaStatusCreated {
		t.Fatalf("upload status = %q", up.Status)
	}
	again, err := c.UploadFile(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if again.Status != immich.AssetMediaStatusDuplicate || again.Id != up.Id {
		t.Fatalf("second upload = %+v", again)
	}

	// UploadMissing skips the file the server has and sends only the new one.
	newPath := t.TempDir() + "/integration-new.jpg"
	data2 := testJPEG(t)
	if err := os.WriteFile(newPath, data2, 0o600); err != nil {
		t.Fatal(err)
	}
	var last immich.UploadMissingProgress
	missing, err := c.UploadMissing(ctx, []string{path, newPath}, &immich.UploadMissingOptions{
		OnProgress: func(p immich.UploadMissingProgress) { last = p },
	})
	if err != nil {
		t.Fatal(err)
	}
	if newSize := int64(len(data2)); last.Path != newPath || last.Sent != newSize || last.AllSent != newSize || last.AllQueued != newSize {
		t.Fatalf("last progress = %+v, want %d bytes of %s", last, newSize, newPath)
	}
	if missing[0].Status != immich.UploadMissingSkipped || missing[0].AssetID != up.Id {
		t.Fatalf("UploadMissing on the uploaded file = %+v", missing[0])
	}
	if missing[1].Status != immich.UploadMissingUploaded || missing[1].AssetID == up.Id {
		t.Fatalf("UploadMissing on the new file = %+v", missing[1])
	}
	newID := missing[1].AssetID
	defer func() {
		_, _ = c.DeleteAssetsWithResponse(context.Background(), immich.AssetBulkDeleteDto{Ids: []immich.UUID{newID}, Force: ptr(true)})
	}()
	newInfo, err := c.GetAssetInfoWithResponse(ctx, newID, nil)
	must(t, newInfo, err)
	if newInfo.JSON200.OriginalFileName != "integration-new.jpg" {
		t.Fatalf("new asset = %q", newInfo.JSON200.OriginalFileName)
	}
	again2, err := c.UploadMissing(ctx, []string{path, newPath}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if again2[0].Status != immich.UploadMissingSkipped || again2[1].Status != immich.UploadMissingSkipped || again2[1].AssetID != newID {
		t.Fatalf("second UploadMissing = %+v", again2)
	}

	info, err := c.GetAssetInfoWithResponse(ctx, up.Id, nil)
	must(t, info, err)
	if info.JSON200.OriginalFileName != "integration.jpg" || info.JSON200.Type != immich.AssetTypeEnumIMAGE {
		t.Fatalf("asset = %+v", info.JSON200)
	}

	name := "integration.jpg"
	found, err := c.SearchAssetsWithResponse(ctx, nil, immich.MetadataSearchDto{OriginalFileName: &name})
	must(t, found, err)
	if len(found.JSON200.Assets.Items) != 1 || found.JSON200.Assets.Items[0].Id != up.Id {
		t.Fatalf("metadata search = %+v", found.JSON200.Assets)
	}

	var all int
	for a, err := range c.SearchAll(ctx, immich.MetadataSearchDto{OriginalFileName: &name}) {
		if err != nil {
			t.Fatal(err)
		}
		if a.Id != up.Id {
			t.Fatalf("SearchAll yielded %s", a.Id)
		}
		all++
	}
	if all != 1 {
		t.Fatalf("SearchAll yielded %d assets", all)
	}

	// A second asset, so an album of two can be paged one asset at a time.
	path2 := t.TempDir() + "/integration2.jpg"
	if err := os.WriteFile(path2, testJPEG(t), 0o600); err != nil {
		t.Fatal(err)
	}
	up2, err := c.UploadFile(ctx, path2)
	if err != nil {
		t.Fatal(err)
	}

	ids := []immich.UUID{up.Id, up2.Id}
	album, err := c.CreateAlbumWithResponse(ctx, immich.CreateAlbumDto{AlbumName: "integration", AssetIds: &ids})
	must(t, album, err)
	albums, err := c.GetAllAlbumsWithResponse(ctx, nil)
	must(t, albums, err)
	var listed bool
	for _, a := range *albums.JSON200 {
		if a.Id == album.JSON201.Id && a.AssetCount == 2 {
			listed = true
		}
	}
	if !listed {
		t.Fatalf("album %s not listed with 2 assets: %+v", album.JSON201.Id, *albums.JSON200)
	}

	// Page through the album one asset at a time, with the flat fields (page
	// numbers) and with a filter (cursor). Only this album is searched, so
	// other assets on the server can't change the result.
	albumIDs := []immich.UUID{album.JSON201.Id}
	for _, tc := range []struct {
		name   string
		filter immich.MetadataSearchDto
	}{
		{"page numbers", immich.MetadataSearchDto{AlbumIds: &albumIDs, Size: ptr(1)}},
		{"cursor", immich.MetadataSearchDto{Filter: &immich.SearchFilter{AlbumIds: &immich.IdsFilter{Any: &albumIDs}}, Size: ptr(1)}},
	} {
		pages, seen := 0, map[immich.UUID]bool{}
		for page, err := range c.SearchAssetPages(ctx, tc.filter) {
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			pages++
			for _, a := range page {
				seen[a.Id] = true
			}
		}
		if !seen[up.Id] || !seen[up2.Id] || len(seen) != 2 || pages < 2 {
			t.Fatalf("%s: %d pages, assets %v", tc.name, pages, seen)
		}
	}

	body, err := c.Download(ctx, up.Id)
	if err != nil {
		t.Fatal(err)
	}
	downloaded, err := io.ReadAll(body)
	body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(downloaded, data) {
		t.Fatalf("downloaded %d bytes, uploaded %d", len(downloaded), len(data))
	}

	dest := t.TempDir() + "/original.jpg"
	n, err := c.DownloadToFile(ctx, up.Id, dest)
	if err != nil {
		t.Fatal(err)
	}
	if onDisk, err := os.ReadFile(dest); err != nil || !bytes.Equal(onDisk, data) || n != int64(len(data)) {
		t.Fatalf("DownloadToFile wrote %d bytes (n=%d, err=%v), uploaded %d", len(onDisk), n, err, len(data))
	}

	var calls []immich.DownloadProgress
	n, err = c.DownloadToFileWithProgress(ctx, up.Id, t.TempDir()+"/progress.jpg", func(p immich.DownloadProgress) {
		calls = append(calls, p)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) == 0 || calls[len(calls)-1].Received != n || n != int64(len(data)) {
		t.Fatalf("download progress %+v for %d bytes", calls, n)
	}
	if total := calls[len(calls)-1].Total; total != n && total != -1 {
		t.Fatalf("download progress Total = %d, want %d or -1", total, n)
	}

	// Thumbnails are made by a background job; wait for it.
	var thumb []byte
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Second) {
		body, err := c.Thumbnail(ctx, up.Id, immich.AssetMediaSizeThumbnail)
		if err != nil {
			continue
		}
		thumb, err = io.ReadAll(body)
		body.Close()
		if err == nil && len(thumb) > 0 {
			break
		}
	}
	if len(thumb) == 0 {
		t.Fatal("no thumbnail after 90s")
	}

	del, err := c.DeleteAssetsWithResponse(ctx, immich.AssetBulkDeleteDto{Ids: ids, Force: ptr(true)})
	must(t, del, err)
}

func ptr[T any](v T) *T { return &v }
