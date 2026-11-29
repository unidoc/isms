package api

// The visitor side of access requests (#527): POST and GET /requests, the draft
// a not-signed-in request leaves beside its sign-in link, and how redeeming the
// link turns it into a request. Mail goes to the fake SMTP sink. Run with:
//
//	ISMS_TEST_DATABASE_URL=... go test ./internal/isms/api/ -run TrustRequestVisitor
//
// Access log rows cannot be deleted, so nothing is cleaned up here: the test
// organization's cascade does, and every query is scoped to it.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"isms.sh/internal/isms/db"
)

func (g *reqAPIFx) post(body string, mods ...func(*http.Request)) trustResp {
	return vdo(g.s, http.MethodPost, g.e.path("/requests"), body, mods...)
}

func (g *reqAPIFx) postAs(cookie, body string) trustResp {
	return g.post(body, cookieMods(cookie)...)
}

func reqBody(reason, message string, items ...string) string {
	b, _ := json.Marshal(map[string]any{"reason": reason, "message": message, "items": items})
	return string(b)
}

func anonBody(email, name, company, reason, message string, items ...string) string {
	b, _ := json.Marshal(map[string]any{"email": email, "name": name, "company": company, "reason": reason, "message": message, "items": items})
	return string(b)
}

type requestAnswer struct {
	Status   string             `json:"status"`
	Request  *trustRequestJSON  `json:"request"`
	Requests []trustRequestJSON `json:"requests"`
}

func decodeAnswer(t *testing.T, r trustResp) requestAnswer {
	t.Helper()
	var a requestAnswer
	if err := json.Unmarshal([]byte(r.body), &a); err != nil {
		t.Fatalf("decode %q: %v", r.body, err)
	}
	return a
}

func (g *reqAPIFx) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	rawQuery(t, q, append([]any{g.o.id}, args...), &n)
	return n
}

func (g *reqAPIFx) requestRows(t *testing.T) int {
	return g.count(t, `SELECT count(*) FROM trust_access_requests WHERE organization_id = $1`)
}

func (g *reqAPIFx) draftRows(t *testing.T) int {
	return g.count(t, `SELECT count(*) FROM trust_access_request_drafts WHERE organization_id = $1`)
}

func (g *reqAPIFx) visitorRows(t *testing.T, email string) int {
	return g.count(t, `SELECT count(*) FROM trust_visitors WHERE organization_id = $1 AND email = $2`, email)
}

// A signed-in visitor's request: created, merged, already granted, over the
// limit, and every kind of item that cannot be requested.
func TestTrustRequestVisitorSignedInAnswers(t *testing.T) {
	g := newReqAPIFx(t, "rqv-in")
	r := g.postAs(g.cookie, reqBody("auditor", "for the audit", g.restrDoc, g.restrCert))
	if r.code != http.StatusCreated {
		t.Fatalf("create = %d %s", r.code, r.body)
	}
	a := decodeAnswer(t, r)
	if a.Status != "created" || a.Request == nil || a.Request.Status != "pending" || a.Request.Reason != "auditor" ||
		a.Request.Message != "for the audit" || len(a.Request.Items) != 2 {
		t.Fatalf("created = %+v", a)
	}
	if it := a.Request.Items[0]; it.Status != "pending" || it.Kind != "document" || it.Title != "Restricted Doc" || it.ItemID == nil || *it.ItemID != g.restrDoc {
		t.Errorf("item 0 = %+v", it)
	}
	if it := a.Request.Items[1]; it.Kind != "certification" || it.Title != "Restricted file" || *it.ItemID != g.restrCert {
		t.Errorf("item 1 = %+v", it)
	}
	if n := len(logRows(t, g.o.id, db.TrustLogRequested, "reader@auditco.test")); n != 2 {
		t.Errorf("requested rows = %d", n)
	}
	// Open to nobody yet.
	g.wantRestrictedLocked(t, g.cookie, "pending request")

	// The same items again merge into the pending request, and write nothing.
	r = g.postAs(g.cookie, reqBody("other", "", g.restrDoc))
	m := decodeAnswer(t, r)
	if r.code != http.StatusOK || m.Status != "merged" || len(m.Requests) != 1 || m.Requests[0].ID != a.Request.ID || m.Request != nil {
		t.Fatalf("merge = %d %s", r.code, r.body)
	}
	if g.requestRows(t) != 1 {
		t.Error("a merge created a request")
	}
	// Approve the document: asking for only it is "already_granted"; asking for it
	// with a new item makes a request for the new one.
	reqItems, _ := g.s.db.ListVisitorTrustAccessRequests(context.Background(), g.o.id, visitorIDOf(t, g.o.id, "reader@auditco.test"))
	if _, _, err := g.s.db.DecideTrustAccessItems(context.Background(), g.o.id,
		[]db.TrustRequestDecision{{ItemID: reqItems[0].Items[0].ID, Approve: true}}, "mgr@auditco.test", ""); err != nil {
		t.Fatal(err)
	}
	r = g.postAs(g.cookie, reqBody("auditor", "", g.restrDoc))
	if got := decodeAnswer(t, r); r.code != http.StatusOK || got.Status != "already_granted" || got.Requests == nil || len(got.Requests) != 0 {
		t.Errorf("already granted = %d %s", r.code, r.body)
	}
	r = g.postAs(g.cookie, reqBody("auditor", "", g.restrDoc, g.otherDoc))
	if got := decodeAnswer(t, r); r.code != http.StatusCreated || got.Request == nil || len(got.Request.Items) != 1 || got.Request.Items[0].Title != "Other Restricted Doc" {
		t.Errorf("new item with a granted one = %d %s", r.code, r.body)
	}
}

