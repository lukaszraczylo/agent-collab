package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/lukaszraczylo/agent-collab/examples/hooks"
)

const (
	hooksKey   = "hooks"
	matcherKey = "matcher"
	commandKey = "command"
	matcherSep = "|"
	matchAll   = "*"
)

var hookCommandSub = regexp.MustCompile(`collab hook ([a-z-]+)`)

type hookCommand struct {
	Command string `json:"command"`
}

// wantedHook is one hook of the example settings.
type wantedHook struct {
	event, matcher, command, sub string
	raw                          json.RawMessage
}

// own reports a command that holds nothing but this collab hook: the shipped form or its bare call,
// also with a plain path to collab, which holds no shell syntax. path is that path.
func (w wantedHook) own(command string) (path string, ok bool) {
	m := regexp.MustCompile(`^[ \t]*(?:command -v collab >/dev/null 2>&1 && )?([A-Za-z0-9_.+@~/-]*/)?collab hook ` +
		regexp.QuoteMeta(w.sub) + `(?: \|\| true)?[ \t]*$`).FindStringSubmatch(command)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// calls reports a command that runs this collab hook, also as a part of a longer command.
func (w wantedHook) calls(command string) bool {
	return slices.ContainsFunc(collabCalls(command), func(args []string) bool {
		return len(args) > 1 && args[0] == "hook" && args[1] == w.sub
	})
}

// mentions reports a command that holds the text of this collab hook, run or not.
func (w wantedHook) mentions(command string) bool {
	return regexp.MustCompile(`collab hook ` + regexp.QuoteMeta(w.sub) + `($|[^\w-])`).MatchString(command)
}

// hookGroupEntry is one matcher group of an event. raw stays as read until the group changes.
type hookGroupEntry struct {
	keys    map[string]json.RawMessage
	matcher string
	raw     json.RawMessage
	hooks   []json.RawMessage
}

func wantedHooks() ([]wantedHook, error) {
	data, err := hooks.Files.ReadFile(hooks.SettingsFile)
	if err != nil {
		return nil, fmt.Errorf("read the example hooks: %w", err)
	}
	var example struct {
		Hooks map[string][]struct {
			Matcher string            `json:"matcher"`
			Hooks   []json.RawMessage `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &example); err != nil {
		return nil, fmt.Errorf("parse the example hooks: %w", err)
	}
	var out []wantedHook
	for _, event := range slices.Sorted(maps.Keys(example.Hooks)) {
		for _, group := range example.Hooks[event] {
			for _, raw := range group.Hooks {
				var h hookCommand
				if err := json.Unmarshal(raw, &h); err != nil {
					return nil, fmt.Errorf("parse the example hooks: %w", err)
				}
				sub := hookCommandSub.FindStringSubmatch(h.Command)
				if sub == nil {
					return nil, fmt.Errorf("example hook %q runs no collab hook", h.Command)
				}
				out = append(out, wantedHook{event: event, matcher: group.Matcher, command: h.Command, sub: sub[1], raw: raw})
			}
		}
	}
	return out, nil
}

// mergeHooks adds the example hooks to the settings. It returns one line for each change, and one
// note for each command that names a collab hook and does not run it.
func mergeHooks(keys map[string]json.RawMessage) (changes, notes []string, err error) {
	wanted, err := wantedHooks()
	if err != nil {
		return nil, nil, err
	}
	events := map[string]json.RawMessage{}
	if raw, ok := keys[hooksKey]; ok {
		if err := json.Unmarshal(raw, &events); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", hooksKey, err)
		}
		if events == nil {
			events = map[string]json.RawMessage{}
		}
	}
	for _, w := range wanted {
		groups, err := parseGroups(events[w.event])
		if err != nil {
			return nil, nil, fmt.Errorf("%s.%s: %w", hooksKey, w.event, err)
		}
		notes = append(notes, unrun(groups, w)...)
		groups, done, err := mergeHook(groups, w)
		if err != nil {
			return nil, nil, fmt.Errorf("%s.%s: %w", hooksKey, w.event, err)
		}
		if len(done) == 0 {
			continue
		}
		changes = append(changes, done...)
		raws := make([]json.RawMessage, len(groups))
		for i, g := range groups {
			raws[i] = g.raw
		}
		if events[w.event], err = rawJSON(raws); err != nil {
			return nil, nil, err
		}
	}
	if len(changes) > 0 {
		if keys[hooksKey], err = rawJSON(events); err != nil {
			return nil, nil, err
		}
	}
	return changes, notes, nil
}

// unrun describes each command of the groups that mentions w without a call of it.
func unrun(groups []hookGroupEntry, w wantedHook) []string {
	var notes []string
	for _, g := range groups {
		for _, raw := range g.hooks {
			var h hookCommand
			if json.Unmarshal(raw, &h) == nil && w.mentions(h.Command) && !w.calls(h.Command) {
				notes = append(notes, fmt.Sprintf("%s hook %q names `collab hook %s` but does not run it; it stays", w.event, h.Command, w.sub))
			}
		}
	}
	return notes
}

func parseGroups(raw json.RawMessage) ([]hookGroupEntry, error) {
	if raw == nil {
		return nil, nil
	}
	var raws []json.RawMessage
	if err := json.Unmarshal(raw, &raws); err != nil {
		return nil, err
	}
	groups := make([]hookGroupEntry, len(raws))
	for i, r := range raws {
		g := hookGroupEntry{raw: r}
		if err := json.Unmarshal(r, &g.keys); err != nil {
			return nil, err
		}
		if m, ok := g.keys[matcherKey]; ok {
			if err := json.Unmarshal(m, &g.matcher); err != nil {
				return nil, fmt.Errorf("%s: %w", matcherKey, err)
			}
		}
		if h, ok := g.keys[hooksKey]; ok {
			if err := json.Unmarshal(h, &g.hooks); err != nil {
				return nil, fmt.Errorf("%s: %w", hooksKey, err)
			}
		}
		groups[i] = g
	}
	return groups, nil
}

// mergeHook makes sure that w runs for each of its tools. It widens only a group that holds
// nothing but w, so no other hook gets more tool calls.
func mergeHook(groups []hookGroupEntry, w wantedHook) ([]hookGroupEntry, []string, error) {
	var changes []string
	var matchers []string
	ownGroup, ownHook := -1, -1
	for i := range groups {
		g := &groups[i]
		for j, raw := range g.hooks {
			var h hookCommand
			// A hook of another shape is not a collab hook.
			if json.Unmarshal(raw, &h) != nil || !w.calls(h.Command) {
				continue
			}
			matchers = append(matchers, g.matcher)
			path, own := w.own(h.Command)
			if !own {
				continue
			}
			if ownGroup < 0 {
				ownGroup, ownHook = i, j
			}
			// The user chose the path, so the command stays.
			if path != "" || h.Command == w.command {
				continue
			}
			updated, err := setKey(raw, commandKey, w.command)
			if err != nil {
				return nil, nil, err
			}
			g.hooks[j] = updated
			if err := g.setHooks(); err != nil {
				return nil, nil, err
			}
			changes = append(changes, fmt.Sprintf("update %s: %s -> %s", w.event, h.Command, w.command))
		}
	}
	if len(matchers) == 0 {
		g, err := newGroup(w.matcher, w.raw)
		if err != nil {
			return nil, nil, err
		}
		return append(groups, g), []string{addLine(w, w.matcher)}, nil
	}
	missing := uncovered(w.matcher, matchers)
	if len(missing) == 0 {
		return groups, changes, nil
	}
	if ownGroup < 0 {
		matcher := strings.Join(missing, matcherSep)
		g, err := newGroup(matcher, w.raw)
		if err != nil {
			return nil, nil, err
		}
		return append(groups, g), append(changes, addLine(w, matcher)), nil
	}
	g := &groups[ownGroup]
	matcher := strings.Join(append([]string{g.matcher}, missing...), matcherSep)
	changes = append(changes, fmt.Sprintf("set %s matcher %s -> %s for collab hook %s", w.event, g.matcher, matcher, w.sub))
	if len(g.hooks) == 1 {
		var err error
		if g.raw, err = setKey(g.raw, matcherKey, matcher); err != nil {
			return nil, nil, err
		}
		g.matcher = matcher
		return groups, changes, json.Unmarshal(g.raw, &g.keys)
	}
	moved, err := newGroup(matcher, g.hooks[ownHook])
	if err != nil {
		return nil, nil, err
	}
	g.hooks = slices.Delete(g.hooks, ownHook, ownHook+1)
	if err := g.setHooks(); err != nil {
		return nil, nil, err
	}
	return append(groups, moved), changes, nil
}

// setHooks writes the hooks of the group back into its JSON.
func (g *hookGroupEntry) setHooks() error {
	var err error
	if g.keys[hooksKey], err = rawJSON(g.hooks); err != nil {
		return err
	}
	g.raw, err = rawJSON(g.keys)
	return err
}

func newGroup(matcher string, hook json.RawMessage) (hookGroupEntry, error) {
	g := hookGroupEntry{matcher: matcher, hooks: []json.RawMessage{hook}}
	var err error
	g.raw, err = rawJSON(struct {
		Matcher string            `json:"matcher,omitempty"`
		Hooks   []json.RawMessage `json:"hooks"`
	}{matcher, g.hooks})
	if err != nil {
		return hookGroupEntry{}, err
	}
	return g, json.Unmarshal(g.raw, &g.keys)
}

// uncovered returns the tools of the matcher want that no matcher in have selects.
// A hook without a tool matcher has nothing to cover.
func uncovered(want string, have []string) []string {
	if want == "" {
		return nil
	}
	var out []string
	for tool := range strings.SplitSeq(want, matcherSep) {
		if !slices.ContainsFunc(have, func(m string) bool { return selects(m, tool) }) {
			out = append(out, tool)
		}
	}
	return out
}

// selects reports whether the Claude Code matcher runs its hooks for tool.
func selects(matcher, tool string) bool {
	if matcher == "" || matcher == matchAll {
		return true
	}
	re, err := regexp.Compile(`^(?:` + matcher + `)$`)
	return err == nil && re.MatchString(tool)
}

func addLine(w wantedHook, matcher string) string {
	if matcher != "" {
		return fmt.Sprintf("add %s %s: %s", w.event, matcher, w.command)
	}
	return fmt.Sprintf("add %s: %s", w.event, w.command)
}

// setKey returns the JSON object raw with key set to the string value.
func setKey(raw json.RawMessage, key, value string) (json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, err
	}
	var err error
	if object[key], err = rawJSON(value); err != nil {
		return nil, err
	}
	return rawJSON(object)
}

func rawJSON(v any) (json.RawMessage, error) {
	var out bytes.Buffer
	if err := jsonEncoder(&out).Encode(v); err != nil {
		return nil, fmt.Errorf("encode settings: %w", err)
	}
	return bytes.TrimSpace(out.Bytes()), nil
}
