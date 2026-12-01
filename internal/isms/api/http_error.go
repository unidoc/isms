package api

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"net/http"
	"regexp"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
)

// A request that fails inside the server must not show the caller why (#497).
// Most handlers build their 500 from err.Error(), which carries SQL text,
// table and column names, SQLSTATE codes and repository paths. Rather than
// rewrite every call site, the server's error handler replaces the body of
// every such 500 with a fixed message and a request id, and logs the cause
// under that id. The call sites keep err.Error() in their messages on purpose:
// that text is what ends up in the log.

// requestIDPattern is what an incoming X-Request-ID must look like to be kept.
// A proxy's id (nginx $request_id is 32 hex characters) then links its log to
// ours. Anything else is replaced, because the id is written into logs and
// into the error body the caller sees.
var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{8,64}$`)

// newRequestID returns 32 random hex characters, the same length as an nginx
// $request_id.
func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand does not fail on supported platforms; a fixed id still
		// lets the request through and the log line still carries the cause.
		return "unavailable"
	}
	return hex.EncodeToString(b[:])
}

// requestIDMiddleware gives every request an id, sent back in the
// X-Request-ID response header. It is registered with Pre so that requests
// answered before routing get one too. A well-formed incoming id is kept; a
// malformed one is dropped before echo's RequestID reads it.
func requestIDMiddleware() echo.MiddlewareFunc {
	withID := middleware.RequestIDWithConfig(middleware.RequestIDConfig{Generator: newRequestID})
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		h := withID(next)
		return func(c echo.Context) error {
			req := c.Request()
			if id := req.Header.Get(echo.HeaderXRequestID); id != "" && !requestIDPattern.MatchString(id) {
				req.Header.Del(echo.HeaderXRequestID)
			}
			return h(c)
		}
	}
}

// requestIDOf returns the request's id, creating one if the request skipped
// requestIDMiddleware (only possible in tests that build their own echo).
func requestIDOf(c echo.Context) string {
	if id := c.Response().Header().Get(echo.HeaderXRequestID); id != "" {
		return id
	}
	if id := c.Request().Header.Get(echo.HeaderXRequestID); requestIDPattern.MatchString(id) {
		c.Response().Header().Set(echo.HeaderXRequestID, id)
		return id
	}
	id := newRequestID()
	c.Response().Header().Set(echo.HeaderXRequestID, id)
	return id
}

// httpErrorHandler is the server's echo.HTTPErrorHandler.
//
// A 500 gets the internal_error body naming the request id, and its cause is
// logged with that id. That covers an *echo.HTTPError with code 500 and a
// plain-string message (the err.Error() call sites), any error that is not an
// *echo.HTTPError, and a panic turned into an error by middleware.Recover.
//
// Everything else is answered exactly as echo's default handler answers it:
// every other status, and a 500 built with apiError, whose catalogued message
// is safe by construction (export_failed).
func httpErrorHandler(err error, c echo.Context) {
	if c.Response().Committed {
		return
	}
	// Resolve the error the way echo's DefaultHTTPErrorHandler does, so the
	// status decided here is the status it would have sent.
	he, ok := err.(*echo.HTTPError)
	if ok && he.Internal != nil {
		if inner, isHTTP := he.Internal.(*echo.HTTPError); isHTTP {
			he = inner
		}
	}
	if ok && he.Code != http.StatusInternalServerError {
		c.Echo().DefaultHTTPErrorHandler(err, c)
		return
	}
	if ok {
		if body, isBody := he.Message.(errorBody); isBody && body.Code != "" {
			c.Echo().DefaultHTTPErrorHandler(err, c)
			return
		}
	}

	id := requestIDOf(c)
	req := c.Request()
	log.Printf("internal server error: request_id=%s %s %s: %v", id, req.Method, req.URL.Path, err)

	var werr error
	if req.Method == http.MethodHead {
		werr = c.NoContent(http.StatusInternalServerError)
	} else {
		werr = c.JSON(http.StatusInternalServerError, apiError(http.StatusInternalServerError, CodeInternalError, Ref(id)).Message)
	}
	if werr != nil {
		log.Printf("internal server error: request_id=%s: writing the response: %v", id, werr)
	}
}
