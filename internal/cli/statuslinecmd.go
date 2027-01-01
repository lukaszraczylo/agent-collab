package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lukaszraczylo/agent-collab/internal/config"
	"github.com/lukaszraczylo/agent-collab/internal/peers"
	"github.com/lukaszraczylo/agent-collab/internal/queue"
	"github.com/lukaszraczylo/agent-collab/internal/registry"
	"github.com/lukaszraczylo/agent-collab/internal/task"
)

const (
	columnsEnv     = "COLUMNS"
	defaultColumns = 80
	// statusMargin is the room that Claude Code takes on the sides of the status line.
	statusMargin  = 4
	maxStatusData = 1 << 20

	statusPrefix = "collab: "
	statusSep    = " | "
	statusMore   = " …"
	heldPrefix   = "held:"
	statusIdle   = "idle"
)

// statuslineCmd prints one line about the repository of the session directory, for the Claude Code status line.
// It reads only, takes no lock and stays silent on every error. The install subcommand writes settings.
func (a *app) statuslineCmd(ctx context.Context, args []string) int {
	if len(args) > 0 {
		if args[0] != subInstall {
			return a.usageError("statusline takes no argument or %s", subInstall)
		}
		return a.statuslineInstall(ctx, args[1:])
	}
	return a.noArgs("statusline", args, func() int {
		commonDir, ok := a.statusRepo(ctx, a.sessionDir())
		if !ok {
			return ExitOK
		}
		parts := a.statusParts(commonDir)
		if len(parts) == 0 {
			// A silent line would look the same as a repository without collab.
			parts = []string{statusIdle}
		}
		a.printf(a.env.Stdout, "%s\n", fitLine(parts, a.statusWidth()))
		return ExitOK
	})
}

// sessionDir returns the directory that Claude Code names on stdin, else the working directory.
func (a *app) sessionDir() string {
	if f, ok := a.env.Stdin.(interface{ Stat() (os.FileInfo, error) }); ok {
		// A run by hand in a terminal must not wait for input.
		if info, err := f.Stat(); err != nil || info.Mode()&os.ModeCharDevice != 0 {
			return a.env.Dir
		}
	}
	var in struct {
		Cwd       string `json:"cwd"`
		Workspace struct {
			CurrentDir string `json:"current_dir"`
		} `json:"workspace"`
	}
	if json.NewDecoder(io.LimitReader(a.env.Stdin, maxStatusData)).Decode(&in) == nil {
		for _, dir := range []string{in.Workspace.CurrentDir, in.Cwd} {
			if filepath.IsAbs(dir) {
				return dir
			}
		}
	}
	return a.env.Dir
}

// statusRepo returns the git common directory of dir when collab is enabled there.
// It runs less git than gitx.Discover, because the status line runs often.
func (a *app) statusRepo(ctx context.Context, dir string) (string, bool) {
	common, err := a.env.Git.Run(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", false
	}
	if top, err := a.env.Git.Run(ctx, dir, "rev-parse", "--show-toplevel"); err == nil {
		_, err = os.Stat(filepath.Join(top, config.FileName))
		return common, err == nil
	}
	_, err = a.env.Git.Run(ctx, common, "cat-file", "-e", "HEAD:"+config.FileName)
	return common, err == nil
}

// statusParts returns the non-zero parts, the most urgent first.
func (a *app) statusParts(commonDir string) []string {
	var parts []string
	count := func(n int, one, many string) {
		switch {
		case n == 1:
			parts = append(parts, "1 "+one)
		case n > 1:
			parts = append(parts, strconv.Itoa(n)+" "+many)
		}
	}
	tasks, unreadable, err := a.registry(commonDir).Scan()
	if err != nil {
		parts = append(parts, "tasks unreadable")
	}
	var live, queued, held, rejected, conflict int
	for _, t := range tasks {
		if !t.State.Live() {
			continue
		}
		live++
		switch t.State {
		case registry.StateRejected:
			rejected++
		case registry.StateConflict:
			conflict++
		case registry.StateQueued:
			queued++
			if strings.HasPrefix(t.Detail, heldPrefix) {
				held++
			}
		case registry.StateActive, registry.StateLanded, registry.StateAbandoned:
		}
	}
	count(rejected, "rejected", "rejected")
	count(conflict, "conflict", "conflict")
	count(held, "held", "held")
	if landing := a.statusLanding(commonDir); landing != "" {
		parts = append(parts, landing)
	}
	count(len(unreadable), "unreadable task", "unreadable tasks")
	if queued > 0 {
		parts = append(parts, "queue "+strconv.Itoa(queued))
	}
	count(a.waitingOffers(commonDir), "offer", "offers")
	count(live, "task", "tasks")
	if sessions := statusSessions(commonDir); sessions != "" {
		parts = append(parts, sessions)
	}
	return parts
}

func (a *app) statusLanding(commonDir string) string {
	cur, ok, err := queue.ReadCurrent(commonDir)
	switch {
	case err != nil:
		return "stale landing"
	case !ok:
		return ""
	case !cur.Alive():
		return "stale landing"
	}
	age := formatAge(a.env.Now().Sub(cur.Started).Truncate(time.Second))
	return fmt.Sprintf("landing %s %s %s", printable(cur.Task), printable(cur.Phase), age)
}

// waitingOffers counts the offers that no session took yet. It releases none.
func (a *app) waitingOffers(commonDir string) int {
	// An invalid offer file is an error beside the valid offers; doctor and status report it.
	offers, _ := task.Offers(a.taskDeps(commonDir))
	n := 0
	for _, o := range offers {
		if o.Waiting(a.env.Now()) {
			n++
		}
	}
	return n
}

// statusSessions counts the running sessions by state. peers.Store.Live deletes dead records, so it reads one by one.
func statusSessions(commonDir string) string {
	entries, err := fs.ReadDir(os.DirFS(commonDir), "collab/peers")
	if err != nil {
		return ""
	}
	store := peers.NewStore(commonDir)
	states := map[string]int{}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		if p, found, err := store.Get(id); err == nil && found && peers.Running(p.Socket) {
			states[peerState(p)]++
		}
	}
	var out []string
	for _, s := range []string{stateBusy, stateIdle, stateAway, stateUnavailable} {
		if n := states[s]; n > 0 {
			out = append(out, strconv.Itoa(n)+" "+s)
		}
	}
	if len(out) == 0 {
		return ""
	}
	return "sessions " + strings.Join(out, " ")
}

// printable keeps printable ASCII, so data cannot control the terminal and one byte is one column.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return -1
		}
		return r
	}, s)
}

func (a *app) statusWidth() int {
	columns, err := strconv.Atoi(a.env.Getenv(columnsEnv))
	if err != nil || columns <= 0 {
		columns = defaultColumns
	}
	return max(columns-statusMargin, 1)
}

// fitLine joins the parts into at most width columns. It drops the last parts first and marks the cut.
func fitLine(parts []string, width int) string {
	for n := len(parts); n > 0; n-- {
		line := statusPrefix + strings.Join(parts[:n], statusSep)
		if n < len(parts) {
			line += statusMore
		}
		if len([]rune(line)) <= width {
			return line
		}
	}
	if len(parts) == 0 {
		return ""
	}
	cut := []rune(statusPrefix + parts[0])
	return string(cut[:width-1]) + "…"
}
