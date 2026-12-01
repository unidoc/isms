package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
)

// #497: a 500 must not show the caller why it failed. These pin
// httpErrorHandler and requestIDMiddleware against a real echo instance wired
// the way server.go wires them.

const leakySQL = `overdue systems: ERROR: column "next_review" does not exist (SQLSTATE 42703)`

// errorServer is an echo wired like the server: request ids before routing,
// httpErrorHandler, the access log, then panic recovery. accessLog receives
// the access-log lines.
func errorServer(accessLog *bytes.Buffer) *echo.Echo {
	e := echo.New()
	e.Logger.SetOutput(accessLog)
	e.Pre(requestIDMiddleware())
	e.HTTPErrorHandler = httpErrorHandler
	e.Use(requestLogger())
	e.Use(middleware.Recover())
	return e
}

// lastLine is the access-log line of the request. On a panic, Recover writes
// its own stack-trace line first.
func lastLine(buf *bytes.Buffer) []byte {
	lines := bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n"))
	return lines[len(lines)-1]
}

// captureLog sends the standard logger to a buffer for the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	t.Cleanup(func() {
		log.SetOutput(prev)
		log.SetFlags(flags)
	})
	return &buf
}

type internalErrorBody struct {
	Message string            `json:"message"`
	Code    string            `json:"code"`
	Params  map[string]string `json:"params"`
}

var generatedID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func TestInternalErrorHidesTheCause(t *testing.T) {
	cases := map[string]struct {
		handler echo.HandlerFunc
		cause   string // must reach the server log, never the response
	}{
		"500 built from err.Error()": {
			handler: func(echo.Context) error { return echo.NewHTTPError(http.StatusInternalServerError, leakySQL) },
			cause:   "SQLSTATE 42703",
		},
		"pgxHTTPError fallback": {
			handler: func(echo.Context) error { return pgxHTTPError(errors.New(leakySQL)) },
			cause:   "SQLSTATE 42703",
		},
		"plain error": {
			handler: func(echo.Context) error { return errors.New("dial tcp 10.0.0.5:5432: connection refused") },
			cause:   "10.0.0.5:5432",
		},
		"500 wrapping another 500": {
			handler: func(echo.Context) error {
				return echo.NewHTTPError(http.StatusBadGateway, "outer").SetInternal(echo.NewHTTPError(http.StatusInternalServerError, leakySQL))
			},
			cause: "SQLSTATE 42703",
		},
		"panic": {
			handler: func(echo.Context) error { panic("repo at /var/lib/isms/acme.git is corrupt") },
			cause:   "/var/lib/isms/acme.git",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			logged := captureLog(t)
			var access bytes.Buffer
			e := errorServer(&access)
			e.GET("/x", tc.handler)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))

			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500", rec.Code)
			}
			id := rec.Header().Get(echo.HeaderXRequestID)
			if !generatedID.MatchString(id) {
				t.Fatalf("X-Request-ID = %q, want 32 hex characters", id)
			}
			var body internalErrorBody
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("body %s: %v", rec.Body.String(), err)
			}
			want := internalErrorBody{
				Message: "internal server error (request id " + id + ")",
				Code:    CodeInternalError,
				Params:  map[string]string{ParamRef: id},
			}
			if body.Message != want.Message || body.Code != want.Code || len(body.Params) != 1 || body.Params[ParamRef] != id {
				t.Errorf("body = %+v, want %+v", body, want)
			}
			for _, leak := range []string{tc.cause, "SQLSTATE", "next_review", "panic", "PANIC"} {
				if strings.Contains(rec.Body.String(), leak) {
					t.Errorf("response body leaks %q: %s", leak, rec.Body.String())
				}
			}

			// The cause is logged under the same id the caller was given.
			if !strings.Contains(logged.String(), "request_id="+id) || !strings.Contains(logged.String(), tc.cause) {
				t.Errorf("server log lacks the id %s or the cause %q:\n%s", id, tc.cause, logged.String())
			}
			// The access log names the same id and the 500.
			var line requestLogLine
			if err := json.Unmarshal(lastLine(&access), &line); err != nil {
				t.Fatalf("access log %q: %v", access.String(), err)
			}
			if line.ID != id || line.Status != http.StatusInternalServerError {
				t.Errorf("access log id=%q status=%d, want %q and 500", line.ID, line.Status, id)
			}
			// Recover handles a panic itself and logs the stack, so only a
			// returned error reaches the access line's error field.
			if name != "panic" && !strings.Contains(line.Error, tc.cause) {
				t.Errorf("access log error = %q, want it to keep the cause %q", line.Error, tc.cause)
			}
		})
	}
}

