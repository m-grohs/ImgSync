package sync

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"imgsync/config"
	"imgsync/discover"
	"imgsync/state"
)

// folderConflict describes an existing series folder that has no pages of the
// bookmark recorded inside it, so writing there may replace unrelated files.
type folderConflict struct {
	slug     string
	path     string
	chapters int
	files    int
	owner    string // another bookmark that owns the folder, when set
}

// seriesFolderChoice is the resolved folder for a bookmark without an explicit
// location. selected is the existing folder to use or the target path to
// create. renameFrom is set when selected must be renamed to target first.
type seriesFolderChoice struct {
	target     string
	selected   string
	renameFrom string
	candidates []string
}

// seriesCandidatePaths returns the title-based folder and the legacy
// slug-derived folder for a bookmark.
func seriesCandidatePaths(b state.Bookmark) (target, legacy string, err error) {
	base, err := config.OutputDir()
	if err != nil {
		return "", "", err
	}
	return filepath.Join(base, discover.SeriesFolderName(b.Title, b.Slug)),
		filepath.Join(base, discover.SeriesFolder(b.Slug)), nil
}

// seriesFolderCandidates returns the title-based target, the legacy slug-based
// folder and every existing directory matching the target name ignoring case.
// Matches are sorted so choosing among more than one is deterministic.
func seriesFolderCandidates(b state.Bookmark) (target, legacy string, matches []string, err error) {
	base, err := config.OutputDir()
	if err != nil {
		return "", "", nil, err
	}
	targetName := discover.SeriesFolderName(b.Title, b.Slug)
	target = filepath.Join(base, targetName)
	legacy = filepath.Join(base, discover.SeriesFolder(b.Slug))

	entries, err := os.ReadDir(base)
	if err != nil {
		if os.IsNotExist(err) {
			return target, legacy, nil, nil
		}
		return "", "", nil, err
	}

	add := func(path string) {
		for _, existing := range matches {
			if existing == path || sameDir(existing, path) {
				return
			}
		}
		matches = append(matches, path)
	}
	for _, entry := range entries {
		path := filepath.Join(base, entry.Name())
		if isDir(path) && strings.EqualFold(entry.Name(), targetName) {
			add(path)
		}
	}
	if isDir(legacy) {
		add(legacy)
	}
	slices.Sort(matches)
	return target, legacy, matches, nil
}

// resolveSeriesFolder picks the on-disk folder for a bookmark. A single
// case-insensitive match is renamed to the title's case; multiple matches are
// left untouched and chosen by preference.
func resolveSeriesFolder(st *state.State, b state.Bookmark) (seriesFolderChoice, error) {
	target, legacy, matches, err := seriesFolderCandidates(b)
	if err != nil {
		return seriesFolderChoice{}, err
	}
	choice := seriesFolderChoice{target: target, selected: target, candidates: matches}

	switch len(matches) {
	case 0:
		return choice, nil
	case 1:
		if sameDir(matches[0], target) {
			return choice, nil
		}
		choice.selected = matches[0]
		choice.renameFrom = matches[0]
		return choice, nil
	default:
		selected, err := chooseSeriesFolder(st, b.Slug, target, legacy, matches)
		if err != nil {
			return seriesFolderChoice{}, err
		}
		choice.selected = selected
		return choice, nil
	}
}

// chooseSeriesFolder prefers the exact title case, then a folder holding pages
// of the bookmark, then the legacy slug folder, then the first sorted match.
func chooseSeriesFolder(st *state.State, slug, target, legacy string, matches []string) (string, error) {
	if slices.Contains(matches, target) {
		return target, nil
	}

	pages, err := st.PagesForBookmark(slug)
	if err != nil {
		return "", err
	}
	owned := map[string]bool{}
	for _, p := range pages {
		if p.Path == "" {
			continue
		}
		for _, match := range matches {
			if withinDir(p.Path, match) {
				owned[match] = true
			}
		}
	}
	for _, match := range matches {
		if owned[match] && samePath(match, legacy) {
			return match, nil
		}
	}
	for _, match := range matches {
		if owned[match] {
			return match, nil
		}
	}
	for _, match := range matches {
		if samePath(match, legacy) {
			return match, nil
		}
	}
	return matches[0], nil
}

