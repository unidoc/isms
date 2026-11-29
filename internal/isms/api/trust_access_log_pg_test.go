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
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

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
	// The manager's own rows keep the manager's address; the erased row has none.
	for _, row := range logRows(t, g.o.id, db.TrustLogBlocked, "") {
		if row.VisitorID != nil && *row.VisitorID == oldID && row.IP == "" {
			t.Errorf("the block row lost the manager's ip: %+v", row)
		}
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

// ---- the read API (#526 C) -------------------------------------------------

type alogFx struct {
	mgrEnv
	ids              map[string]int64 // r1..r7 -> row id
	v1, v2, v3       int64            // v3 has no visitor row (erased)
	item1, item2     string           // public ids
	otherOrg         trustOrg
	order            []string // names newest first
	foreignRowsCount int
}

type alogEntry struct {
	ID        int64   `json:"id"`
	CreatedAt int64   `json:"created_at"`
	Action    string  `json:"action"`
	Actor     *string `json:"actor"`
	IP        string  `json:"ip"`
	Visitor   *struct {
		ID      int64  `json:"id"`
		Email   string `json:"email"`
		Name    string `json:"name"`
		Company string `json:"company"`
		Erased  bool   `json:"erased"`
	} `json:"visitor"`
	Item *struct {
		Kind     string  `json:"kind"`
		PublicID *string `json:"public_id"`
		Ref      string  `json:"ref"`
		Title    string  `json:"title"`
	} `json:"item"`
	Version     string `json:"version"`
	VersionID   *int64 `json:"version_id"`
	ContentHash string `json:"content_hash"`
	CommitHash  string `json:"commit_hash"`
	FilePath    string `json:"file_path"`
	FileName    string `json:"file_name"`
	FileSHA256  string `json:"file_sha256"`
}

type alogPage struct {
	Entries    []alogEntry `json:"entries"`
	NextCursor *string     `json:"next_cursor"`
}

func newAlogFx(t *testing.T) *alogFx {
	t.Helper()
	f := &alogFx{mgrEnv: mgrSetup(t), ids: map[string]int64{}}
	f.otherOrg = trustNewOrg(t, f.s, "alogrd2", true)
	f.item1, f.item2 = "6f1d3c52-0c0a-4a52-9d0e-5f1f6a2c9b11", "0a5b6c7d-1e2f-4a3b-8c4d-9e0f1a2b3c4d"
	mk := func(org int, email, name, company string) int64 {
		var id int64
		rawQuery(t, `INSERT INTO trust_visitors (organization_id, email, name, company) VALUES ($1, $2, $3, $4) RETURNING id`,
			[]any{org, email, name, company}, &id)
		return id
	}
	f.v1 = mk(f.org.id, "ada@alog-read.test", "Ada", "=1+1 Corp")
	f.v2 = mk(f.org.id, "bob@alog-read.test", "Bob", "Bob, \"Inc\"")
	f.v3 = f.v1 + 1000000 // erased: no visitor row
	vo := mk(f.otherOrg.id, "other@alog-read.test", "Other", "Other Co")
	add := func(name string, org int, vid any, action, actor, kind string, pub any, ref, title, at string) {
		var id int64
		rawQuery(t, `INSERT INTO trust_access_log (organization_id, visitor_id, action, actor, item_kind, item_public_id, item_ref, item_title,
			version_id, version, content_hash, commit_hash, file_path, file_name, file_sha256, ip, created_at)
			VALUES ($1, $2, $3, NULLIF($4, ''), $5, $6::uuid, $7, $8, 5, '2', 'ch', 'cm', 'documents/x.md', 'f.pdf', 'sha', '192.0.2.1', $9::timestamptz)
			RETURNING id`, []any{org, vid, action, actor, kind, pub, ref, title, at}, &id)
		if name != "" {
			f.ids[name] = id
		}
	}
	add("r1", f.org.id, f.v1, "signed_in", "", "", nil, "", "", "2026-01-10T10:00:00Z")
	add("r2", f.org.id, f.v1, "viewed", "", "document", f.item1, "doc-1", "@SUM(A1)", "2026-01-10T12:00:00Z")
	add("r3", f.org.id, f.v2, "downloaded", "", "certification", f.item2, "42", "Cert", "2026-01-11T09:00:00Z")
	add("r4", f.org.id, f.v2, "viewed", "", "document", f.item1, "doc-1", "Doc", "2026-01-11T09:00:00Z")
	add("r5", f.org.id, f.v2, "blocked", "manager@vmgr.test", "", nil, "", "", "2026-01-12T23:59:59Z")
	add("r6", f.org.id, f.v3, "viewed", "", "document", f.item2, "doc-2", "Old", "2026-01-05T00:00:00Z") // older, higher id
	add("r7", f.org.id, nil, "sessions_revoked", "manager@vmgr.test", "", nil, "", "", "2026-01-09T08:00:00Z")
	// Another organization's rows must never show, whatever the filter.
	add("", f.otherOrg.id, vo, "viewed", "", "document", f.item1, "doc-1", "Foreign", "2026-01-11T10:00:00Z")
	add("", f.otherOrg.id, vo, "signed_in", "", "", nil, "", "", "2026-01-12T10:00:00Z")
	f.order = []string{"r5", "r4", "r3", "r2", "r1", "r7", "r6"}
	return f
}

func (f *alogFx) get(role, query string) trustResp {
	return f.do(role, http.MethodGet, "/access-log"+query, "")
}

func (f *alogFx) page(t *testing.T, query string) alogPage {
	t.Helper()
	r := f.get("manager", query)
	if r.code != http.StatusOK {
		t.Fatalf("GET access-log%s = %d %s", query, r.code, r.body)
	}
	var p alogPage
	if err := json.Unmarshal([]byte(r.body), &p); err != nil || p.Entries == nil {
		t.Fatalf("body %q: %v", r.body, err)
	}
	return p
}

func (f *alogFx) names(t *testing.T, p alogPage) []string {
	t.Helper()
	back := map[int64]string{}
	for n, id := range f.ids {
		back[id] = n
	}
	out := []string{}
	for _, e := range p.Entries {
		n, ok := back[e.ID]
		if !ok {
			t.Fatalf("entry %d is not one of this test's rows (another organization's?)", e.ID)
		}
		out = append(out, n)
	}
	return out
}

func (f *alogFx) want(t *testing.T, query string, want ...string) {
	t.Helper()
	got := f.names(t, f.page(t, query))
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("access-log%s = %v, want %v", query, got, want)
	}
}