func TestTrustRequestVisitorLimit(t *testing.T) {
	g := newReqAPIFx(t, "rqv-lim")
	var ids []string
	for i := 0; i < 6; i++ {
		ids = append(ids, g.mkFile(fmt.Sprintf("Extra %d", i), certPDF, map[string]string{"publish": "true", "access_level": "restricted"}).Item.ID)
	}
	for i := 0; i < db.TrustRequestOpenLimit; i++ {
		if r := g.postAs(g.cookie, reqBody("other", "", ids[i])); r.code != http.StatusCreated {
			t.Fatalf("request %d = %d %s", i, r.code, r.body)
		}
	}
	r := g.postAs(g.cookie, reqBody("other", "", ids[5]))
	if r.code != http.StatusConflict || codeOfBody(r) != CodeTrustRequestLimit || !strings.Contains(r.body, `"count":"5"`) {
		t.Fatalf("sixth = %d %s", r.code, r.body)
	}
	if g.requestRows(t) != 5 {
		t.Errorf("requests = %d", g.requestRows(t))
	}
	// A pending item still merges at the limit.
	if r := g.postAs(g.cookie, reqBody("other", "", ids[0])); r.code != http.StatusOK || decodeAnswer(t, r).Status != "merged" {
		t.Errorf("merge at the limit = %d %s", r.code, r.body)
	}
}

func TestTrustRequestVisitorNotRequestableAndBadInput(t *testing.T) {
	g := newReqAPIFx(t, "rqv-bad")
	// Another organization's restricted item, a hidden one, a retired document.
	orgB := trustNewOrg(t, g.s, "rqv-badb", true)
	var foreign string
	rawQuery(t, `INSERT INTO trust_center_items (organization_id, kind, reference, access_level, published_by)
		VALUES ($1, 'document', 'x', 'restricted', 'mgr@example.com') RETURNING public_id::text`, []any{orgB.id}, &foreign)
	hidden := g.mkFile("Hidden file", certPDF, map[string]string{"publish": "true", "access_level": "restricted"})
	if err := g.s.db.HideTrustCenterItem(context.Background(), g.o.id, mustItemID(t, g, hidden.Item.ID), db.TrustHiddenRetired, "mgr@auditco.test"); err != nil {
		t.Fatal(err)
	}
	retired := g.f().withDoc("retire-me", "Retire Me")
	retired.save("# T\n\nbody\n")
	retired.approve()
	retiredID := retired.publishOK("restricted")
	retired.mustOK(retired.docCall(retired.s.handleUpdateDocumentMetadata, http.MethodPut, `{"fields":{"status":"retired"}}`, "manager", retired.mgr), "retire")

	want := func(r trustResp, status int, code, why string) {
		t.Helper()
		if r.code != status || codeOfBody(r) != code {
			t.Errorf("%s = %d %s, want %d %s", why, r.code, r.body, status, code)
		}
	}
	for why, id := range map[string]string{
		"unknown": "00000000-0000-4000-8000-000000000000", "not a uuid": "nope", "gated": g.gatedDoc, "public": g.publicID,
		"another organization": foreign, "hidden": hidden.Item.ID, "retired document": retiredID,
	} {
		want(g.postAs(g.cookie, reqBody("auditor", "", g.restrDoc, id)), http.StatusBadRequest, CodeTrustRequestItemNotRequestable, why)
	}
	long := strings.Repeat("x", 2001)
	var many []string
	for i := 0; i < 21; i++ {
		many = append(many, g.restrDoc)
	}
	for why, body := range map[string]string{
		"bad reason": reqBody("friend", "", g.restrDoc), "empty reason": reqBody("", "", g.restrDoc), "no items": reqBody("other", ""),
		"21 items": reqBody("other", "", many...), "long message": reqBody("other", long, g.restrDoc), "not json": "{",
	} {
		want(g.postAs(g.cookie, body), http.StatusBadRequest, CodeInvalidRequest, why)
	}
	// 2000 multi-byte characters fit the body limit and the rule.
	if r := g.postAs(g.cookie, reqBody("other", strings.Repeat("é", 2000), g.restrDoc)); r.code != http.StatusCreated {
		t.Errorf("2000 characters = %d %s", r.code, r.body)
	}
	if r := g.post(reqBody("other", "", g.otherDoc), withContentType("text/plain"), withCookie(g.cookie)); r.code != http.StatusBadRequest {
		t.Errorf("text/plain = %d", r.code)
	}
	// Nothing else was written, and a not-signed-in refusal is the same 400.
	if g.requestRows(t) != 1 {
		t.Errorf("requests = %d, want the one valid", g.requestRows(t))
	}
	want(g.post(anonBody("a@auditco.test", "A", "B", "other", "", g.gatedDoc)), http.StatusBadRequest, CodeTrustRequestItemNotRequestable, "anonymous, gated")
}

