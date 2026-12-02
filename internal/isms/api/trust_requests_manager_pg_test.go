package api

// The manager side of access requests (#527): list, decide per item, revoke, the
// end of grants when an item stops being restricted, and the decision email.
// Run with:
//
//	ISMS_TEST_DATABASE_URL=... go test ./internal/isms/api/ -run TrustRequestManager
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
	"time"

	"github.com/labstack/echo/v4"
	"isms.sh/internal/isms/db"
)

const trustReqPath = "/api/v1/trust-center/requests"

// jwt returns a bearer token for a member of the fixture's organization with the
// role, created once per role.
func (g *reqAPIFx) jwt(t *testing.T, role string) string {
	t.Helper()
	return g.jwtFor(t, role+"-"+g.o.slug+"@auditco.test", role, false)
}

func (g *reqAPIFx) jwtFor(t *testing.T, email, role string, agent bool) string {
	t.Helper()
	u := &db.User{Email: email, Name: email, Active: true, IsAgent: agent}
	if err := g.s.db.UpsertUser(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	if err := g.s.db.AddOrgMember(context.Background(), g.o.id, u.ID, role); err != nil {
		t.Fatal(err)
	}
	jwt, err := g.s.createSessionJWT(u, g.o.id, role, g.o.slug, "Org")
	if err != nil {
		t.Fatal(err)
	}
	return jwt
}

func (g *reqAPIFx) mgrDo(t *testing.T, method, path, body string) trustResp {
	return g.as(g.jwt(t, "manager"), method, path, body)
}

func (g *reqAPIFx) as(jwt, method, path, body string) trustResp {
	return vdo(g.s, method, path, body, withBearer(jwt))
}

type mgrItem struct {
	ID        int64   `json:"id"`
	ItemID    *string `json:"item_id"`
	Kind      string  `json:"kind"`
	Title     string  `json:"title"`
	Status    string  `json:"status"`
	ExpiresAt *int64  `json:"expires_at"`
	DecidedBy *string `json:"decided_by"`
	DecidedAt *int64  `json:"decided_at"`
	RevokedBy *string `json:"revoked_by"`
	RevokedAt *int64  `json:"revoked_at"`
}

type mgrRequest struct {
	ID        int64  `json:"id"`
	CreatedAt int64  `json:"created_at"`
	Reason    string `json:"reason"`
	Message   string `json:"message"`
	Status    string `json:"status"`
	Visitor   struct {
		ID      int64  `json:"id"`
		Email   string `json:"email"`
		Name    string `json:"name"`
		Company string `json:"company"`
		Blocked bool   `json:"blocked"`
	} `json:"visitor"`
	Items []mgrItem `json:"items"`
}

type mgrList struct {
	Requests   []mgrRequest `json:"requests"`
	NextBefore *int64       `json:"next_before"`
}

func (g *reqAPIFx) list(t *testing.T, query string) mgrList {
	t.Helper()
	r := g.mgrDo(t, http.MethodGet, trustReqPath+query, "")
	if r.code != http.StatusOK {
		t.Fatalf("list %q = %d %s", query, r.code, r.body)
	}
	var l mgrList
	if err := json.Unmarshal([]byte(r.body), &l); err != nil {
		t.Fatal(err)
	}
	return l
}

func decodeMgrRequest(t *testing.T, r trustResp) mgrRequest {
	t.Helper()
	var m mgrRequest
	if err := json.Unmarshal([]byte(r.body), &m); err != nil {
		t.Fatalf("decode %q: %v", r.body, err)
	}
	return m
}

func (g *reqAPIFx) decideBody(decisions ...string) string {
	return `{"decisions":[` + strings.Join(decisions, ",") + `]}`
}

func approve(item int64, expiresOn string) string {
	if expiresOn == "null" {
		return fmt.Sprintf(`{"item":%d,"decision":"approve","expires_on":null}`, item)
	}
	if expiresOn == "" {
		return fmt.Sprintf(`{"item":%d,"decision":"approve"}`, item)
	}
	return fmt.Sprintf(`{"item":%d,"decision":"approve","expires_on":%q}`, item, expiresOn)
}

func deny(item int64) string { return fmt.Sprintf(`{"item":%d,"decision":"deny"}`, item) }

func utcDay(offset int) string { return time.Now().UTC().AddDate(0, 0, offset).Format("2006-01-02") }

func (g *reqAPIFx) requestOf(t *testing.T, email string, ids ...string) mgrRequest {
	t.Helper()
	items := g.request(t, email, ids...)
	return mgrRequest{ID: items[0].RequestID, Items: func() []mgrItem {
		var out []mgrItem
		for _, it := range items {
			out = append(out, mgrItem{ID: it.ID})
		}
		return out
	}()}
}

// The three routes are for managers and admins only.
func TestTrustRequestManagerRoles(t *testing.T) {
	g := newReqAPIFx(t, "rqm-role")
	req := g.requestOf(t, "reader@auditco.test", g.restrDoc)
	routes := []struct{ method, path, body string }{
		{http.MethodGet, trustReqPath, ""},
		{http.MethodPost, fmt.Sprintf("%s/%d/decide", trustReqPath, req.ID), g.decideBody(deny(req.Items[0].ID))},
		{http.MethodPost, fmt.Sprintf("%s/items/%d/revoke", trustReqPath, req.Items[0].ID), ""},
	}
	for _, role := range []string{"reader", "contributor"} {
		jwt := g.jwt(t, role)
		for _, rt := range routes {
			if r := g.as(jwt, rt.method, rt.path, rt.body); r.code != http.StatusForbidden {
				t.Errorf("%s %s %s = %d, want 403", role, rt.method, rt.path, r.code)
			}
		}
	}
	for _, rt := range routes {
		if r := vdo(g.s, rt.method, rt.path, rt.body); r.code != http.StatusUnauthorized {
			t.Errorf("anonymous %s %s = %d, want 401", rt.method, rt.path, r.code)
		}
	}
	// An admin may.
	if r := g.as(g.jwt(t, "admin"), http.MethodGet, trustReqPath, ""); r.code != http.StatusOK {
		t.Errorf("admin list = %d", r.code)
	}
	if n := g.count(t, `SELECT count(*) FROM trust_access_request_items WHERE organization_id = $1 AND status <> 'pending'`); n != 0 {
		t.Errorf("a refused call decided %d items", n)
	}
}

func TestTrustRequestManagerList(t *testing.T) {
	g := newReqAPIFx(t, "rqm-list")
	other := g.e.signIn(t, "other@auditco.test")
	_ = other
	if _, err := g.s.db.CreateTrustAccessRequest(context.Background(), g.o.id, visitorIDOf(t, g.o.id, "reader@auditco.test"),
		db.TrustReasonAuditor, "<b>bold</b> please", []db.TrustRequestItemInput{{PublicID: g.restrDoc, Title: "Restricted Doc"}, {PublicID: g.restrCert, Title: "Restricted file"}}, "192.0.2.1"); err != nil {
		t.Fatal(err)
	}
	second := g.requestOf(t, "other@auditco.test", g.otherDoc)
	third := g.requestOf(t, "reader@auditco.test", g.otherDoc)

	l := g.list(t, "")
	if len(l.Requests) != 3 || l.NextBefore != nil || l.Requests[0].ID != third.ID || l.Requests[1].ID != second.ID {
		t.Fatalf("open list = %+v", l)
	}
	first := l.Requests[2]
	if first.Reason != "auditor" || first.Message != "<b>bold</b> please" || first.Status != "pending" || first.Visitor.Email != "reader@auditco.test" ||
		first.Visitor.Name != "Ada Auditor" || first.Visitor.Company != "Audit Co" || first.Visitor.Blocked || first.CreatedAt == 0 || len(first.Items) != 2 {
		t.Errorf("first = %+v", first)
	}
	if it := first.Items[0]; it.Title != "Restricted Doc" || it.Kind != "document" || it.Status != "pending" || it.ItemID == nil || *it.ItemID != g.restrDoc ||
		it.ExpiresAt != nil || it.DecidedBy != nil || it.ID == 0 {
		t.Errorf("item = %+v", it)
	}
	r := g.mgrDo(t, http.MethodGet, trustReqPath, "")
	if !strings.HasPrefix(r.hdr.Get("Content-Type"), "application/json") {
		t.Errorf("content type %q", r.hdr.Get("Content-Type"))
	}

	// Decided requests leave the default list but stay in all.
	if _, _, err := g.s.db.DecideTrustAccessItems(context.Background(), g.o.id,
		[]db.TrustRequestDecision{{ItemID: second.Items[0].ID}}, "mgr@auditco.test", ""); err != nil {
		t.Fatal(err)
	}
	if l := g.list(t, "?status=open"); len(l.Requests) != 2 {
		t.Errorf("open after a decision = %d", len(l.Requests))
	}
	all := g.list(t, "?status=all")
	if len(all.Requests) != 3 || all.Requests[1].Status != "denied" {
		t.Errorf("all = %+v", all)
	}
	// A request whose only pending item became unavailable is not open.
	if err := g.s.db.UnpublishTrustCenterItem(context.Background(), g.o.id, mustItemID(t, g, g.otherDoc), "mgr@auditco.test"); err != nil {
		t.Fatal(err)
	}
	if l := g.list(t, ""); len(l.Requests) != 1 || l.Requests[0].ID != first.ID {
		t.Errorf("open with an unavailable item = %+v", l)
	}
	// Filter by visitor, cursor paging.
	vid := visitorIDOf(t, g.o.id, "reader@auditco.test")
	if l := g.list(t, fmt.Sprintf("?status=all&visitor_id=%d", vid)); len(l.Requests) != 2 {
		t.Errorf("visitor filter = %d", len(l.Requests))
	}
	p1 := g.list(t, "?status=all&limit=2")
	if len(p1.Requests) != 2 || p1.NextBefore == nil || *p1.NextBefore != p1.Requests[1].ID {
		t.Fatalf("page 1 = %+v", p1)
	}
	p2 := g.list(t, fmt.Sprintf("?status=all&limit=2&before=%d", *p1.NextBefore))
	if len(p2.Requests) != 1 || p2.NextBefore != nil || p2.Requests[0].ID != first.ID {
		t.Errorf("page 2 = %+v", p2)
	}
	for _, q := range []string{"?status=bogus", "?limit=0", "?limit=201", "?limit=x", "?before=0", "?before=x", "?visitor_id=x", "?visitor_id=0"} {
		if r := g.mgrDo(t, http.MethodGet, trustReqPath+q, ""); r.code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", q, r.code)
		}
	}
	// Another organization's manager sees none of them.
	orgB := newReqAPIFx(t, "rqm-listb")
	if l := orgB.list(t, "?status=all"); len(l.Requests) != 0 {
		t.Errorf("another organization's list = %d", len(l.Requests))
	}
}

