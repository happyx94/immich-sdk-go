// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"strconv"
)

// Errors from the search paging helpers. They come wrapped in a [*PagingError],
// so check them with errors.Is.
var (
	// ErrRepeatedPage means the server returned a next-page token it had
	// already returned, so paging would never end.
	ErrRepeatedPage = errors.New("immich: server returned the same next page twice")
	// ErrInvalidNextPage means the server returned a nextPage that isn't a
	// page number.
	ErrInvalidNextPage = errors.New("immich: server returned a nextPage that isn't a page number")
	// ErrUnsupportedPaging means the server answered a cursor-shaped request
	// (Filter, OrderBy or Cursor set) with a page number, which it won't accept
	// back together with those fields. Usually the server is too old for cursor
	// paging on that endpoint.
	ErrUnsupportedPaging = errors.New("immich: server answered a cursor request with page numbers")
)

// PagingError is returned by the search paging helpers when the server's paging
// answers can't be followed. Err is one of [ErrRepeatedPage],
// [ErrInvalidNextPage] or [ErrUnsupportedPaging].
type PagingError struct {
	Err       error
	Operation string // the generated operation, e.g. "SearchAssets"
	Value     string // the offending nextPage, for ErrInvalidNextPage
}

func (e *PagingError) Error() string {
	if e.Value != "" {
		return fmt.Sprintf("%v (%s: %q)", e.Err, e.Operation, e.Value)
	}
	return fmt.Sprintf("%v (%s)", e.Err, e.Operation)
}

func (e *PagingError) Unwrap() error { return e.Err }

// SearchAssetPages runs a metadata search (POST /search/metadata) and yields one
// page of assets at a time, fetching the next page as you range over it.
// filter.Size sets the page size (server default 250, max 1000).
//
// Both request shapes Immich accepts work: the cursor one (Filter, OrderBy,
// Cursor; Immich v3.2 and newer for metadata search) and the older flat fields,
// which the server pages with page numbers. Leave Cursor and Page unset; the
// iterator fills them in. The caller's filter is not modified.
//
// Stop early by breaking out of the loop. On a request error the iterator
// yields it once with a nil page and stops. If a page arrives with a next-page
// answer that can't be followed (a [*PagingError]), that page is yielded first
// and the error after it. Each range starts again from the first page.
//
//	for page, err := range c.SearchAssetPages(ctx, immich.MetadataSearchDto{Size: &size}) {
//		if err != nil {
//			return err
//		}
//		for _, a := range page {
//			fmt.Println(a.OriginalFileName)
//		}
//	}
func (c *Client) SearchAssetPages(ctx context.Context, filter MetadataSearchDto, reqEditors ...RequestEditorFn) iter.Seq2[[]AssetResponseDto, error] {
	cursorShaped := filter.Filter != nil || filter.OrderBy != nil || filter.Cursor != nil
	return searchPages("SearchAssets", cursorShaped, startToken(filter.Cursor, filter.Page), func(tok *pageToken) (*SearchAssetResponseDto, error) {
		f := filter
		tok.apply(&f.Cursor, &f.Page)
		resp, err := c.SearchAssetsWithResponse(ctx, nil, f, reqEditors...)
		if err := CheckResponse(resp, err); err != nil {
			return nil, err
		}
		if resp.JSON200 == nil {
			return nil, errors.New("immich: search response has no JSON body")
		}
		return &resp.JSON200.Assets, nil
	})
}

// SearchSmartPages runs a smart (CLIP) search (POST /search/smart) and yields one
// page of assets at a time. It needs machine learning enabled on the server.
// See [Client.SearchAssetPages] for how paging works.
//
// Smart search with Filter set only pages on Immich v4. On v3.2 to v3.x it
// returns the first page with no next token, so you get at most Size results;
// use the flat fields there. A server that answers a Filter request with a page
// number gets an [ErrUnsupportedPaging] error after the first page, since page
// numbers can't be sent back together with Filter.
func (c *Client) SearchSmartPages(ctx context.Context, query SmartSearchDto, reqEditors ...RequestEditorFn) iter.Seq2[[]AssetResponseDto, error] {
	cursorShaped := query.Filter != nil || query.Cursor != nil
	return searchPages("SearchSmart", cursorShaped, startToken(query.Cursor, query.Page), func(tok *pageToken) (*SearchAssetResponseDto, error) {
		q := query
		tok.apply(&q.Cursor, &q.Page)
		resp, err := c.SearchSmartWithResponse(ctx, q, reqEditors...)
		if err := CheckResponse(resp, err); err != nil {
			return nil, err
		}
		if resp.JSON200 == nil {
			return nil, errors.New("immich: search response has no JSON body")
		}
		return &resp.JSON200.Assets, nil
	})
}