func mustItemID(t *testing.T, g *reqAPIFx, publicID string) int64 {
	t.Helper()
	it, err := g.s.db.GetTrustCenterItem(context.Background(), g.o.id, publicID)
	if err != nil {
		t.Fatal(err)
	}
	return it.ID
}

// GET /requests: the visitor's own, with effective status; nobody else's, and no
// manager address.
func TestTrustRequestVisitorListShowsEffectiveStatus(t *testing.T) {
	g := newReqAPIFx(t, "rqv-list")
	other := g.e.signIn(t, "other@auditco.test")
	g.assertNotFound(vdo(g.s, http.MethodGet, g.e.path("/requests"), ""), "anonymous")
	if r := vdo(g.s, http.MethodGet, g.e.path("/requests"), "", withCookie(other)); r.code != http.StatusOK || strings.TrimSpace(r.body) != "[]" {
		t.Errorf("a visitor with none = %d %s", r.code, r.body)
	}
	g.assertNotFound(vdo(g.s, http.MethodGet, g.e.path("/requests"), "", withBearer(g.cookie)), "visitor token as Bearer")

	extra := g.mkFile("Extra", certPDF, map[string]string{"publish": "true", "access_level": "restricted"})
	items := g.request(t, "reader@auditco.test", g.restrDoc, g.restrCert, g.otherDoc, extra.Item.ID)
	if _, _, err := g.s.db.DecideTrustAccessItems(context.Background(), g.o.id, []db.TrustRequestDecision{
		{ItemID: items[0].ID, Approve: true}, {ItemID: items[1].ID, Approve: true}, {ItemID: items[2].ID}}, "mgr@auditco.test", ""); err != nil {
		t.Fatal(err)
	}
	// The certification grant ran out; the pending item's trust item is unpublished.
	rawExec(t, `UPDATE trust_access_request_items SET expires_at = now() - interval '1 minute' WHERE id = $1`, items[1].ID)
	if err := g.s.db.UnpublishTrustCenterItem(context.Background(), g.o.id, mustItemID(t, g, extra.Item.ID), "mgr@auditco.test"); err != nil {
		t.Fatal(err)
	}
	r := vdo(g.s, http.MethodGet, g.e.path("/requests"), "", withCookie(g.cookie))
	if r.code != http.StatusOK || r.hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("list = %d %v", r.code, r.hdr)
	}
	if strings.Contains(r.body, "mgr@auditco.test") || strings.Contains(r.body, "decided_by") {
		t.Errorf("the deciding manager is in the answer: %s", r.body)
	}
	var list []trustRequestJSON
	if err := json.Unmarshal([]byte(r.body), &list); err != nil || len(list) != 1 {
		t.Fatalf("list = %s %v", r.body, err)
	}
	got := map[string]trustRequestItemJSON{}
	for _, it := range list[0].Items {
		got[it.Title] = it
	}
	if list[0].Message != "for the audit" || list[0].Status != "partly_approved" {
		t.Errorf("request = %+v", list[0])
	}
	if it := got["Title of "+g.restrDoc]; it.Status != "approved" || it.DecidedAt == nil || it.ExpiresAt != nil || it.ItemID == nil {
		t.Errorf("approved item = %+v", it)
	}
	if it := got["Title of "+g.restrCert]; it.Status != "expired" || it.ExpiresAt == nil {
		t.Errorf("expired item = %+v", it)
	}
	if it := got["Title of "+g.otherDoc]; it.Status != "denied" {
		t.Errorf("denied item = %+v", it)
	}
	if it := got["Title of "+extra.Item.ID]; it.Status != "unavailable" || it.ItemID != nil {
		t.Errorf("unavailable item = %+v", it)
	}
	// Another visitor does not see them.
	if r := vdo(g.s, http.MethodGet, g.e.path("/requests"), "", withCookie(other)); strings.TrimSpace(r.body) != "[]" {
		t.Errorf("another visitor's list = %s", r.body)
	}
}