// Approve one item and deny the other in one call; the visitor sees each result,
// the grant opens the document, and the decision is logged with the manager.
func TestTrustRequestManagerDecide(t *testing.T) {
	g := newReqAPIFx(t, "rqm-dec")
	req := g.requestOf(t, "reader@auditco.test", g.restrDoc, g.restrCert)
	path := fmt.Sprintf("%s/%d/decide", trustReqPath, req.ID)
	g.wantRestrictedLocked(t, g.cookie, "pending")

	r := g.mgrDo(t, http.MethodPost, path, g.decideBody(approve(req.Items[0].ID, utcDay(10)), deny(req.Items[1].ID)))
	if r.code != http.StatusOK {
		t.Fatalf("decide = %d %s", r.code, r.body)
	}
	got := decodeMgrRequest(t, r)
	if got.ID != req.ID || got.Status != "partly_approved" || len(got.Items) != 2 || got.Items[0].Status != "approved" || got.Items[1].Status != "denied" ||
		got.Items[0].DecidedBy == nil || *got.Items[0].DecidedBy != "manager-"+g.o.slug+"@auditco.test" || got.Items[0].DecidedAt == nil || got.Items[0].ExpiresAt == nil {
		t.Fatalf("answer = %+v", got)
	}
	// valid through that UTC day: the stored end is the start of the next one.
	var ok bool
	rawQuery(t, `SELECT expires_at = (($2::date + 1)::timestamp AT TIME ZONE 'UTC') FROM trust_access_request_items WHERE id = $1`,
		[]any{req.Items[0].ID, utcDay(10)}, &ok)
	if !ok {
		t.Error("expires_at is not the start of the day after expires_on, UTC")
	}
	// The visitor sees each item's result; the grant opens the document only.
	vr := vdo(g.s, http.MethodGet, g.e.path("/requests"), "", withCookie(g.cookie))
	var vlist []trustRequestJSON
	if err := json.Unmarshal([]byte(vr.body), &vlist); err != nil || len(vlist) != 1 || vlist[0].Status != "partly_approved" ||
		vlist[0].Items[0].Status != "approved" || vlist[0].Items[1].Status != "denied" {
		t.Fatalf("visitor list = %s", vr.body)
	}
	if r := g.doc(g.restrDoc, g.cookie); r.code != http.StatusOK {
		t.Errorf("approved document = %d", r.code)
	}
	g.assertNotFound(g.certFile(g.restrCert, g.cookie), "denied file")
	// Logged with the manager as actor.
	ap := wantLogCount(t, g.o.id, db.TrustLogApproved, "reader@auditco.test", 1, "approved row")
	de := wantLogCount(t, g.o.id, db.TrustLogDenied, "reader@auditco.test", 1, "denied row")
	if ap[0].Actor != "manager-"+g.o.slug+"@auditco.test" || de[0].Actor != ap[0].Actor || ap[0].Ref != "restr-doc" {
		t.Errorf("rows = %+v %+v", ap, de)
	}
	// Decided items cannot be decided again.
	r = g.mgrDo(t, http.MethodPost, path, g.decideBody(deny(req.Items[0].ID)))
	if r.code != http.StatusConflict || codeOfBody(r) != CodeTrustRequestItemNotPending {
		t.Errorf("deciding twice = %d %s", r.code, r.body)
	}
}