func TestTrustAccessLogListAndFilters(t *testing.T) {
	f := newAlogFx(t)
	f.want(t, "", f.order...)
	f.want(t, fmt.Sprintf("?visitor_id=%d", f.v1), "r2", "r1")
	f.want(t, fmt.Sprintf("?visitor_id=%d", f.v3), "r6")
	f.want(t, "?item=document:doc-1", "r4", "r2")
	f.want(t, "?item=DOCUMENT:DOC-1", "r4", "r2")
	f.want(t, "?item=certification:42", "r3")
	f.want(t, "?item=document:doc-2", "r6")
	f.want(t, "?item=document:42")
	f.want(t, "?action=viewed&action=downloaded", "r4", "r3", "r2", "r6")
	f.want(t, "?action=viewed,downloaded", "r4", "r3", "r2", "r6")
	f.want(t, "?action=blocked", "r5")
	f.want(t, "?from=2026-01-11", "r5", "r4", "r3")
	f.want(t, "?to=2026-01-10", "r2", "r1", "r7", "r6")
	f.want(t, "?to=2026-01-12", f.order...)
	f.want(t, "?from=2026-01-10&to=2026-01-10", "r2", "r1")
	f.want(t, fmt.Sprintf("?visitor_id=%d&action=blocked", f.v2), "r5")
	f.want(t, fmt.Sprintf("?visitor_id=%d&action=blocked", f.v1))
	f.want(t, "?from=2030-01-01")

	// Entry shape.
	p := f.page(t, "")
	by := map[int64]alogEntry{}
	for _, e := range p.Entries {
		by[e.ID] = e
	}
	r2 := by[f.ids["r2"]]
	if r2.Visitor == nil || r2.Visitor.ID != f.v1 || r2.Visitor.Email != "ada@alog-read.test" || r2.Visitor.Name != "Ada" ||
		r2.Visitor.Company != "=1+1 Corp" || r2.Visitor.Erased || r2.Item == nil || r2.Item.Kind != "document" ||
		r2.Item.PublicID == nil || *r2.Item.PublicID != f.item1 || r2.Item.Ref != "doc-1" || r2.Item.Title != "@SUM(A1)" ||
		r2.Version != "2" || r2.VersionID == nil || *r2.VersionID != 5 || r2.ContentHash != "ch" || r2.CommitHash != "cm" ||
		r2.FilePath != "documents/x.md" || r2.FileName != "f.pdf" || r2.FileSHA256 != "sha" || r2.IP != "192.0.2.1" ||
		r2.Actor != nil || r2.CreatedAt != 1768046400 {
		t.Errorf("r2 = %+v visitor %+v item %+v", r2, r2.Visitor, r2.Item)
	}
	if r1 := by[f.ids["r1"]]; r1.Item != nil || r1.VersionID == nil {
		t.Errorf("r1 item = %+v", r1.Item)
	}
	r5 := by[f.ids["r5"]]
	if r5.Actor == nil || *r5.Actor != "manager@vmgr.test" {
		t.Errorf("r5 actor = %v", r5.Actor)
	}
	r6 := by[f.ids["r6"]]
	if r6.Visitor == nil || r6.Visitor.ID != f.v3 || !r6.Visitor.Erased || r6.Visitor.Email != "" || r6.Visitor.Name != "" || r6.Visitor.Company != "" {
		t.Errorf("erased visitor = %+v", r6.Visitor)
	}
	if r7 := by[f.ids["r7"]]; r7.Visitor != nil {
		t.Errorf("row without a visitor has visitor %+v", r7.Visitor)
	}
	if p.NextCursor != nil {
		t.Errorf("next_cursor = %q with every row on one page", *p.NextCursor)
	}
}

