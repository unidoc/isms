package api

// Access log of the trust center (#526): every gated view and download, sign-in,
// NDA acceptance and manager action on a visitor leaves exactly one row; public
// items and the manager preview leave none. Run with:
//
//	ISMS_TEST_DATABASE_URL=... go test ./internal/isms/api/ -run TrustAccessLog
//
// Young log rows cannot be deleted, so nothing is cleaned up here: the test
// organization's cascade does, and every query is scoped to it.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"isms.sh/internal/isms/db"
)

type logRow struct {
	Action, Actor, Kind, PublicID, Ref, Title string
	VersionID                                 *int64
	Version, ContentHash, CommitHash, Path    string
	FileName, FileSHA256, IP                  string
	VisitorID                                 *int64
}

// logRows returns the organization's rows for an action (and, when email is not
// empty, a visitor), oldest first.
func logRows(t *testing.T, orgID int, action, email string) []logRow {
	t.Helper()
	conn := rawConn(t)
	defer conn.Close(t.Context())
	rows, err := conn.Query(t.Context(), `
		SELECT l.action, COALESCE(l.actor, ''), l.item_kind, COALESCE(l.item_public_id::text, ''), l.item_ref, l.item_title,
		       l.version_id, l.version, l.content_hash, l.commit_hash, l.file_path, l.file_name, l.file_sha256, l.ip, l.visitor_id
		FROM trust_access_log l LEFT JOIN trust_visitors v ON v.id = l.visitor_id AND v.organization_id = l.organization_id
		WHERE l.organization_id = $1 AND l.action = $2 AND ($3 = '' OR v.email = $3)
		ORDER BY l.id`, orgID, action, email)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []logRow
	for rows.Next() {
		var r logRow
		if err := rows.Scan(&r.Action, &r.Actor, &r.Kind, &r.PublicID, &r.Ref, &r.Title, &r.VersionID, &r.Version, &r.ContentHash,
			&r.CommitHash, &r.Path, &r.FileName, &r.FileSHA256, &r.IP, &r.VisitorID); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func wantLogCount(t *testing.T, orgID int, action, email string, want int, why string) []logRow {
	t.Helper()
	rows := logRows(t, orgID, action, email)
	if len(rows) != want {
		t.Fatalf("%s: %s rows = %d, want %d", why, action, len(rows), want)
	}
	return rows
}

func totalLogRows(t *testing.T, orgID int, actions ...string) int {
	t.Helper()
	n := 0
	for _, a := range actions {
		n += len(logRows(t, orgID, a, ""))
	}
	return n
}

// a. A gated document view writes one row with the served version's snapshot.
func TestTrustAccessLogGatedDocumentView(t *testing.T) {
	g := newNDAFx(t, "alog-doc")
	r := g.doc(g.gatedDoc, g.cookie)
	if r.code != http.StatusOK {
		t.Fatalf("gated read = %d %s", r.code, r.body)
	}
	var served struct{ Title, Version, ContentHash string }
	var raw map[string]any
	if err := json.Unmarshal([]byte(r.body), &raw); err != nil {
		t.Fatal(err)
	}
	served.Title, _ = raw["title"].(string)
	served.Version, _ = raw["version"].(string)
	served.ContentHash, _ = raw["content_hash"].(string)

	rows := wantLogCount(t, g.o.id, db.TrustLogViewed, "reader@auditco.test", 1, "after one read")
	got := rows[0]
	if got.Kind != "document" || got.PublicID != g.gatedDoc || got.Ref != "gated-doc" || got.Title != served.Title || got.Title == "" ||
		got.Version != served.Version || got.ContentHash != served.ContentHash || got.ContentHash == "" ||
		got.VersionID == nil || *got.VersionID <= 0 || got.CommitHash == "" || got.Path == "" || got.VisitorID == nil {
		t.Errorf("row = %+v, served %+v", got, served)
	}
	if got.FileName != "" || got.FileSHA256 != "" {
		t.Errorf("a document row carries file fields: %+v", got)
	}
	// The commit and path really are the served bytes' place in git.
	file, err := g.nda.st.ReadFileAtRef(got.CommitHash, got.Path)
	if err != nil {
		t.Fatalf("reading %s at %s: %v", got.Path, got.CommitHash, err)
	}
	if sum := sha256.Sum256(file); hex.EncodeToString(sum[:]) != got.ContentHash {
		t.Errorf("sha256 of the committed file = %x, row content_hash = %s", sum, got.ContentHash)
	}

	g.doc(g.gatedDoc, g.cookie)
	wantLogCount(t, g.o.id, db.TrustLogViewed, "reader@auditco.test", 2, "after a second read")

	// A refused read (anonymous, restricted-like 404) writes nothing.
	g.doc(g.gatedDoc, "")
	wantLogCount(t, g.o.id, db.TrustLogViewed, "", 2, "after an anonymous read")
}

// b. A gated certification download writes one row; the preview writes none.
func TestTrustAccessLogGatedCertificationDownload(t *testing.T) {
	g := newNDAFx(t, "alog-cert")
	gated := g.mkFile("Logged file", certPDF, map[string]string{"publish": "true", "access_level": "gated"})
	if r := g.certFile(gated.Item.ID, g.cookie); r.code != http.StatusOK || r.body != string(certPDF) {
		t.Fatalf("gated download = %d", r.code)
	}
	sum := sha256.Sum256(certPDF)
	rows := wantLogCount(t, g.o.id, db.TrustLogDownloaded, "reader@auditco.test", 1, "after one download")
	got := rows[0]
	if got.Kind != "certification" || got.PublicID != gated.Item.ID || got.Ref != fmt.Sprint(gated.ID) || got.Title != "Logged file" ||
		got.FileName != "Logged file.pdf" || got.FileSHA256 != hex.EncodeToString(sum[:]) || got.VersionID != nil {
		t.Errorf("row = %+v", got)
	}

	// The manager preview of the same files (nil viewer) writes nothing, for a
	// gated file that it cannot read and a public one that it can.
	u := contractTestUser(t, g.s, g.o.id, "mgr-alog-cert@vis.test", "manager")
	jwt, err := g.s.createSessionJWT(u, g.o.id, "manager", g.o.slug, "Org")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{gated.Item.ID, g.pubCert} {
		vdo(g.s, http.MethodGet, "/api/v1/trust-center/preview/certifications/"+id+"/file", "", withBearer(jwt), withCookie(g.cookie))
	}
	wantLogCount(t, g.o.id, db.TrustLogDownloaded, "", 1, "after the preview")
}

// c. Public items never write a row, anonymous or signed in.
func TestTrustAccessLogPublicItemsWriteNothing(t *testing.T) {
	g := newNDAFx(t, "alog-pub")
	for _, cookie := range []string{"", g.cookie} {
		if r := g.doc(g.publicID, cookie); r.code != http.StatusOK {
			t.Fatalf("public doc = %d", r.code)
		}
		if r := g.certFile(g.pubCert, cookie); r.code != http.StatusOK {
			t.Fatalf("public file = %d", r.code)
		}
	}
	// Also what the page loads around them.
	vdo(g.s, http.MethodGet, g.e.path("/items"), "", withCookie(g.cookie))
	vdo(g.s, http.MethodGet, g.e.path(""), "", withCookie(g.cookie))
	vdo(g.s, http.MethodGet, g.e.path("/visitor"), "", withCookie(g.cookie))
	if n := totalLogRows(t, g.o.id, db.TrustLogViewed, db.TrustLogDownloaded); n != 0 {
		t.Errorf("rows for public reads = %d, want 0", n)
	}
	// Sign-out is not logged either.
	before := totalLogRows(t, g.o.id, db.TrustLogSignedIn)
	vdo(g.s, http.MethodPost, g.e.path("/visitor/sign-out"), "", withCookie(g.cookie))
	if after := totalLogRows(t, g.o.id, db.TrustLogSignedIn); after != before {
		t.Errorf("sign-out changed the signed_in rows: %d -> %d", before, after)
	}
}

// d. Sign-in, NDA acceptance and the domain skip write one row each.
func TestTrustAccessLogSignInAndNDA(t *testing.T) {
	g := newNDAFx(t, "alog-nda")
	// newNDAFx signed reader@auditco.test in once.
	rows := wantLogCount(t, g.o.id, db.TrustLogSignedIn, "reader@auditco.test", 1, "after the fixture's sign-in")
	if rows[0].Kind != "" || rows[0].PublicID != "" || rows[0].Actor != "" {
		t.Errorf("signed_in row = %+v", rows[0])
	}

	g.setNDA(g.nda.docID)
	n := g.wantNDA(t, g.cookie)
	if r := g.accept(n.ContentHash, g.cookie); r.code != http.StatusOK {
		t.Fatalf("accept = %d %s", r.code, r.body)
	}
	rows = wantLogCount(t, g.o.id, db.TrustLogNDAAccepted, "reader@auditco.test", 1, "after accepting")
	if rows[0].Kind != "document" || rows[0].Ref != g.nda.docID || rows[0].ContentHash != n.ContentHash || rows[0].CommitHash == "" ||
		rows[0].Path == "" || rows[0].VersionID == nil || rows[0].Title == "" {
		t.Errorf("nda_accepted row = %+v", rows[0])
	}
	g.wantProvable(t, rows[0].CommitHash, rows[0].Path, rows[0].ContentHash)
	// Accepting the same version again changes nothing.
	if r := g.accept(n.ContentHash, g.cookie); r.code != http.StatusOK {
		t.Fatalf("second accept = %d", r.code)
	}
	wantLogCount(t, g.o.id, db.TrustLogNDAAccepted, "reader@auditco.test", 1, "after accepting twice")

	// A skip-listed domain: one nda_skipped row, on the first gated read only.
	g.setSkip("example.com")
	email := uniqueEmail("example.com")
	cookie := g.e.signIn(t, email)
	wantLogCount(t, g.o.id, db.TrustLogNDASkipped, email, 0, "before any gated read")
	g.visitorNDA(t, cookie) // the status read is not a gated read
	wantLogCount(t, g.o.id, db.TrustLogNDASkipped, email, 0, "after reading the visitor status")
	if r := g.doc(g.gatedDoc, cookie); r.code != http.StatusOK {
		t.Fatalf("skipped visitor read = %d", r.code)
	}
	g.doc(g.gatedDoc, cookie)
	rows = wantLogCount(t, g.o.id, db.TrustLogNDASkipped, email, 1, "after two gated reads")
	if rows[0].Ref != g.nda.docID || rows[0].CommitHash == "" {
		t.Errorf("nda_skipped row = %+v", rows[0])
	}
	wantLogCount(t, g.o.id, db.TrustLogViewed, email, 2, "viewed rows of the skipped visitor")
}

// e. Block, unblock and revoke-sessions by a manager each write one row with the
// manager as actor.
func TestTrustAccessLogManagerActions(t *testing.T) {
	m := mgrSetup(t)
	email := "acted@auditco.test"
	m.signIn(t, email)
	var vid int64
	rawQuery(t, `SELECT id FROM trust_visitors WHERE organization_id = $1 AND email = $2`, []any{m.org.id, email}, &vid)
	base := fmt.Sprintf("/visitors/%d", vid)

	if r := m.do("manager", http.MethodPost, base+"/revoke-sessions", ""); r.code != http.StatusOK {
		t.Fatalf("revoke = %d %s", r.code, r.body)
	}
	if r := m.do("admin", http.MethodPut, base+"/blocked", `{"blocked":true}`); r.code != http.StatusOK {
		t.Fatalf("block = %d %s", r.code, r.body)
	}
	if r := m.do("manager", http.MethodPut, base+"/blocked", `{"blocked":false}`); r.code != http.StatusOK {
		t.Fatalf("unblock = %d %s", r.code, r.body)
	}
	for action, actor := range map[string]string{
		db.TrustLogSessionsRevoked: "manager@vmgr.test", db.TrustLogBlocked: "admin@vmgr.test", db.TrustLogUnblocked: "manager@vmgr.test",
	} {
		rows := wantLogCount(t, m.org.id, action, email, 1, "after the manager action")
		if rows[0].Actor != actor {
			t.Errorf("%s actor = %q, want %q", action, rows[0].Actor, actor)
		}
	}
	// A refused request (a reader, a foreign id) writes nothing.
	m.do("reader", http.MethodPut, base+"/blocked", `{"blocked":true}`)
	m.do("manager", http.MethodPost, fmt.Sprintf("/visitors/%d/revoke-sessions", vid+999999), "")
	if n := totalLogRows(t, m.org.id, db.TrustLogBlocked, db.TrustLogSessionsRevoked); n != 2 {
		t.Errorf("blocked + sessions_revoked rows = %d, want 2", n)
	}
}

// g. A gated read whose visitor row is gone writes nothing and fails closed. The
// session is resolved before the row disappears, which a request cannot be held
// at, so the write point is driven directly (the db test covers the SQL).
func TestTrustAccessLogGatedReadFailsClosedWithoutTheVisitor(t *testing.T) {
	g := newNDAFx(t, "alog-gone")
	c := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/", nil), httptest.NewRecorder())
	org := &db.Organization{ID: g.o.id}
	gone := &trustViewer{Visitor: &db.TrustVisitor{ID: 999999999, Email: "gone@auditco.test"}}
	err := g.s.recordTrustGatedRead(c, org, db.TrustAccessGated, gone, db.TrustAccessEntry{Action: db.TrustLogViewed, ItemKind: "document", ItemRef: "x"})
	if err == nil {
		t.Error("a gated read for a missing visitor was recorded without error")
	}
	// Public level and no viewer write nothing and fail nothing.
	if err := g.s.recordTrustGatedRead(c, org, db.TrustAccessPublic, gone, db.TrustAccessEntry{Action: db.TrustLogViewed}); err != nil {
		t.Errorf("public level: %v", err)
	}
	if err := g.s.recordTrustGatedRead(c, org, db.TrustAccessGated, nil, db.TrustAccessEntry{Action: db.TrustLogViewed}); err != nil {
		t.Errorf("nil viewer: %v", err)
	}
	if n := totalLogRows(t, g.o.id, db.TrustLogViewed); n != 0 {
		t.Errorf("viewed rows = %d, want 0", n)
	}
}

func visitorIDOf(t *testing.T, orgID int, email string) int64 {
	t.Helper()
	var id int64
	rawQuery(t, `SELECT id FROM trust_visitors WHERE organization_id = $1 AND email = $2`, []any{orgID, email}, &id)
	return id
}

func visitorCount(t *testing.T, orgID int, email string) int {
	t.Helper()
	var n int
	rawQuery(t, `SELECT count(*) FROM trust_visitors WHERE organization_id = $1 AND email = $2`, []any{orgID, email}, &n)
	return n
}

// DELETE /trust-center/visitors/:id erases a visitor and keeps their log rows
// without the ip.
func TestTrustAccessLogEraseVisitor(t *testing.T) {
	g := newNDAFx(t, "alog-erase")
	jwts := map[string]string{}
	for _, role := range []string{"admin", "manager", "contributor", "reader"} {
		u := contractTestUser(t, g.s, g.o.id, role+"@alog-erase.test", role)
		tok, err := g.s.createSessionJWT(u, g.o.id, role, g.o.slug, "Org")
		if err != nil {
			t.Fatal(err)
		}
		jwts[role] = tok
	}
	del := func(role, id string) trustResp {
		return vdo(g.s, http.MethodDelete, tcAPI+"/visitors/"+id, "", withBearer(jwts[role]))
	}
	email := "reader@auditco.test"
	id := visitorIDOf(t, g.o.id, email)
	ids := fmt.Sprint(id)
	if r := g.doc(g.gatedDoc, g.cookie); r.code != http.StatusOK {
		t.Fatalf("gated read = %d", r.code)
	}
	if rows := wantLogCount(t, g.o.id, db.TrustLogViewed, email, 1, "before erasing"); rows[0].IP == "" {
		t.Fatalf("the view row has no ip to erase: %+v", rows[0])
	}

	// Refused: roles that may not, an unknown id, a non-number, another org's visitor.
	for _, role := range []string{"contributor", "reader"} {
		if r := del(role, ids); r.code != http.StatusForbidden {
			t.Errorf("%s DELETE = %d, want 403", role, r.code)
		}
	}
	orgB := trustNewOrg(t, g.s, "alogerb", true)
	visitorEnv{s: g.s, sink: g.e.sink, org: orgB}.signIn(t, "reader@auditco.test")
	foreign := fmt.Sprint(visitorIDOf(t, orgB.id, "reader@auditco.test"))
	for _, bad := range []string{"999999999", "abc", foreign} {
		if r := del("manager", bad); r.code != http.StatusNotFound {
			t.Errorf("DELETE %s = %d, want 404", bad, r.code)
		}
	}
	if visitorCount(t, g.o.id, email) != 1 || visitorCount(t, orgB.id, "reader@auditco.test") != 1 {
		t.Fatal("a refused erasure removed a visitor")
	}
	if r := vdo(g.s, http.MethodDelete, tcAPI+"/visitors/"+ids, ""); r.code != http.StatusUnauthorized {
		t.Errorf("anonymous DELETE = %d, want 401", r.code)
	}

	if r := del("manager", ids); r.code != http.StatusNoContent || r.body != "" {
		t.Fatalf("manager DELETE = %d %q, want 204", r.code, r.body)
	}
	if visitorCount(t, g.o.id, email) != 0 {
		t.Error("the visitor is still there")
	}
	list := vdo(g.s, http.MethodGet, tcAPI+"/visitors", "", withBearer(jwts["manager"]))
	if list.code != http.StatusOK || strings.Contains(list.body, email) {
		t.Errorf("visitor list after erasure = %d %s", list.code, list.body)
	}
	if r := g.doc(g.gatedDoc, g.cookie); r.code != http.StatusNotFound {
		t.Errorf("gated read with the old cookie = %d, want 404", r.code)
	}
	if r := del("manager", ids); r.code != http.StatusNotFound {
		t.Errorf("second DELETE = %d, want 404", r.code)
	}
	for _, a := range []string{db.TrustLogViewed, db.TrustLogSignedIn} {
		for _, row := range logRows(t, g.o.id, a, "") {
			if row.VisitorID != nil && *row.VisitorID == id && row.IP != "" {
				t.Errorf("%s row keeps ip %q", a, row.IP)
			}
		}
	}
	wantLogCount(t, g.o.id, db.TrustLogViewed, "", 1, "the views stay")
	er := wantLogCount(t, g.o.id, db.TrustLogErased, "", 1, "after erasing")
	if er[0].Actor != "manager@alog-erase.test" || er[0].IP != "" || er[0].VisitorID == nil || *er[0].VisitorID != id {
		t.Errorf("erased row = %+v", er[0])
	}

	// D1: a blocked visitor can be erased, and signs in again as a new visitor.
	blockedEmail := uniqueEmail("auditco.test")
	g.e.signIn(t, blockedEmail)
	oldID := visitorIDOf(t, g.o.id, blockedEmail)
	if r := vdo(g.s, http.MethodPut, tcAPI+"/visitors/"+fmt.Sprint(oldID)+"/blocked", `{"blocked":true}`, withBearer(jwts["admin"])); r.code != http.StatusOK {
		t.Fatalf("block = %d %s", r.code, r.body)
	}
	if r := del("admin", fmt.Sprint(oldID)); r.code != http.StatusNoContent {
		t.Fatalf("erasing a blocked visitor = %d %s", r.code, r.body)
	}
	g.e.signIn(t, blockedEmail)
	newID := visitorIDOf(t, g.o.id, blockedEmail)
	if newID == oldID {
		t.Errorf("the returning visitor has the old id %d", oldID)
	}
	rows := wantLogCount(t, g.o.id, db.TrustLogSignedIn, blockedEmail, 1, "new visitor")
	if rows[0].VisitorID == nil || *rows[0].VisitorID != newID {
		t.Errorf("signed_in row = %+v, want visitor %d", rows[0], newID)
	}
}

// B1: the retention setting.
func TestTrustAccessLogRetentionSetting(t *testing.T) {
	m := mgrSetup(t)
	get := func() map[string]any {
		r := m.do("manager", http.MethodGet, "/settings", "")
		var o map[string]any
		if err := json.Unmarshal([]byte(r.body), &o); err != nil || r.code != http.StatusOK {
			t.Fatalf("GET settings = %d %s", r.code, r.body)
		}
		return o
	}
	if v := get()["access_log_retention_years"]; v != float64(3) {
		t.Fatalf("default retention = %v, want 3", v)
	}
	for _, bad := range []string{`0`, `11`, `-1`, `"3"`, `2.5`, `true`} {
		if r := m.do("manager", http.MethodPut, "/settings", `{"access_log_retention_years":`+bad+`}`); r.code != http.StatusBadRequest {
			t.Errorf("PUT %s = %d %s, want 400", bad, r.code, r.body)
		}
	}
	if v := get()["access_log_retention_years"]; v != float64(3) {
		t.Errorf("retention after refused updates = %v", v)
	}
	if r := m.do("manager", http.MethodPut, "/settings", `{"access_log_retention_years":7}`); r.code != http.StatusOK ||
		!strings.Contains(r.body, `"access_log_retention_years":7`) {
		t.Fatalf("PUT 7 = %d %s", r.code, r.body)
	}
	// Absent and null leave it alone.
	m.do("manager", http.MethodPut, "/settings", `{"title":"T"}`)
	m.do("manager", http.MethodPut, "/settings", `{"access_log_retention_years":null}`)
	if v := get()["access_log_retention_years"]; v != float64(7) {
		t.Errorf("retention after absent/null = %v, want 7", v)
	}
	// One changelog row for the change, none for a repeat.
	m.do("manager", http.MethodPut, "/settings", `{"access_log_retention_years":7}`)
	cl, err := m.s.db.ListEntityChangelog(context.Background(), m.org.id, "trust_center_settings", int64(m.org.id))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range cl {
		if e.Field == "access_log_retention_years" {
			n++
			if e.OldValue == nil || *e.OldValue != "3" || e.NewValue == nil || *e.NewValue != "7" {
				t.Errorf("changelog row = %v -> %v", e.OldValue, e.NewValue)
			}
		}
	}
	if n != 1 {
		t.Errorf("changelog rows for the retention = %d, want 1", n)
	}
	if r := m.do("reader", http.MethodPut, "/settings", `{"access_log_retention_years":5}`); r.code != http.StatusForbidden {
		t.Errorf("reader PUT = %d", r.code)
	}
}