// The end date: null clears it, a day is valid through that day, absent is an error.
func TestTrustRequestManagerEndDates(t *testing.T) {
	g := newReqAPIFx(t, "rqm-end")
	req := g.requestOf(t, "reader@auditco.test", g.restrDoc, g.restrCert, g.otherDoc)
	path := fmt.Sprintf("%s/%d/decide", trustReqPath, req.ID)
	a, b, c := req.Items[0].ID, req.Items[1].ID, req.Items[2].ID

	bad := map[string]string{
		"absent on approve":   g.decideBody(approve(a, "")),
		"past day":            g.decideBody(approve(a, utcDay(-1))),
		"not a date":          g.decideBody(approve(a, "2026-13-40")),
		"wrong format":        g.decideBody(approve(a, "01/02/2027")),
		"date on a denial":    g.decideBody(fmt.Sprintf(`{"item":%d,"decision":"deny","expires_on":%q}`, a, utcDay(5))),
		"unknown decision":    g.decideBody(fmt.Sprintf(`{"item":%d,"decision":"maybe"}`, a)),
		"no decisions":        g.decideBody(),
		"item of no request":  g.decideBody(deny(1 << 40)),
		"not json":            "{",
		"the same item twice": g.decideBody(deny(a), deny(a)),
		"missing item":        g.decideBody(`{"decision":"deny"}`),
	}
	for why, body := range bad {
		r := g.mgrDo(t, http.MethodPost, path, body)
		if r.code != http.StatusBadRequest && r.code != http.StatusNotFound {
			t.Errorf("%s = %d %s, want 400", why, r.code, r.body)
		}
	}
	if n := g.count(t, `SELECT count(*) FROM trust_access_request_items WHERE organization_id = $1 AND status <> 'pending'`); n != 0 {
		t.Fatalf("a refused call decided %d items", n)
	}
	// An item of another request is a 400, nothing written.
	g.e.signIn(t, "other@auditco.test")
	other := g.requestOf(t, "other@auditco.test", g.otherDoc)
	if r := g.mgrDo(t, http.MethodPost, path, g.decideBody(deny(a), deny(other.Items[0].ID))); r.code != http.StatusBadRequest {
		t.Errorf("item of another request = %d %s", r.code, r.body)
	}

	// null: no end date. today: valid through the end of today (UTC).
	r := g.mgrDo(t, http.MethodPost, path, g.decideBody(approve(a, "null"), approve(b, utcDay(0)), approve(c, utcDay(30))))
	if r.code != http.StatusOK {
		t.Fatalf("decide = %d %s", r.code, r.body)
	}
	var nullEnd bool
	var todayOK bool
	rawQuery(t, `SELECT (SELECT expires_at IS NULL FROM trust_access_request_items WHERE id = $1),
		(SELECT expires_at = ((CURRENT_TIMESTAMP AT TIME ZONE 'UTC')::date + 1)::timestamp AT TIME ZONE 'UTC' FROM trust_access_request_items WHERE id = $2)`,
		[]any{a, b}, &nullEnd, &todayOK)
	if !nullEnd {
		t.Error("expires_on null stored an end date")
	}
	if !todayOK {
		t.Error("expires_on today is not stored as the start of tomorrow, UTC")
	}
	// A grant for today still opens the item now, and the end day is the last.
	if r := g.doc(g.restrDoc, g.cookie); r.code != http.StatusOK {
		t.Errorf("no end date = %d", r.code)
	}
	if r := g.certFile(g.restrCert, g.cookie); r.code != http.StatusOK {
		t.Errorf("valid through today = %d", r.code)
	}
	got := decodeMgrRequest(t, r)
	if got.Items[0].ExpiresAt != nil || got.Items[1].ExpiresAt == nil {
		t.Errorf("answer end dates = %+v", got.Items)
	}
}

