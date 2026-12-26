package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/intentius/mudflaps/internal/flaps"
)

// flyGoError mirrors how superfly/fly-go reads an error body: `status` is a
// string, so a numeric status would fail to decode.
type flyGoError struct {
	Error  string `json:"error"`
	Status string `json:"status"`
}

func decodeFlyGoError(t *testing.T, body []byte) flyGoError {
	t.Helper()
	var e flyGoError
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatalf("error body %s does not decode the way fly-go reads it: %v", body, err)
	}
	if e.Error == "" {
		t.Fatalf("error body %s has no error message", body)
	}
	return e
}

func TestDuplicateAppIsNameTaken(t *testing.T) {
	h := newHarness(t)
	req := flaps.CreateAppRequest{Name: "taken", OrgSlug: "personal"}
	if code, body := h.do(http.MethodPost, "/v1/apps", req, nil); code != http.StatusCreated {
		t.Fatalf("first create = %d %s", code, body)
	}
	code, body := h.do(http.MethodPost, "/v1/apps", req, nil)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("duplicate create = %d %s, want 422", code, body)
	}
	e := decodeFlyGoError(t, body)
	if e.Status != string(flaps.ErrorStatusNameTaken) || !strings.Contains(e.Error, flaps.NameTakenMessage) {
		t.Fatalf("duplicate create body = %s, want status name_taken and %q", body, flaps.NameTakenMessage)
	}
}

// Unclassified errors carry a message and no status at all — never the HTTP
// code, which the spec's status field cannot hold.
func TestUnclassifiedErrorsHaveNoStatus(t *testing.T) {
	h := newHarness(t)
	m := h.createStartedMachine("demo")

	invalidJSON := func() (int, []byte) {
		req, _ := http.NewRequest(http.MethodPost, h.ts.URL+"/v1/apps/demo/machines", bytes.NewReader([]byte("{")))
		resp, err := h.ts.Client().Do(req)
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, out
	}
	for _, c := range []struct {
		name string
		call func() (int, []byte)
		want int
	}{
		{"missing app", func() (int, []byte) { return h.do(http.MethodGet, "/v1/apps/nope", nil, nil) }, http.StatusNotFound},
		{"missing machine", func() (int, []byte) { return h.do(http.MethodGet, "/v1/apps/demo/machines/nope", nil, nil) }, http.StatusNotFound},
		{"invalid signal", func() (int, []byte) {
			return h.do(http.MethodPost, "/v1/apps/demo/machines/"+m.ID+"/signal", flaps.SignalRequest{Signal: "NOPE"}, nil)
		}, http.StatusBadRequest},
		{"invalid JSON", invalidJSON, http.StatusBadRequest},
	} {
		code, body := c.call()
		if code != c.want {
			t.Fatalf("%s = %d %s, want %d", c.name, code, body, c.want)
		}
		if e := decodeFlyGoError(t, body); e.Status != "" {
			t.Fatalf("%s body = %s, want no status", c.name, body)
		}
	}
}
