package backend

import (
	"context"
	"slices"
	"time"
)

// OutputLine is a line a machine's process wrote to stdout or stderr.
type OutputLine struct {
	Time time.Time
	Text string // without its newline
}

// OutputReader is implemented by backends whose machines write output. What a
// machine wrote can be read from its creation until it is destroyed, over its
// restarts and updates.
type OutputReader interface {
	// Output returns up to limit lines, oldest first: with after zero the last
	// ones, else the first ones after that time (see PageOutput).
	Output(ctx context.Context, app, machineID string, after time.Time, limit int) ([]OutputLine, error)
}

// PageOutput picks from lines, in the order of their times, the last limit ones
// or, with after, the first limit ones after that time. The lines of one
// instant stay together, though that makes more than limit: a reader goes on
// from the time of the last line it has, and would miss the others.
func PageOutput(lines []OutputLine, after time.Time, limit int) []OutputLine {
	if after.IsZero() {
		return lines[max(0, len(lines)-limit):]
	}
	start := slices.IndexFunc(lines, func(l OutputLine) bool { return l.Time.After(after) })
	if start < 0 {
		return nil
	}
	lines = lines[start:]
	end := min(limit, len(lines))
	for end > 0 && end < len(lines) && lines[end].Time.Equal(lines[end-1].Time) {
		end++
	}
	return lines[:end]
}
