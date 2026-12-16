package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"time"
)

// Every list the app shows (sessions, a session's timeline, today's blocked
// and allowed findings, the review rules) comes in numbered pages of
// pageSize, newest first. Page 1 returns as_of, its "now"; later pages pass
// it back with --as-of so items that arrive while the developer pages do not
// shift the rows.

const pageSize = 10

// pageInfo is a list's page metadata.
type pageInfo struct {
	Number int       `json:"number"`
	Size   int       `json:"size"`
	Total  int       `json:"total"`
	Pages  int       `json:"pages"`
	AsOf   time.Time `json:"as_of"`
}

// pageReq is the page a caller asked for.
type pageReq struct {
	Number int
	AsOf   time.Time
}

func (r pageReq) offset() int { return (r.Number - 1) * pageSize }

func (r pageReq) offsetFor(size int) int { return (r.Number - 1) * size }

// pageFlags registers --page and --as-of on fs. The returned func, called
// after fs.Parse, validates them; with no --as-of, as_of is now to the
// second, in UTC.
func pageFlags(fs *flag.FlagSet) func(now time.Time) (pageReq, error) {
	page := fs.String("page", "1", "the page of results to show, 10 per page, newest first")
	asOf := fs.String("as-of", "", "the as_of time page 1 returned, so later pages do not shift (RFC3339)")
	return func(now time.Time) (pageReq, error) {
		n, err := strconv.Atoi(*page)
		if err != nil || n < 1 {
			return pageReq{}, errors.New("--page must be a positive whole number")
		}
		req := pageReq{Number: n, AsOf: now.Truncate(time.Second).UTC()}
		if *asOf != "" {
			at, err := time.Parse(time.RFC3339, *asOf)
			if err != nil {
				return pageReq{}, errors.New("--as-of must be an RFC3339 time")
			}
			req.AsOf = at.UTC()
		}
		return req, nil
	}
}

// printPageLine is the text form of a page: where it is, and how to ask for
// the next one.
func printPageLine(w io.Writer, p pageInfo, items string) {
	fmt.Fprintf(w, "\nPage %d of %d (%d %s)\n", p.Number, p.Pages, p.Total, items)
	if p.Number < p.Pages {
		fmt.Fprintf(w, "next page: --page %d --as-of %s\n", p.Number+1, p.AsOf.Format(time.RFC3339))
	}
}

// newPageInfo describes page req of a list of total items.
func newPageInfo(total int, req pageReq) pageInfo {
	return newPageInfoSize(total, req, pageSize)
}

func newPageInfoSize(total int, req pageReq, size int) pageInfo {
	if size < 1 {
		panic("page size must be positive")
	}
	return pageInfo{Number: req.Number, Size: size, Total: total,
		Pages: max(1, (total+size-1)/size), AsOf: req.AsOf}
}

// pageOf slices one page from an ordered, already as_of-filtered list. A page
// past the end is empty, not an error.
func pageOf[T any](items []T, req pageReq) ([]T, pageInfo) {
	return pageOfSize(items, req, pageSize)
}

// pageOfSize slices one page using an explicit bounded projection size.
// Legacy callers continue through pageOf and retain the ten-row contract.
func pageOfSize[T any](items []T, req pageReq, size int) ([]T, pageInfo) {
	info := newPageInfoSize(len(items), req, size)
	start := min(req.offsetFor(size), len(items))
	end := min(start+size, len(items))
	out := make([]T, end-start)
	copy(out, items[start:end])
	return out, info
}
