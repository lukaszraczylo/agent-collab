package gitx

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
)

// Minimum git release that collab supports; git 2.39 and 2.40 reject the --attr-source option.
const (
	MinMajor = 2
	MinMinor = 43
)

const versionArg = "version"

var versionPattern = regexp.MustCompile(`^git version (\d+)\.(\d+)`)

// Version is the major and minor number of a git release.
type Version struct {
	Major, Minor int
}

// String formats v as major.minor.
func (v Version) String() string { return fmt.Sprintf("%d.%d", v.Major, v.Minor) }

// Supported reports whether v is at least MinMajor.MinMinor.
func (v Version) Supported() bool {
	if v.Major != MinMajor {
		return v.Major > MinMajor
	}
	return v.Minor >= MinMinor
}

// MinVersion returns the oldest supported git release.
func MinVersion() Version { return Version{Major: MinMajor, Minor: MinMinor} }

// ParseVersion reads the output of `git version`, for example "git version 2.39.3 (Apple Git-146)".
func ParseVersion(out string) (Version, error) {
	m := versionPattern.FindStringSubmatch(out)
	if m == nil {
		return Version{}, fmt.Errorf("parse git version from %q", out)
	}
	major, err := strconv.Atoi(m[1])
	if err != nil {
		return Version{}, fmt.Errorf("parse git major version %q: %w", m[1], err)
	}
	minor, err := strconv.Atoi(m[2])
	if err != nil {
		return Version{}, fmt.Errorf("parse git minor version %q: %w", m[2], err)
	}
	return Version{Major: major, Minor: minor}, nil
}

// InstalledVersion runs `git version` in dir and parses the result.
func InstalledVersion(ctx context.Context, r Runner, dir string) (Version, error) {
	out, err := r.Run(ctx, dir, versionArg)
	if err != nil {
		return Version{}, fmt.Errorf("run git version: %w", err)
	}
	return ParseVersion(out)
}
