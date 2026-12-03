package commands

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"imgsync/internal/ui"
	"imgsync/state"
	"imgsync/sync"
)

func TestRenderRunReportSuccess(t *testing.T) {
	result := sync.Result{}
	items := []sync.BookmarkResult{
		{
			Bookmark: state.Bookmark{Title: "Series A", Slug: "a"},
			Summary:  sync.Summary{New: 71, NewChapters: []string{"338", "339", "343", "344"}, Skipped: 291, Assumed: 807},
		},
		{
			Bookmark: state.Bookmark{Title: "Series B", Slug: "b"},
			Summary:  sync.Summary{Assumed: 486},
		},
	}
	for _, item := range items {
		result.Totals.Add(item.Summary)
		result.Bookmarks = append(result.Bookmarks, item)
	}

	got := renderRunReportStyled(result, 64*time.Second, false, ui.Style{})
	for _, want := range []string{
		"✓ Sync complete in 1m 04s — 4 chapters, 71 pages downloaded",
		"Series A · Chapter 338-339, 343-344",
		"291 pages unchanged · 1293 chapters assumed · 2 bookmarks",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("report =\n%s\nwant %q", got, want)
		}
	}
}

func TestRenderRunReportAllCaughtUp(t *testing.T) {
	result := sync.Result{Totals: sync.Summary{Skipped: 4}, Bookmarks: []sync.BookmarkResult{{
		Bookmark: state.Bookmark{Slug: "a"},
		Summary:  sync.Summary{Skipped: 4},
	}}}
	got := renderRunReportStyled(result, 42*time.Second, false, ui.Style{})
	if !strings.Contains(got, "✓ All caught up in 42s — no new pages") {
		t.Errorf("report = %q", got)
	}
	if strings.Contains(got, "downloaded") {
		t.Errorf("report should not mention downloads: %q", got)
	}
}

func TestRenderRunReportErrors(t *testing.T) {
	result := sync.Result{Bookmarks: []sync.BookmarkResult{
		{
			Bookmark: state.Bookmark{Title: "Series A", Slug: "a"},
			Summary:  sync.Summary{New: 13, NewChapters: []string{"074"}},
		},
		{
			Bookmark: state.Bookmark{Title: "Series B", Slug: "b"},
			Summary:  sync.Summary{Failed: 3},
		},
		{
			Bookmark: state.Bookmark{Title: "Series C", Slug: "c"},
			Err:      errors.New("HTTP 403"),
		},
	}}
	result.Totals.Add(result.Bookmarks[0].Summary)
	result.Totals.Add(result.Bookmarks[1].Summary)
	result.Totals.FailedBookmarks = 1

	got := renderRunReportStyled(result, 5*time.Second, false, ui.Style{})
	for _, want := range []string{
		"✗ Sync finished with 2 problems in 5s",
		"Downloaded",
		"Series A · Chapter 074",
		"Problems",
		"Series B\n    3 pages failed",
		"Series C\n    HTTP 403",
		"1 chapter, 13 pages downloaded",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("report =\n%s\nwant %q", got, want)
		}
	}
}

func TestRenderRunReportErrorsShowsPartialDownloads(t *testing.T) {
	result := sync.Result{Bookmarks: []sync.BookmarkResult{
		{
			Bookmark: state.Bookmark{Title: "Series A", Slug: "a"},
			Summary:  sync.Summary{New: 4, NewChapters: []string{"001"}},
		},
		{
			Bookmark: state.Bookmark{Title: "Series B", Slug: "b"},
			Summary:  sync.Summary{New: 2, NewChapters: []string{"002"}, Failed: 1},
		},
	}}
	result.Totals.Add(result.Bookmarks[0].Summary)
	result.Totals.Add(result.Bookmarks[1].Summary)

	got := renderRunReportStyled(result, 5*time.Second, false, ui.Style{})
	downloadedAt := strings.Index(got, "Downloaded")
	problemsAt := strings.Index(got, "Problems")
	seriesAAt := strings.Index(got, "Series A · Chapter 001")
	seriesBAt := strings.Index(got, "Series B · Chapter 002")
	if downloadedAt == -1 || problemsAt == -1 || seriesAAt == -1 || seriesBAt == -1 {
		t.Fatalf("report is missing a section or downloaded chapter: %s", got)
	}
	if !(downloadedAt < seriesAAt && seriesAAt < problemsAt && seriesBAt < problemsAt) {
		t.Errorf("completed downloads should be listed before problems: %s", got)
	}
	if !strings.Contains(got, "Series B\n    1 page failed") {
		t.Errorf("partial bookmark problem is missing: %s", got)
	}
}

func TestRenderRunReportErrorsWithoutDownloads(t *testing.T) {
	result := sync.Result{Bookmarks: []sync.BookmarkResult{{
		Bookmark: state.Bookmark{Title: "Series A", Slug: "a"},
		Summary:  sync.Summary{Failed: 1},
	}}}
	result.Totals.Add(result.Bookmarks[0].Summary)

	got := renderRunReportStyled(result, 5*time.Second, false, ui.Style{})
	if strings.Contains(got, "Downloaded") {
		t.Errorf("report should omit an empty downloaded section: %s", got)
	}
	if !strings.Contains(got, "Problems") || !strings.Contains(got, "1 page failed") {
		t.Errorf("report is missing its problem details: %s", got)
	}
}

func TestRenderRunReportDryRunErrorsUseWouldDownload(t *testing.T) {
	result := sync.Result{Bookmarks: []sync.BookmarkResult{
		{
			Bookmark: state.Bookmark{Title: "Series A", Slug: "a"},
			Summary:  sync.Summary{New: 1, NewChapters: []string{"001"}},
		},
		{
			Bookmark: state.Bookmark{Title: "Series B", Slug: "b"},
			Summary:  sync.Summary{Failed: 1},
		},
	}}
	result.Totals.Add(result.Bookmarks[0].Summary)
	result.Totals.Add(result.Bookmarks[1].Summary)

	got := renderRunReportStyled(result, 5*time.Second, true, ui.Style{})
	if !strings.Contains(got, "Would download") {
		t.Errorf("dry-run report should say Would download: %s", got)
	}
	if strings.Contains(got, "Downloaded\n") {
		t.Errorf("dry-run report should not say Downloaded: %s", got)
	}
}

func TestRenderInterrupt(t *testing.T) {
	summary := sync.Summary{New: 18, NewChapters: []string{"338"}}
	result := sync.Result{Totals: summary, Bookmarks: []sync.BookmarkResult{{
		Bookmark: state.Bookmark{Title: "Series A", Slug: "a"},
		Summary:  summary,
		Err:      context.Canceled,
	}}}
	got := renderInterruptStyled(result, 42*time.Second, ui.Style{})
	for _, want := range []string{
		"⚠ Interrupted after 42s — progress saved, rerun to continue",
		"1 chapter, 18 pages downloaded",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("report =\n%s\nwant %q", got, want)
		}
	}
}
