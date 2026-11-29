package api

// Restricted trust center items are readable by a signed-in visitor who holds an
// active grant (#527), on top of the NDA step; every other case stays the one
// 404. Run with:
//
//	ISMS_TEST_DATABASE_URL=... go test ./internal/isms/api/ -run TrustRequest
//
// Access log rows cannot be deleted, so nothing is cleaned up here: the test
// organization's cascade does, and every query is scoped to it. An end date is
// moved into the past by a plain UPDATE of the request item (no trigger).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"isms.sh/internal/isms/db"
)

type reqAPIFx struct {
	*ndaFx
	restrFx   *tdFx
	restrDoc  string // public id of the restricted document
	restrCert string // public id of the restricted certification
	certID    int64
	otherDoc  string // a second restricted document nobody is granted
}

func newReqAPIFx(t *testing.T, tag string) *reqAPIFx {
	t.Helper()
	g := &reqAPIFx{ndaFx: newNDAFx(t, tag)}
	publish := func(fx *tdFx, body string) string {
		fx.save("# T\n\n" + body + "\n")
		fx.approve()
		return fx.publishOK("restricted")
	}
	g.restrFx = g.f().withDoc("restr-doc", "Restricted Doc")
	g.restrDoc = publish(g.restrFx, "restricted body text")
	g.otherDoc = publish(g.f().withDoc("other-restr-doc", "Other Restricted Doc"), "other restricted text")
	c := g.mkFile("Restricted file", certPDF, map[string]string{"publish": "true", "access_level": "restricted"})
	g.restrCert, g.certID = c.Item.ID, c.ID
	return g
}

func (g *reqAPIFx) f() *tdFx { return g.ndaFx.certFx.tdFx }