func TestTrustRequestManagerNotFoundAndUnavailable(t *testing.T) {
	g := newReqAPIFx(t, "rqm-nf")
	req := g.requestOf(t, "reader@auditco.test", g.restrDoc, g.restrCert)
	for _, id := range []string{"x", "0", "-1", "999999999999", "1.5"} {
		for _, p := range []string{fmt.Sprintf("%s/%s/decide", trustReqPath, id), fmt.Sprintf("%s/items/%s/revoke", trustReqPath, id)} {
			if r := g.mgrDo(t, http.MethodPost, p, g.decideBody(deny(req.Items[0].ID))); r.code != http.StatusNotFound {
				t.Errorf("POST %s = %d, want 404", p, r.code)
			}
		}
	}
	// Another organization's request is the same 404.
	orgB := newReqAPIFx(t, "rqm-nfb")
	if r := orgB.mgrDo(t, http.MethodPost, fmt.Sprintf("%s/%d/decide", trustReqPath, req.ID), g.decideBody(deny(req.Items[0].ID))); r.code != http.StatusNotFound {
		t.Errorf("another organization's request = %d", r.code)
	}
	if r := orgB.mgrDo(t, http.MethodPost, fmt.Sprintf("%s/items/%d/revoke", trustReqPath, req.Items[0].ID), ""); r.code != http.StatusNotFound {
		t.Errorf("another organization's item = %d", r.code)
	}

	// Unpublished: approving is a 409, denying is fine.
	if err := g.s.db.UnpublishTrustCenterItem(context.Background(), g.o.id, mustItemID(t, g, g.restrCert), "mgr@auditco.test"); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("%s/%d/decide", trustReqPath, req.ID)
	r := g.mgrDo(t, http.MethodPost, path, g.decideBody(approve(req.Items[0].ID, "null"), approve(req.Items[1].ID, "null")))
	if r.code != http.StatusConflict || codeOfBody(r) != CodeTrustRequestItemUnavailable {
		t.Fatalf("approve of an unavailable item = %d %s", r.code, r.body)
	}
	if n := g.count(t, `SELECT count(*) FROM trust_access_request_items WHERE organization_id = $1 AND status <> 'pending'`); n != 0 {
		t.Errorf("a refused batch wrote %d items", n)
	}
	r = g.mgrDo(t, http.MethodPost, path, g.decideBody(approve(req.Items[0].ID, "null"), deny(req.Items[1].ID)))
	if r.code != http.StatusOK || decodeMgrRequest(t, r).Items[1].Status != "denied" {
		t.Errorf("approve one, deny the unavailable = %d %s", r.code, r.body)
	}
}

