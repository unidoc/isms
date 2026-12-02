package api

import (
	"encoding/base64"
	"encoding/csv"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"isms.sh/internal/isms/db"
)

// Read side of the trust center access log (#526): a filtered, keyset-paged
// list and a CSV export of the same filter. Admin or manager only; the rows are
// always the session organization's. The visitor is joined live, so an erased
// visitor reads as {"id": <kept id>, "erased": true} with no identity.

const (
	trustAccessDefaultLimit = 100
	trustAccessMaxLimit     = 500
)

// A document id as stored: lower-case letters, digits, dots, hyphens and underscores.
var trustRefRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

type trustAccessVisitorJSON struct {
	ID      int64  `json:"id"`
	Email   string `json:"email"`
	Name    string `json:"name"`
	Company string `json:"company"`
	Erased  bool   `json:"erased"`
}

type trustAccessItemJSON struct {
	Kind     string  `json:"kind"`
	PublicID *string `json:"public_id"`
	Ref      string  `json:"ref"`
	Title    string  `json:"title"`
}

type trustAccessEntryJSON struct {
	ID          int64                   `json:"id"`
	CreatedAt   db.Epoch                `json:"created_at"`
	Action      string                  `json:"action"`
	Actor       *string                 `json:"actor"`
	IP          string                  `json:"ip"`
	Visitor     *trustAccessVisitorJSON `json:"visitor"`
	Item        *trustAccessItemJSON    `json:"item"`
	Version     string                  `json:"version"`
	VersionID   *int64                  `json:"version_id"`
	ContentHash string                  `json:"content_hash"`
	CommitHash  string                  `json:"commit_hash"`
	FilePath    string                  `json:"file_path"`
	FileName    string                  `json:"file_name"`
	FileSHA256  string                  `json:"file_sha256"`
}

type trustAccessPageJSON struct {
	Entries    []trustAccessEntryJSON `json:"entries"`
	NextCursor *string                `json:"next_cursor"`
}

func trustAccessEntry(r *db.TrustAccessRow) trustAccessEntryJSON {
	e := trustAccessEntryJSON{
		ID: r.ID, CreatedAt: db.Epoch{Time: r.CreatedAt}, Action: r.Action, Actor: r.Actor, IP: r.IP,
		Version: r.Version, VersionID: r.VersionID, ContentHash: r.ContentHash, CommitHash: r.CommitHash,
		FilePath: r.FilePath, FileName: r.FileName, FileSHA256: r.FileSHA256,
	}
	if r.VisitorID != nil {
		e.Visitor = &trustAccessVisitorJSON{ID: *r.VisitorID, Email: r.Email, Name: r.Name, Company: r.Company, Erased: !r.VisitorFound}
	}
	if r.ItemKind != "" {
		e.Item = &trustAccessItemJSON{Kind: r.ItemKind, PublicID: r.ItemPublicID, Ref: r.ItemRef, Title: r.ItemTitle}
	}
	return e
}

// trustAccessCursor is the opaque continuation token: base64url of
// "<unix micros>:<id>" of the last row of a page.
func trustAccessCursor(r *db.TrustAccessRow) string {
	return base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%d:%d", r.CreatedAt.UnixMicro(), r.ID)))
}

func parseTrustAccessCursor(s string) (time.Time, int64, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return time.Time{}, 0, false
	}
	a, b, ok := strings.Cut(string(raw), ":")
	if !ok {
		return time.Time{}, 0, false
	}
	micros, err1 := strconv.ParseInt(a, 10, 64)
	id, err2 := strconv.ParseInt(b, 10, 64)
	if err1 != nil || err2 != nil || id <= 0 {
		return time.Time{}, 0, false
	}
	// Within what Postgres stores and a real log can hold; anything else is bogus.
	t := time.UnixMicro(micros).UTC()
	if micros < 0 || t.Year() > 9999 {
		return time.Time{}, 0, false
	}
	return t, id, true
}

// parseTrustAccessFilter reads the query; every invalid value is a 400.
func parseTrustAccessFilter(c echo.Context) (f db.TrustAccessFilter, csvOut bool, err error) {
	bad := apiError(http.StatusBadRequest, CodeInvalidRequest)
	q := c.QueryParams()
	if v, ok := q["visitor_id"]; ok {
		id, e := strconv.ParseInt(v[0], 10, 64)
		if e != nil || id <= 0 {
			return f, false, bad
		}
		f.VisitorID = id
	}
	if v, ok := q["item"]; ok {
		kind, ref, ok := strings.Cut(v[0], ":")
		kind, ref = strings.ToLower(kind), strings.ToLower(ref)
		switch {
		case !ok || len(ref) > 200:
			return f, false, bad
		case kind == "certification":
			if n, e := strconv.ParseInt(ref, 10, 64); e != nil || n <= 0 || strconv.FormatInt(n, 10) != ref {
				return f, false, bad
			}
		case kind == "document":
			if !trustRefRe.MatchString(ref) {
				return f, false, bad
			}
		default:
			return f, false, bad
		}
		f.ItemKind, f.ItemRef = kind, ref
	}
	known := db.TrustAccessActions()
	for _, v := range q["action"] {
		for _, a := range strings.Split(v, ",") {
			if !slices.Contains(known, a) {
				return f, false, bad
			}
			f.Actions = append(f.Actions, a)
		}
	}
	day := func(key string) (*time.Time, error) {
		v, ok := q[key]
		if !ok {
			return nil, nil
		}
		t, e := time.Parse("2006-01-02", v[0])
		if e != nil {
			return nil, bad
		}
		return &t, nil
	}
	from, err := day("from")
	if err != nil {
		return f, false, err
	}
	to, err := day("to")
	if err != nil {
		return f, false, err
	}
	if from != nil && to != nil && from.After(*to) {
		return f, false, bad
	}
	f.From = from
	if to != nil {
		end := to.AddDate(0, 0, 1)
		f.Before = &end
	}
	switch v, ok := q["format"]; {
	case !ok || v[0] == "json":
	case v[0] == "csv":
		csvOut = true
	default:
		return f, false, bad
	}
	if csvOut {
		return f, true, nil // unpaged: limit and cursor are ignored
	}
	f.Limit = trustAccessDefaultLimit
	if v, ok := q["limit"]; ok {
		n, e := strconv.Atoi(v[0])
		if e != nil || n < 1 || n > trustAccessMaxLimit {
			return f, false, bad
		}
		f.Limit = n
	}
	if v, ok := q["cursor"]; ok {
		at, id, ok := parseTrustAccessCursor(v[0])
		if !ok {
			return f, false, bad
		}
		f.AfterAt, f.AfterID = &at, id
	}
	return f, false, nil
}

