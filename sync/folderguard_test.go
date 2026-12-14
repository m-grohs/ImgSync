package sync

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"imgsync/discover"
	"imgsync/fetch"
	"imgsync/state"
)

func TestFindSeriesFolderConflict(t *testing.T) {
	base := t.TempDir()
	t.Setenv("IMGSYNC_OUTPUT", base)

	st, err := state.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const slug = "some-series-abc123"
	const title = "Some Series"
	b := state.Bookmark{Slug: slug, Title: title}
	target := filepath.Join(base, title)
	page := filepath.Join(target, "Chapter 001", "001.webp")

	got, err := findSeriesFolderConflict(st, b)
	if err != nil || got != nil {
		t.Fatalf("empty output dir: conflict = %+v, err = %v", got, err)
	}

	if err := os.MkdirAll(filepath.Dir(page), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(page, []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err = findSeriesFolderConflict(st, b)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.path != target || got.chapters != 1 || got.files != 0 {
		t.Fatalf("unowned folder: conflict = %+v", got)
	}

	// A page recorded inside the folder makes it ours, so no prompt is needed.
	if err := st.UpsertPage(slug, "001", 0, "url", page, "", "", "sha", 3); err != nil {
		t.Fatal(err)
	}
	got, err = findSeriesFolderConflict(st, b)
	if err != nil || got != nil {
		t.Fatalf("owned folder: conflict = %+v, err = %v", got, err)
	}

	// An explicit location is managed by set-location and is never questioned.
	b.Location = filepath.Join(base, "elsewhere")
	got, err = findSeriesFolderConflict(st, b)
	if err != nil || got != nil {
		t.Fatalf("explicit location: conflict = %+v, err = %v", got, err)
	}
}

func TestFolderOwnedByChapterRows(t *testing.T) {
	base := t.TempDir()
	t.Setenv("IMGSYNC_OUTPUT", base)

	st, err := state.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const slug = "known-chapters"
	folder := filepath.Join(base, "Known Chapters")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "001.webp"), []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}

	b := state.Bookmark{Slug: slug, Title: "Known Chapters"}
	got, err := findSeriesFolderConflict(st, b)
	if err != nil || got == nil {
		t.Fatalf("before chapters: conflict = %+v, err = %v", got, err)
	}

	// unsync leaves chapter rows behind; the folder is still ours.
	if err := st.SetChapter(slug, "001", "url", state.ChapterStatusOK, 1); err != nil {
		t.Fatal(err)
	}
	got, err = findSeriesFolderConflict(st, b)
	if err != nil || got != nil {
		t.Fatalf("after chapters: conflict = %+v, err = %v", got, err)
	}
}

func TestFindSeriesFolderConflictLegacy(t *testing.T) {
	base := t.TempDir()
	t.Setenv("IMGSYNC_OUTPUT", base)

	st, err := state.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const slug = "the-genius-knight-of-a-fallen-race-7ba78ec7"
	const title = "The Genius Knight of a Fallen Race"
	legacy := filepath.Join(base, discover.SeriesFolder(slug))
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "001.webp"), []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := findSeriesFolderConflict(st, state.Bookmark{Slug: slug, Title: title})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.path != legacy || got.files != 1 {
		t.Fatalf("legacy folder: conflict = %+v", got)
	}
}

func TestConfirmFolderUse(t *testing.T) {
	c := &folderConflict{slug: "a", path: "/tmp/a", chapters: 2, files: 10}

	for _, tc := range []struct {
		name      string
		answer    string
		assumeYes bool
		want      bool
	}{
		{"yes", "y\n", false, true},
		{"yes long", "yes\n", false, true},
		{"no", "n\n", false, false},
		{"default", "\n", false, false},
		{"eof", "", false, false},
		{"assume yes", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := confirmFolderUse(c, tc.assumeYes, true, strings.NewReader(tc.answer))
			if err != nil || got != tc.want {
				t.Fatalf("confirmFolderUse = %v, %v; want %v, nil", got, err, tc.want)
			}
		})
	}

	if _, err := confirmFolderUse(c, false, false, strings.NewReader("y\n")); err == nil ||
		!strings.Contains(err.Error(), "--yes") {
		t.Fatalf("non-interactive error = %v, want --yes hint", err)
	}
}

func boolPtr(v bool) *bool { return &v }