// Revoking ends the grant at once, is logged with the manager, and only works
// on an active grant.
func TestTrustRequestManagerRevoke(t *testing.T) {
	g := newReqAPIFx(t, "rqm-rev")
	req := g.requestOf(t, "reader@auditco.test", g.restrDoc, g.restrCert)
	revoke := func(id int64) trustResp {
		return g.mgrDo(t, http.MethodPost, fmt.Sprintf("%s/items/%d/revoke", trustReqPath, id), "")
	}
	if r := revoke(req.Items[0].ID); r.code != http.StatusConflict || codeOfBody(r) != CodeTrustGrantNotActive {
		t.Errorf("revoking a pending item = %d %s", r.code, r.body)
	}
	g.mgrDo(t, http.MethodPost, fmt.Sprintf("%s/%d/decide", trustReqPath, req.ID), g.decideBody(approve(req.Items[0].ID, "null"), approve(req.Items[1].ID, utcDay(3))))
	g.wantRestrictedOpen(t, g.cookie, "granted")
	r := revoke(req.Items[0].ID)
	if r.code != http.StatusOK {
		t.Fatalf("revoke = %d %s", r.code, r.body)
	}
	var it mgrItem
	if err := json.Unmarshal([]byte(r.body), &it); err != nil || it.Status != "revoked" || it.RevokedBy == nil || it.RevokedAt == nil || it.ID != req.Items[0].ID {
		t.Fatalf("revoked item = %s", r.body)
	}
	g.assertNotFound(g.doc(g.restrDoc, g.cookie), "revoked document")
	if r := g.certFile(g.restrCert, g.cookie); r.code != http.StatusOK {
		t.Errorf("the other grant = %d", r.code)
	}
	rows := wantLogCount(t, g.o.id, db.TrustLogRevoked, "reader@auditco.test", 1, "revoked row")
	if rows[0].Actor != "manager-"+g.o.slug+"@auditco.test" || rows[0].Ref != "restr-doc" {
		t.Errorf("row = %+v", rows[0])
	}
	if r := revoke(req.Items[0].ID); r.code != http.StatusConflict || codeOfBody(r) != CodeTrustGrantNotActive {
		t.Errorf("second revoke = %d %s", r.code, r.body)
	}
	// An expired grant is not active either.
	rawExec(t, `UPDATE trust_access_request_items SET expires_at = now() - interval '1 minute' WHERE id = $1`, req.Items[1].ID)
	if r := revoke(req.Items[1].ID); r.code != http.StatusConflict || codeOfBody(r) != CodeTrustGrantNotActive {
		t.Errorf("revoking an expired grant = %d %s", r.code, r.body)
	}
}

