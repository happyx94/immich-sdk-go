// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// makeTree creates files (and their folders) under a temp dir. A name ending
// in "/" makes an empty folder.
func makeTree(t *testing.T, names ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, n := range names {
		p := filepath.Join(root, filepath.FromSlash(n))
		if strings.HasSuffix(n, "/") {
			if err := os.MkdirAll(p, 0o700); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(n), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func relAll(t *testing.T, root string, paths []string) []string {
	t.Helper()
	out := []string{}
	for _, p := range paths {
		r, err := filepath.Rel(root, p)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, filepath.ToSlash(r))
	}
	return out
}

var walkTree = []string{
	"a.jpg", "b.JPG", "c.txt", "d.mp4", "noext", ".hidden.jpg", "e.xmp", "x.heic",
	"2024/01/p.jpg", "2024/01/q.png", "2024/02/r.jpg", "2024/notes.md",
	".thumbs/t.jpg", "node_modules/m.jpg", "a/b.jpg", "a.b/c.jpg", "empty/",
}

func TestFindFiles(t *testing.T) {
	root := makeTree(t, walkTree...)
	cases := []struct {
		name string
		opts *WalkOptions
		want []string
	}{
		{"defaults", nil, []string{"a.jpg", "b.JPG", "d.mp4", "x.heic"}},
		{"recursive", &WalkOptions{Recursive: true}, []string{
			"2024/01/p.jpg", "2024/01/q.png", "2024/02/r.jpg", "a.b/c.jpg", "a.jpg", "a/b.jpg", "b.JPG", "d.mp4",
			"node_modules/m.jpg", "x.heic"}},
		{"hidden", &WalkOptions{Recursive: true, IncludeHidden: true, Include: []string{"*.jpg"}}, []string{
			".hidden.jpg", ".thumbs/t.jpg", "2024/01/p.jpg", "2024/02/r.jpg", "a.b/c.jpg", "a.jpg", "a/b.jpg",
			"node_modules/m.jpg"}},
		{"exclude prunes folder", &WalkOptions{Recursive: true, Exclude: []string{"node_modules", "2024"}}, []string{
			"a.b/c.jpg", "a.jpg", "a/b.jpg", "b.JPG", "d.mp4", "x.heic"}},
		{"include path", &WalkOptions{Recursive: true, Include: []string{"2024/*/*.jpg"}}, []string{
			"2024/01/p.jpg", "2024/02/r.jpg"}},
		{"double star", &WalkOptions{Recursive: true, Include: []string{"**/01/**"}}, []string{
			"2024/01/p.jpg", "2024/01/q.png"}},
		{"double star zero dirs", &WalkOptions{Recursive: true, Include: []string{"**/a.jpg"}}, []string{"a.jpg"}},
		{"glob is case sensitive", &WalkOptions{Include: []string{"*.jpg"}}, []string{"a.jpg"}},
		{"class", &WalkOptions{Include: []string{"[a-c].*"}}, []string{"a.jpg", "b.JPG"}},
		{"negated class", &WalkOptions{Include: []string{"[!a]*"}}, []string{"b.JPG", "d.mp4", "x.heic"}},
		{"question mark", &WalkOptions{Recursive: true, Include: []string{"?.jpg"}}, []string{
			"2024/01/p.jpg", "2024/02/r.jpg", "a.b/c.jpg", "a.jpg", "a/b.jpg", "node_modules/m.jpg"}},
		{"star does not cross slash", &WalkOptions{Recursive: true, Include: []string{"2024/*.jpg"}}, []string{}},
		{"exclude file", &WalkOptions{Exclude: []string{"*.mp4", "/a.jpg"}}, []string{"b.JPG", "x.heic"}},
		{"extensions", &WalkOptions{Extensions: []string{".TXT", "md"}, Recursive: true}, []string{"2024/notes.md", "c.txt"}},
		{"exclude path prunes folder", &WalkOptions{Recursive: true, Exclude: []string{"2024/01"}}, []string{
			"2024/02/r.jpg", "a.b/c.jpg", "a.jpg", "a/b.jpg", "b.JPG", "d.mp4", "node_modules/m.jpg", "x.heic"}},
		{"exclude double star prunes folder", &WalkOptions{Recursive: true, Exclude: []string{"2024/**", "node_modules/"}}, []string{
			"a.b/c.jpg", "a.jpg", "a/b.jpg", "b.JPG", "d.mp4", "x.heic"}},
		{"empty extension entries dropped", &WalkOptions{Extensions: []string{"", ".", "txt"}}, []string{"c.txt"}},
		{"any extension", &WalkOptions{AnyExtension: true, Extensions: []string{"jpg"}}, []string{
			"a.jpg", "b.JPG", "c.txt", "d.mp4", "e.xmp", "noext", "x.heic"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := FindFiles(root, tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			if r := relAll(t, root, got); !reflect.DeepEqual(r, tc.want) {
				t.Fatalf("got %q\nwant %q", r, tc.want)
			}
		})
	}
}

func TestFindFilesOrderIsByRelativePath(t *testing.T) {
	// Walk order would give a/x.jpg before a.jpg; byte order puts "." (0x2E)
	// before "/" (0x2F).
	root := makeTree(t, "a/x.jpg", "a.jpg", "a-b.jpg", "B.jpg")
	got, err := FindFiles(root, &WalkOptions{Recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"B.jpg", "a-b.jpg", "a.jpg", "a/x.jpg"}
	if r := relAll(t, root, got); !reflect.DeepEqual(r, want) {
		t.Fatalf("got %q, want %q", r, want)
	}
}

func TestFindFilesSkipsSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	root := makeTree(t, "real.jpg", "dir/in.jpg")
	other := makeTree(t, "outside.jpg")
	if err := os.Symlink(filepath.Join(root, "real.jpg"), filepath.Join(root, "link.jpg")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(root, "linkdir")); err != nil {
		t.Fatal(err)
	}
	got, err := FindFiles(root, &WalkOptions{Recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	if r := relAll(t, root, got); !reflect.DeepEqual(r, []string{"dir/in.jpg", "real.jpg"}) {
		t.Fatalf("got %q", r)
	}
	// The root itself may be a link, also when walking into subfolders.
	if err := os.MkdirAll(filepath.Join(other, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "sub", "deep.jpg"), []byte("deep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "rootlink")
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	got, err = FindFiles(link, &WalkOptions{Recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(link, "outside.jpg"), filepath.Join(link, "sub", "deep.jpg")}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestFindFilesUnicode(t *testing.T) {
	// A combining mark (U+0301) right after "/" or a leading "." must not
	// change where names split or what counts as hidden. Order is by UTF-8
	// bytes, and only A-Z are folded in extensions.
	// Names are picked to list the same on case-insensitive and normalizing
	// file systems (macOS): no two differ only by case, and U+00F8 has no
	// decomposed form.
	root := makeTree(t, "a/\u0301b.jpg", ".\u0301x.jpg", "\u00f8.jpg", "z.jpg", "Y.jpg", "f.I", "f.\u0130")
	got, err := FindFiles(root, &WalkOptions{Recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	if r, want := relAll(t, root, got), []string{"Y.jpg", "a/\u0301b.jpg", "z.jpg", "\u00f8.jpg"}; !reflect.DeepEqual(r, want) {
		t.Fatalf("got %q, want %q", r, want)
	}
	got, err = FindFiles(root, &WalkOptions{Recursive: true, Include: []string{"a/*"}})
	if err != nil {
		t.Fatal(err)
	}
	if r, want := relAll(t, root, got), []string{"a/\u0301b.jpg"}; !reflect.DeepEqual(r, want) {
		t.Fatalf("include a/*: got %q", r)
	}
	got, err = FindFiles(root, &WalkOptions{Extensions: []string{"i"}})
	if err != nil {
		t.Fatal(err)
	}
	if r, want := relAll(t, root, got), []string{"f.I"}; !reflect.DeepEqual(r, want) {
		t.Fatalf("extension i: got %q", r)
	}
}

func TestFindFilesErrors(t *testing.T) {
	root := makeTree(t, "a.jpg")
	for _, bad := range []string{"[abc", "a/[", "", "/", "a//b", "[]", "[!]"} {
		_, err := FindFiles(root, &WalkOptions{Exclude: []string{bad}})
		var pe *PatternError
		if !errors.As(err, &pe) || pe.Pattern != bad {
			t.Errorf("pattern %q: err %v", bad, err)
		}
	}
	if _, err := FindFiles(filepath.Join(root, "nope"), nil); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing root: %v", err)
	}
	var pathErr *fs.PathError
	if _, err := FindFiles(filepath.Join(root, "a.jpg"), nil); !errors.Is(err, syscall.ENOTDIR) || !errors.As(err, &pathErr) {
		t.Errorf("file as root: %v", err)
	}
}

func TestFindFilesUnreadableFolderStops(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a non-root Unix user")
	}
	root := makeTree(t, "a.jpg", "locked/b.jpg")
	locked := filepath.Join(root, "locked")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	if _, err := FindFiles(root, &WalkOptions{Recursive: true}); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("err = %v", err)
	}
	// Not recursive: the folder is never opened.
	if _, err := FindFiles(root, nil); err != nil {
		t.Fatalf("not recursive: %v", err)
	}
}

func TestSegmentMatch(t *testing.T) {
	cases := []struct {
		pat, name string
		want      bool
	}{
		{"*", "", true},
		{"*", "abc", true},
		{"a*c", "abbbc", true},
		{"a*c", "abcd", false},
		{"*.*", "a.b.c", true},
		{"a**b", "axxb", true},
		{"?", "", false},
		{"[]]", "]", true},
		{"[!]]", "a", true},
		{"[!]]", "]", false},
		{"[a-]", "-", true},
		{"[a-c]x", "bx", true},
		{"[a-c]x", "dx", false},
		{"é*", "été", true},
		{"?", "é", true},
	}
	for _, c := range cases {
		if got := segmentMatch(c.pat, c.name); got != c.want {
			t.Errorf("segmentMatch(%q, %q) = %v", c.pat, c.name, got)
		}
	}
}

func TestDefaultMediaExtensionsIsACopy(t *testing.T) {
	a := DefaultMediaExtensions()
	a[0] = "changed"
	if DefaultMediaExtensions()[0] == "changed" {
		t.Fatal("DefaultMediaExtensions shares its slice")
	}
	for _, x := range DefaultMediaExtensions() {
		if x == "xmp" {
			t.Error("xmp sidecars should not be in the list")
		}
	}
	for _, e := range []string{"jpg", "heic", "dng", "mp4", "mov"} {
		found := false
		for _, x := range DefaultMediaExtensions() {
			found = found || x == e
		}
		if !found {
			t.Errorf("%s missing", e)
		}
	}
}

func TestUploadDir(t *testing.T) {
	lib, c := newFakeLibrary(t)
	root := makeTree(t, "x.jpg", "sub/y.jpg", "sub/skip.txt", ".z.jpg")
	lib.known[sha1Hex([]byte("x.jpg"))] = "00000000-0000-4000-8000-0000000000aa"
	res, err := c.UploadDir(context.Background(), root, &WalkOptions{Recursive: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || res[0].Path != filepath.Join(root, "sub", "y.jpg") || res[1].Path != filepath.Join(root, "x.jpg") {
		t.Fatalf("results %+v", res)
	}
	if res[0].Status != UploadMissingUploaded || res[1].Status != UploadMissingSkipped {
		t.Fatalf("statuses %s %s", res[0].Status, res[1].Status)
	}
	if len(lib.uploads) != 1 {
		t.Fatalf("%d uploads", len(lib.uploads))
	}

	// A walk error sends nothing.
	lib.checks = nil
	if res, err := c.UploadDir(context.Background(), root, &WalkOptions{Include: []string{"["}}, nil); res != nil || err == nil {
		t.Fatalf("bad pattern: %v %v", res, err)
	}
	if len(lib.checks) != 0 {
		t.Fatal("checked files after a walk error")
	}

	// A context that ended during the walk sends nothing.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if res, err := c.UploadDir(ctx, root, nil, nil); res != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v %v", res, err)
	}
	if len(lib.checks) != 0 {
		t.Fatal("checked files after cancel")
	}

	// An empty folder makes no requests.
	empty := makeTree(t, "empty/")
	res, err = c.UploadDir(context.Background(), empty, nil, nil)
	if err != nil || len(res) != 0 || len(lib.checks) != 0 {
		t.Fatalf("empty: %v %v %d checks", res, err, len(lib.checks))
	}
}