// Not signed in: the form is validated first, then follows the sign-in link
// rules; a created link carries one draft and one mail.
func TestTrustRequestVisitorAnonymousDraft(t *testing.T) {
	g := newReqAPIFx(t, "rqv-anon")
	g.s.trustLinkLimit = &trustLinkLimiter{} // many invalid requests below; the limit has its own test
	good := func(email string) string {
		return anonBody(email, "Neo Newbie", "Newbie Co", "prospective_customer", "hello there", g.restrDoc, g.restrCert)
	}
	sent := len(g.e.sink.messages())
	links := g.count(t, `SELECT count(*) FROM trust_visitor_links WHERE organization_id = $1`)

	// 400s first, before any link, mail or draft.
	for why, body := range map[string]string{
		"bad reason":      anonBody("a@auditco.test", "N", "C", "friend", "", g.restrDoc),
		"no items":        anonBody("a@auditco.test", "N", "C", "other", ""),
		"not requestable": anonBody("a@auditco.test", "N", "C", "other", "", g.gatedDoc),
		"no name":         anonBody("a@auditco.test", "", "C", "other", "", g.restrDoc),
		"no company":      anonBody("a@auditco.test", "N", " ", "other", "", g.restrDoc),
		"long name":       anonBody("a@auditco.test", strings.Repeat("n", 201), "C", "other", "", g.restrDoc),
		"long company":    anonBody("a@auditco.test", "N", strings.Repeat("c", 201), "other", "", g.restrDoc),
		"long message":    anonBody("a@auditco.test", "N", "C", "other", strings.Repeat("m", 2001), g.restrDoc),
		"bad email":       anonBody("not-an-email", "N", "C", "other", "", g.restrDoc),
		"empty email":     anonBody("", "N", "C", "other", "", g.restrDoc),
		"blocked domain":  anonBody(newGmail(), "N", "C", "other", "", g.restrDoc),
	} {
		if r := g.post(body); r.code != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", why, r.code, r.body)
		}
	}
	if g.draftRows(t) != 0 || g.count(t, `SELECT count(*) FROM trust_visitor_links WHERE organization_id = $1`) != links {
		t.Error("a refused request left a link or a draft")
	}

	// The accepted answer is the sign-in link route's own.
	link := vdo(g.s, http.MethodPost, g.e.path("/visitor/link"), `{"email":"plain@auditco.test"}`)
	waitSinkMail(t, g.e.sink, sent+1)
	sent++
	r := g.post(good("newbie@auditco.test"))
	if r.code != http.StatusAccepted || r.body != link.body {
		t.Fatalf("answer = %d %q, want %d %q", r.code, r.body, link.code, link.body)
	}
	msgs := waitSinkMail(t, g.e.sink, sent+1)
	assertNoMail(t, g.e.sink, sent+1)
	tok := tokenFromMail(t, msgs[sent])
	if g.draftRows(t) != 1 {
		t.Fatalf("drafts = %d, want one", g.draftRows(t))
	}
	var email, name, company, reason, message string
	var ids []string
	rawQuery(t, `SELECT email, name, company, reason, message, item_public_ids::text[] FROM trust_access_request_drafts WHERE organization_id = $1`,
		[]any{g.o.id}, &email, &name, &company, &reason, &message, &ids)
	if email != "newbie@auditco.test" || name != "Neo Newbie" || company != "Newbie Co" || reason != "prospective_customer" ||
		message != "hello there" || len(ids) != 2 || ids[0] != g.restrDoc || ids[1] != g.restrCert {
		t.Errorf("draft = %s %s %s %s %s %v", email, name, company, reason, message, ids)
	}
	// Unverified: no visitor, no request, nothing for a manager.
	if g.visitorRows(t, "newbie@auditco.test") != 0 || g.requestRows(t) != 0 {
		t.Error("an unverified request created a visitor or a request")
	}
	if all, err := g.s.db.ListTrustAccessRequests(context.Background(), g.o.id, db.TrustAccessRequestFilter{}); err != nil || len(all) != 0 {
		t.Errorf("manager list = %v %v", all, err)
	}
	if n := len(logRows(t, g.o.id, db.TrustLogRequested, "")); n != 0 {
		t.Errorf("requested rows before verification = %d", n)
	}

	// The link needs no profile; a plain link for a new address does.
	ins := vdo(g.s, http.MethodPost, g.e.path("/visitor/link/inspect"), `{"token":"`+tok+`"}`)
	if ins.code != 200 || !strings.Contains(ins.body, `"needs_profile":false`) {
		t.Errorf("inspect with a draft = %d %s", ins.code, ins.body)
	}
	plain := tokenFromMail(t, g.e.sink.messages()[sent-1])
	if ins := vdo(g.s, http.MethodPost, g.e.path("/visitor/link/inspect"), `{"token":"`+plain+`"}`); !strings.Contains(ins.body, `"needs_profile":true`) {
		t.Errorf("inspect of a plain link = %s", ins.body)
	}

	// Redeeming with no profile fields: the draft's profile and the request.
	r = vdo(g.s, http.MethodPost, g.e.path("/visitor/session"), `{"token":"`+tok+`"}`)
	if r.code != http.StatusOK || visitorCookieOf(t, r) == nil {
		t.Fatalf("redeem = %d %s", r.code, r.body)
	}
	var sess struct {
		Visitor *trustVisitorInfo    `json:"visitor"`
		Request *trustRequestOutcome `json:"request"`
	}
	if err := json.Unmarshal([]byte(r.body), &sess); err != nil || sess.Visitor == nil || sess.Visitor.Name != "Neo Newbie" ||
		sess.Visitor.Company != "Newbie Co" || sess.Request == nil || sess.Request.Status != "created" || sess.Request.Request == nil ||
		len(sess.Request.Request.Items) != 2 || sess.Request.Request.Message != "hello there" {
		t.Fatalf("session = %s (%v)", r.body, err)
	}
	if g.draftRows(t) != 0 || g.requestRows(t) != 1 {
		t.Errorf("after the redeem: %d drafts, %d requests", g.draftRows(t), g.requestRows(t))
	}
	rows := wantLogCount(t, g.o.id, db.TrustLogRequested, "newbie@auditco.test", 2, "requested rows after the redeem")
	if rows[0].Title != "Restricted Doc" || rows[1].Title != "Restricted file" || rows[0].IP == "" {
		t.Errorf("requested rows = %+v", rows)
	}
	all, _ := g.s.db.ListTrustAccessRequests(context.Background(), g.o.id, db.TrustAccessRequestFilter{})
	if len(all) != 1 || all[0].VisitorEmail != "newbie@auditco.test" || all[0].Status != db.TrustRequestPending {
		t.Errorf("manager list after the redeem = %+v", all)
	}
	// A plain sign-in has no "request" member.
	r = vdo(g.s, http.MethodPost, g.e.path("/visitor/session"), `{"token":"`+plain+`","name":"P","company":"Q"}`)
	if r.code != 200 || strings.Contains(r.body, `"request"`) {
		t.Errorf("plain session = %d %s", r.code, r.body)
	}
	// The link is used up.
	if r := vdo(g.s, http.MethodPost, g.e.path("/visitor/session"), `{"token":"`+tok+`"}`); r.code != http.StatusBadRequest {
		t.Errorf("second redeem = %d", r.code)
	}
}