// grant has the visitor ask for the items and a manager approve them all, with
// no end date; it returns the request items.
func (g *reqAPIFx) grant(t *testing.T, email string, publicIDs ...string) []db.TrustAccessRequestItem {
	t.Helper()
	reqItems := g.request(t, email, publicIDs...)
	var ds []db.TrustRequestDecision
	for _, it := range reqItems {
		ds = append(ds, db.TrustRequestDecision{ItemID: it.ID, Approve: true})
	}
	_, got, err := g.s.db.DecideTrustAccessItems(context.Background(), g.o.id, ds, "mgr@auditco.test", "192.0.2.9")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (g *reqAPIFx) request(t *testing.T, email string, publicIDs ...string) []db.TrustAccessRequestItem {
	t.Helper()
	var in []db.TrustRequestItemInput
	for _, id := range publicIDs {
		in = append(in, db.TrustRequestItemInput{PublicID: id, Title: "Title of " + id})
	}
	res, err := g.s.db.CreateTrustAccessRequest(context.Background(), g.o.id, visitorIDOf(t, g.o.id, email), db.TrustReasonAuditor, "for the audit", in, "192.0.2.1")
	if err != nil || res.Request == nil {
		t.Fatalf("request: %+v %v", res, err)
	}
	return res.Request.Items
}

func (g *reqAPIFx) acceptNDA(t *testing.T, cookie string) {
	t.Helper()
	n := g.wantNDA(t, cookie)
	if r := g.accept(n.ContentHash, cookie); r.code != http.StatusOK {
		t.Fatalf("accept = %d %s", r.code, r.body)
	}
}

func (g *reqAPIFx) wantRestrictedLocked(t *testing.T, cookie, why string) {
	t.Helper()
	r := g.doc(g.restrDoc, cookie)
	g.assertNotFound(r, why+": restricted document")
	if strings.Contains(r.body, "restricted body text") {
		t.Errorf("%s: a body leaked", why)
	}
	g.assertNotFound(g.certFile(g.restrCert, cookie), why+": restricted file")
}

func (g *reqAPIFx) wantRestrictedOpen(t *testing.T, cookie, why string) {
	t.Helper()
	if r := g.doc(g.restrDoc, cookie); r.code != http.StatusOK || !strings.Contains(r.body, "restricted body text") {
		t.Errorf("%s: restricted document = %d %s", why, r.code, r.body)
	}
	if r := g.certFile(g.restrCert, cookie); r.code != http.StatusOK || r.body != string(certPDF) {
		t.Errorf("%s: restricted file = %d", why, r.code)
	}
}

func (g *reqAPIFx) restrictedItemListed(t *testing.T, cookie string) map[string]any {
	t.Helper()
	r := vdo(g.s, http.MethodGet, g.e.path("/items"), "", cookieMods(cookie)...)
	for _, it := range decodeItemList(t, r) {
		if it["id"] == g.restrCert {
			return it
		}
	}
	t.Fatalf("restricted certification not listed: %s", r.body)
	return nil
}

func decodeItemList(t *testing.T, r trustResp) []map[string]any {
	t.Helper()
	if r.code != http.StatusOK {
		t.Fatalf("items = %d %s", r.code, r.body)
	}
	var list []map[string]any
	if err := json.Unmarshal([]byte(r.body), &list); err != nil {
		t.Fatal(err)
	}
	return list
}

func cookieMods(cookie string) []func(*http.Request) {
	if cookie == "" {
		return nil
	}
	return []func(*http.Request){withCookie(cookie)}
}

// a. Restricted stays refused for a signed-in visitor who accepted the NDA until
// an approved grant exists; then the document and the file are readable, each read
// is logged, and nobody else gains anything.
func TestTrustRequestGrantOpensRestrictedItems(t *testing.T) {
	g := newReqAPIFx(t, "rq-open")
	g.setNDA(g.nda.docID)
	g.acceptNDA(t, g.cookie)
	g.wantRestrictedLocked(t, g.cookie, "NDA accepted, no grant")
	g.wantRestrictedLocked(t, "", "anonymous")
	for _, k := range []string{"url", "file_name", "file_size"} {
		if _, ok := g.restrictedItemListed(t, g.cookie)[k]; ok {
			t.Errorf("items list carries %s before a grant", k)
		}
	}
	// A pending request opens nothing.
	items := g.request(t, "reader@auditco.test", g.restrDoc, g.restrCert)
	g.wantRestrictedLocked(t, g.cookie, "pending request")

	if _, _, err := g.s.db.DecideTrustAccessItems(context.Background(), g.o.id,
		[]db.TrustRequestDecision{{ItemID: items[0].ID, Approve: true}, {ItemID: items[1].ID, Approve: true}}, "mgr@auditco.test", "192.0.2.9"); err != nil {
		t.Fatal(err)
	}
	g.wantRestrictedOpen(t, g.cookie, "granted")
	if it := g.restrictedItemListed(t, g.cookie); it["file_name"] != "Restricted file.pdf" {
		t.Errorf("items list after a grant = %v", it)
	}
	// Not for anonymous viewers, other visitors, or another restricted item.
	g.wantRestrictedLocked(t, "", "anonymous after a grant")
	other := g.e.signIn(t, "other@auditco.test")
	g.acceptNDA(t, other)
	g.wantRestrictedLocked(t, other, "another visitor")
	g.assertNotFound(g.doc(g.otherDoc, g.cookie), "an ungranted restricted document")
	if it := g.restrictedItemListed(t, other); it["file_name"] != nil {
		t.Errorf("another visitor's items list = %v", it)
	}

	// The reads are logged as any non-public read is.
	viewed := wantLogCount(t, g.o.id, db.TrustLogViewed, "reader@auditco.test", 1, "one granted document read")
	if viewed[0].Kind != "document" || viewed[0].PublicID != g.restrDoc || viewed[0].Ref != "restr-doc" || viewed[0].Title != "Restricted Doc" || viewed[0].CommitHash == "" {
		t.Errorf("viewed row = %+v", viewed[0])
	}
	dl := wantLogCount(t, g.o.id, db.TrustLogDownloaded, "reader@auditco.test", 1, "one granted file download")
	if dl[0].Kind != "certification" || dl[0].PublicID != g.restrCert || dl[0].Title != "Restricted file" || dl[0].FileSHA256 == "" {
		t.Errorf("downloaded row = %+v", dl[0])
	}
	// The request and its decision carry the item snapshot and the actor.
	req := wantLogCount(t, g.o.id, db.TrustLogRequested, "reader@auditco.test", 2, "two requested rows")
	if req[0].Ref != "restr-doc" || req[1].Kind != "certification" || req[1].Ref == "" {
		t.Errorf("requested rows = %+v", req)
	}
	ap := wantLogCount(t, g.o.id, db.TrustLogApproved, "reader@auditco.test", 2, "two approved rows")
	if ap[0].Actor != "mgr@auditco.test" || ap[0].IP != "192.0.2.9" {
		t.Errorf("approved row = %+v", ap[0])
	}
}

// b. The NDA step still applies on top of a grant.
func TestTrustRequestGrantStillNeedsTheNDA(t *testing.T) {
	g := newReqAPIFx(t, "rq-nda")
	g.setNDA(g.nda.docID)
	g.grant(t, "reader@auditco.test", g.restrDoc, g.restrCert)
	g.wantRestrictedLocked(t, g.cookie, "grant, NDA not accepted")
	if it := g.restrictedItemListed(t, g.cookie); it["file_name"] != nil || it["url"] != nil {
		t.Errorf("items list with a grant and no NDA = %v", it)
	}
	g.acceptNDA(t, g.cookie)
	g.wantRestrictedOpen(t, g.cookie, "grant, NDA accepted")
}

// c. An end date in the past closes the grant at read time with no sweep; the
// sweep then flips it and logs it once.
func TestTrustRequestExpiryIsEnforcedAtReadTime(t *testing.T) {
	g := newReqAPIFx(t, "rq-exp")
	items := g.grant(t, "reader@auditco.test", g.restrDoc, g.restrCert)
	g.wantRestrictedOpen(t, g.cookie, "granted")
	rawExec(t, `UPDATE trust_access_request_items SET expires_at = now() - interval '1 minute' WHERE organization_id = $1`, g.o.id)
	g.wantRestrictedLocked(t, g.cookie, "past the end date, no sweep yet")
	if it := g.restrictedItemListed(t, g.cookie); it["file_name"] != nil {
		t.Errorf("items list past the end date = %v", it)
	}
	var stored string
	rawQuery(t, `SELECT status FROM trust_access_request_items WHERE id = $1`, []any{items[0].ID}, &stored)
	if stored != db.TrustItemApproved {
		t.Errorf("stored status = %s before the sweep", stored)
	}
	wantLogCount(t, g.o.id, db.TrustLogExpired, "", 0, "before the sweep")
	if n, err := g.s.db.ExpireTrustGrants(context.Background(), g.o.id); err != nil || n != 2 {
		t.Fatalf("sweep = %d %v", n, err)
	}
	if n, err := g.s.db.ExpireTrustGrants(context.Background(), g.o.id); err != nil || n != 0 {
		t.Fatalf("second sweep = %d %v", n, err)
	}
	wantLogCount(t, g.o.id, db.TrustLogExpired, "reader@auditco.test", 2, "after the sweeps")
	g.wantRestrictedLocked(t, g.cookie, "after the sweep")

	// A grant with a future end date works until then.
	g.grant(t, "reader@auditco.test", g.otherDoc)
	if r := g.doc(g.otherDoc, g.cookie); r.code != http.StatusOK {
		t.Errorf("a fresh grant = %d", r.code)
	}
}

// d. Revoking closes the grant at once and logs the actor.
func TestTrustRequestRevokeClosesAtOnce(t *testing.T) {
	g := newReqAPIFx(t, "rq-rev")
	items := g.grant(t, "reader@auditco.test", g.restrDoc, g.restrCert)
	g.wantRestrictedOpen(t, g.cookie, "granted")
	for _, it := range items {
		if _, err := g.s.db.RevokeTrustGrant(context.Background(), g.o.id, it.ID, "boss@auditco.test", "192.0.2.5"); err != nil {
			t.Fatal(err)
		}
	}
	g.wantRestrictedLocked(t, g.cookie, "revoked")
	rows := wantLogCount(t, g.o.id, db.TrustLogRevoked, "reader@auditco.test", 2, "revoked rows")
	if rows[0].Actor != "boss@auditco.test" {
		t.Errorf("revoked row = %+v", rows[0])
	}
}

// e. One request, one item approved and one denied: only the approved one opens.
func TestTrustRequestPerItemDecision(t *testing.T) {
	g := newReqAPIFx(t, "rq-per")
	items := g.request(t, "reader@auditco.test", g.restrDoc, g.restrCert)
	if _, _, err := g.s.db.DecideTrustAccessItems(context.Background(), g.o.id,
		[]db.TrustRequestDecision{{ItemID: items[0].ID, Approve: true}, {ItemID: items[1].ID}}, "mgr@auditco.test", ""); err != nil {
		t.Fatal(err)
	}
	if r := g.doc(g.restrDoc, g.cookie); r.code != http.StatusOK {
		t.Errorf("approved document = %d", r.code)
	}
	g.assertNotFound(g.certFile(g.restrCert, g.cookie), "denied file")
	reqs, err := g.s.db.ListVisitorTrustAccessRequests(context.Background(), g.o.id, visitorIDOf(t, g.o.id, "reader@auditco.test"))
	if err != nil || len(reqs) != 1 || reqs[0].Status != db.TrustRequestPartlyApproved {
		t.Fatalf("requests = %+v %v", reqs, err)
	}
	wantLogCount(t, g.o.id, db.TrustLogDenied, "reader@auditco.test", 1, "denied rows")
}

// g. A grant belongs to the published item, not to the document: unpublishing
// ends it and publishing the same document again does not bring it back.
func TestTrustRequestGrantDoesNotSurviveARepublish(t *testing.T) {
	g := newReqAPIFx(t, "rq-repub")
	g.grant(t, "reader@auditco.test", g.restrDoc)
	if r := g.doc(g.restrDoc, g.cookie); r.code != http.StatusOK {
		t.Fatalf("granted = %d", r.code)
	}
	old := g.restrFx.item()
	if err := g.s.db.UnpublishTrustCenterItem(context.Background(), g.o.id, old.ID, "mgr@auditco.test"); err != nil {
		t.Fatal(err)
	}
	g.assertNotFound(g.doc(g.restrDoc, g.cookie), "unpublished")
	newID := g.restrFx.publishOK("restricted")
	if newID == g.restrDoc {
		t.Fatal("republishing kept the public id")
	}
	g.assertNotFound(g.doc(newID, g.cookie), "republished, old grant")
}

// j. The manager preview stays the anonymous view: a grant on a visitor opens
// nothing there, not even with that visitor's cookie.
func TestTrustRequestPreviewStaysAnonymous(t *testing.T) {
	g := newReqAPIFx(t, "rq-prev")
	g.grant(t, "reader@auditco.test", g.restrDoc, g.restrCert)
	g.wantRestrictedOpen(t, g.cookie, "granted")
	u := contractTestUser(t, g.s, g.o.id, "mgr-rq-prev@vis.test", "manager")
	jwt, err := g.s.createSessionJWT(u, g.o.id, "manager", g.o.slug, "Org")
	if err != nil {
		t.Fatal(err)
	}
	r := vdo(g.s, http.MethodGet, "/api/v1/trust-center/preview/certifications/"+g.restrCert+"/file", "", withBearer(jwt), withCookie(g.cookie))
	g.assertNotFound(r, "preview of a restricted file")
	r = vdo(g.s, http.MethodGet, "/api/v1/trust-center/preview/documents/"+g.restrDoc, "", withBearer(jwt), withCookie(g.cookie))
	g.assertNotFound(r, "preview of a restricted document")
	if strings.Contains(r.body, "restricted body text") {
		t.Error("the preview leaked a body")
	}
	// The preview wrote no read rows beyond the visitor's own two.
	wantLogCount(t, g.o.id, db.TrustLogViewed, "", 1, "after the preview")
	wantLogCount(t, g.o.id, db.TrustLogDownloaded, "", 1, "after the preview")
}

// The item-aware rule on viewers whose NDA status and grants are already
// resolved. No database needed.
func TestTrustViewerMayReadItem(t *testing.T) {
	visitor := &db.TrustVisitor{ID: 1, Email: "a@b.test"}
	viewer := func(status string, granted ...int64) *trustViewer {
		g := map[int64]db.TrustGrant{}
		for _, id := range granted {
			g[id] = db.TrustGrant{ItemID: id}
		}
		return &trustViewer{Visitor: visitor, done: true, status: status, grantsDone: true, grants: g}
	}
	cases := []struct {
		name  string
		level string
		v     *trustViewer
		want  bool
	}{
		{"restricted granted, NDA accepted", db.TrustAccessRestricted, viewer(trustNDAAccepted, 7), true},
		{"restricted granted, no NDA set", db.TrustAccessRestricted, viewer(trustNDANone, 7), true},
		{"restricted granted, NDA skipped", db.TrustAccessRestricted, viewer(trustNDASkipped, 7), true},
		{"restricted granted, NDA required", db.TrustAccessRestricted, viewer(trustNDARequired, 7), false},
		{"restricted granted, NDA unavailable", db.TrustAccessRestricted, viewer(trustNDAUnavailable, 7), false},
		{"restricted, no grant", db.TrustAccessRestricted, viewer(trustNDAAccepted), false},
		{"restricted, grant for another item", db.TrustAccessRestricted, viewer(trustNDAAccepted, 8), false},
		{"restricted anonymous", db.TrustAccessRestricted, nil, false},
		{"restricted, failed grants lookup", db.TrustAccessRestricted,
			&trustViewer{Visitor: visitor, done: true, status: trustNDANone, grantsDone: true, err: errors.New("db")}, false},
		{"gated needs no grant", db.TrustAccessGated, viewer(trustNDAAccepted), true},
		{"gated NDA required", db.TrustAccessGated, viewer(trustNDARequired, 7), false},
		{"public anonymous", db.TrustAccessPublic, nil, true},
		{"unknown level, granted", "secret", viewer(trustNDAAccepted, 7), false},
	}
	for _, c := range cases {
		if got := trustViewerMayReadItem(7, c.level, c.v); got != c.want {
			t.Errorf("%s: trustViewerMayReadItem(7, %q) = %v, want %v", c.name, c.level, got, c.want)
		}
	}
	// The level-only rule still refuses restricted for everyone.
	if trustViewerMayRead(db.TrustAccessRestricted, viewer(trustNDAAccepted, 7)) {
		t.Error("trustViewerMayRead(restricted) = true")
	}
}