// An agent identity never decides or revokes, even with a manager role.
func TestTrustRequestManagerRefusesAgents(t *testing.T) {
	g := newReqAPIFx(t, "rqm-agent")
	req := g.requestOf(t, "reader@auditco.test", g.restrDoc, g.restrCert)
	agent := g.jwtFor(t, "agent-"+g.o.slug+"@auditco.test", "manager", true)
	if r := g.as(agent, http.MethodPost, fmt.Sprintf("%s/%d/decide", trustReqPath, req.ID), g.decideBody(approve(req.Items[0].ID, "null"))); r.code != http.StatusForbidden {
		t.Errorf("agent decide = %d %s", r.code, r.body)
	}
	g.mgrDo(t, http.MethodPost, fmt.Sprintf("%s/%d/decide", trustReqPath, req.ID), g.decideBody(approve(req.Items[1].ID, "null")))
	if r := g.as(agent, http.MethodPost, fmt.Sprintf("%s/items/%d/revoke", trustReqPath, req.Items[1].ID), ""); r.code != http.StatusForbidden {
		t.Errorf("agent revoke = %d %s", r.code, r.body)
	}
	if n := g.count(t, `SELECT count(*) FROM trust_access_request_items WHERE organization_id = $1 AND status IN ('approved','denied','revoked')`); n != 1 {
		t.Errorf("decided items = %d, want only the human's one", n)
	}
	if r := g.as(agent, http.MethodGet, trustReqPath, ""); r.code != http.StatusOK {
		t.Errorf("an agent may read the list = %d", r.code)
	}
}

