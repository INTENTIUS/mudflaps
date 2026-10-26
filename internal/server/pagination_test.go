package server

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/intentius/mudflaps/internal/flaps"
)

// createCert creates a certificate through the API.
func (h *harness) createCert(app, hostname string) {
	h.t.Helper()
	if code, body := h.do(http.MethodPost, "/v1/apps/"+app+"/certificates/acme", flaps.CreateCertificateRequest{Hostname: hostname}, nil); code != http.StatusCreated {
		h.t.Fatalf("create certificate %s: %d %s", hostname, code, body)
	}
}

// doWithHeader is h.do that also returns one response header.
func (h *harness) doWithHeader(method, path, header string) (int, []byte, string) {
	h.t.Helper()
	req, err := http.NewRequest(method, h.ts.URL+path, nil)
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}
	resp, err := h.ts.Client().Do(req)
	if err != nil {
		h.t.Fatalf("do %s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body, resp.Header.Get(header)
}

func TestListsAreSorted(t *testing.T) {
	h := newHarness(t)
	for _, app := range []string{"zeta", "alpha", "mid"} {
		h.createStartedMachine(app)
	}
	for range 4 {
		if code, body := h.do(http.MethodPost, "/v1/apps/alpha/machines", flaps.CreateMachineRequest{Config: &flaps.MachineConfig{Image: "nginx"}}, nil); code != http.StatusOK {
			t.Fatalf("create machine: %d %s", code, body)
		}
		h.createVolume("alpha", flaps.CreateVolumeRequest{Name: "data"})
	}
	for _, host := range []string{"c.example.com", "a.example.com", "b.example.com"} {
		h.createCert("alpha", host)
	}
	for _, name := range []string{"Z", "A", "M"} {
		if code, body := h.do(http.MethodPost, "/v1/apps/alpha/secrets/"+name, flaps.SetAppSecretRequest{Value: "v"}, nil); code != http.StatusCreated {
			t.Fatalf("set secret: %d %s", code, body)
		}
	}

	keys := map[string]func([]byte) []string{
		"/v1/apps?org_slug=personal": func(b []byte) []string {
			var r flaps.ListAppsResponse
			h.mustJSON(b, &r)
			return mapKeys(r.Apps, func(a flaps.App) string { return a.Name })
		},
		"/v1/apps/alpha/machines": func(b []byte) []string {
			var r []flaps.Machine
			h.mustJSON(b, &r)
			return mapKeys(r, func(m flaps.Machine) string { return m.ID })
		},
		"/v1/apps/alpha/volumes": func(b []byte) []string {
			var r []flaps.Volume
			h.mustJSON(b, &r)
			return mapKeys(r, func(v flaps.Volume) string { return v.ID })
		},
		"/v1/apps/alpha/certificates": func(b []byte) []string {
			var r flaps.ListCertificatesResponse
			h.mustJSON(b, &r)
			return mapKeys(r.Certificates, func(c flaps.CertificateSummary) string { return c.Hostname })
		},
		"/v1/apps/alpha/secrets": func(b []byte) []string {
			var r flaps.ListAppSecretsResp
			h.mustJSON(b, &r)
			return mapKeys(r.Secrets, func(s flaps.AppSecret) string { return s.Name })
		},
		"/v1/orgs/personal/machines": func(b []byte) []string {
			var r []flaps.Machine
			h.mustJSON(b, &r)
			return mapKeys(r, func(m flaps.Machine) string { return m.ID })
		},
	}
	for path, keysOf := range keys {
		_, body := h.do(http.MethodGet, path, nil, nil)
		got := keysOf(body)
		if len(got) < 3 || !slices.IsSorted(got) {
			t.Fatalf("GET %s keys = %v, want at least 3 in sorted order", path, got)
		}
		for range 5 {
			_, again := h.do(http.MethodGet, path, nil, nil)
			if !slices.Equal(keysOf(again), got) {
				t.Fatalf("GET %s changed order between reads", path)
			}
		}
	}
}

func mapKeys[T any](items []T, key func(T) string) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = key(it)
	}
	return out
}

func TestAppListPagination(t *testing.T) {
	h := newHarness(t)
	for i := range 5 {
		if code, body := h.do(http.MethodPost, "/v1/apps", flaps.CreateAppRequest{Name: fmt.Sprintf("app-%d", i), OrgSlug: "acme"}, nil); code != http.StatusCreated {
			t.Fatalf("create app: %d %s", code, body)
		}
	}
	if code, body := h.do(http.MethodPost, "/v1/apps", flaps.CreateAppRequest{Name: "elsewhere", OrgSlug: "other"}, nil); code != http.StatusCreated {
		t.Fatalf("create app: %d %s", code, body)
	}

	if code, _ := h.do(http.MethodGet, "/v1/apps", nil, nil); code != http.StatusBadRequest {
		t.Fatalf("list without org_slug = %d, want 400", code)
	}
	var all flaps.ListAppsResponse
	_, body := h.do(http.MethodGet, "/v1/apps?org_slug=acme", nil, nil)
	h.mustJSON(body, &all)
	if len(all.Apps) != 5 || all.NextCursor != "" || all.TotalApps != 5 {
		t.Fatalf("unpaged list = %s, want the 5 acme apps, no cursor, total 5", body)
	}

	var names []string
	path := "/v1/apps?org_slug=acme&limit=2"
	for pages := 0; ; pages++ {
		if pages > 5 {
			t.Fatal("app pages never ended")
		}
		var page flaps.ListAppsResponse
		_, body := h.do(http.MethodGet, path, nil, nil)
		h.mustJSON(body, &page)
		if len(page.Apps) > 2 || page.TotalApps != 5 {
			t.Fatalf("page %s, want at most 2 apps and total 5", body)
		}
		names = append(names, mapKeys(page.Apps, func(a flaps.App) string { return a.Name })...)
		if page.NextCursor == "" {
			break
		}
		path = "/v1/apps?org_slug=acme&limit=2&cursor=" + page.NextCursor
	}
	if want := mapKeys(all.Apps, func(a flaps.App) string { return a.Name }); !slices.Equal(names, want) {
		t.Fatalf("paged names = %v, want %v", names, want)
	}

	for _, bad := range []string{"&limit=0", "&limit=x", "&cursor=***", "&limit=2&cursor=!"} {
		if code, _ := h.do(http.MethodGet, "/v1/apps?org_slug=acme"+bad, nil, nil); code != http.StatusBadRequest {
			t.Fatalf("list apps%s = %d, want 400", bad, code)
		}
	}
}

