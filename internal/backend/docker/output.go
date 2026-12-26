package docker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/intentius/mudflaps/internal/backend"
)

var _ backend.OutputReader = (*Backend)(nil)

// keptLines is how many of its last lines are kept of a machine's containers
// that are gone.
const keptLines = 10000

// output holds what machines wrote in the containers they no longer have: each
// boot is on a new container, and the daemon's log goes with the old one.
type output struct {
	mu   sync.Mutex
	kept map[string][]backend.OutputLine // by app/machine, oldest first
}

func (o *output) of(key string) []backend.OutputLine {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.kept[key]
}

func (o *output) keep(key string, lines []backend.OutputLine) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.kept == nil {
		o.kept = map[string][]backend.OutputLine{}
	}
	// A new slice, for the readers that have the old one.
	all := append(append([]backend.OutputLine{}, o.kept[key]...), lines...)
	o.kept[key] = all[max(0, len(all)-keptLines):]
}

func (o *output) forget(key string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.kept, key)
}

func (o *output) forgetApp(app string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for key := range o.kept {
		if strings.HasPrefix(key, machineKey(app, "")) {
			delete(o.kept, key)
		}
	}
}

// Output reads what the machine has written: of the containers it had, and of
// the one it has.
func (b *Backend) Output(ctx context.Context, app, machineID string, after time.Time, limit int) ([]backend.OutputLine, error) {
	key := machineKey(app, machineID)
	kept := b.output.of(key)
	live, err := b.liveOutput(ctx, app, machineID, logRange{after: lastOf(kept, after), limit: limit, last: after.IsZero()})
	if err != nil {
		return nil, err
	}
	// A container replaced meanwhile has its lines kept by now.
	if again := b.output.of(key); len(again) > 0 && (len(kept) == 0 || !again[len(again)-1].Time.Equal(kept[len(kept)-1].Time)) {
		kept = again
		for len(live) > 0 && !live[0].Time.After(kept[len(kept)-1].Time) {
			live = live[1:]
		}
	}
	all := append(append([]backend.OutputLine{}, kept...), live...)
	// The daemon reads stdout and stderr apart, and may log them out of order.
	slices.SortStableFunc(all, func(a, b backend.OutputLine) int { return a.Time.Compare(b.Time) })
	return backend.PageOutput(all, after, limit), nil
}

// lastOf is the later of after and the time of the last line.
func lastOf(lines []backend.OutputLine, after time.Time) time.Time {
	if n := len(lines); n > 0 && lines[n-1].Time.After(after) {
		return lines[n-1].Time
	}
	return after
}

// liveOutput reads lines in the log of the container the machine has; none if it
// has no container.
func (b *Backend) liveOutput(ctx context.Context, app, machineID string, which logRange) ([]backend.OutputLine, error) {
	id, err := b.machineContainer(ctx, app, machineID)
	if err == nil {
		var lines []backend.OutputLine
		if lines, err = b.client.ContainerLogs(ctx, id, which); err == nil {
			return lines, nil
		}
	}
	// The daemon answers 409 for one it is removing, whose lines are kept by then
	// unless the machine is destroyed.
	if IsNotFound(err) || IsConflict(err) {
		return nil, nil
	}
	return nil, err
}

// keepOutput keeps what a machine's container wrote, before the container is
// replaced. Without it the machine goes on all the same.
func (b *Backend) keepOutput(ctx context.Context, app, machineID string) {
	key := machineKey(app, machineID)
	lines, err := b.liveOutput(ctx, app, machineID, logRange{after: lastOf(b.output.of(key), time.Time{}), limit: keptLines, last: true})
	if err != nil {
		b.log.Warn("docker: a machine's output is lost with its container", "app", app, "machine", machineID, "err", err)
		return
	}
	if len(lines) > 0 {
		b.output.keep(key, lines)
	}
}

// logRange picks lines of a log: of those after a time (zero: all), the last
// limit ones, or else the first, and the others of the same instant as the last
// of these.
type logRange struct {
	after time.Time
	limit int
	last  bool
}

// ContainerLogs reads lines of a container's log, stdout and stderr, oldest
// first.
func (c *Client) ContainerLogs(ctx context.Context, id string, which logRange) ([]backend.OutputLine, error) {
	in, err := c.InspectContainer(ctx, id)
	if err != nil {
		return nil, err
	}
	q := url.Values{"stdout": {"true"}, "stderr": {"true"}, "timestamps": {"true"}}
	stopAt := which.limit
	if which.last {
		stopAt = 0
		q.Set("tail", strconv.Itoa(which.limit))
	}
	if !which.after.IsZero() {
		q.Set("since", fmt.Sprintf("%d.%09d", which.after.Unix(), which.after.Nanosecond()))
	}
	resp, err := c.call(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/logs", q, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	next := logFrames(resp.Body)
	if in.Config.Tty { // one stream, not framed
		next = logLines(resp.Body)
	}
	return readLog(next, which.after, stopAt)
}

// readLog collects the messages next returns, each a time, a space and what was
// written, until its io.EOF or, unless stopAt is 0, that many lines. The
// daemon splits a long line (over 16 KiB) in messages that end without a newline
// and all have the time of the first: they are one line again here.
func readLog(next func() (stream byte, msg []byte, err error), after time.Time, stopAt int) ([]backend.OutputLine, error) {
	var lines []backend.OutputLine
	open := map[byte]int{} // by stream, the index in lines of one not ended yet
	for {
		stream, msg, err := next()
		if errors.Is(err, io.EOF) {
			return lines, nil
		}
		if err != nil {
			return lines, fmt.Errorf("docker logs: %w", err)
		}
		stamp, text, _ := bytes.Cut(msg, []byte(" "))
		at, err := time.Parse(time.RFC3339Nano, string(stamp))
		if err != nil {
			return lines, fmt.Errorf("docker logs: %w", err)
		}
		text, ended := bytes.CutSuffix(text, []byte("\n"))
		i, continues := open[stream]
		switch {
		case continues:
			lines[i].Text += string(text)
		case !at.After(after): // since includes the instant itself
			continue
		default:
			if n := len(lines); stopAt > 0 && n >= stopAt && len(open) == 0 && !at.Equal(lines[n-1].Time) {
				return lines, nil
			}
			i = len(lines)
			lines = append(lines, backend.OutputLine{Time: at, Text: string(text)})
		}
		if ended {
			delete(open, stream)
		} else {
			open[stream] = i
		}
	}
}

// logFrames reads a multiplexed log (see demux), a message a frame.
func logFrames(r io.Reader) func() (byte, []byte, error) {
	return func() (byte, []byte, error) {
		var hdr [8]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return 0, nil, err
		}
		msg := make([]byte, binary.BigEndian.Uint32(hdr[4:]))
		if _, err := io.ReadFull(r, msg); err != nil {
			return 0, nil, io.ErrUnexpectedEOF
		}
		return hdr[0], msg, nil
	}
}

// logLines reads the log of a container with a TTY, a message a line.
func logLines(r io.Reader) func() (byte, []byte, error) {
	br := bufio.NewReader(r)
	return func() (byte, []byte, error) {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 && errors.Is(err, io.EOF) {
			err = nil
		}
		if n := len(line); n > 1 && line[n-2] == '\r' {
			line = append(line[:n-2], '\n')
		}
		return streamStdout, line, err
	}
}