// A grant ends when its item stops being restricted, and does not come back.
func TestTrustRequestManagerLevelChangeEndsGrants(t *testing.T) {
	g := newReqAPIFx(t, "rqm-lvl")
	items := g.grant(t, "reader@auditco.test", g.restrDoc, g.restrCert)
	g.wantRestrictedOpen(t, g.cookie, "granted")
	pending := g.request(t, "reader@auditco.test", g.otherDoc)

	r := g.mgrDo(t, http.MethodPatch, "/api/v1/trust-center/items/"+g.restrDoc, `{"access_level":"gated"}`)
	if r.code != http.StatusOK {
		t.Fatalf("patch = %d %s", r.code, r.body)
	}
	status := func(id int64) string {
		var s string
		rawQuery(t, `SELECT status FROM trust_access_request_items WHERE id = $1`, []any{id}, &s)
		return s
	}
	if status(items[0].ID) != "revoked" || status(items[1].ID) != "approved" || status(pending[0].ID) != "pending" {
		t.Errorf("statuses = %s %s %s", status(items[0].ID), status(items[1].ID), status(pending[0].ID))
	}
	var by *string
	var at *time.Time
	rawQuery(t, `SELECT revoked_by, revoked_at FROM trust_access_request_items WHERE id = $1`, []any{items[0].ID}, &by, &at)
	if by == nil || *by != "manager-"+g.o.slug+"@auditco.test" || at == nil {
		t.Errorf("revoked_by/at = %v %v", by, at)
	}
	rows := wantLogCount(t, g.o.id, db.TrustLogRevoked, "reader@auditco.test", 1, "revoked row")
	if rows[0].Actor != "manager-"+g.o.slug+"@auditco.test" || rows[0].Ref != "restr-doc" || rows[0].Title == "" || rows[0].PublicID != g.restrDoc || rows[0].Kind != "document" {
		t.Errorf("row = %+v", rows[0])
	}
	// Gated now; back to restricted: the old grant does not come back.
	if r := g.mgrDo(t, http.MethodPatch, "/api/v1/trust-center/items/"+g.restrDoc, `{"access_level":"restricted"}`); r.code != http.StatusOK {
		t.Fatalf("patch back = %d %s", r.code, r.body)
	}
	g.assertNotFound(g.doc(g.restrDoc, g.cookie), "restricted again, old grant")
	if r := g.certFile(g.restrCert, g.cookie); r.code != http.StatusOK {
		t.Errorf("the other item's grant = %d", r.code)
	}
	// The same level changes nothing.
	g.mgrDo(t, http.MethodPatch, "/api/v1/trust-center/items/"+g.restrCert, `{"access_level":"restricted"}`)
	if status(items[1].ID) != "approved" {
		t.Error("a patch to the same level ended a grant")
	}

	// Hiding and showing again at the same restricted level keeps the grant;
	// showing it again at another level ends it.
	certItem := mustItemID(t, g, g.restrCert)
	ctx := context.Background()
	if err := g.s.db.HideTrustCenterItem(ctx, g.o.id, certItem, db.TrustHiddenRetired, "mgr@auditco.test"); err != nil {
		t.Fatal(err)
	}
	if err := g.s.db.RepublishTrustCenterItem(ctx, g.o.id, certItem, db.TrustAccessRestricted, "mgr@auditco.test"); err != nil {
		t.Fatal(err)
	}
	if status(items[1].ID) != "approved" {
		t.Error("hide and show again at the same level ended the grant")
	}
	if err := g.s.db.HideTrustCenterItem(ctx, g.o.id, certItem, db.TrustHiddenRetired, "mgr@auditco.test"); err != nil {
		t.Fatal(err)
	}
	if err := g.s.db.RepublishTrustCenterItem(ctx, g.o.id, certItem, db.TrustAccessGated, "boss@auditco.test"); err != nil {
		t.Fatal(err)
	}
	if status(items[1].ID) != "revoked" {
		t.Errorf("show again at gated left the grant %s", status(items[1].ID))
	}
	rows = logRows(t, g.o.id, db.TrustLogRevoked, "reader@auditco.test")
	if len(rows) != 2 || rows[1].Actor != "boss@auditco.test" || rows[1].Ref != fmt.Sprint(g.certID) {
		t.Errorf("revoked rows = %+v", rows)
	}
}

// Erasure still works with requests, grants and decisions present.
func TestTrustRequestManagerErasureWithRequests(t *testing.T) {
	g := newReqAPIFx(t, "rqm-er")
	req := g.requestOf(t, "reader@auditco.test", g.restrDoc, g.restrCert)
	g.mgrDo(t, http.MethodPost, fmt.Sprintf("%s/%d/decide", trustReqPath, req.ID), g.decideBody(approve(req.Items[0].ID, "null"), deny(req.Items[1].ID)))
	vid := visitorIDOf(t, g.o.id, "reader@auditco.test")
	if r := g.mgrDo(t, http.MethodDelete, fmt.Sprintf("/api/v1/trust-center/visitors/%d", vid), ""); r.code != http.StatusNoContent {
		t.Fatalf("erase = %d %s", r.code, r.body)
	}
	if g.requestRows(t) != 0 || g.list(t, "?status=all").Requests == nil {
		t.Error("requests survived the erasure or the list is not an array")
	}
}