// TestCertificateListPagination is #71: the list always pages, 25 by default,
// at most 500, with next_cursor and a total_count over every page.
func TestCertificateListPagination(t *testing.T) {
	h := newHarness(t)
	h.createStartedMachine("demo")
	for i := range 30 {
		h.createCert("demo", fmt.Sprintf("h%02d.example.com", i))
	}
	h.createCert("demo", "other.test")

	var first flaps.ListCertificatesResponse
	_, body := h.do(http.MethodGet, "/v1/apps/demo/certificates", nil, nil)
	h.mustJSON(body, &first)
	if len(first.Certificates) != 25 || first.NextCursor == "" || first.TotalCount != 31 {
		t.Fatalf("first page: %d certs, cursor %q, total %d; want 25, a cursor, 31", len(first.Certificates), first.NextCursor, first.TotalCount)
	}
	var second flaps.ListCertificatesResponse
	_, body = h.do(http.MethodGet, "/v1/apps/demo/certificates?cursor="+first.NextCursor, nil, nil)
	h.mustJSON(body, &second)
	if len(second.Certificates) != 6 || second.NextCursor != "" || second.TotalCount != 31 {
		t.Fatalf("second page = %s, want the last 6, no cursor, total 31", body)
	}
	if second.Certificates[0].Hostname <= first.Certificates[24].Hostname {
		t.Fatal("pages overlap")
	}

	var capped flaps.ListCertificatesResponse
	_, body = h.do(http.MethodGet, "/v1/apps/demo/certificates?limit=600", nil, nil)
	h.mustJSON(body, &capped)
	if len(capped.Certificates) != 31 || capped.NextCursor != "" {
		t.Fatalf("limit above the cap: %d certs, cursor %q; want all 31", len(capped.Certificates), capped.NextCursor)
	}

	var filtered flaps.ListCertificatesResponse
	_, body = h.do(http.MethodGet, "/v1/apps/demo/certificates?filter=other", nil, nil)
	h.mustJSON(body, &filtered)
	if len(filtered.Certificates) != 1 || filtered.TotalCount != 1 {
		t.Fatalf("filtered list = %s, want only other.test", body)
	}

	for _, bad := range []string{"?limit=0", "?cursor=***"} {
		if code, _ := h.do(http.MethodGet, "/v1/apps/demo/certificates"+bad, nil, nil); code != http.StatusBadRequest {
			t.Fatalf("list certificates%s = %d, want 400", bad, code)
		}
	}
}

// Machines and volumes page only when asked (?limit=), with the cursor in the
// fly-next-cursor header.
func TestMachineAndVolumeListPagination(t *testing.T) {
	h := newHarness(t)
	h.createStartedMachine("demo")
	for range 4 {
		if code, body := h.do(http.MethodPost, "/v1/apps/demo/machines", flaps.CreateMachineRequest{Config: &flaps.MachineConfig{Image: "nginx"}}, nil); code != http.StatusOK {
			t.Fatalf("create machine: %d %s", code, body)
		}
	}
	for range 5 {
		h.createVolume("demo", flaps.CreateVolumeRequest{Name: "data"})
	}

	for _, list := range []string{"/v1/apps/demo/machines", "/v1/apps/demo/volumes"} {
		code, body, cursor := h.doWithHeader(http.MethodGet, list, NextCursorHeader)
		var all []map[string]any
		h.mustJSON(body, &all)
		if code != http.StatusOK || len(all) != 5 || cursor != "" {
			t.Fatalf("unpaged %s: %d, %d items, cursor %q; want 5 and no cursor", list, code, len(all), cursor)
		}
		var ids []string
		path := list + "?limit=2"
		for pages := 0; ; pages++ {
			if pages > 5 {
				t.Fatalf("%s pages never ended", list)
			}
			_, body, cursor := h.doWithHeader(http.MethodGet, path, NextCursorHeader)
			var page []map[string]any
			h.mustJSON(body, &page)
			for _, it := range page {
				ids = append(ids, it["id"].(string))
			}
			if cursor == "" {
				break
			}
			path = list + "?limit=2&cursor=" + cursor
		}
		want := make([]string, len(all))
		for i, it := range all {
			want[i] = it["id"].(string)
		}
		if !slices.Equal(ids, want) {
			t.Fatalf("paged %s ids = %v, want %v", list, ids, want)
		}
		for _, bad := range []string{"?limit=0", "?limit=1001", "?cursor=" + "YQ"} {
			if code, _ := h.do(http.MethodGet, list+bad, nil, nil); code != http.StatusBadRequest {
				t.Fatalf("GET %s%s = %d, want 400", list, bad, code)
			}
		}
	}
}
