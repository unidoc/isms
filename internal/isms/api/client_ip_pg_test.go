package api

import (
	"context"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/labstack/echo/v4"

	"isms.sh/internal/isms/db"
)

// TestServerClientIPWiring builds the server through New, as production does,
// and reads c.RealIP() from its echo instance. It fails if New stops installing
// the client IP extractor: echo's default RealIP is then the peer only, so a
// trusted proxy's X-Forwarded-For is lost and every user behind the proxy
// shares one address.
//
// Requires a migrated Postgres; skipped without ISMS_TEST_DATABASE_URL.
func TestServerClientIPWiring(t *testing.T) {
	url := os.Getenv("ISMS_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("ISMS_TEST_DATABASE_URL not set — skipping server wiring test")
	}
	t.Setenv("ISMS_SECRET", "0123456789abcdef0123456789abcdef")
	t.Setenv("ISMS_STORAGE_BACKEND", "file")
	t.Setenv("ISMS_DATA_DIR", t.TempDir())
	t.Setenv("ISMS_DEV_MODE", "1")
	t.Setenv("ISMS_TRUSTED_PROXIES", "")
	t.Setenv("ISMS_TRUST_CLOUDFLARE", "")

	d, err := db.New(context.Background(), url)
	if err != nil {
		t.Fatalf("connecting to test database: %v", err)
	}
	t.Cleanup(d.Close)
	srv := New("127.0.0.1:0", "", d)
	srv.echo.GET("/__client-ip", func(c echo.Context) error { return c.String(200, c.RealIP()) })

	get := func(remote string, hdr ...string) string {
		req := httptest.NewRequest("GET", "/__client-ip", nil)
		req.RemoteAddr = remote
		for i := 0; i < len(hdr); i += 2 {
			req.Header.Add(hdr[i], hdr[i+1])
		}
		rec := httptest.NewRecorder()
		srv.echo.ServeHTTP(rec, req)
		return rec.Body.String()
	}
	if got := get("198.51.100.4:1000", "X-Forwarded-For", "203.0.113.7", "X-Real-Ip", "203.0.113.8"); got != "198.51.100.4" {
		t.Errorf("untrusted peer with forged headers: RealIP = %q, want the peer", got)
	}
	if got := get("127.0.0.1:1000", "X-Forwarded-For", "203.0.113.7, 198.51.100.9"); got != "198.51.100.9" {
		t.Errorf("trusted proxy: RealIP = %q, want 198.51.100.9", got)
	}
}