// A returning visitor keeps their profile; a request they make without signing
// in is created when they redeem the link, whatever name the form carried.
func TestTrustRequestVisitorReturningKeepsTheirProfile(t *testing.T) {
	g := newReqAPIFx(t, "rqv-ret")
	sent := len(g.e.sink.messages())
	r := g.post(anonBody("reader@auditco.test", "Someone Else", "Other Co", "auditor", "", g.restrDoc))
	if r.code != http.StatusAccepted {
		t.Fatalf("answer = %d %s", r.code, r.body)
	}
	tok := tokenFromMail(t, waitSinkMail(t, g.e.sink, sent+1)[sent])
	r = vdo(g.s, http.MethodPost, g.e.path("/visitor/session"), `{"token":"`+tok+`"}`)
	var sess struct {
		Visitor *trustVisitorInfo    `json:"visitor"`
		Request *trustRequestOutcome `json:"request"`
	}
	if err := json.Unmarshal([]byte(r.body), &sess); err != nil || r.code != 200 || sess.Visitor.Name != "Ada Auditor" || sess.Visitor.Company != "Audit Co" ||
		sess.Request == nil || sess.Request.Status != "created" {
		t.Fatalf("session = %d %s", r.code, r.body)
	}
	var n, c string
	rawQuery(t, `SELECT name, company FROM trust_visitors WHERE organization_id = $1 AND email = 'reader@auditco.test'`, []any{g.o.id}, &n, &c)
	if n != "Ada Auditor" || c != "Audit Co" {
		t.Errorf("profile = %s / %s", n, c)
	}
}

