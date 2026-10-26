package server

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/intentius/mudflaps/internal/flaps"
)

// TestOrgMachinesMatchSpec: the org machine list is an object of overviews,
// oldest updated_at first, paged with next_cursor and filtered by
// updated_after.
func TestOrgMachinesMatchSpec(t *testing.T) {
	h := newHarness(t)
	var ids []string
	for _, a := range []struct{ app, org string }{{"a1", "acme"}, {"a2", "acme"}, {"other", "elsewhere"}} {
		if code, body := h.do(http.MethodPost, "/v1/apps", flaps.CreateAppRequest{Name: a.app, OrgSlug: a.org}, nil); code != http.StatusCreated {
			t.Fatalf("create app: %d %s", code, body)
		}
		for range 2 {
			h.clk.Advance(time.Minute)
			code, body := h.do(http.MethodPost, "/v1/apps/"+a.app+"/machines", flaps.CreateMachineRequest{Config: &flaps.MachineConfig{
				Image: "nginx", Env: map[string]string{"SECRET": "x"}, Metadata: map[string]string{"role": "web"},
			}}, nil)
			if code != http.StatusOK {
				t.Fatalf("create machine: %d %s", code, body)
			}
			var m flaps.Machine
			h.mustJSON(body, &m)
			if a.org == "acme" {
				ids = append(ids, m.ID)
			}
		}
	}
	// Touch the first machine last: it moves to the end of the list.
	h.clk.Advance(time.Minute)
	if code, body := h.do(http.MethodPost, "/v1/apps/a1/machines/"+ids[0]+"/cordon", nil, nil); code != http.StatusOK {
		t.Fatalf("cordon: %d %s", code, body)
	}
	wantOrder := append(append([]string{}, ids[1:]...), ids[0])

	var all flaps.OrgMachinesResponse
	_, body := h.do(http.MethodGet, "/v1/orgs/acme/machines", nil, nil)
	h.mustJSON(body, &all)
	got := mapKeys(all.Machines, func(m flaps.OrgMachine) string { return m.ID })
	if fmt.Sprint(got) != fmt.Sprint(wantOrder) || all.NextCursor != "" || all.ErrorRegions == nil {
		t.Fatalf("org machines = %v (cursor %q, error_regions %v), want %v by updated_at", got, all.NextCursor, all.ErrorRegions, wantOrder)
	}
	if last := all.Machines[len(all.Machines)-1]; all.LastMachineID != last.ID || all.LastUpdatedAt != last.UpdatedAt {
		t.Fatalf("last_machine_id/last_updated_at = %s/%s, want the last machine's", all.LastMachineID, all.LastUpdatedAt)
	}
	first := all.Machines[0]
	if first.AppName == "" || first.Version == "" || first.Config == nil || first.Config.Image != "nginx" || first.Config.Metadata["role"] != "web" {
		t.Fatalf("overview = %+v, want app_name, version and image/metadata", first)
	}
	if raw := decodeAny(t, body).(map[string]any)["machines"].([]any)[0].(map[string]any)["config"].(map[string]any); raw["env"] != nil {
		t.Fatalf("overview config = %v, want only image, guest and metadata", raw)
	}

	// Pages of one, chained by next_cursor.
	var paged []string
	path := "/v1/orgs/acme/machines?limit=1"
	for pages := 0; ; pages++ {
		if pages > 5 {
			t.Fatal("org pages never ended")
		}
		var page flaps.OrgMachinesResponse
		_, body := h.do(http.MethodGet, path, nil, nil)
		h.mustJSON(body, &page)
		paged = append(paged, mapKeys(page.Machines, func(m flaps.OrgMachine) string { return m.ID })...)
		if page.NextCursor == "" {
			break
		}
		path = "/v1/orgs/acme/machines?limit=1&cursor=" + page.NextCursor
	}
	if fmt.Sprint(paged) != fmt.Sprint(wantOrder) {
		t.Fatalf("paged org machines = %v, want %v", paged, wantOrder)
	}

	// updated_after keeps the machines updated later.
	var recent flaps.OrgMachinesResponse
	_, body = h.do(http.MethodGet, "/v1/orgs/acme/machines?updated_after="+all.Machines[2].UpdatedAt, nil, nil)
	h.mustJSON(body, &recent)
	if len(recent.Machines) != 1 || recent.Machines[0].ID != ids[0] {
		t.Fatalf("updated_after = %s, want only %s", body, ids[0])
	}
	for _, bad := range []string{"?updated_after=yesterday", "?limit=0", "?cursor=***"} {
		if code, _ := h.do(http.MethodGet, "/v1/orgs/acme/machines"+bad, nil, nil); code != http.StatusBadRequest {
			t.Fatalf("org machines%s = %d, want 400", bad, code)
		}
	}
}

func TestOrgVolumesMatchSpec(t *testing.T) {
	h := newHarness(t)
	if code, body := h.do(http.MethodPost, "/v1/apps", flaps.CreateAppRequest{Name: "a1", OrgSlug: "acme"}, nil); code != http.StatusCreated {
		t.Fatalf("create app: %d %s", code, body)
	}
	for range 3 {
		h.createVolume("a1", flaps.CreateVolumeRequest{Name: "data"})
	}
	var page flaps.OrgVolumesResponse
	_, body := h.do(http.MethodGet, "/v1/orgs/acme/volumes?limit=2", nil, nil)
	h.mustJSON(body, &page)
	if len(page.Volumes) != 2 || page.NextCursor == "" || page.LastVolumeID != page.Volumes[1].ID || page.Volumes[0].AppName != "a1" {
		t.Fatalf("first org volume page = %s, want 2 volumes of a1, a cursor and last_volume_id", body)
	}
	_, body = h.do(http.MethodGet, "/v1/orgs/acme/volumes?limit=2&cursor="+page.NextCursor, nil, nil)
	var rest flaps.OrgVolumesResponse
	h.mustJSON(body, &rest)
	if len(rest.Volumes) != 1 || rest.NextCursor != "" {
		t.Fatalf("second org volume page = %s, want the last volume and no cursor", body)
	}
	_, body = h.do(http.MethodGet, "/v1/orgs/nobody/volumes", nil, nil)
	var none flaps.OrgVolumesResponse
	h.mustJSON(body, &none)
	if none.Volumes == nil || len(none.Volumes) != 0 {
		t.Fatalf("unknown org volumes = %s, want an empty list", body)
	}
}
