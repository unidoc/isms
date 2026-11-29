package api

// #497 end to end: a real query fails inside a real handler, and the caller
// gets the request id while the log gets the SQL error. Run with:
//
//	ISMS_TEST_DATABASE_URL=... go test ./internal/isms/api/ -run InternalErrorPG

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"isms.sh/internal/isms/db"
)

// shadowSystemsServer returns a Server whose database connection sees a
// `systems` view without the next_review column, so the overdue summary's
// systems query fails the way a schema drift would. The view lives in its own
// schema, first on the search_path; the shared schema is never altered.
func shadowSystemsServer(t *testing.T) *Server {
	t.Helper()
	ctx := context.Background()
	dbURL := os.Getenv("ISMS_TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("ISMS_TEST_DATABASE_URL not set — skipping internal error database test")
	}
	schema := fmt.Sprintf("internal_error_shadow_%d", time.Now().UnixNano())

	admin, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connecting to test database: %v", err)
	}
	defer admin.Close()
	for _, stmt := range []string{
		`CREATE SCHEMA ` + schema,
		`CREATE VIEW ` + schema + `.systems AS SELECT s.id, s.organization_id, s.identifier, s.name, s.criticality, s.owner_id, s.deleted_at FROM public.systems s`,
	} {
		if _, err := admin.Exec(ctx, stmt); err != nil {
			_, _ = admin.Exec(ctx, `DROP SCHEMA IF EXISTS `+schema+` CASCADE`)
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	t.Cleanup(func() {
		c, err := pgxpool.New(context.Background(), dbURL)
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = c.Exec(context.Background(), `DROP SCHEMA IF EXISTS `+schema+` CASCADE`)
	})

	sep := "?"
	if strings.Contains(dbURL, "?") {
		sep = "&"
	}
	// %20, not QueryEscape's "+": pgx passes options through without turning
	// "+" back into a space.
	opts := strings.ReplaceAll(url.QueryEscape("-c search_path="+schema+",public"), "+", "%20")
	d, err := db.New(ctx, dbURL+sep+"options="+opts)
	if err != nil {
		t.Fatalf("connecting shadow database: %v", err)
	}
	t.Cleanup(d.Close)
	return &Server{db: d, searchIndex: NewSearchIndex()}
}

func TestInternalErrorPG_OverdueSummaryHidesSQL(t *testing.T) {
	s := shadowSystemsServer(t)
	orgID := newTestOrg(t, s, "internalerr")

	logged := captureLog(t)
	var access bytes.Buffer
	e := errorServer(&access)
	e.GET("/api/v1/overdue", s.handleOverdueSummary, func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set("org_id", orgID)
			c.Set("user_role", "admin")
			return next(c)
		}
	})
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/overdue", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500: %s", rec.Code, rec.Body.String())
	}
	id := rec.Header().Get(echo.HeaderXRequestID)
	var body internalErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %s: %v", rec.Body.String(), err)
	}
	if body.Code != CodeInternalError || body.Params[ParamRef] != id || id == "" {
		t.Errorf("body = %+v, want code %s naming request id %q", body, CodeInternalError, id)
	}
	low := strings.ToLower(rec.Body.String())
	for _, leak := range []string{"sqlstate", "next_review", "column", "systems", "does not exist"} {
		if strings.Contains(low, leak) {
			t.Errorf("response leaks %q: %s", leak, rec.Body.String())
		}
	}

	// The operator finds the SQL error by the id the user reports.
	if !strings.Contains(logged.String(), "request_id="+id) || !strings.Contains(logged.String(), "next_review") {
		t.Errorf("server log lacks the id %s or the SQL error:\n%s", id, logged.String())
	}
	var line requestLogLine
	if err := json.Unmarshal(lastLine(&access), &line); err != nil {
		t.Fatalf("access log %q: %v", access.String(), err)
	}
	if line.ID != id || !strings.Contains(line.Error, "next_review") {
		t.Errorf("access log id=%q error=%q, want %q and the SQL error", line.ID, line.Error, id)
	}
}

// org_id 0 (signed in, no organization yet) and a deleted organization are
// errOrgNotFound, so the repo routes answer 400 rather than an internal error.
func TestInternalErrorPG_StoreForMissingOrg(t *testing.T) {
	s := testServer(t)
	for _, orgID := range []int{0, 2000000000} {
		if _, err := s.storeForOrg(context.Background(), orgID); !errors.Is(err, errOrgNotFound) {
			t.Errorf("storeForOrg(%d) err = %v, want errOrgNotFound", orgID, err)
		}
	}
}
