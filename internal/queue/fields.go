package queue

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	reasonMaxBytes = 200
	timingSep      = ", "
)

// timingLabels names the phases of Outcome.Timing in the order they run.
var timingLabels = []struct{ key, label string }{
	{FieldLockWaitS, "lock"}, {FieldRebaseS, "rebase"}, {FieldGateS, "gates"}, {FieldMergeS, "merge"},
}

// stamp copies the named durations that this landing measured into fields, as seconds.
func (l *lander) stamp(fields map[string]string, keys ...string) {
	for _, k := range keys {
		if d, ok := l.took[k]; ok {
			fields[k] = formatSeconds(d)
		}
	}
}

func formatSeconds(d time.Duration) string {
	return strconv.FormatFloat(d.Seconds(), 'f', secondsPrec, 64)
}

// timingText lists the measured phases, for example "rebase 0.4s, gates 12.0s".
func timingText(took map[string]time.Duration) string {
	var parts []string
	for _, t := range timingLabels {
		if d, ok := took[t.key]; ok {
			parts = append(parts, t.label+" "+formatSeconds(d)+"s")
		}
	}
	return strings.Join(parts, timingSep)
}

// wholeSeconds renders a duration as a rounded count of seconds, such as 1395s.
func wholeSeconds(d time.Duration) string {
	return fmt.Sprintf("%ds", int64(d.Round(time.Second)/time.Second))
}

// oneLine returns the first line of s, capped, for a journal reason.
func oneLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return capHead(line, reasonMaxBytes)
}