// Every response other than a hidden 500 is exactly what echo's default
// handler sends.
func TestErrorHandlerLeavesOtherErrorsAlone(t *testing.T) {
	cases := map[string]error{
		"400 string":            echo.NewHTTPError(http.StatusBadRequest, "title is required"),
		"404 apiError":          errNotFound("risk"),
		"409 pgx unique":        pgxHTTPError(&pgconn.PgError{Code: "23505"}),
		"503 apiError":          apiError(http.StatusServiceUnavailable, CodeTrustSignInUnavailable),
		"500 catalogued code":   apiError(http.StatusInternalServerError, CodeExportFailed),
		"401 wrapping internal": echo.NewHTTPError(http.StatusUnauthorized, "token exchange failed").SetInternal(errors.New("oidc: bad issuer")),
	}
	for name, err := range cases {
		t.Run(name, func(t *testing.T) {
			captureLog(t)
			serve := func(e *echo.Echo) *httptest.ResponseRecorder {
				e.GET("/x", func(echo.Context) error { return err })
				rec := httptest.NewRecorder()
				e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
				return rec
			}
			var access bytes.Buffer
			got := serve(errorServer(&access))
			want := serve(echo.New())
			if got.Code != want.Code || got.Body.String() != want.Body.String() {
				t.Errorf("got %d %s, want echo's default %d %s", got.Code, got.Body.String(), want.Code, want.Body.String())
			}
		})
	}
}

func TestInternalErrorOnHeadHasNoBody(t *testing.T) {
	captureLog(t)
	var access bytes.Buffer
	e := errorServer(&access)
	e.HEAD("/x", func(echo.Context) error { return errors.New(leakySQL) })
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/x", nil))
	if rec.Code != http.StatusInternalServerError || rec.Body.Len() != 0 {
		t.Errorf("HEAD got %d with body %q, want 500 and no body", rec.Code, rec.Body.String())
	}
	if rec.Header().Get(echo.HeaderXRequestID) == "" {
		t.Error("HEAD response has no X-Request-ID")
	}
}

// A handler that already wrote its response keeps it.
func TestErrorHandlerLeavesCommittedResponse(t *testing.T) {
	captureLog(t)
	var access bytes.Buffer
	e := errorServer(&access)
	e.GET("/x", func(c echo.Context) error {
		_ = c.String(http.StatusOK, "partial")
		return errors.New(leakySQL)
	})
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "partial" {
		t.Errorf("got %d %q, want the handler's own 200 \"partial\"", rec.Code, rec.Body.String())
	}
}

func TestRequestIDFromTheProxy(t *testing.T) {
	cases := map[string]struct {
		incoming string
		keep     bool
	}{
		"nginx request id":   {"0f8fad5bd9cb469fa16570867728950e", true},
		"uuid":               {"6ba7b810-9dad-11d1-80b4-00c04fd430c8", true},
		"too short":          {"abc", false},
		"too long":           {strings.Repeat("a", 65), false},
		"markup":             {"<script>alert(1)</script>", false},
		"spaces and quotes":  {`id "with" spaces`, false},
		"no incoming header": {"", false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			captureLog(t)
			var access bytes.Buffer
			e := errorServer(&access)
			e.GET("/x", func(echo.Context) error { return errors.New(leakySQL) })
			req := httptest.NewRequest(http.MethodGet, "/x", nil)
			if tc.incoming != "" {
				req.Header.Set(echo.HeaderXRequestID, tc.incoming)
			}
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)

			id := rec.Header().Get(echo.HeaderXRequestID)
			if tc.keep && id != tc.incoming {
				t.Errorf("X-Request-ID = %q, want the proxy's %q", id, tc.incoming)
			}
			if !tc.keep && !generatedID.MatchString(id) {
				t.Errorf("X-Request-ID = %q, want a generated id in place of %q", id, tc.incoming)
			}
			var body internalErrorBody
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Params[ParamRef] != id {
				t.Errorf("body ref = %q (err %v), want %q", body.Params[ParamRef], err, id)
			}
			var line requestLogLine
			if err := json.Unmarshal(lastLine(&access), &line); err != nil || line.ID != id {
				t.Errorf("access log id = %q (err %v), want %q", line.ID, err, id)
			}
		})
	}
}

// A successful request gets an id too, so a proxy log line can always be
// matched to ours.
func TestRequestIDOnSuccess(t *testing.T) {
	var access bytes.Buffer
	e := errorServer(&access)
	e.GET("/x", func(c echo.Context) error { return c.String(http.StatusOK, "fine") })
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if !generatedID.MatchString(rec.Header().Get(echo.HeaderXRequestID)) {
		t.Errorf("X-Request-ID = %q, want a generated id", rec.Header().Get(echo.HeaderXRequestID))
	}
}

// A session with no organization (org_id 0) is the caller's 400, as it was
// before #497; any other storeForOrg failure is a hidden 500.
func TestStoreForOrgError(t *testing.T) {
	var he *echo.HTTPError
	if !errors.As(storeForOrgError(errOrgNotFound), &he) || he.Code != http.StatusBadRequest || he.Message != "organization not found" {
		t.Errorf("missing organization = %+v, want 400 \"organization not found\"", he)
	}
	if !errors.As(storeForOrgError(errors.New("opening repo for org 7: /var/lib/isms/acme.git: not found")), &he) || he.Code != http.StatusInternalServerError {
		t.Errorf("repo failure = %+v, want 500", he)
	}
}