// Paging is keyset on (created_at, id): r3 and r4 share a created_at, and r6 is
// older than every other row yet has a higher id than most.
func TestTrustAccessLogPaging(t *testing.T) {
	f := newAlogFx(t)
	for _, limit := range []int{1, 2, 3, 7, 8} {
		var got []string
		cursor := ""
		for pages := 0; pages < 20; pages++ {
			q := fmt.Sprintf("?limit=%d", limit)
			if cursor != "" {
				q += "&cursor=" + cursor
			}
			p := f.page(t, q)
			if len(p.Entries) > limit {
				t.Fatalf("limit %d: page of %d", limit, len(p.Entries))
			}
			got = append(got, f.names(t, p)...)
			if p.NextCursor == nil {
				break
			}
			if len(p.Entries) != limit {
				t.Fatalf("limit %d: a short page with a cursor", limit)
			}
			cursor = *p.NextCursor
		}
		if strings.Join(got, ",") != strings.Join(f.order, ",") {
			t.Errorf("limit %d walked %v, want %v", limit, got, f.order)
		}
	}
	// A cursor keeps the filters honest.
	p := f.page(t, "?limit=1&action=viewed")
	if p.NextCursor == nil {
		t.Fatal("no cursor")
	}
	f.want(t, "?limit=2&action=viewed&cursor="+*p.NextCursor, "r2", "r6")
}

func TestTrustAccessLogBadRequestsAndRoles(t *testing.T) {
	f := newAlogFx(t)
	for _, q := range []string{
		"?visitor_id=0", "?visitor_id=-1", "?visitor_id=abc", "?visitor_id=1.5", "?item=nope", "?item=6f1d3c52", "?item=" + "6f1d3c52-0c0a-4a52-9d0e-5f1f6a2c9b11", "?item=document", "?item=document:", "?item=:doc-1",
		"?item=subprocessor:1", "?item=certification:abc", "?item=certification:0", "?item=document:a%20b", "?item=document:" + strings.Repeat("x", 201),
		"?action=bogus", "?action=viewed,bogus", "?action=",
		"?from=2026-13-01", "?from=2026-1-1", "?from=yesterday", "?to=2026-02-30", "?from=2026-01-12&to=2026-01-11",
		"?limit=0", "?limit=501", "?limit=abc", "?limit=-5", "?cursor=!!",
		"?cursor=" + base64.RawURLEncoding.EncodeToString([]byte("253402300800000000:5")), "?cursor=" + base64.RawURLEncoding.EncodeToString([]byte("-1:5")), "?cursor=YWJj", "?cursor=" + base64.RawURLEncoding.EncodeToString([]byte("x:y")),
		"?format=xml", "?format=",
	} {
		r := f.get("manager", q)
		if r.code != http.StatusBadRequest || codeOfBody(r) != CodeInvalidRequest {
			t.Errorf("GET %s = %d %s, want 400 invalid_request", q, r.code, r.body)
		}
	}
	for _, q := range []string{"?limit=500", "?limit=1", "?format=json", "?format=csv", "?to=2026-01-10&from=2026-01-10"} {
		if r := f.get("admin", q); r.code != http.StatusOK {
			t.Errorf("GET %s = %d %s, want 200", q, r.code, r.body)
		}
	}
	for _, role := range []string{"contributor", "reader"} {
		for _, q := range []string{"", "?format=csv"} {
			if r := f.get(role, q); r.code != http.StatusForbidden {
				t.Errorf("%s GET %s = %d, want 403", role, q, r.code)
			}
		}
	}
	if r := vdo(f.s, http.MethodGet, tcAPI+"/access-log", ""); r.code != http.StatusUnauthorized {
		t.Errorf("anonymous = %d, want 401", r.code)
	}
}