// GET /api/v1/trust-center/access-log
func (s *Server) handleListTrustAccessLog(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	f, csvOut, err := parseTrustAccessFilter(c)
	if err != nil {
		return err
	}
	if csvOut {
		return s.trustAccessLogCSV(c, f)
	}
	limit := f.Limit
	f.Limit = limit + 1 // one more row says whether there is a next page
	page := trustAccessPageJSON{Entries: []trustAccessEntryJSON{}}
	var last *db.TrustAccessRow
	err = s.db.EachTrustAccess(c.Request().Context(), getOrgID(c), f, func(r *db.TrustAccessRow) error {
		if len(page.Entries) == limit {
			cur := trustAccessCursor(last)
			page.NextCursor = &cur
			return nil
		}
		page.Entries = append(page.Entries, trustAccessEntry(r))
		cp := *r
		last = &cp
		return nil
	})
	if err != nil {
		return trustInternalError(c, "listing the access log", err)
	}
	return c.JSON(http.StatusOK, page)
}

// GET /api/v1/trust-center/access-log/items: every item the log has rows for
// (published or not), for the item filter. Value of an entry is `kind:ref`.
func (s *Server) handleListTrustAccessItems(c echo.Context) error {
	if err := requireRole(c, "admin", "manager"); err != nil {
		return err
	}
	items, err := s.db.ListTrustAccessItems(c.Request().Context(), getOrgID(c))
	if err != nil {
		return trustInternalError(c, "listing the access log items", err)
	}
	return c.JSON(http.StatusOK, items)
}

// trustCSVCell neutralises a value a spreadsheet would run as a formula: one
// that starts with =, +, -, @, tab or carriage return gets a leading quote.
func trustCSVCell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

var trustAccessCSVHeader = []string{"time", "action", "visitor_id", "visitor_email", "visitor_name", "visitor_company",
	"visitor_erased", "actor", "item_kind", "item_title", "item_ref", "item_public_id", "version", "content_hash",
	"commit_hash", "file_path", "file_name", "file_sha256", "ip"}

// trustAccessLogCSV streams every row matching f as CSV, written as it is read.
// The query is started and its first row fetched before the 200 and the header
// go out, so a failure to start answers the normal 500 instead of a header-only
// file that reads as "no activity". A failure after that cannot change the
// status: the connection is aborted, so the download fails instead of ending
// short and looking complete.
func (s *Server) trustAccessLogCSV(c echo.Context, f db.TrustAccessFilter) error {
	rows, err := s.db.OpenTrustAccess(c.Request().Context(), getOrgID(c), f)
	if err != nil {
		return trustInternalError(c, "exporting the access log", err)
	}
	defer rows.Close()
	more := rows.Next()
	if !more && rows.Err() != nil {
		return trustInternalError(c, "exporting the access log", rows.Err())
	}
	res := c.Response()
	h := res.Header()
	h.Set(echo.HeaderContentType, "text/csv; charset=utf-8")
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="trust-access-log-%s.csv"`, time.Now().UTC().Format("2006-01-02")))
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	res.WriteHeader(http.StatusOK)
	w := csv.NewWriter(res)
	if err := w.Write(trustAccessCSVHeader); err != nil {
		return nil
	}
	for n := 1; more; n++ {
		r := rows.Row()
		vid, actor, pub := "", "", ""
		if r.VisitorID != nil {
			vid = strconv.FormatInt(*r.VisitorID, 10)
		}
		if r.Actor != nil {
			actor = *r.Actor
		}
		if r.ItemPublicID != nil {
			pub = *r.ItemPublicID
		}
		rec := []string{
			r.CreatedAt.UTC().Format(time.RFC3339), r.Action, vid, r.Email, r.Name, r.Company,
			strconv.FormatBool(r.VisitorID != nil && !r.VisitorFound), actor, r.ItemKind, r.ItemTitle, r.ItemRef, pub,
			r.Version, r.ContentHash, r.CommitHash, r.FilePath, r.FileName, r.FileSHA256, r.IP,
		}
		for i := range rec {
			rec[i] = trustCSVCell(rec[i])
		}
		if err := w.Write(rec); err != nil {
			return nil // the client went away
		}
		if n%500 == 0 {
			w.Flush()
			res.Flush()
		}
		more = rows.Next()
	}
	if err := rows.Err(); err != nil {
		log.Printf("trust center: access log export for org %d: %v", getOrgID(c), err)
		panic(http.ErrAbortHandler) // net/http drops the connection; Recover re-panics this one
	}
	w.Flush()
	return nil
}
