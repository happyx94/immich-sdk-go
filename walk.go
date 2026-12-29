// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// defaultMediaExtensions are the image and video extensions Immich v4.0.1
// accepts (server/src/utils/mime-types.ts), without the sidecar .xmp.
var defaultMediaExtensions = []string{
	"3fr", "3gp", "3gpp", "ari", "arw", "avi", "avif", "bmp", "cap", "cin", "cr2", "cr3", "crw", "dcr",
	"dng", "erf", "fff", "flv", "gif", "heic", "heif", "hif", "iiq", "insp", "insv", "jfif", "jp2", "jpe",
	"jpeg", "jpg", "jxl", "k25", "kdc", "m2t", "m2ts", "m4v", "mkv", "mov", "mp4", "mpe", "mpeg", "mpg",
	"mpo", "mrw", "mts", "mxf", "nef", "nrw", "orf", "ori", "pef", "png", "psd", "raf", "raw", "rw2",
	"rwl", "sr2", "srf", "srw", "svg", "tif", "tiff", "ts", "vob", "webm", "webp", "wmv", "x3f",
}

// DefaultMediaExtensions returns the extensions [FindFiles] keeps when
// [WalkOptions.Extensions] is empty: the image and video types Immich accepts,
// lower case, without the dot. Sidecar files (.xmp) are not in the list. The
// slice is a copy.
func DefaultMediaExtensions() []string {
	return append([]string(nil), defaultMediaExtensions...)
}

// WalkOptions says which files [FindFiles] and [Client.UploadDir] pick from a
// directory. The zero value picks the media files directly in the directory,
// skipping hidden ones.
//
// Patterns in Include and Exclude are matched against the path relative to the
// directory, with "/" between names on every platform. A pattern without a "/"
// is matched against the file or directory name alone, so "*.jpg" matches at
// any depth; a pattern with a "/" is matched against the whole relative path
// ("2024/*/*.jpg"). A leading or trailing "/" is ignored. Syntax: "*" matches
// any run of characters other than "/", "?" one character other than "/",
// "[abc]", "[a-z]" and "[!abc]" one character from (or not from) the set, and
// "**" as a whole path segment matches zero or more directories. There is no
// escape character. Matching is case-sensitive.
type WalkOptions struct {
	// Recursive also picks files in subdirectories, at any depth.
	Recursive bool
	// Include, if not empty, keeps only files that match at least one
	// pattern. It is checked on files only, never on directories.
	Include []string
	// Exclude drops files that match any pattern. A directory that matches
	// is not entered at all.
	Exclude []string
	// IncludeHidden also picks files and enters directories whose name
	// starts with ".". By default they are skipped.
	IncludeHidden bool
	// Extensions keeps only files with one of these extensions; a leading "."
	// is ignored, A-Z match either case, and empty entries are dropped. Empty
	// means [DefaultMediaExtensions].
	Extensions []string
	// AnyExtension turns the extension filter off; Extensions is ignored.
	AnyExtension bool
}

// PatternError is returned by [FindFiles] and [Client.UploadDir] for an
// Include or Exclude pattern that can't be parsed, such as one with an
// unclosed "[".
type PatternError struct {
	Pattern string
}

func (e *PatternError) Error() string {
	return fmt.Sprintf("immich: bad pattern %q", e.Pattern)
}

// FindFiles lists the files under root picked by opts (nil for the
// defaults), sorted by their path relative to root, compared byte by byte.
// Each returned path is root joined with that relative path.
//
// Only regular files are picked. Symbolic links inside root are skipped,
// whether they point to files or directories; root itself may be a link.
// root must be a directory; if it is a file, the error is a [*fs.PathError]
// wrapping syscall.ENOTDIR. An error reading root or any directory it enters
// stops the walk and is returned, as is a bad pattern ([*PatternError]).
func FindFiles(root string, opts *WalkOptions) ([]string, error) {
	var o WalkOptions
	if opts != nil {
		o = *opts
	}
	include, err := compilePatterns(o.Include)
	if err != nil {
		return nil, err
	}
	exclude, err := compilePatterns(o.Exclude)
	if err != nil {
		return nil, err
	}
	exts := map[string]bool{}
	if !o.AnyExtension {
		list := o.Extensions
		if len(list) == 0 {
			list = defaultMediaExtensions
		}
		for _, e := range list {
			if e = asciiLower(strings.TrimPrefix(e, ".")); e != "" {
				exts[e] = true
			}
		}
	}

	info, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("immich: walk: %w", err)
	}
	if !info.IsDir() {
		return nil, &fs.PathError{Op: "walk", Path: root, Err: syscall.ENOTDIR}
	}

	type found struct{ rel, path string }
	var files []found
	// segs is the relative path of dir, one entry per name.
	var walk func(dir, rel string, segs []string) error
	walk = func(dir, rel string, segs []string) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return fmt.Errorf("immich: walk: %w", err)
		}
		for _, e := range entries {
			name := e.Name()
			if !o.IncludeHidden && strings.HasPrefix(name, ".") {
				continue
			}
			childRel := name
			if rel != "" {
				childRel = rel + "/" + name
			}
			childPath := filepath.Join(dir, name)
			childSegs := append(segs[:len(segs):len(segs)], name)
			t := e.Type()
			switch {
			case t&os.ModeSymlink != 0:
				continue
			case t.IsDir():
				if !o.Recursive || matchAny(exclude, childSegs) {
					continue
				}
				if err := walk(childPath, childRel, childSegs); err != nil {
					return err
				}
			case t.IsRegular():
				if !o.AnyExtension && !exts[fileExtension(name)] {
					continue
				}
				if len(include) > 0 && !matchAny(include, childSegs) {
					continue
				}
				if matchAny(exclude, childSegs) {
					continue
				}
				files = append(files, found{childRel, childPath})
			}
		}
		return nil
	}
	if err := walk(root, "", nil); err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].rel < files[j].rel })
	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = f.path
	}
	return paths, nil
}

