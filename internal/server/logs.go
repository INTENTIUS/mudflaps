package server

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/intentius/mudflaps/internal/backend"
	"github.com/intentius/mudflaps/internal/flaps"
	"github.com/intentius/mudflaps/internal/store"
)

// logsPage is how many log entries an answer has, as on Fly.
const logsPage = 100

// appLogs handles GET /api/v1/apps/{app}/logs, the route of Fly's own API that
// `fly logs` reads: what the app's machines wrote, oldest first, of all of them
// or of one ?instance= or ?region=. Without ?next_token= these are the last
// entries; with it, the first ones after that time, in nanoseconds. A machine's
// entries go when it is destroyed.
func (s *Server) appLogs(w http.ResponseWriter, r *http.Request) {
	app, q := r.PathValue("app"), r.URL.Query()
	var after time.Time
	token := q.Get("next_token")
	if token != "" {
		ns, err := strconv.ParseInt(token, 10, 64)
		if err != nil || ns < 0 {
			s.writeError(w, http.StatusBadRequest, "invalid next_token: it must be a Unix time in nanoseconds")
			return
		}
		after = time.Unix(0, ns)
	}
	machines, err := s.store.ListMachines(app)
	if s.handleLookupError(w, err) {
		return
	}

	type entry struct {
		backend.OutputLine
		machine flaps.Machine
	}
	var entries []entry
	reader, _ := s.backend.(backend.OutputReader)
	for _, m := range machines {
		if reader == nil || (q.Get("instance") != "" && q.Get("instance") != m.ID) || (q.Get("region") != "" && q.Get("region") != m.Region) {
			continue
		}
		lines, err := reader.Output(r.Context(), app, m.ID, after, logsPage)
		if err != nil {
			if _, gone := s.store.GetMachine(app, m.ID); errors.Is(gone, store.ErrMachineNotFound) {
				continue
			}
			s.writeError(w, http.StatusInternalServerError, "backend: "+err.Error())
			return
		}
		for _, l := range lines {
			entries = append(entries, entry{l, m})
		}
	}
	slices.SortStableFunc(entries, func(a, b entry) int { return a.Time.Compare(b.Time) })
	if after.IsZero() {
		entries = entries[max(0, len(entries)-logsPage):]
	} else if len(entries) > logsPage {
		// As in backend.PageOutput, the entries of one instant stay together.
		end := logsPage
		for end < len(entries) && entries[end].Time.Equal(entries[end-1].Time) {
			end++
		}
		entries = entries[:end]
	}

	resp := flaps.LogsResponse{Data: []flaps.LogRecord{}, Meta: flaps.LogsMeta{NextToken: token}}
	for i, e := range entries {
		ns := strconv.FormatInt(e.Time.UnixNano(), 10)
		resp.Data = append(resp.Data, flaps.NewLogRecord(ns+"-"+strconv.Itoa(i), e.Time, e.Text, e.machine.ID, e.machine.Region))
		resp.Meta.NextToken = ns
	}
	writeJSON(w, http.StatusOK, resp)
}
