// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	openapi_types "github.com/oapi-codegen/runtime/types"
)

// DownloadToFile writes an asset's original file to path as it arrives and
// returns the number of bytes written.
//
// The file is written next to path under a temporary name and renamed into
// place once complete, replacing any file already there. If the download fails
// or is cut short, the partial file is removed and path is left as it was. The
// directory must exist, and path must not be a directory.
//
// A new file gets mode 0666 minus the umask. A file that is replaced keeps its
// mode. A symlink at path is replaced by the file, not followed.
func (c *Client) DownloadToFile(ctx context.Context, id openapi_types.UUID, path string, reqEditors ...RequestEditorFn) (n int64, err error) {
	return c.downloadToFile(ctx, id, path, nil, reqEditors...)
}

// DownloadToFileWithProgress is [Client.DownloadToFile] with a progress
// callback. onProgress counts the bytes received from the server, as described
// for [Client.DownloadWithProgress], and every call happens before this one
// returns.
func (c *Client) DownloadToFileWithProgress(ctx context.Context, id openapi_types.UUID, path string, onProgress func(DownloadProgress), reqEditors ...RequestEditorFn) (n int64, err error) {
	return c.downloadToFile(ctx, id, path, onProgress, reqEditors...)
}

func (c *Client) downloadToFile(ctx context.Context, id openapi_types.UUID, path string, onProgress func(DownloadProgress), reqEditors ...RequestEditorFn) (n int64, err error) {
	keepMode, replacing, err := checkDestination(path)
	if err != nil {
		return 0, err
	}

	body, err := c.DownloadWithProgress(ctx, id, onProgress, reqEditors...)
	if err != nil {
		return 0, err
	}
	defer body.Close()

	tmp, err := createTemp(path)
	if err != nil {
		return 0, err
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()

	// net/http reports a body shorter than its Content-Length as
	// io.ErrUnexpectedEOF, so a cut-off download fails here.
	if n, err = io.Copy(tmp, body); err != nil {
		return n, err
	}
	if replacing {
		if err = tmp.Chmod(keepMode); err != nil {
			return n, err
		}
	}
	if err = tmp.Sync(); err != nil {
		return n, err
	}
	if err = tmp.Close(); err != nil {
		return n, err
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return n, err
	}
	return n, nil
}

// checkDestination checks that path is a regular file, a symlink or nothing,
// and returns the mode to keep when a regular file is replaced.
func checkDestination(path string) (keepMode fs.FileMode, replacing bool, err error) {
	st, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return 0, false, nil
	case err != nil:
		return 0, false, err
	case st.Mode().IsRegular():
		return st.Mode().Perm(), true, nil
	case st.Mode()&fs.ModeSymlink != 0:
		// Replaced by a new file; the link target is left alone.
		return 0, false, nil
	default:
		return 0, false, &fs.PathError{Op: "download", Path: path, Err: errors.New("not a regular file")}
	}
}

// createTemp makes an empty file next to path. Unlike os.CreateTemp it uses
// mode 0666, so the umask applies the same way it would to os.Create.
func createTemp(path string) (*os.File, error) {
	dir, base := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	// Keep the temporary name within common 255-byte name limits.
	if len(base) > 200 {
		base = base[:200]
	}
	for range 10 {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, err
		}
		name := filepath.Join(dir, "."+base+"."+hex.EncodeToString(b[:])+".part")
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return f, err
	}
	return nil, &fs.PathError{Op: "download", Path: path, Err: errors.New("could not create a temporary file")}
}
