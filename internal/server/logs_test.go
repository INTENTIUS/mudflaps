package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/intentius/mudflaps/internal/backend"
	"github.com/intentius/mudflaps/internal/clock"
	"github.com/intentius/mudflaps/internal/flaps"
	"github.com/intentius/mudflaps/internal/machine"
	"github.com/intentius/mudflaps/internal/store"
)

// logs reads an app's log entries.
func (h *harness) logs(app, query string) flaps.LogsResponse {
	h.t.Helper()
	code, body := h.do(http.MethodGet, "/api/v1/apps/"+app+"/logs"+query, nil, nil)
	if code != http.StatusOK {
		h.t.Fatalf("logs of %s%s = %d %s", app, query, code, body)
	}
	var out flaps.LogsResponse
	h.mustJSON(body, &out)
	return out
}

// writingBackend is the memory backend with output, by machine.
type writingBackend struct {
	backend.Backend
	lines map[string][]backend.OutputLine
	err   error
}

func (b *writingBackend) Output(_ context.Context, _, id string, after time.Time, limit int) ([]backend.OutputLine, error) {
	return backend.PageOutput(b.lines[id], after, limit), b.err
}

func TestAppLogs(t *testing.T) {
	clk, st := clock.NewFake(time.Time{}), store.New()
	opts := withDefaults(Options{Version: "test", Clock: clk})
	be := &writingBackend{Backend: machine.NewAdvancer(st, clk, opts.Delays, nil), lines: map[string][]backend.OutputLine{}}
	ts := httptest.NewServer(newServer(opts, st, be).Handler())
	t.Cleanup(ts.Close)
	h := &harness{t: t, ts: ts, clk: clk}
	a := h.createStartedMachine("demo")
	code, body := h.do(http.MethodPost, "/v1/apps/demo/machines", map[string]any{"region": "fra", "config": map[string]any{"image": "x"}}, nil)
	if code != http.StatusOK {
		t.Fatalf("create: %d %s", code, body)
	}
	var b flaps.Machine
	h.mustJSON(body, &b)

	if got := h.logs("demo", ""); len(got.Data) != 0 || got.Data == nil || got.Meta.NextToken != "" {
		t.Fatalf("logs of silent machines = %+v, want an empty list", got)
	}
	// The two take turns, a line a second; the last two lines share an instant,
	// where the machine with the lower ID comes first.
	turns := []flaps.Machine{a, b}
	if b.ID < a.ID {
		turns = []flaps.Machine{b, a}
	}
	start := time.Unix(1700000000, 5)
	for i := range 150 {
		m := turns[i%2]
		at := start.Add(time.Duration(i) * time.Second)
		if i == 149 {
			at = start.Add(148 * time.Second)
		}
		be.lines[m.ID] = append(be.lines[m.ID], backend.OutputLine{Time: at, Text: "line " + strconv.Itoa(i)})
	}

	last := h.logs("demo", "")
	if n := len(last.Data); n != 100 || last.Data[0].Attributes.Message != "line 50" || last.Data[99].Attributes.Message != "line 149" {
		t.Fatalf("without a token: %d entries, want lines 50 to 149", n)
	}
	e := last.Data[1].Attributes
	if e.Instance != turns[1].ID || e.Region != turns[1].Region || e.Level != "info" || e.Timestamp != "2023-11-14T22:14:11.000000005Z" ||
		e.Meta.Instance != turns[1].ID || e.Meta.Event.Provider != "app" {
		t.Fatalf("entry = %+v", e)
	}

	// Paging from before the first line gives each once, in order.
	token, seen := strconv.FormatInt(start.UnixNano()-1, 10), 0
	for {
		page := h.logs("demo", "?next_token="+token)
		if len(page.Data) == 0 {
			if page.Meta.NextToken != token {
				t.Fatalf("an empty page's token = %q, want the request's %q", page.Meta.NextToken, token)
			}
			break
		}
		for _, r := range page.Data {
			if want := fmt.Sprintf("line %d", seen); r.Attributes.Message != want {
				t.Fatalf("entry %d = %q", seen, r.Attributes.Message)
			}
			seen++
		}
		token = page.Meta.NextToken
	}
	if seen != 150 {
		t.Fatalf("paging gave %d entries, want 150", seen)
	}

	for query, id := range map[string]string{"?instance=" + a.ID: a.ID, "?region=fra": b.ID} {
		got := h.logs("demo", query)
		if len(got.Data) != 75 || got.Data[0].Attributes.Instance != id {
			t.Errorf("logs%s = %d entries, want the 75 of %s", query, len(got.Data), id)
		}
	}
	if got := h.logs("demo", "?instance=nope"); len(got.Data) != 0 {
		t.Errorf("logs of an unknown machine = %+v", got.Data)
	}
	be.err = errors.New("boom")
	for path, want := range map[string]int{
		"/api/v1/apps/demo/logs?next_token=soon": http.StatusBadRequest,
		"/api/v1/apps/nope/logs":                 http.StatusNotFound,
		"/api/v1/apps/demo/logs":                 http.StatusInternalServerError,
	} {
		if code, body := h.do(http.MethodGet, path, nil, nil); code != want {
			t.Errorf("GET %s = %d %s, want %d", path, code, body, want)
		}
	}
}

// TestAppLogsMemory: the memory backend's machines write nothing.
func TestAppLogsMemory(t *testing.T) {
	h := newHarness(t)
	h.createStartedMachine("demo")
	if got := h.logs("demo", ""); len(got.Data) != 0 {
		t.Fatalf("logs = %+v, want none", got.Data)
	}
}