func TestTrustAccessLogCSV(t *testing.T) {
	f := newAlogFx(t)
	read := func(query string) (trustResp, [][]string) {
		t.Helper()
		r := f.get("manager", query)
		if r.code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", query, r.code, r.body)
		}
		recs, err := csv.NewReader(strings.NewReader(r.body)).ReadAll()
		if err != nil {
			t.Fatalf("csv: %v\n%s", err, r.body)
		}
		return r, recs
	}
	r, recs := read("?format=csv&limit=1&cursor=ignored")
	wantHeader := "time,action,visitor_id,visitor_email,visitor_name,visitor_company,visitor_erased,actor,item_kind,item_title,item_ref,item_public_id,version,content_hash,commit_hash,file_path,file_name,file_sha256,ip"
	if strings.Join(recs[0], ",") != wantHeader {
		t.Errorf("header = %v", recs[0])
	}
	if ct := r.hdr.Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	wantDisp := fmt.Sprintf(`attachment; filename="trust-access-log-%s.csv"`, time.Now().UTC().Format("2006-01-02"))
	if cd := r.hdr.Get("Content-Disposition"); cd != wantDisp {
		t.Errorf("Content-Disposition = %q, want %q", cd, wantDisp)
	}
	if r.hdr.Get("Cache-Control") != "no-store" || r.hdr.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("headers = %v", r.hdr)
	}

	// Same rows, same order as the JSON of the same filter (no paging).
	for _, q := range []string{"", "?action=viewed,downloaded", fmt.Sprintf("?visitor_id=%d", f.v1), "?from=2026-01-11&to=2026-01-11"} {
		sep := "?"
		if q != "" {
			sep = "&"
		}
		p := f.page(t, q)
		_, rows := read(q + sep + "format=csv")
		if len(rows)-1 != len(p.Entries) {
			t.Fatalf("%s: %d csv rows, %d json entries", q, len(rows)-1, len(p.Entries))
		}
		for i, e := range p.Entries {
			row := rows[i+1]
			vid := ""
			if e.Visitor != nil {
				vid = fmt.Sprint(e.Visitor.ID)
			}
			if row[0] != time.Unix(e.CreatedAt, 0).UTC().Format(time.RFC3339) || row[1] != e.Action || row[2] != vid {
				t.Errorf("%s row %d = %v, json %+v", q, i, row[:3], e)
			}
		}
	}

	_, rows := read("?format=csv")
	if len(rows) != 8 {
		t.Fatalf("csv rows = %d, want header + 7", len(rows))
	}
	byAction := map[string][]string{}
	for _, row := range rows[1:] {
		byAction[row[1]+"/"+row[2]] = row
	}
	r2 := byAction[fmt.Sprintf("viewed/%d", f.v1)]
	if r2 == nil || r2[5] != "'=1+1 Corp" || r2[9] != "'@SUM(A1)" || r2[3] != "ada@alog-read.test" || r2[6] != "false" ||
		r2[8] != "document" || r2[10] != "doc-1" || r2[11] != f.item1 || r2[0] != "2026-01-10T12:00:00Z" || r2[18] != "192.0.2.1" {
		t.Errorf("r2 row = %q", r2)
	}
	if bob := byAction[fmt.Sprintf("downloaded/%d", f.v2)]; bob == nil || bob[5] != `Bob, "Inc"` {
		t.Errorf("a company with a comma and quotes = %q", bob)
	}
	if er := byAction[fmt.Sprintf("viewed/%d", f.v3)]; er == nil || er[6] != "true" || er[3] != "" {
		t.Errorf("erased visitor row = %q", er)
	}
	if rv := byAction["sessions_revoked/"]; rv == nil || rv[7] != "manager@vmgr.test" || rv[2] != "" {
		t.Errorf("row without a visitor = %q", rv)
	}

	// Nothing matched: the header only.
	r, _ = read("?format=csv&from=2030-01-01")
	if strings.TrimSpace(r.body) != wantHeader {
		t.Errorf("empty export body = %q", r.body)
	}
}

