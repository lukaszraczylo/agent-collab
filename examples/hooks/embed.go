// Package hooks embeds the example hooks, which `collab hooks install` writes.
package hooks

import "embed"

// SettingsFile names the Claude Code hooks in Files.
const SettingsFile = "claude-settings.json"

// Files holds the Claude Code settings and the git hooks, each under its file name.
//
//go:embed claude-settings.json pre-commit pre-merge-commit post-commit
var Files embed.FS