// UploadDir uploads the files under root that the server doesn't have yet:
// it picks files with [FindFiles] using walk (nil for the defaults) and passes
// them to [Client.UploadMissing] with opts. If the walk fails, nothing is
// uploaded and its error is returned with nil results; if ctx has ended by
// the time the walk is done, nothing is sent and ctx's error is returned with
// nil results. Otherwise the results
// and error are those of UploadMissing, one result per picked file in
// FindFiles order. Set [UploadMissingOptions.DryRun] to see what would be sent
// without sending it.
func (c *Client) UploadDir(ctx context.Context, root string, walk *WalkOptions, opts *UploadMissingOptions, reqEditors ...RequestEditorFn) ([]UploadMissingResult, error) {
	paths, err := FindFiles(root, walk)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.UploadMissing(ctx, paths, opts, reqEditors...)
}

// fileExtension is the text after the last "." in name with A-Z lower-cased,
// or "" if there is none or the only dot starts the name.
func fileExtension(name string) string {
	i := strings.LastIndexByte(name, '.')
	if i <= 0 {
		return ""
	}
	return asciiLower(name[i+1:])
}

// asciiLower lower-cases A-Z only, so extension matching doesn't depend on
// Unicode case rules.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

type pattern struct {
	segs     []string
	baseOnly bool
}

func compilePatterns(list []string) ([]pattern, error) {
	out := make([]pattern, 0, len(list))
	for _, raw := range list {
		p := strings.Trim(raw, "/")
		if p == "" {
			return nil, &PatternError{Pattern: raw}
		}
		segs := strings.Split(p, "/")
		for _, s := range segs {
			if s == "" || !validSegment(s) {
				return nil, &PatternError{Pattern: raw}
			}
		}
		out = append(out, pattern{segs: segs, baseOnly: len(segs) == 1})
	}
	return out, nil
}

// matchAny reports whether any pattern matches path, the relative path one
// entry per name; its last entry is the file or directory name.
func matchAny(ps []pattern, path []string) bool {
	for _, p := range ps {
		if p.baseOnly {
			if segmentMatch(p.segs[0], path[len(path)-1]) {
				return true
			}
		} else if pathMatch(p.segs, path) {
			return true
		}
	}
	return false
}

func pathMatch(p, s []string) bool {
	if len(p) == 0 {
		return len(s) == 0
	}
	if p[0] == "**" {
		return pathMatch(p[1:], s) || (len(s) > 0 && pathMatch(p, s[1:]))
	}
	return len(s) > 0 && segmentMatch(p[0], s[0]) && pathMatch(p[1:], s[1:])
}

// validSegment reports whether every "[" in s has a closing "]".
func validSegment(s string) bool {
	r := []rune(s)
	for i := 0; i < len(r); i++ {
		if r[i] == '[' {
			end := classEnd(r, i)
			if end < 0 {
				return false
			}
			i = end
		}
	}
	return true
}

// classEnd returns the index of the "]" closing the class that starts at
// r[i] == '[', or -1. A "]" right after "[" or "[!" is part of the set.
func classEnd(r []rune, i int) int {
	j := i + 1
	if j < len(r) && r[j] == '!' {
		j++
	}
	if j < len(r) && r[j] == ']' {
		j++
	}
	for ; j < len(r); j++ {
		if r[j] == ']' {
			return j
		}
	}
	return -1
}

func classMatch(set []rune, c rune) bool {
	neg := len(set) > 0 && set[0] == '!'
	if neg {
		set = set[1:]
	}
	hit := false
	for k := 0; k < len(set); k++ {
		if k+2 < len(set) && set[k+1] == '-' {
			if set[k] <= c && c <= set[k+2] {
				hit = true
			}
			k += 2
		} else if set[k] == c {
			hit = true
		}
	}
	return hit != neg
}

// segmentMatch matches one path segment against one pattern segment ("**"
// outside a whole segment acts like "*").
func segmentMatch(pat, name string) bool {
	p, s := []rune(pat), []rune(name)
	pi, si := 0, 0
	starP, starS := -1, 0
	for si < len(s) {
		if pi < len(p) {
			switch p[pi] {
			case '*':
				for pi < len(p) && p[pi] == '*' {
					pi++
				}
				starP, starS = pi, si
				continue
			case '?':
				pi++
				si++
				continue
			case '[':
				end := classEnd(p, pi)
				if classMatch(p[pi+1:end], s[si]) {
					pi = end + 1
					si++
					continue
				}
			default:
				if p[pi] == s[si] {
					pi++
					si++
					continue
				}
			}
		}
		if starP < 0 {
			return false
		}
		starS++
		pi, si = starP, starS
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}