// findSeriesFolderConflict reports an existing, non-empty series folder that is
// not associated with the bookmark. Bookmarks with an explicit location are
// exempt: set-location has already integrated their files into the database.
func findSeriesFolderConflict(st *state.State, b state.Bookmark) (*folderConflict, error) {
	choice, err := resolveSeriesFolder(st, b)
	if err != nil {
		return nil, err
	}
	if len(choice.candidates) == 0 {
		return nil, nil
	}
	if len(choice.candidates) > 1 {
		slog.Warn(
			"multiple series folders match the title ignoring case - using one and leaving the others untouched",
			"bookmark", b.Slug, "using", choice.selected, "candidates", choice.candidates,
		)
	}

	owned, err := folderOwnedPath(st, b.Slug, choice.selected)
	if err != nil {
		return nil, err
	}
	if owned {
		return nil, nil
	}

	owner, err := otherOwner(st, b.Slug, choice.selected)
	if err != nil {
		return nil, err
	}
	if owner != "" {
		return &folderConflict{slug: b.Slug, path: choice.selected, owner: owner}, nil
	}

	chapters, files := folderContents(choice.selected)
	if chapters == 0 && files == 0 {
		return nil, nil
	}
	return &folderConflict{slug: b.Slug, path: choice.selected, chapters: chapters, files: files}, nil
}

// folderOwnedPath reports whether the bookmark has data in path. Chapter rows
// count only when the bookmark has no page rows at all, which is the state left
// by unsync; otherwise they cannot tell two candidate folders apart.
func folderOwnedPath(st *state.State, slug, path string) (bool, error) {
	pages, err := st.PagesForBookmark(slug)
	if err != nil {
		return false, err
	}
	for _, p := range pages {
		if p.Path != "" && withinDir(p.Path, path) {
			return true, nil
		}
	}
	if len(pages) > 0 {
		return false, nil
	}
	chapters, err := st.AllChaptersForBookmark(slug)
	if err != nil {
		return false, err
	}
	return len(chapters) > 0, nil
}

// otherOwner returns the slug of a different bookmark that owns path, either
// through stored page paths or by already having chapters in its own folder.
func otherOwner(st *state.State, slug, path string) (string, error) {
	bookmarks, err := st.ListBookmarks()
	if err != nil {
		return "", err
	}
	for _, b := range bookmarks {
		if b.Slug == slug {
			continue
		}
		pages, err := st.PagesForBookmark(b.Slug)
		if err != nil {
			return "", err
		}
		for _, p := range pages {
			if p.Path != "" && withinDir(p.Path, path) {
				return b.Slug, nil
			}
		}
		matches, err := bookmarkFolderMatches(b, path)
		if err != nil {
			return "", err
		}
		if !matches {
			continue
		}
		chapters, err := st.AllChaptersForBookmark(b.Slug)
		if err != nil {
			return "", err
		}
		if len(chapters) > 0 {
			return b.Slug, nil
		}
	}
	return "", nil
}

func bookmarkFolderMatches(b state.Bookmark, path string) (bool, error) {
	if b.Location != "" {
		return samePath(b.Location, path), nil
	}
	target, legacy, err := seriesCandidatePaths(b)
	if err != nil {
		return false, err
	}
	return samePath(target, path) || samePath(legacy, path), nil
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// sameDir reports whether two paths name the same directory, which also covers
// case-insensitive filesystems where only the spelling differs.
func sameDir(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(ai, bi)
}

// withinDir reports whether path is inside dir, comparing clean absolute paths.
func withinDir(path, dir string) bool {
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(dir, abs)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// folderContents counts chapter folders and loose files in an existing folder.
func folderContents(path string) (chapters, files int) {
	entries, err := os.ReadDir(path)
	if err != nil {
		return 0, 0
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".imgsync-") {
			continue
		}
		if entry.IsDir() {
			chapters++
		} else {
			files++
		}
	}
	return chapters, files
}

func (c *folderConflict) contents() string {
	parts := make([]string, 0, 2)
	if c.chapters > 0 {
		parts = append(parts, fmt.Sprintf("%d chapter %s", c.chapters, plural(c.chapters, "folder", "folders")))
	}
	if c.files > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", c.files, plural(c.files, "file", "files")))
	}
	return strings.Join(parts, ", ")
}

// confirmFolderUse asks once whether the existing folder may be used. A
// non-interactive run without --yes fails closed instead of guessing.
func confirmFolderUse(c *folderConflict, assumeYes, interactive bool, in io.Reader) (bool, error) {
	fmt.Printf("series folder for %s already exists and is not linked to this bookmark:\n", c.slug)
	fmt.Printf("  %s\n", c.path)
	if contents := c.contents(); contents != "" {
		fmt.Printf("  %s\n", contents)
	}
	if assumeYes {
		fmt.Println("using it (--yes): files at the same destination path may be overwritten")
		return true, nil
	}
	if !interactive {
		return false, fmt.Errorf(
			"existing series folder %s is not linked to this bookmark; rerun with --yes to use it, or set-location to adopt it",
			c.path,
		)
	}

	fmt.Print("Use it anyway? Files at the same destination path may be overwritten. [y/N] ")
	answer, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes", nil
}

func isInteractive(in io.Reader) bool {
	f, ok := in.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