// At the redeem the usual rules apply: nothing is created past the open limit,
// and an item unpublished since is dropped.
func TestTrustRequestVisitorRedeemLimitAndUnpublished(t *testing.T) {
	g := newReqAPIFx(t, "rqv-red")
	var ids []string
	for i := 0; i < 6; i++ {
		ids = append(ids, g.mkFile(fmt.Sprintf("Extra %d", i), certPDF, map[string]string{"publish": "true", "access_level": "restricted"}).Item.ID)
	}
	for i := 0; i < db.TrustRequestOpenLimit; i++ {
		g.request(t, "reader@auditco.test", ids[i])
	}
	redeem := func(email string, items ...string) requestAnswer {
		t.Helper()
		sent := len(g.e.sink.messages())
		if r := g.post(anonBody(email, "Ada Auditor", "Audit Co", "other", "", items...)); r.code != http.StatusAccepted {
			t.Fatalf("answer = %d %s", r.code, r.body)
		}
		tok := tokenFromMail(t, waitSinkMail(t, g.e.sink, sent+1)[sent])
		r := vdo(g.s, http.MethodPost, g.e.path("/visitor/session"), `{"token":"`+tok+`"}`)
		if r.code != 200 {
			t.Fatalf("redeem = %d %s", r.code, r.body)
		}
		var s struct {
			Request *requestAnswer `json:"request"`
		}
		if err := json.Unmarshal([]byte(r.body), &s); err != nil || s.Request == nil {
			t.Fatalf("no outcome: %s", r.body)
		}
		return *s.Request
	}
	if got := redeem("reader@auditco.test", ids[5]); got.Status != "limit" || got.Request != nil {
		t.Errorf("past the limit = %+v", got)
	}
	if g.requestRows(t) != 5 || g.draftRows(t) != 0 {
		t.Errorf("after a limit: %d requests, %d drafts", g.requestRows(t), g.draftRows(t))
	}
	// Merged: the items are pending already.
	if got := redeem("reader@auditco.test", ids[0]); got.Status != "merged" {
		t.Errorf("pending item = %+v", got)
	}
	// Unpublished between the form and the sign-in: dropped, none left.
	sent := len(g.e.sink.messages())
	g.post(anonBody("late@auditco.test", "Late", "Co", "other", "", g.otherDoc))
	tok := tokenFromMail(t, waitSinkMail(t, g.e.sink, sent+1)[sent])
	item, err := g.s.db.GetTrustCenterItemByReference(context.Background(), g.o.id, db.TrustKindDocument, "other-restr-doc")
	if err != nil {
		t.Fatal(err)
	}
	if err := g.s.db.UnpublishTrustCenterItem(context.Background(), g.o.id, item.ID, "mgr@auditco.test"); err != nil {
		t.Fatal(err)
	}
	r := vdo(g.s, http.MethodPost, g.e.path("/visitor/session"), `{"token":"`+tok+`"}`)
	if r.code != 200 || !strings.Contains(r.body, `"status":"not_requestable"`) {
		t.Errorf("unpublished = %d %s", r.code, r.body)
	}
	if g.visitorRows(t, "late@auditco.test") != 1 || g.draftRows(t) != 0 {
		t.Error("the sign-in did not complete or the draft stayed")
	}
}

