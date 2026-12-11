// Package diffx parses zero-context git diffs for the revert guard and the leftover checks.
package diffx

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/lukaszraczylo/agent-collab/internal/gitx"
)

// ErrMalformed means the diff text does not follow the git patch format.
var ErrMalformed = errors.New("malformed diff")

const (
	filePrefix     = "diff --git "
	hunkPrefix     = "@@ "
	newFilePrefix  = "new file mode "
	delFilePrefix  = "deleted file mode "
	binaryPrefix   = "Binary files "
	noNewlineMark  = '\\'
	oldSidePrefix  = "a/"
	pathPairFixed  = 5 // len("a/" + " b/") plus the shared path counted twice
	pathPairSlash  = 2
	removedMarker  = '-'
	addedMarker    = '+'
	hunkGroupCount = 5
	defaultCount   = 1
)

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// Hunk is one zero-context change. A count of 0 means the side has no lines.
type Hunk struct {
	// Added holds the new-side lines, which start at NewStart.
	Added    []string
	OldStart int
	OldCount int
	NewStart int
	NewCount int
}

// File is the diff of one path.
type File struct {
	Path    string
	Hunks   []Hunk
	Binary  bool
	Added   bool
	Deleted bool
}

// Parse reads the output of `git diff -U0 --no-renames` with the a/ and b/ prefixes.
func Parse(patch string) ([]File, error) {
	var files []File
	var oldLeft, newLeft int
	for line := range strings.SplitSeq(patch, "\n") {
		if oldLeft > 0 || newLeft > 0 {
			var err error
			if oldLeft, newLeft, err = consumeBody(&files[len(files)-1], line, oldLeft, newLeft); err != nil {
				return nil, err
			}
			continue
		}
		var err error
		switch {
		case strings.HasPrefix(line, filePrefix):
			var path string
			if path, err = pathOf(strings.TrimPrefix(line, filePrefix)); err != nil {
				return nil, err
			}
			files = append(files, File{Path: path})
		case strings.HasPrefix(line, hunkPrefix):
			if len(files) == 0 {
				return nil, fmt.Errorf("%w: hunk before file header", ErrMalformed)
			}
			var h Hunk
			if h, err = parseHunk(line); err != nil {
				return nil, err
			}
			f := &files[len(files)-1]
			f.Hunks = append(f.Hunks, h)
			oldLeft, newLeft = h.OldCount, h.NewCount
		default:
			markFlags(files, line)
		}
	}
	return files, nil
}

func markFlags(files []File, line string) {
	if len(files) == 0 {
		return
	}
	f := &files[len(files)-1]
	switch {
	case strings.HasPrefix(line, newFilePrefix):
		f.Added = true
	case strings.HasPrefix(line, delFilePrefix):
		f.Deleted = true
	case strings.HasPrefix(line, binaryPrefix):
		f.Binary = true
	}
}

func consumeBody(f *File, line string, oldLeft, newLeft int) (int, int, error) {
	if line == "" {
		return 0, 0, fmt.Errorf("%w: empty line inside hunk of %s", ErrMalformed, f.Path)
	}
	h := &f.Hunks[len(f.Hunks)-1]
	switch line[0] {
	case removedMarker:
		oldLeft--
	case addedMarker:
		newLeft--
		h.Added = append(h.Added, line[1:])
	case noNewlineMark:
	default:
		return 0, 0, fmt.Errorf("%w: unexpected line inside hunk of %s", ErrMalformed, f.Path)
	}
	if oldLeft < 0 || newLeft < 0 {
		return 0, 0, fmt.Errorf("%w: hunk of %s longer than its header", ErrMalformed, f.Path)
	}
	return oldLeft, newLeft, nil
}

func parseHunk(line string) (Hunk, error) {
	m := hunkHeader.FindStringSubmatch(line)
	if len(m) != hunkGroupCount {
		return Hunk{}, fmt.Errorf("%w: hunk header %q", ErrMalformed, line)
	}
	var n [hunkGroupCount - 1]int
	for i := range n {
		n[i] = defaultCount
		if m[i+1] == "" {
			continue
		}
		v, err := strconv.Atoi(m[i+1])
		if err != nil {
			return Hunk{}, fmt.Errorf("%w: hunk header %q: %w", ErrMalformed, line, err)
		}
		n[i] = v
	}
	return Hunk{OldStart: n[0], OldCount: n[1], NewStart: n[2], NewCount: n[3]}, nil
}

// pathOf extracts the shared path from `a/P b/P`. --no-renames makes both sides equal.
func pathOf(rest string) (string, error) {
	if strings.HasPrefix(rest, `"`) {
		quoted, err := strconv.QuotedPrefix(rest)
		if err != nil {
			return "", fmt.Errorf("%w: quoted path in %q: %w", ErrMalformed, rest, err)
		}
		unq, err := strconv.Unquote(quoted)
		if err != nil || !strings.HasPrefix(unq, oldSidePrefix) {
			return "", fmt.Errorf("%w: quoted path in %q", ErrMalformed, rest)
		}
		return strings.TrimPrefix(unq, oldSidePrefix), nil
	}
	n := len(rest) - pathPairFixed
	if n < 1 || n%2 != 0 {
		return "", fmt.Errorf("%w: file header %q", ErrMalformed, rest)
	}
	half := n / 2
	path := rest[pathPairSlash : pathPairSlash+half]
	if rest != oldSidePrefix+path+" b/"+path {
		return "", fmt.Errorf("%w: file header %q", ErrMalformed, rest)
	}
	return path, nil
}

// Diff runs a zero-context diff of base against head and parses it.
func Diff(ctx context.Context, git gitx.Runner, dir, base, head string) ([]File, error) {
	out, err := git.Run(ctx, dir, "-c", "core.quotePath=false", "diff", "-U0", "--no-renames",
		"--no-ext-diff", "--no-color", "--src-prefix=a/", "--dst-prefix=b/", base, head, "--")
	if err != nil {
		return nil, fmt.Errorf("diff %s %s: %w", base, head, err)
	}
	files, err := Parse(out)
	if err != nil {
		return nil, fmt.Errorf("diff %s %s: %w", base, head, err)
	}
	return files, nil
}

// Names lists the paths that differ between base and head, sorted by git.
func Names(ctx context.Context, git gitx.Runner, dir, base, head string) ([]string, error) {
	out, err := git.Run(ctx, dir, "diff", "--name-only", "--no-renames", "--no-ext-diff", "-z", base, head, "--")
	if err != nil {
		return nil, fmt.Errorf("diff names %s %s: %w", base, head, err)
	}
	return SplitNUL(out), nil
}

// SplitNUL splits NUL-separated git output and drops empty items.
func SplitNUL(out string) []string {
	var items []string
	for item := range strings.SplitSeq(out, "\x00") {
		if item != "" {
			items = append(items, item)
		}
	}
	return items
}