// SearchAll runs a metadata search and yields every matching asset, one at a
// time. It pages like [Client.SearchAssetPages].
//
// Stop early by breaking out of the loop. On an error, SearchAll yields it
// once with a zero asset and stops.
//
//	for asset, err := range c.SearchAll(ctx, immich.MetadataSearchDto{IsFavorite: &fav}) {
//		if err != nil {
//			return err
//		}
//		fmt.Println(asset.OriginalFileName)
//	}
func (c *Client) SearchAll(ctx context.Context, filter MetadataSearchDto, reqEditors ...RequestEditorFn) iter.Seq2[AssetResponseDto, error] {
	return flatten(c.SearchAssetPages(ctx, filter, reqEditors...))
}

// SearchSmartAll is [Client.SearchAll] for smart search. It pages like
// [Client.SearchSmartPages].
func (c *Client) SearchSmartAll(ctx context.Context, query SmartSearchDto, reqEditors ...RequestEditorFn) iter.Seq2[AssetResponseDto, error] {
	return flatten(c.SearchSmartPages(ctx, query, reqEditors...))
}

// CollectAssets ranges over pages from [Client.SearchAssetPages] or
// [Client.SearchSmartPages] and returns every asset in one slice. Fine for small
// result sets; for a whole library, range over the pages instead. On an error it
// returns the assets collected so far along with the error.
func CollectAssets(pages iter.Seq2[[]AssetResponseDto, error]) ([]AssetResponseDto, error) {
	var all []AssetResponseDto
	for page, err := range pages {
		if err != nil {
			return all, err
		}
		all = append(all, page...)
	}
	return all, nil
}

func flatten(pages iter.Seq2[[]AssetResponseDto, error]) iter.Seq2[AssetResponseDto, error] {
	return func(yield func(AssetResponseDto, error) bool) {
		for page, err := range pages {
			if err != nil {
				yield(AssetResponseDto{}, err)
				return
			}
			for _, a := range page {
				if !yield(a, nil) {
					return
				}
			}
		}
	}
}

// pageToken says where the next page starts. Immich answers a cursor-shaped
// request with nextCursor and a request with the older flat fields with
// nextPage, never both.
type pageToken struct {
	cursor string
	page   int
}

// apply sets the request's cursor or page number. A nil token (first page)
// leaves both as the caller set them.
func (t *pageToken) apply(cursor **string, page **int) {
	if t == nil {
		return
	}
	if t.cursor != "" {
		c := t.cursor
		*cursor, *page = &c, nil
		return
	}
	p := t.page
	*cursor, *page = nil, &p
}

// startToken is where the caller's own request starts, so a server that answers
// with that same position counts as a repeated page.
func startToken(cursor *string, page *int) *pageToken {
	switch {
	case cursor != nil && *cursor != "":
		return &pageToken{cursor: *cursor}
	case page != nil:
		return &pageToken{page: *page}
	default:
		return &pageToken{page: 1}
	}
}

func nextToken(op string, r *SearchAssetResponseDto) (*pageToken, error) {
	if next, err := r.NextCursor.Get(); err == nil && next != "" {
		return &pageToken{cursor: next}, nil
	}
	raw, err := r.NextPage.Get() //nolint:staticcheck // deprecated upstream, still how flat requests page
	if err != nil || raw == "" {
		return nil, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return nil, &PagingError{Err: ErrInvalidNextPage, Operation: op, Value: raw}
	}
	return &pageToken{page: n}, nil
}

func searchPages(op string, cursorShaped bool, start *pageToken, fetch func(*pageToken) (*SearchAssetResponseDto, error)) iter.Seq2[[]AssetResponseDto, error] {
	return func(yield func([]AssetResponseDto, error) bool) {
		var tok *pageToken
		seen := map[pageToken]bool{}
		if start != nil {
			seen[*start] = true
		}
		for {
			r, err := fetch(tok)
			if err != nil {
				yield(nil, err)
				return
			}
			next, err := nextToken(op, r)
			if err == nil && next != nil {
				switch {
				case next.cursor == "" && cursorShaped:
					// Immich rejects page numbers mixed with filter, orderBy or cursor.
					err = &PagingError{Err: ErrUnsupportedPaging, Operation: op}
				case seen[*next]:
					// A server that hands back a token it already gave would loop forever.
					err = &PagingError{Err: ErrRepeatedPage, Operation: op}
				}
			}
			if !yield(r.Items, nil) {
				return
			}
			if err != nil {
				yield(nil, err)
				return
			}
			if next == nil || len(r.Items) == 0 {
				return
			}
			seen[*next] = true
			tok = next
		}
	}
}