// A blocked visitor and a throttled address get the same 202, no mail, no draft;
// without a mailer the form is a 503 after valid input.
func TestTrustRequestVisitorAnonymousRefusalsAreUniform(t *testing.T) {
	g := newReqAPIFx(t, "rqv-uni")
	ctx := context.Background()
	g.e.signIn(t, "blocked@auditco.test")
	blocked, err := g.s.db.GetTrustVisitorByEmail(ctx, g.o.id, "blocked@auditco.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.s.db.SetTrustVisitorBlocked(ctx, g.o.id, blocked.ID, true, "mgr@example.com", ""); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		_, h := newHashedToken()
		if err := g.s.db.CreateTrustVisitorLink(ctx, g.o.id, "capped@auditco.test", h, 0+60e9); err != nil {
			t.Fatal(err)
		}
	}
	sent := len(g.e.sink.messages())
	base := g.post(anonBody("fresh@auditco.test", "N", "C", "other", "", g.restrDoc))
	waitSinkMail(t, g.e.sink, sent+1)
	sent++
	drafts := g.draftRows(t) // the fresh one
	for name, email := range map[string]string{"blocked": "blocked@auditco.test", "throttled": "capped@auditco.test"} {
		r := g.post(anonBody(email, "N", "C", "other", "", g.restrDoc))
		if r.code != base.code || r.body != base.body {
			t.Errorf("%s answer = %d %q, want %d %q", name, r.code, r.body, base.code, base.body)
		}
	}
	assertNoMail(t, g.e.sink, sent)
	if g.draftRows(t) != drafts {
		t.Errorf("drafts = %d, want %d: a refused link stored a draft", g.draftRows(t), drafts)
	}
	// An org-wide cap is silent too.
	t.Setenv("ISMS_TRUST_SIGNIN_ORG_HOURLY", "1")
	if r := g.post(anonBody("another@auditco.test", "N", "C", "other", "", g.restrDoc)); r.code != base.code || r.body != base.body {
		t.Errorf("org-capped answer = %d %q", r.code, r.body)
	}
	if g.draftRows(t) != drafts {
		t.Error("an org-capped link stored a draft")
	}

	g.s.mailer = nil
	r := g.post(anonBody("x@auditco.test", "N", "C", "other", "", g.restrDoc))
	if r.code != http.StatusServiceUnavailable || codeOfBody(r) != CodeTrustSignInUnavailable {
		t.Errorf("no mailer = %d %s", r.code, r.body)
	}
	if r := g.post(anonBody("x@auditco.test", "N", "C", "friend", "", g.restrDoc)); r.code != http.StatusBadRequest {
		t.Errorf("no mailer, bad input = %d", r.code)
	}
	// A signed-in request needs no mail.
	if r := g.postAs(g.cookie, reqBody("other", "", g.restrDoc)); r.code != http.StatusCreated {
		t.Errorf("signed in, no mailer = %d %s", r.code, r.body)
	}
}

// The per-IP limit on link requests also covers the request form.
func TestTrustRequestVisitorAnonymousIsPerIPLimited(t *testing.T) {
	g := newReqAPIFx(t, "rqv-ip")
	t.Setenv("ISMS_RATE_LIMIT", "")
	g.s.trustLinkLimit = newTrustLinkLimiter()
	if g.s.trustLinkLimit.store == nil {
		t.Skip("rate limiting is disabled")
	}
	// Invalid requests spend the budget too: the limit is checked before the items
	// are looked up, so a flood of bad requests costs nothing but a 429.
	got429 := false
	for i := 0; i < trustLinkIPBudget+3; i++ {
		r := g.post(anonBody(fmt.Sprintf("ip%d@auditco.test", i), "N", "C", "friend", "", g.restrDoc))
		if r.code == http.StatusTooManyRequests {
			got429 = true
			break
		}
	}
	if !got429 {
		t.Error("no 429 after the per-IP budget")
	}
	// A signed-in request does not spend it.
	for i := 0; i < trustLinkIPBudget+3; i++ {
		if r := g.postAs(g.cookie, reqBody("friend", "", g.restrDoc)); r.code == http.StatusTooManyRequests {
			t.Fatalf("signed-in request %d was limited", i)
		}
	}
}

