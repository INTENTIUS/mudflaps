package docker

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/intentius/mudflaps/internal/backend"
	"github.com/intentius/mudflaps/internal/flaps"
)

// texts reads a machine's output and returns its lines' texts.
func texts(t *testing.T, b *Backend, id string, after time.Time, limit int) []string {
	t.Helper()
	lines, err := b.Output(t.Context(), "demo", id, after, limit)
	if err != nil {
		t.Fatalf("Output: %v", err)
	}
	out := []string{}
	for _, l := range lines {
		out = append(out, l.Text)
	}
	return out
}

// TestOutput: a machine's output is that of all the containers it had, page by
// page, and goes when it is destroyed.
func TestOutput(t *testing.T) {
	fd := newFakeDaemon(t)
	fd.images["app:1"] = true
	b, st := openBackend(t, fd)
	const name = "mf-demo-m1"
	at := func(s int) time.Time { return time.Date(2026, 1, 2, 3, 4, s, 9, time.UTC) }
	equal := func(what string, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Fatalf("%s = %q, want %q", what, got, want)
		}
	}
	newMachine(t, st, "m1", `{"image": "app:1"}`, flaps.StateCreating)
	equal("output before the container", texts(t, b, "m1", time.Time{}, 100))
	b.Create("demo", "m1")
	waitState(t, st, "m1", flaps.StateStarted)

	// A line in two messages, which have the time of the first as the daemon's do,
	// and one of the other stream between them.
	fd.write(name, fakeLog{streamStdout, at(1), "a long "}, fakeLog{streamStderr, at(2), "err\n"}, fakeLog{streamStdout, at(1), "line\n"},
		fakeLog{streamStdout, at(4), "three\n"}, fakeLog{streamStdout, at(4), "and four\n"})
	equal("output", texts(t, b, "m1", time.Time{}, 100), "a long line", "err", "three", "and four")
	equal("the last two", texts(t, b, "m1", time.Time{}, 2), "three", "and four")
	equal("the first after a time", texts(t, b, "m1", at(1), 1), "err")
	equal("those of one instant", texts(t, b, "m1", at(2), 1), "three", "and four")

	// Each way to a new container keeps what the old one wrote.
	second := 10
	want := []string{"a long line", "err", "three", "and four"}
	for _, boot := range []struct {
		name string
		do   func()
	}{
		{"restart", func() { b.Restart("demo", "m1", flaps.StopOptions{}) }},
		{"update", func() { b.Update("demo", "m1", true) }},
		{"stop and start", func() {
			b.Stop("demo", "m1", flaps.StopOptions{})
			b.Start("demo", "m1")
		}},
	} {
		setState(t, st, "m1", flaps.StateStarting)
		boot.do()
		if err := b.jobs.flush(t.Context(), machineKey("demo", "m1")); err != nil {
			t.Fatal(err)
		}
		equal("output after a "+boot.name, texts(t, b, "m1", time.Time{}, 100), want...)
		fd.write(name, fakeLog{streamStdout, at(second), boot.name + "\n"}, fakeLog{streamStdout, at(second + 1), "more\n"})
		want = append(want, boot.name, "more")
		equal("output with the new container's", texts(t, b, "m1", time.Time{}, 100), want...)
		equal("the last one", texts(t, b, "m1", time.Time{}, 1), "more")
		equal("the one after the kept", texts(t, b, "m1", at(second-1), 1), boot.name)
		second += 10
	}

	fd.mu.Lock()
	fd.find(name).Removing = true
	fd.mu.Unlock()
	equal("output while the container is removed", texts(t, b, "m1", time.Time{}, 100), want[:len(want)-2]...)
	fd.mu.Lock()
	fd.find(name).Removing = false
	fd.mu.Unlock()

	setState(t, st, "m1", flaps.StateDestroying)
	b.Destroy("demo", "m1")
	if err := b.jobs.flush(t.Context(), machineKey("demo", "m1")); err != nil {
		t.Fatal(err)
	}
	equal("output of a destroyed machine", texts(t, b, "m1", time.Time{}, 100))
	if len(b.output.kept) != 0 {
		t.Fatalf("kept after the destroy: %v", b.output.kept)
	}
}

// TestOutputTTY: with a TTY the log is one stream of lines.
func TestOutputTTY(t *testing.T) {
	fd := newFakeDaemon(t)
	fd.images["app:1"] = true
	b, st := openBackend(t, fd)
	newMachine(t, st, "m1", `{"image": "app:1", "init": {"tty": true}}`, flaps.StateCreating)
	b.Create("demo", "m1")
	waitState(t, st, "m1", flaps.StateStarted)
	now := time.Now()
	fd.write("mf-demo-m1", fakeLog{At: now, Text: "one\r\n"}, fakeLog{At: now.Add(1), Text: "prompt> "})
	if got := texts(t, b, "m1", time.Time{}, 10); !slices.Equal(got, []string{"one", "prompt> "}) {
		t.Fatalf("output = %q", got)
	}
}

func TestOutputIsBounded(t *testing.T) {
	var o output
	for i := range 3 {
		lines := make([]backend.OutputLine, keptLines/2)
		for j := range lines {
			lines[j].Text = strconv.Itoa(i)
		}
		o.keep("demo/m1", lines)
	}
	if got := o.of("demo/m1"); len(got) != keptLines || got[0].Text != "1" {
		t.Fatalf("kept %d lines from %q, want the last %d", len(got), got[0].Text, keptLines)
	}
	o.forgetApp("demo")
	if len(o.kept) != 0 {
		t.Fatal("forgetApp kept output")
	}
}