// The decision email: one per call, English, escaped, after the commit; failures
// and a missing mailer never change the answer.
func TestTrustRequestManagerDecisionMail(t *testing.T) {
	g := newReqAPIFx(t, "rqm-mail")
	if err := g.s.db.SetOrgSetting(context.Background(), g.o.id, "branding_name", "<i>Brand</i>"); err != nil {
		t.Fatal(err)
	}
	g.s.mailer = g.e.sink.mailer()
	res, err := g.s.db.CreateTrustAccessRequest(context.Background(), g.o.id, visitorIDOf(t, g.o.id, "reader@auditco.test"), db.TrustReasonAuditor, "m",
		[]db.TrustRequestItemInput{{PublicID: g.restrDoc, Title: "<b>x</b>"}, {PublicID: g.restrCert, Title: "SOC 2 & more"}, {PublicID: g.otherDoc, Title: "Third"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	it := res.Request.Items
	sent := len(g.e.sink.messages())
	day := utcDay(20)
	want, _ := time.Parse("2006-01-02", day)
	r := g.mgrDo(t, http.MethodPost, fmt.Sprintf("%s/%d/decide", trustReqPath, res.Request.ID),
		g.decideBody(approve(it[0].ID, day), approve(it[1].ID, "null"), deny(it[2].ID)))
	if r.code != http.StatusOK {
		t.Fatalf("decide = %d %s", r.code, r.body)
	}
	msgs := waitSinkMail(t, g.e.sink, sent+1)
	assertNoMail(t, g.e.sink, sent+1)
	m := msgs[sent]
	if m.To != "reader@auditco.test" && !strings.Contains(m.Body, "To: reader@auditco.test") {
		t.Errorf("mail to %q", m.To)
	}
	if !strings.Contains(m.Body, "Subject: <i>Brand</i> — Your access request") {
		t.Errorf("subject:\n%s", m.Body)
	}
	_, html, _ := strings.Cut(m.Body, "\n\n")
	for _, s := range []string{
		"&lt;b&gt;x&lt;/b&gt;", "until " + want.Format("2 Jan 2006"), "SOC 2 &amp; more", "with no end date", "Third", "not approved",
		"&lt;i&gt;Brand&lt;/i&gt;", "/trust",
	} {
		if !strings.Contains(html, s) {
			t.Errorf("mail lacks %q:\n%s", s, html)
		}
	}
	if strings.Contains(html, "<b>x</b>") || strings.Contains(html, "<i>Brand</i>") || strings.Contains(m.Body, "manager-"+g.o.slug) || strings.Contains(html, "sign-in") {
		t.Errorf("unescaped value, manager address or sign-in route in the mail:\n%s", m.Body)
	}

	// Revoking sends nothing.
	g.mgrDo(t, http.MethodPost, fmt.Sprintf("%s/items/%d/revoke", trustReqPath, it[1].ID), "")
	assertNoMail(t, g.e.sink, sent+1)

	// A failing relay does not fail the call; no mailer means no mail.
	g.e.signIn(t, "other@auditco.test")
	req2 := g.requestOf(t, "other@auditco.test", g.otherDoc)
	g.e.sink.reject.Store(true)
	if r := g.mgrDo(t, http.MethodPost, fmt.Sprintf("%s/%d/decide", trustReqPath, req2.ID), g.decideBody(deny(req2.Items[0].ID))); r.code != http.StatusOK {
		t.Errorf("decide with a failing relay = %d %s", r.code, r.body)
	}
	g.e.sink.reject.Store(false)
	g.s.mailer = nil
	req3 := g.requestOf(t, "reader@auditco.test", g.otherDoc)
	before := len(g.e.sink.messages())
	if r := g.mgrDo(t, http.MethodPost, fmt.Sprintf("%s/%d/decide", trustReqPath, req3.ID), g.decideBody(deny(req3.Items[0].ID))); r.code != http.StatusOK {
		t.Errorf("decide without a mailer = %d %s", r.code, r.body)
	}
	assertNoMail(t, g.e.sink, before)
}

// An agent check that cannot be made refuses: it fails closed.
func TestTrustRequestManagerAgentCheckFailsClosed(t *testing.T) {
	g := newReqAPIFx(t, "rqm-fc")
	email := "manager-" + g.o.slug + "@auditco.test"
	g.jwt(t, "manager")
	c, _ := reviewCtxForPath(g.o.id, http.MethodPost, "/x", "", "manager", email)
	if err := g.s.trustRefuseAgent(c); err != nil {
		t.Fatalf("a human manager = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.SetRequest(c.Request().WithContext(ctx))
	err := g.s.trustRefuseAgent(c)
	he, ok := err.(*echo.HTTPError)
	if !ok || he.Code != http.StatusInternalServerError {
		t.Errorf("a failed lookup = %v, want a 500", err)
	}
}

// The decision mail links to where the visitor's cookie is: the trust domain,
// else the organization's own app domain, else the base URL path.
func TestTrustDecisionLink(t *testing.T) {
	td, dom := "trust.acme.test", "app.acme.test"
	cases := []struct {
		name string
		org  db.Organization
		want string
	}{
		{"trust domain", db.Organization{Slug: "acme", TrustDomain: &td, Domain: &dom}, "https://trust.acme.test/"},
		{"app domain", db.Organization{Slug: "acme", Domain: &dom}, "https://app.acme.test/trust"},
		{"app domain with a scheme", db.Organization{Slug: "acme", Domain: func() *string { d := "https://app.acme.test/"; return &d }()}, "https://app.acme.test/trust"},
		{"base url", db.Organization{Slug: "acme"}, "https://isms.example/acme/trust"},
	}
	for _, c := range cases {
		org := c.org
		if got := trustDecisionLink("https://isms.example", &org, false); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
