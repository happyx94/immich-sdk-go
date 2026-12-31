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
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

	// UploadDir walks a folder: the copy of integration.jpg in a subfolder is
	// skipped, the new photo is sent, and the hidden file and the text file
	// are left out.
	tree := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tree, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	data3 := testJPEG(t)
	for name, b := range map[string][]byte{"sub/copy.jpg": data, "dir-new.JPG": data3, ".hidden.jpg": testJPEG(t), "notes.txt": []byte("x")} {
		if err := os.WriteFile(filepath.Join(tree, filepath.FromSlash(name)), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A dry run first: same answers, nothing sent.
	dry, err := c.UploadDir(ctx, tree, &immich.WalkOptions{Recursive: true}, &immich.UploadMissingOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(dry) != 2 || dry[0].Status != immich.UploadMissingWouldUpload || dry[1].Status != immich.UploadMissingSkipped || dry[1].AssetID != up.Id {
		t.Fatalf("UploadDir dry run: got %d results: %+v", len(dry), dry)
	}
	dirRes, err := c.UploadDir(ctx, tree, &immich.WalkOptions{Recursive: true}, nil)
	for _, r := range dirRes {
		if r.Status == immich.UploadMissingUploaded {
			id := r.AssetID
			defer func() {
				_, _ = c.DeleteAssetsWithResponse(context.Background(), immich.AssetBulkDeleteDto{Ids: []immich.UUID{id}, Force: ptr(true)})
			}()
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(dirRes) != 2 || filepath.Base(dirRes[0].Path) != "dir-new.JPG" || filepath.Base(dirRes[1].Path) != "copy.jpg" {
		t.Fatalf("UploadDir results = %+v", dirRes)
	}
	if dirRes[0].Status != immich.UploadMissingUploaded || dirRes[1].Status != immich.UploadMissingSkipped || dirRes[1].AssetID != up.Id {
		t.Fatalf("UploadDir results = %+v", dirRes)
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

	// A video, for playback and resumable downloads. The bytes are random, so
	// Immich can't transcode it and playback serves the original file.
	video := make([]byte, 3<<20+517)
	if _, err := rand.Read(video); err != nil {
		t.Fatal(err)
	}
	videoPath := t.TempDir() + "/integration.mp4"
	if err := os.WriteFile(videoPath, video, 0o600); err != nil {
		t.Fatal(err)
	}
	vup, err := c.UploadFile(ctx, videoPath)
	if err != nil {
		t.Fatal(err)
	}
	ids = append(ids, vup.Id)

	var vcalls []immich.DownloadProgress
	vbody, err := c.VideoPlaybackWithProgress(ctx, vup.Id, func(p immich.DownloadProgress) { vcalls = append(vcalls, p) })
	if err != nil {
		t.Fatal(err)
	}
	played, err := io.ReadAll(vbody)
	vbody.Close()
	if err != nil || !bytes.Equal(played, video) {
		t.Fatalf("playback: %d bytes (err %v), uploaded %d", len(played), err, len(video))
	}
	if len(vcalls) == 0 || vcalls[len(vcalls)-1].Received != int64(len(video)) {
		t.Fatalf("playback progress %+v", vcalls)
	}
	var perr *immich.APIError
	if b, err := c.VideoPlayback(ctx, up.Id); err == nil {
		b.Close()
		t.Fatal("playback of a photo succeeded")
	} else if !errors.As(err, &perr) || perr.StatusCode != http.StatusNotFound {
		t.Fatalf("playback of a photo: %v", err)
	}

	vdest := t.TempDir() + "/playback.mp4"
	if n, err := c.ResumableDownload(ctx, vup.Id, vdest, &immich.ResumableDownloadOptions{Video: true}); err != nil || n != int64(len(video)) {
		t.Fatalf("ResumableDownload video: n=%d err=%v", n, err)
	}
	if onDisk, err := os.ReadFile(vdest); err != nil || !bytes.Equal(onDisk, video) {
		t.Fatalf("ResumableDownload video wrote %d bytes (err %v)", len(onDisk), err)
	}

	// Cut the first download of the original off partway, then resume it.
	cut := &cutTransport{after: 1 << 20}
	cc, err := immich.NewClient(url, key.JSON201.Secret, immich.WithClient(&http.Client{Transport: cut}))
	if err != nil {
		t.Fatal(err)
	}
	odest := t.TempDir() + "/resumed.mp4"
	if _, err := cc.ResumableDownload(ctx, vup.Id, odest, nil); err == nil {
		t.Fatal("cut-off download succeeded")
	}
	st, err := os.Stat(odest + ".part")
	if err != nil || st.Size() < 1<<20 || st.Size() >= int64(len(video)) {
		t.Fatalf("partial file after the cut: %v", err)
	}
	var rcalls []immich.DownloadProgress
	n, err = cc.ResumableDownload(ctx, vup.Id, odest, &immich.ResumableDownloadOptions{
		OnProgress: func(p immich.DownloadProgress) { rcalls = append(rcalls, p) },
	})
	if err != nil || n != int64(len(video)) {
		t.Fatalf("resumed download: n=%d err=%v", n, err)
	}
	if onDisk, err := os.ReadFile(odest); err != nil || !bytes.Equal(onDisk, video) {
		t.Fatalf("resumed download wrote %d bytes (err %v)", len(onDisk), err)
	}
	if got := cut.lastRange(); got != fmt.Sprintf("bytes=%d-", st.Size()) {
		t.Fatalf("resume sent Range %q, partial file had %d bytes", got, st.Size())
	}
	if cut.lastStatus() != http.StatusPartialContent {
		t.Fatalf("resume got status %d, want 206", cut.lastStatus())
	}
	if len(rcalls) == 0 || rcalls[0].Received <= st.Size() || rcalls[len(rcalls)-1] != (immich.DownloadProgress{Received: n, Total: n}) {
		t.Fatalf("resume progress %+v", rcalls)
	}

	// Open* with an ETag: the same version answers 304.
	var nm *immich.NotModifiedError
	om, err := c.OpenOriginal(ctx, up.Id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(om.Body); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("OpenOriginal: %d bytes (err %v)", len(got), err)
	}
	om.Body.Close()
	if om.ETag == "" || !strings.HasSuffix(om.FileName, ".jpg") || (om.ContentLength != int64(len(data)) && om.ContentLength != -1) || om.LastModified.IsZero() {
		t.Fatalf("OpenOriginal media = %+v", *om)
	}
	if m, err := c.OpenOriginal(ctx, up.Id, &immich.DownloadOptions{IfNoneMatch: om.ETag}); !errors.As(err, &nm) {
		if m != nil {
			m.Body.Close()
		}
		t.Fatalf("OpenOriginal with its own ETag: %v, want NotModifiedError", err)
	}
	// An asset without edits serves the original when asked for the edited version.
	if m, err := c.OpenOriginal(ctx, up.Id, &immich.DownloadOptions{Edited: ptr(true), IfNoneMatch: `"stale"`}); err != nil {
		t.Fatalf("OpenOriginal edited: %v", err)
	} else if got, _ := io.ReadAll(m.Body); !bytes.Equal(got, data) {
		m.Body.Close()
		t.Fatalf("OpenOriginal edited: %d bytes", len(got))
	} else {
		m.Body.Close()
	}
	tm, err := c.OpenThumbnail(ctx, up.Id, immich.AssetMediaSizeThumbnail, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(tm.Body); !bytes.Equal(got, thumb) || tm.ETag == "" || !strings.HasPrefix(tm.FileName, "integration_thumbnail.") || !strings.HasPrefix(tm.ContentType, "image/") {
		t.Fatalf("OpenThumbnail: %d bytes, media %+v", len(got), *tm)
	}
	tm.Body.Close()
	if _, err := c.OpenThumbnail(ctx, up.Id, immich.AssetMediaSizeThumbnail, &immich.DownloadOptions{IfNoneMatch: tm.ETag}); !errors.As(err, &nm) {
		t.Fatalf("OpenThumbnail with its own ETag: %v, want NotModifiedError", err)
	}

	// Shared links: one by key that allows downloads, one by slug that doesn't.
	// The client without credentials gets in only through them.
	slug := fmt.Sprintf("sdk-go-%d", time.Now().UnixNano())
	linkAssets := []immich.UUID{up.Id, vup.Id}
	keyLink, err := c.CreateSharedLinkWithResponse(ctx, immich.SharedLinkCreateDto{
		Type: immich.SharedLinkTypeINDIVIDUAL, AssetIds: &linkAssets, AllowDownload: ptr(true),
	})
	must(t, keyLink, err)
	defer func() { _, _ = c.RemoveSharedLinkWithResponse(context.Background(), keyLink.JSON201.Id) }()
	slugLink, err := c.CreateSharedLinkWithResponse(ctx, immich.SharedLinkCreateDto{
		Type: immich.SharedLinkTypeINDIVIDUAL, AssetIds: &linkAssets, AllowDownload: ptr(false),
		Slug: nullable.NewNullableWithValue(slug),
	})
	must(t, slugLink, err)
	defer func() { _, _ = c.RemoveSharedLinkWithResponse(context.Background(), slugLink.JSON201.Id) }()

	byKey := &immich.DownloadOptions{SharedLinkKey: keyLink.JSON201.Key}
	bySlug := &immich.DownloadOptions{SharedLinkSlug: slug}
	if m, err := public.OpenOriginal(ctx, up.Id, byKey); err != nil {
		t.Fatalf("OpenOriginal by link key: %v", err)
	} else if got, _ := io.ReadAll(m.Body); !bytes.Equal(got, data) {
		m.Body.Close()
		t.Fatalf("OpenOriginal by link key: %d bytes", len(got))
	} else {
		m.Body.Close()
	}
	if m, err := public.OpenVideoPlayback(ctx, vup.Id, bySlug); err != nil {
		t.Fatalf("OpenVideoPlayback by link slug: %v", err)
	} else if got, _ := io.ReadAll(m.Body); !bytes.Equal(got, video) {
		m.Body.Close()
		t.Fatalf("OpenVideoPlayback by link slug: %d bytes", len(got))
	} else {
		m.Body.Close()
	}
	if m, err := public.OpenThumbnail(ctx, up.Id, immich.AssetMediaSizeThumbnail, bySlug); err != nil {
		t.Fatalf("OpenThumbnail by link slug: %v", err)
	} else {
		m.Body.Close()
	}
	var aerr *immich.APIError
	if m, err := public.OpenOriginal(ctx, up.Id, bySlug); err == nil {
		m.Body.Close()
		t.Fatal("original through a link without downloads succeeded")
	} else if !errors.As(err, &aerr) || aerr.StatusCode != http.StatusNotFound {
		t.Fatalf("original through a link without downloads: %v", err)
	}
	if m, err := public.OpenOriginal(ctx, up2.Id, byKey); err == nil {
		m.Body.Close()
		t.Fatal("asset outside the link succeeded")
	} else if !errors.As(err, &aerr) || aerr.StatusCode != http.StatusNotFound {
		t.Fatalf("asset outside the link: %v", err)
	}
	if m, err := public.OpenOriginal(ctx, up.Id, nil); err == nil {
		m.Body.Close()
		t.Fatal("OpenOriginal without credentials succeeded")
	} else if !errors.As(err, &aerr) || aerr.StatusCode != http.StatusUnauthorized {
		t.Fatalf("OpenOriginal without credentials: %v", err)
	}

	// Resumable downloads through the links: cut each one off partway, then
	// resume it with a Range request, still without credentials.
	for _, tc := range []struct {
		name string
		opts immich.ResumableDownloadOptions
	}{
		{"original by link key", immich.ResumableDownloadOptions{SharedLinkKey: keyLink.JSON201.Key}},
		{"playback by link slug", immich.ResumableDownloadOptions{Video: true, SharedLinkSlug: slug}},
	} {
		lcut := &cutTransport{after: 1 << 20}
		lc, err := immich.NewClient(url, "", immich.WithClient(&http.Client{Transport: lcut}))
		if err != nil {
			t.Fatal(err)
		}
		dest := t.TempDir() + "/shared.mp4"
		opts := tc.opts
		if _, err := lc.ResumableDownload(ctx, vup.Id, dest, &opts); err == nil {
			t.Fatalf("%s: cut-off download succeeded", tc.name)
		}
		pst, err := os.Stat(dest + ".part")
		if err != nil || pst.Size() == 0 || pst.Size() >= int64(len(video)) {
			t.Fatalf("%s: partial file after the cut: %v", tc.name, err)
		}
		n, err := lc.ResumableDownload(ctx, vup.Id, dest, &opts)
		if err != nil || n != int64(len(video)) {
			t.Fatalf("%s: resumed download: n=%d err=%v", tc.name, n, err)
		}
		if onDisk, err := os.ReadFile(dest); err != nil || !bytes.Equal(onDisk, video) {
			t.Fatalf("%s: resumed download wrote %d bytes (err %v)", tc.name, len(onDisk), err)
		}
		if got := lcut.lastRange(); got != fmt.Sprintf("bytes=%d-", pst.Size()) || lcut.lastStatus() != http.StatusPartialContent {
			t.Fatalf("%s: resume sent Range %q and got %d, partial file had %d bytes", tc.name, got, lcut.lastStatus(), pst.Size())
		}
	}
	if _, err := public.ResumableDownload(ctx, vup.Id, t.TempDir()+"/denied.mp4", &immich.ResumableDownloadOptions{SharedLinkSlug: slug}); !errors.As(err, &aerr) || aerr.StatusCode != http.StatusNotFound {
		t.Fatalf("resumable original through a link without downloads: %v", err)
	}

	// Sync stream: needs the session, not the API key.
	syncTypes := []immich.SyncRequestType{immich.SyncRequestTypeAuthUsersV1, immich.SyncRequestTypeAssetsV2}
	readSync := func(cl *immich.Client, opts *immich.SyncStreamOptions) (map[immich.UUID]bool, *immich.SyncAcks, []immich.SyncEntityType, error) {
		seen := map[immich.UUID]bool{}
		acks := &immich.SyncAcks{}
		var types []immich.SyncEntityType
		for ev, err := range cl.SyncStream(ctx, syncTypes, opts) {
			if err != nil {
				return nil, nil, nil, err
			}
			types = append(types, ev.Type)
			if ev.Type == immich.SyncEntityTypeAssetV2 {
				var a struct {
					ID immich.UUID `json:"id"`
				}
				if err := ev.Decode(&a); err != nil {
					return nil, nil, nil, err
				}
				seen[a.ID] = true
			}
			acks.Add(ev.Ack)
		}
		return seen, acks, types, nil
	}
	if _, _, _, err := readSync(c, nil); !errors.As(err, &aerr) || aerr.StatusCode != http.StatusForbidden {
		t.Fatalf("sync stream with an API key: %v", err)
	}
	seen, acks, types, err := readSync(session, nil)
	if err != nil {
		t.Fatalf("sync stream: %v", err)
	}
	if !seen[up.Id] || !seen[up2.Id] || !seen[vup.Id] || types[0] != immich.SyncEntityTypeAuthUserV1 || types[len(types)-1] != immich.SyncEntityTypeSyncCompleteV1 {
		t.Fatalf("sync stream: types %v, assets %v", types, seen)
	}
	if err := session.AckSync(ctx, acks); err != nil || acks.Len() != 0 {
		t.Fatalf("AckSync: %v", err)
	}
	seen, _, types, err = readSync(session, nil)
	if err != nil || seen[up.Id] || seen[up2.Id] || seen[vup.Id] || types[len(types)-1] != immich.SyncEntityTypeSyncCompleteV1 {
		t.Fatalf("sync stream after ack: types %v, assets %v, err %v", types, seen, err)
	}
	seen, _, _, err = readSync(session, &immich.SyncStreamOptions{Reset: true})
	if err != nil || !seen[up.Id] || !seen[vup.Id] {
		t.Fatalf("sync stream with Reset: assets %v, err %v", seen, err)
	}

	del, err := c.DeleteAssetsWithResponse(ctx, immich.AssetBulkDeleteDto{Ids: ids, Force: ptr(true)})
	must(t, del, err)
}

func ptr[T any](v T) *T { return &v }

// cutTransport cuts off the first response body after `after` bytes, and
// records the Range header and status of the last request.
type cutTransport struct {
	mu     sync.Mutex
	after  int64
	done   bool
	rng    string
	status int
}

func (c *cutTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rng, c.status = req.Header.Get("Range"), resp.StatusCode
	if !c.done && resp.StatusCode == http.StatusOK {
		c.done = true
		resp.Body = &cutBody{ReadCloser: resp.Body, left: c.after}
	}
	return resp, nil
}

func (c *cutTransport) lastRange() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rng
}

func (c *cutTransport) lastStatus() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

type cutBody struct {
	io.ReadCloser
	left int64
}

func (b *cutBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		return 0, io.ErrUnexpectedEOF
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.ReadCloser.Read(p)
	b.left -= int64(n)
	return n, err
}
