// Package scope holds the path-prefix arithmetic behind task scopes.
package scope

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// Root is the normalised prefix that covers the whole repository.
const Root = "."

// ErrInvalidPath is returned by Normalize for paths that cannot be repo-relative.
var ErrInvalidPath = errors.New("invalid scope path")

// Claim is the set of prefixes a task holds.
type Claim struct {
	Owner    string
	Prefixes []string
}

// Clash reports a wanted prefix that overlaps a prefix held by another task.
type Clash struct {
	Prefix      string
	Other       string
	OtherPrefix string
}

// Normalize returns p as a cleaned, forward-slash, repo-relative path.
func Normalize(p string) (string, error) {
	if p == "" {
		return "", fmt.Errorf("%w: empty", ErrInvalidPath)
	}
	s := filepath.ToSlash(p)
	if strings.HasPrefix(s, "/") {
		return "", fmt.Errorf("%w: %q is absolute", ErrInvalidPath, p)
	}
	c := path.Clean(s)
	if c == ".." || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("%w: %q escapes the repository", ErrInvalidPath, p)
	}
	return c, nil
}

// Covers reports whether p equals prefix or lies under prefix as a directory.
func Covers(prefix, p string) bool {
	if prefix == Root {
		return true
	}
	return p == prefix || strings.HasPrefix(p, prefix+"/")
}

// Overlap reports whether one of a and b covers the other.
func Overlap(a, b string) bool {
	return Covers(a, b) || Covers(b, a)
}

// overlapFolded is Overlap after lower-casing both prefixes. Lean: Collab.Scope.no_clash_disjoint_by.
func overlapFolded(a, b string) bool {
	return Overlap(strings.ToLower(a), strings.ToLower(b))
}

// Allowed reports whether some prefix in some list covers p.
func Allowed(p string, lists ...[]string) bool {
	for _, l := range lists {
		for _, prefix := range l {
			if Covers(prefix, p) {
				return true
			}
		}
	}
	return false
}

// AllowedFold is Allowed without regard to letter case. Use it only to deny:
// a case-insensitive file system stores Pkg and pkg in one directory.
func AllowedFold(p string, lists ...[]string) bool {
	for _, l := range lists {
		for _, prefix := range l {
			if Covers(strings.ToLower(prefix), strings.ToLower(p)) {
				return true
			}
		}
	}
	return false
}

// Clashes lists every wanted prefix that overlaps a held prefix, compared without case.
// A case-insensitive file system stores Pkg and pkg in one directory. Prefixes covered by a shared path never clash.
// The result is sorted.
func Clashes(want []string, held []Claim, shared []string) []Clash {
	var out []Clash
	for _, w := range want {
		if Allowed(w, shared) {
			continue
		}
		for _, c := range held {
			for _, hp := range c.Prefixes {
				if Allowed(hp, shared) || !overlapFolded(w, hp) {
					continue
				}
				out = append(out, Clash{Prefix: w, Other: c.Owner, OtherPrefix: hp})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Prefix != b.Prefix {
			return a.Prefix < b.Prefix
		}
		if a.Other != b.Other {
			return a.Other < b.Other
		}
		return a.OtherPrefix < b.OtherPrefix
	})
	return out
}
