package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/labstack/echo/v4"
	"isms.sh/internal/isms/db"
)

// A db.ValidationError — even wrapped, as suggestion-apply wraps it — maps to
// 400 with the unwrapped message (#296).
func TestPgxHTTPErrorValidationError(t *testing.T) {
	bad := 9
	verr := (&db.Risk{Title: "t", RiskType: "threat", Origin: "internal", Status: "open", CurrentLikelihood: &bad}).Validate()
	for name, in := range map[string]error{
		"bare":    verr,
		"wrapped": fmt.Errorf("apply: %w", verr),
	} {
		t.Run(name, func(t *testing.T) {
			var he *echo.HTTPError
			if !errors.As(pgxHTTPError(in), &he) {
				t.Fatalf("pgxHTTPError did not return *echo.HTTPError")
			}
			if he.Code != http.StatusBadRequest {
				t.Fatalf("code = %d, want 400", he.Code)
			}
			if he.Message != "current_likelihood must be 0-5" {
				t.Fatalf("message = %v, want %q", he.Message, "current_likelihood must be 0-5")
			}
		})
	}
}

// A plain error is still a 500 — the new branch must not swallow real failures.
func TestPgxHTTPErrorPlainErrorStays500(t *testing.T) {
	var he *echo.HTTPError
	if !errors.As(pgxHTTPError(errors.New("boom")), &he) || he.Code != http.StatusInternalServerError {
		t.Fatalf("plain error should map to 500, got %+v", he)
	}
}

// Constraint violations answer a fixed message: pgErr.Message names the table,
// column and constraint, which the caller must not see (#296, #497). The full
// text goes to the log.
func TestPgxHTTPErrorConstraintMessagesAreFixed(t *testing.T) {
	cases := []struct {
		code, pgMessage, constraint string
		status                      int
		message                     string
	}{
		{"23514", `new row for relation "risks" violates check constraint "risks_status_check"`, "risks_status_check", http.StatusBadRequest, "invalid value"},
		{"23503", `insert or update on table "comments" violates foreign key constraint "comments_parent_id_fkey"`, "comments_parent_id_fkey", http.StatusBadRequest, "referenced record not found"},
		{"23505", `duplicate key value violates unique constraint "uq_organizations_slug"`, "uq_organizations_slug", http.StatusConflict, "duplicate value"},
		{"23502", `null value in column "assignee_id" of relation "tasks" violates not-null constraint`, "", http.StatusBadRequest, "required field missing"},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			logged := captureLog(t)
			in := fmt.Errorf("updating: %w", &pgconn.PgError{Code: tc.code, Message: tc.pgMessage, ConstraintName: tc.constraint})
			var he *echo.HTTPError
			if !errors.As(pgxHTTPError(in), &he) {
				t.Fatalf("pgxHTTPError did not return *echo.HTTPError")
			}
			if he.Code != tc.status || he.Message != tc.message {
				t.Errorf("got %d %v, want %d %q", he.Code, he.Message, tc.status, tc.message)
			}
			if !strings.Contains(logged.String(), tc.pgMessage) {
				t.Errorf("log lacks the database message %q:\n%s", tc.pgMessage, logged.String())
			}
		})
	}
}