// A gated download whose blob is missing answers 404 and writes no row: a row
// means a file was served.
func TestTrustAccessLogMissingBlobWritesNoRow(t *testing.T) {
	g := newNDAFx(t, "alog-blob")
	gated := g.mkFile("Gone file", certPDF, map[string]string{"publish": "true", "access_level": "gated"})
	if r := g.certFile(gated.Item.ID, g.cookie); r.code != http.StatusOK {
		t.Fatalf("download = %d", r.code)
	}
	wantLogCount(t, g.o.id, db.TrustLogDownloaded, "", 1, "after a real download")
	for _, p := range g.blobFiles() {
		_ = os.Remove(p)
	}
	for i := 0; i < 2; i++ {
		if r := g.certFile(gated.Item.ID, g.cookie); r.code != http.StatusNotFound {
			t.Fatalf("download with a missing blob = %d, want 404", r.code)
		}
	}
	wantLogCount(t, g.o.id, db.TrustLogDownloaded, "", 1, "after two 404s")
}

// A CSV export whose query cannot start answers an error, not a 200 with only
// the header (which would read as "no activity").
func TestTrustAccessLogCSVStartFailureIsAnError(t *testing.T) {
	f := newAlogFx(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx), rec)
	c.Set("org_id", f.org.id)
	err := f.s.trustAccessLogCSV(c, db.TrustAccessFilter{})
	var he *echo.HTTPError
	if !errors.As(err, &he) || he.Code != http.StatusInternalServerError {
		t.Errorf("err = %v, want a 500", err)
	}
	if rec.Body.Len() != 0 || rec.Header().Get("Content-Disposition") != "" {
		t.Errorf("something was written before the failure: %q %v", rec.Body.String(), rec.Header())
	}
	// With a working context the same call is the full export.
	rec = httptest.NewRecorder()
	c = echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/", nil), rec)
	c.Set("org_id", f.org.id)
	if err := f.s.trustAccessLogCSV(c, db.TrustAccessFilter{}); err != nil || rec.Code != http.StatusOK || strings.Count(rec.Body.String(), "\n") != 8 {
		t.Errorf("export = %v %d %q", err, rec.Code, rec.Body.String())
	}
}

// The item filter is the item's kind and reference, so the rows of an item stay
// together after it is unpublished and published again under a new public id.
func TestTrustAccessLogItemFilterSurvivesRepublishing(t *testing.T) {
	f := newAlogFx(t)
	var extra int64
	rawQuery(t, `INSERT INTO trust_access_log (organization_id, visitor_id, action, item_kind, item_public_id, item_ref, item_title, created_at)
		VALUES ($1, $2, 'viewed', 'document', '9a9a9a9a-0c0a-4a52-9d0e-5f1f6a2c9b11', 'doc-1', 'Doc renamed', '2026-01-13T00:00:00Z') RETURNING id`,
		[]any{f.org.id, f.v1}, &extra)
	f.ids["r8"] = extra
	f.want(t, "?item=document:doc-1", "r8", "r4", "r2")

	// The item list holds every item the log has, by its latest title, even
	// though none of them is published: sorted by title, other kinds of rows and
	// other organizations left out.
	r := f.get("manager", "/items")
	if r.code != http.StatusOK {
		t.Fatalf("items = %d %s", r.code, r.body)
	}
	var got []struct{ Kind, Ref, Title string }
	if err := json.Unmarshal([]byte(r.body), &got); err != nil {
		t.Fatal(err)
	}
	want := []struct{ Kind, Ref, Title string }{{"certification", "42", "Cert"}, {"document", "doc-1", "Doc renamed"}, {"document", "doc-2", "Old"}}
	if len(got) != len(want) {
		t.Fatalf("items = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("items[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	if !strings.Contains(r.body, `"kind"`) || strings.Contains(r.body, "public_id") {
		t.Errorf("item list shape: %s", r.body)
	}
	for _, role := range []string{"contributor", "reader"} {
		if r := f.get(role, "/items"); r.code != http.StatusForbidden {
			t.Errorf("%s GET items = %d", role, r.code)
		}
	}
	// Another organization sees none of these.
	if r := vdo(f.s, http.MethodGet, tcAPI+"/access-log/items", ""); r.code != http.StatusUnauthorized {
		t.Errorf("anonymous items = %d", r.code)
	}
}