func TestSyncAllExistingSeriesFolder(t *testing.T) {
	disableProgress(t)
	base := t.TempDir()
	t.Setenv("IMGSYNC_OUTPUT", base)

	var imageRequests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/series/a"):
			_, _ = w.Write([]byte(`<a href="/chapter/1">Chapter 1</a>`))
		case strings.HasPrefix(r.URL.Path, "/chapter/"):
			_, _ = w.Write([]byte(`<img src="/img/1.png">`))
		default:
			imageRequests.Add(1)
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("new"))
		}
	}))
	defer srv.Close()

	run := func(t *testing.T, opts Options) ([]string, string) {
		t.Helper()
		st, err := state.Open(filepath.Join(t.TempDir(), "state.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if _, err := st.UpsertBookmark("a", "id", srv.URL+"/series/a", "Series A"); err != nil {
			t.Fatal(err)
		}

		page := filepath.Join(base, "Series A", "Chapter 001", "001.png")
		if err := os.MkdirAll(filepath.Dir(page), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(page, []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}

		f := fetch.New()
		defer f.Close()
		result, err := SyncAll(t.Context(), f, st, opts)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		return result.Failures(), string(data)
	}

	t.Run("non-interactive fails closed", func(t *testing.T) {
		imageRequests.Store(0)
		failures, data := run(t, Options{Input: strings.NewReader(""), Interactive: boolPtr(false)})
		if len(failures) != 1 || failures[0] != "a" {
			t.Fatalf("failures = %v, want [a]", failures)
		}
		if data != "old" {
			t.Fatalf("existing file = %q, want old", data)
		}
		if n := imageRequests.Load(); n != 0 {
			t.Fatalf("image requests = %d, want 0", n)
		}
	})

	t.Run("declined", func(t *testing.T) {
		imageRequests.Store(0)
		failures, data := run(t, Options{Input: strings.NewReader("n\n")})
		if len(failures) != 0 {
			t.Fatalf("failures = %v, want none", failures)
		}
		if data != "old" {
			t.Fatalf("existing file = %q, want old", data)
		}
		if n := imageRequests.Load(); n != 0 {
			t.Fatalf("image requests = %d, want 0", n)
		}
	})

	t.Run("confirmed", func(t *testing.T) {
		imageRequests.Store(0)
		failures, data := run(t, Options{AssumeYes: true})
		if len(failures) != 0 {
			t.Fatalf("failures = %v, want none", failures)
		}
		if data != "new" {
			t.Fatalf("existing file = %q, want new", data)
		}
		if n := imageRequests.Load(); n != 1 {
			t.Fatalf("image requests = %d, want 1", n)
		}
	})
}

func openSyncTestState(t *testing.T) *state.State {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestSeriesOutRootRenamesSingleCaseVariant(t *testing.T) {
	base := t.TempDir()
	t.Setenv("IMGSYNC_OUTPUT", base)
	st := openSyncTestState(t)

	const slug = "the-last-warrior-abc123"
	const title = "The Last Warrior"
	from := filepath.Join(base, "The last warrior")
	oldPage := filepath.Join(from, "Chapter 001", "001.webp")
	if err := os.MkdirAll(filepath.Dir(oldPage), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldPage, []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertPage(slug, "001", 0, "url", oldPage, "", "", "sha", 3); err != nil {
		t.Fatal(err)
	}

	b := state.Bookmark{Slug: slug, Title: title}
	dryPath, err := seriesOutRoot(st, b, true)
	if err != nil {
		t.Fatal(err)
	}
	if dryPath != from {
		t.Fatalf("dry-run seriesOutRoot = %q, want existing folder %q", dryPath, from)
	}
	if !isDir(from) {
		t.Fatal("dry run must not rename the folder")
	}

	got, err := seriesOutRoot(st, b, false)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(base, title)
	if got != want {
		t.Fatalf("seriesOutRoot = %q, want %q", got, want)
	}
	if !isDir(want) {
		t.Fatalf("expected %s to exist", want)
	}
	if isDir(from) {
		t.Fatalf("case-variant folder %s still exists", from)
	}

	pages, err := st.PagesForBookmark(slug)
	if err != nil {
		t.Fatal(err)
	}
	if wantPage := filepath.Join(want, "Chapter 001", "001.webp"); len(pages) != 1 || pages[0].Path != wantPage {
		t.Fatalf("pages = %+v, want path %q", pages, wantPage)
	}
}

func TestSeriesOutRootKeepsMultipleCaseVariants(t *testing.T) {
	base := t.TempDir()
	t.Setenv("IMGSYNC_OUTPUT", base)
	st := openSyncTestState(t)

	const slug = "the-last-warrior-abc123"
	const title = "The Last Warrior"
	legacy := filepath.Join(base, "the last warrior")
	variant := filepath.Join(base, "The last warrior")
	for _, dir := range []string{legacy, variant} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	b := state.Bookmark{Slug: slug, Title: title}
	got, err := seriesOutRoot(st, b, false)
	if err != nil {
		t.Fatal(err)
	}
	if got != legacy {
		t.Fatalf("seriesOutRoot = %q, want legacy folder %q", got, legacy)
	}
	for _, dir := range []string{legacy, variant} {
		if !isDir(dir) {
			t.Fatalf("multiple matches must not be renamed, %s is missing", dir)
		}
	}

	exact := filepath.Join(base, title)
	if err := os.MkdirAll(exact, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err = seriesOutRoot(st, b, false)
	if err != nil {
		t.Fatal(err)
	}
	if got != exact {
		t.Fatalf("seriesOutRoot = %q, want exact case %q", got, exact)
	}
	if isDir(filepath.Join(base, "the-last-warrior-abc123")) {
		t.Fatal("unexpected renamed folder")
	}
}

func TestFindSeriesFolderConflictCaseVariant(t *testing.T) {
	base := t.TempDir()
	t.Setenv("IMGSYNC_OUTPUT", base)
	st := openSyncTestState(t)

	const slug = "the-last-warrior-abc123"
	const title = "The Last Warrior"
	variant := filepath.Join(base, "The last warrior")
	page := filepath.Join(variant, "Chapter 001", "001.webp")
	if err := os.MkdirAll(filepath.Dir(page), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(page, []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}

	b := state.Bookmark{Slug: slug, Title: title}
	got, err := findSeriesFolderConflict(st, b)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.path != variant || got.chapters != 1 {
		t.Fatalf("case-variant folder: conflict = %+v", got)
	}

	if err := st.UpsertPage(slug, "001", 0, "url", page, "", "", "sha", 3); err != nil {
		t.Fatal(err)
	}
	got, err = findSeriesFolderConflict(st, b)
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("owned case-variant folder: conflict = %+v", got)
	}
}

func TestFindSeriesFolderConflictOwnedByOtherBookmark(t *testing.T) {
	base := t.TempDir()
	t.Setenv("IMGSYNC_OUTPUT", base)
	st := openSyncTestState(t)

	const slug = "the-last-warrior-abc123"
	const other = "other-bookmark"
	variant := filepath.Join(base, "The last warrior")
	page := filepath.Join(variant, "Chapter 001", "001.webp")
	if err := os.MkdirAll(filepath.Dir(page), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(page, []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertBookmark(other, "other-id", "https://example.com/comics/other", "Other"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertPage(other, "001", 0, "url", page, "", "", "sha", 3); err != nil {
		t.Fatal(err)
	}

	b := state.Bookmark{Slug: slug, Title: "The Last Warrior"}
	got, err := findSeriesFolderConflict(st, b)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.owner != other || got.path != variant {
		t.Fatalf("other owner: conflict = %+v", got)
	}

	// Sharing the folder with the other bookmark makes it usable again.
	if err := st.UpsertPage(slug, "001", 0, "url", page, "", "", "sha", 3); err != nil {
		t.Fatal(err)
	}
	got, err = findSeriesFolderConflict(st, b)
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("shared folder: conflict = %+v", got)
	}

	root, err := seriesOutRoot(st, b, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(base, b.Title); root != want {
		t.Fatalf("seriesOutRoot = %q, want %q", root, want)
	}
	if !isDir(filepath.Join(base, b.Title)) {
		t.Fatal("shared folder was not renamed to its title case")
	}
}

func TestSyncAllRenamesCaseInsensitiveSeriesFolder(t *testing.T) {
	disableProgress(t)
	base := t.TempDir()
	t.Setenv("IMGSYNC_OUTPUT", base)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/series/a"):
			_, _ = w.Write([]byte(`<a href="/chapter/1">Chapter 1</a><a href="/chapter/2">Chapter 2</a>`))
		case strings.HasPrefix(r.URL.Path, "/chapter/"):
			_, _ = w.Write([]byte(`<img src="/img/1.png">`))
		default:
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("new"))
		}
	}))
	defer srv.Close()

	st := openSyncTestState(t)
	if _, err := st.UpsertBookmark("a", "id", srv.URL+"/series/a", "Series A"); err != nil {
		t.Fatal(err)
	}

	oldDir := filepath.Join(base, "series a")
	oldPage := filepath.Join(oldDir, "Chapter 001", "001.png")
	if err := os.MkdirAll(filepath.Dir(oldPage), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldPage, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertPage("a", "001", 0, "url", oldPage, "", "", "sha", 3); err != nil {
		t.Fatal(err)
	}

	f := fetch.New()
	defer f.Close()
	result, err := SyncAll(t.Context(), f, st, Options{AssumeYes: true})
	if err != nil {
		t.Fatal(err)
	}
	if failures := result.Failures(); len(failures) != 0 {
		t.Fatalf("failures = %v", failures)
	}

	newDir := filepath.Join(base, "Series A")
	if !isDir(newDir) {
		t.Fatalf("expected %s to exist", newDir)
	}
	if isDir(oldDir) {
		t.Fatalf("case-variant folder %s still exists", oldDir)
	}
	if _, err := os.Stat(filepath.Join(newDir, "Chapter 001", "001.png")); err != nil {
		t.Fatalf("existing page was not moved: %v", err)
	}
	got, err := st.GetPage("a", "002", 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(newDir, "Chapter 002", "001.png"); got == nil || got.Path != want {
		t.Fatalf("new page = %+v, want path %q", got, want)
	}
}
