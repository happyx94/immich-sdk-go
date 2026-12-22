// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"context"
	"errors"
	"iter"
)

// SearchAll runs a metadata search and yields every matching asset, fetching
// the next page with the cursor the server returns until there are no more.
// filter.Size sets the page size (server default 250, max 1000).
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
	return func(yield func(AssetResponseDto, error) bool) {
		for {
			resp, err := c.SearchAssetsWithResponse(ctx, nil, filter, reqEditors...)
			if err := CheckResponse(resp, err); err != nil {
				yield(AssetResponseDto{}, err)
				return
			}
			if resp.JSON200 == nil {
				yield(AssetResponseDto{}, errors.New("immich: search response has no JSON body"))
				return
			}
			page := resp.JSON200.Assets
			for _, a := range page.Items {
				if !yield(a, nil) {
					return
				}
			}
			next, err := page.NextCursor.Get()
			if err != nil || next == "" || len(page.Items) == 0 {
				return
			}
			filter.Cursor = &next
			filter.Page = nil // the cursor replaces the deprecated page number
		}
	}
}