// A name or company with a control character is a 400 for every address, so a
// fresh address cannot be told from a blocked one by a failing insert; the
// sign-in refuses it as well.
func TestTrustRequestVisitorControlCharactersAreRefusedUniformly(t *testing.T) {
	g := newReqAPIFx(t, "rqv-ctl")
	g.s.trustLinkLimit = &trustLinkLimiter{} // many requests below; the limit has its own test
	ctx := context.Background()
	g.e.signIn(t, "blocked@auditco.test")
	blocked, err := g.s.db.GetTrustVisitorByEmail(ctx, g.o.id, "blocked@auditco.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.s.db.SetTrustVisitorBlocked(ctx, g.o.id, blocked.ID, true, "mgr@example.com", ""); err != nil {
		t.Fatal(err)
	}
	sent := len(g.e.sink.messages())
	for _, bad := range []string{"N\u0000x", "N\u0007x", "N\nx", "N\tx"} {
		for _, email := range []string{"fresh@auditco.test", "blocked@auditco.test"} {
			for name, body := range map[string]string{
				"name":    anonBody(email, bad, "C", "other", "", g.restrDoc),
				"company": anonBody(email, "N", bad, "other", "", g.restrDoc),
			} {
				r := g.post(body)
				if r.code != http.StatusBadRequest || codeOfBody(r) != CodeInvalidRequest {
					t.Errorf("%s %q for %s = %d %s, want 400 invalid_request", name, bad, email, r.code, r.body)
				}
			}
		}
	}
	assertNoMail(t, g.e.sink, sent)
	if g.draftRows(t) != 0 {
		t.Error("a refused request stored a draft")
	}
	// The sign-in of a new visitor with such a name is a 400 too, and the link
	// stays usable.
	tok := g.e.requestLink(t, "newcomer@auditco.test")
	r := vdo(g.s, http.MethodPost, g.e.path("/visitor/session"), `{"token":"`+tok+`","name":"N\u0000x","company":"C"}`)
	if r.code != http.StatusBadRequest {
		t.Errorf("session with a NUL name = %d %s", r.code, r.body)
	}
	if r := vdo(g.s, http.MethodPost, g.e.path("/visitor/session"), `{"token":"`+tok+`","name":"N","company":"C"}`); r.code != http.StatusOK {
		t.Errorf("the link after a refused sign-in = %d %s", r.code, r.body)
	}
}

// Routes, methods and bodies outside the documented ones stay the single 404 or 400.
func TestTrustRequestVisitorRoutesAndMethods(t *testing.T) {
	g := newReqAPIFx(t, "rqv-rt")
	notFound := vdo(g.s, http.MethodGet, "/api/v1/trust/no-such-org-zz/visitor", "")
	for _, c := range []struct{ method, rest string }{
		{http.MethodPut, "/requests"}, {http.MethodDelete, "/requests"}, {http.MethodPatch, "/requests"},
		{http.MethodGet, "/requests/1"}, {http.MethodPost, "/requests/1"}, {http.MethodPost, "/requests/extra/x"},
		{http.MethodGet, "/request"}, {http.MethodPost, "/request"},
	} {
		r := vdo(g.s, c.method, g.e.path(c.rest), `{}`, withCookie(g.cookie))
		if r.code != http.StatusNotFound || r.body != notFound.body {
			t.Errorf("%s %s = %d %s, want the single 404", c.method, c.rest, r.code, r.body)
		}
	}
	off := trustNewOrg(t, g.s, "rqv-off", false)
	for _, m := range []string{http.MethodGet, http.MethodPost} {
		r := vdo(g.s, m, "/api/v1/trust/"+off.slug+"/requests", `{}`)
		if r.code != http.StatusNotFound || r.body != notFound.body {
			t.Errorf("trust center off: %s = %d %s", m, r.code, r.body)
		}
	}
	// Another organization's cookie is not signed in here: anonymous path.
	orgB := trustNewOrg(t, g.s, "rqv-rtb", true)
	cookieB := visitorEnv{s: g.s, sink: g.e.sink, org: orgB}.signIn(t, "reader@auditco.test")
	g.assertNotFound(vdo(g.s, http.MethodGet, g.e.path("/requests"), "", withCookie(cookieB)), "org B cookie")
}
