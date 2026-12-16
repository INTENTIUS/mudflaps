package server

import (
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

// NextCursorHeader carries the cursor of the next page on the machine and
// volume lists, which answer with a bare JSON array.
const NextCursorHeader = "fly-next-cursor"

// errBadPage is a malformed limit or cursor (a 400 to the client).
var errBadPage = errors.New("invalid pagination")

// pageRequest is a parsed limit/cursor pair. A zero limit means no limit; after
// is the key the previous page ended on ("" for the first page).
type pageRequest struct {
	limit int
	after string
}

// parsePage reads ?limit= and ?cursor=. def is the limit when none is given
// (0: no limit); a limit above maxLimit (0: none) is clamped when clamp is set
// and rejected otherwise. requireLimit rejects a cursor without a limit, as the machine
// and volume lists do.
func parsePage(r *http.Request, def, maxLimit int, clamp, requireLimit bool) (pageRequest, error) {
	q := r.URL.Query()
	p := pageRequest{limit: def}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		switch {
		case err != nil || n < 1:
			return p, errBadPage
		case maxLimit > 0 && n > maxLimit && clamp:
			n = maxLimit
		case maxLimit > 0 && n > maxLimit:
			return p, errBadPage
		}
		p.limit = n
	}
	if raw := q.Get("cursor"); raw != "" {
		if requireLimit && q.Get("limit") == "" {
			return p, errBadPage
		}
		key, err := base64.RawURLEncoding.DecodeString(raw)
		if err != nil || len(key) == 0 {
			return p, errBadPage
		}
		p.after = string(key)
	}
	return p, nil
}

// paginate returns the items after p.after, at most p.limit of them, and the
// cursor for the next page ("" on the last page). items must be sorted by key,
// so a page boundary survives inserts and deletes between requests.
func paginate[T any](items []T, key func(T) string, p pageRequest) ([]T, string) {
	start := 0
	if p.after != "" {
		for start < len(items) && strings.Compare(key(items[start]), p.after) <= 0 {
			start++
		}
	}
	rest := items[start:]
	if p.limit == 0 || len(rest) <= p.limit {
		return rest, ""
	}
	page := rest[:p.limit]
	return page, base64.RawURLEncoding.EncodeToString([]byte(key(page[len(page)-1])))
}
