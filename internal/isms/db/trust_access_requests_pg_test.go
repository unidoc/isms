package db

// Access requests and grants for restricted trust center items (#527). Run with:
//
//	ISMS_TEST_DATABASE_URL=... go test ./internal/isms/db/ -run TrustRequest
//
// Access log rows cannot be deleted, so nothing here cleans up: the test
// organization's cascade does, and every query is scoped to it. Request items are
// backdated by a plain UPDATE (that table has no trigger).

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type reqFx struct {
	t     *testing.T
	d     *DB
	org   int
	v     *TrustVisitor
	ctx   context.Context
	items []*TrustCenterItem
}

// newReqFx is an organization with a signed-in visitor and n restricted
// document items (pol-1 ...), each with the title "Policy <n>".
func newReqFx(t *testing.T, tag string, n int) *reqFx {
	t.Helper()
	d := testDB(t)
	f := &reqFx{t: t, d: d, ctx: context.Background(), org: trustTestOrg(t, d, tag)}
	f.v, _ = signIn(t, d, f.org, tag+"@example.test")
	for i := 1; i <= n; i++ {
		f.items = append(f.items, trustPublish(t, d, f.org, TrustKindDocument, fmt.Sprintf("pol-%d", i), TrustAccessRestricted))
	}
	return f
}

func (f *reqFx) in(i ...int) []TrustRequestItemInput {
	var out []TrustRequestItemInput
	for _, n := range i {
		out = append(out, TrustRequestItemInput{PublicID: f.items[n].PublicID, Title: fmt.Sprintf("Policy %d", n+1)})
	}
	return out
}

func (f *reqFx) request(visitor int64, items ...int) *TrustAccessRequestResult {
	f.t.Helper()
	res, err := f.d.CreateTrustAccessRequest(f.ctx, f.org, visitor, TrustReasonAuditor, "please", f.in(items...), "10.0.0.7")
	if err != nil {
		f.t.Fatalf("create request %v: %v", items, err)
	}
	return res
}

func (f *reqFx) decide(approve bool, exp *time.Time, ids ...int64) ([]TrustAccessRequestItem, error) {
	var ds []TrustRequestDecision
	for _, id := range ids {
		ds = append(ds, TrustRequestDecision{ItemID: id, Approve: approve, ExpiresAt: exp})
	}
	_, got, err := f.d.DecideTrustAccessItems(f.ctx, f.org, ds, "mgr@example.test", "10.0.0.9")
	return got, err
}

func (f *reqFx) count(q string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.d.pool.QueryRow(f.ctx, q, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *reqFx) logRows(action string) []TrustAccessEntry {
	f.t.Helper()
	rows, err := f.d.pool.Query(f.ctx, `
		SELECT COALESCE(actor, ''), item_kind, COALESCE(item_public_id::text, ''), item_ref, item_title, ip, COALESCE(visitor_id, 0)
		FROM trust_access_log WHERE organization_id = $1 AND action = $2 ORDER BY id`, f.org, action)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	var out []TrustAccessEntry
	for rows.Next() {
		e := TrustAccessEntry{Action: action}
		if err := rows.Scan(&e.Actor, &e.ItemKind, &e.ItemPublicID, &e.ItemRef, &e.ItemTitle, &e.IP, &e.VisitorID); err != nil {
			f.t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func (f *reqFx) itemStatus(id int64) (stored string) {
	f.t.Helper()
	if err := f.d.pool.QueryRow(f.ctx, `SELECT status FROM trust_access_request_items WHERE id = $1`, id).Scan(&stored); err != nil {
		f.t.Fatal(err)
	}
	return stored
}

// i. A request writes one `requested` row per item with the snapshot; each
// decision writes `approved`/`denied` with the actor and ip; the request reads
// partly_approved and only the approved item is a grant.
func TestTrustRequestCreateDecideAndLog(t *testing.T) {
	f := newReqFx(t, "rq-flow", 2)
	res := f.request(f.v.ID, 0, 1)
	if res.Status != TrustRequestCreated || res.Request == nil || len(res.Request.Items) != 2 || res.Request.Status != TrustRequestPending {
		t.Fatalf("result = %+v", res)
	}
	r := res.Request
	if r.Reason != TrustReasonAuditor || r.Message != "please" || r.VisitorID != f.v.ID || r.VisitorEmail != "rq-flow@example.test" {
		t.Errorf("request = %+v", r)
	}
	logged := f.logRows(TrustLogRequested)
	if len(logged) != 2 {
		t.Fatalf("requested rows = %d", len(logged))
	}
	for i, e := range logged {
		if e.ItemKind != "document" || e.ItemRef != fmt.Sprintf("pol-%d", i+1) || e.ItemTitle != fmt.Sprintf("Policy %d", i+1) ||
			e.ItemPublicID != f.items[i].PublicID || e.IP != "10.0.0.7" || e.VisitorID != f.v.ID || e.Actor != "" {
			t.Errorf("requested row %d = %+v", i, e)
		}
	}
	if g, err := f.d.ActiveTrustGrants(f.ctx, f.org, f.v.ID); err != nil || len(g) != 0 {
		t.Fatalf("grants before a decision = %v %v", g, err)
	}

	// e. approve one, deny the other, in one call.
	a, b := r.Items[0], r.Items[1]
	exp := time.Now().Add(48 * time.Hour)
	vid, got, err := f.d.DecideTrustAccessItems(f.ctx, f.org, []TrustRequestDecision{
		{ItemID: a.ID, Approve: true, ExpiresAt: &exp}, {ItemID: b.ID, Approve: false, ExpiresAt: &exp}}, "mgr@example.test", "10.0.0.9")
	if err != nil || vid != f.v.ID || len(got) != 2 {
		t.Fatalf("decide = %d %v %v", vid, got, err)
	}
	if f.itemStatus(a.ID) != TrustItemApproved || f.itemStatus(b.ID) != TrustItemDenied {
		t.Errorf("statuses = %s %s", f.itemStatus(a.ID), f.itemStatus(b.ID))
	}
	var bExp *time.Time
	if err := f.d.pool.QueryRow(f.ctx, `SELECT expires_at FROM trust_access_request_items WHERE id = $1`, b.ID).Scan(&bExp); err != nil || bExp != nil {
		t.Errorf("a denied item kept an end date: %v %v", bExp, err)
	}
	reqs, err := f.d.ListVisitorTrustAccessRequests(f.ctx, f.org, f.v.ID)
	if err != nil || len(reqs) != 1 || reqs[0].Status != TrustRequestPartlyApproved {
		t.Fatalf("list = %+v %v", reqs, err)
	}
	ri := reqs[0].Items
	if ri[0].Status != TrustItemApproved || ri[0].EffectiveStatus != TrustItemApproved || ri[0].DecidedBy == nil || *ri[0].DecidedBy != "mgr@example.test" ||
		ri[0].ExpiresAt == nil || ri[1].EffectiveStatus != TrustItemDenied {
		t.Errorf("items = %+v", ri)
	}
	grants, err := f.d.ActiveTrustGrants(f.ctx, f.org, f.v.ID)
	if err != nil || len(grants) != 1 || grants[*a.ItemID].RequestItemID != a.ID {
		t.Fatalf("grants = %v %v", grants, err)
	}
	ap, de := f.logRows(TrustLogApproved), f.logRows(TrustLogDenied)
	if len(ap) != 1 || len(de) != 1 || ap[0].Actor != "mgr@example.test" || ap[0].IP != "10.0.0.9" || ap[0].ItemTitle != "Policy 1" ||
		ap[0].ItemPublicID != f.items[0].PublicID || de[0].Actor != "mgr@example.test" || de[0].ItemRef != "pol-2" || ap[0].VisitorID != f.v.ID {
		t.Errorf("approved %+v denied %+v", ap, de)
	}
	// Another visitor holds nothing.
	other, _ := signIn(t, f.d, f.org, "rq-flow-other@example.test")
	if g, _ := f.d.ActiveTrustGrants(f.ctx, f.org, other.ID); len(g) != 0 {
		t.Errorf("another visitor's grants = %v", g)
	}
}

// c. A grant past its end date is not a grant, with no sweep run; the sweep then
// marks it and writes one `expired` row, once.
func TestTrustRequestExpiryIsReadTimeThenSwept(t *testing.T) {
	f := newReqFx(t, "rq-exp", 2)
	res := f.request(f.v.ID, 0, 1)
	a, b := res.Request.Items[0], res.Request.Items[1]
	exp := time.Now().Add(time.Hour)
	if _, err := f.decide(true, &exp, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.decide(true, nil, b.ID); err != nil { // no end date
		t.Fatal(err)
	}
	if g, _ := f.d.ActiveTrustGrants(f.ctx, f.org, f.v.ID); len(g) != 2 {
		t.Fatalf("grants = %v", g)
	}
	if _, err := f.d.pool.Exec(f.ctx, `UPDATE trust_access_request_items SET expires_at = now() - interval '1 minute' WHERE id = $1`, a.ID); err != nil {
		t.Fatal(err)
	}
	g, err := f.d.ActiveTrustGrants(f.ctx, f.org, f.v.ID)
	if err != nil || len(g) != 1 || g[*b.ItemID].RequestItemID != b.ID {
		t.Fatalf("grants after the end date = %v %v", g, err)
	}
	if f.itemStatus(a.ID) != TrustItemApproved {
		t.Fatalf("stored status = %s before any sweep", f.itemStatus(a.ID))
	}
	reqs, _ := f.d.ListVisitorTrustAccessRequests(f.ctx, f.org, f.v.ID)
	if reqs[0].Items[0].Status != TrustItemApproved || reqs[0].Items[0].EffectiveStatus != TrustItemExpired {
		t.Errorf("item = %+v", reqs[0].Items[0])
	}
	if len(f.logRows(TrustLogExpired)) != 0 {
		t.Fatal("an expired row before the sweep")
	}
	n, err := f.d.ExpireTrustGrants(f.ctx, f.org)
	if err != nil || n != 1 {
		t.Fatalf("sweep = %d %v", n, err)
	}
	if n, err := f.d.ExpireTrustGrants(f.ctx, f.org); err != nil || n != 0 {
		t.Fatalf("second sweep = %d %v", n, err)
	}
	if f.itemStatus(a.ID) != TrustItemExpired || f.itemStatus(b.ID) != TrustItemApproved {
		t.Errorf("statuses = %s %s", f.itemStatus(a.ID), f.itemStatus(b.ID))
	}
	rows := f.logRows(TrustLogExpired)
	if len(rows) != 1 || rows[0].Actor != "" || rows[0].ItemRef != "pol-1" || rows[0].ItemTitle != "Policy 1" || rows[0].VisitorID != f.v.ID ||
		rows[0].ItemPublicID != f.items[0].PublicID {
		t.Errorf("expired rows = %+v", rows)
	}
	var at *time.Time
	if err := f.d.pool.QueryRow(f.ctx, `SELECT expired_at FROM trust_access_request_items WHERE id = $1`, a.ID).Scan(&at); err != nil || at == nil {
		t.Errorf("expired_at = %v %v", at, err)
	}
	// The expired item cannot be revoked and an expired request reads so.
	if _, err := f.d.RevokeTrustGrant(f.ctx, f.org, a.ID, "mgr@example.test", ""); !errors.Is(err, ErrTrustGrantNotActive) {
		t.Errorf("revoke of an expired grant = %v", err)
	}
}

// d. Revoking ends the grant at once and writes a `revoked` row with the actor.
func TestTrustRequestRevoke(t *testing.T) {
	f := newReqFx(t, "rq-rev", 1)
	it := f.request(f.v.ID, 0).Request.Items[0]
	if _, err := f.d.RevokeTrustGrant(f.ctx, f.org, it.ID, "mgr@example.test", ""); !errors.Is(err, ErrTrustGrantNotActive) {
		t.Fatalf("revoking a pending item = %v", err)
	}
	if _, err := f.decide(true, nil, it.ID); err != nil {
		t.Fatal(err)
	}
	got, err := f.d.RevokeTrustGrant(f.ctx, f.org, it.ID, "boss@example.test", "10.0.0.3")
	if err != nil || got.Status != TrustItemRevoked || got.RevokedBy == nil || *got.RevokedBy != "boss@example.test" || got.RevokedAt == nil {
		t.Fatalf("revoke = %+v %v", got, err)
	}
	if g, _ := f.d.ActiveTrustGrants(f.ctx, f.org, f.v.ID); len(g) != 0 {
		t.Errorf("grants after a revoke = %v", g)
	}
	rows := f.logRows(TrustLogRevoked)
	if len(rows) != 1 || rows[0].Actor != "boss@example.test" || rows[0].IP != "10.0.0.3" || rows[0].ItemRef != "pol-1" {
		t.Errorf("revoked rows = %+v", rows)
	}
	if _, err := f.d.RevokeTrustGrant(f.ctx, f.org, it.ID, "boss@example.test", ""); !errors.Is(err, ErrTrustGrantNotActive) {
		t.Errorf("second revoke = %v", err)
	}
	if _, err := f.d.RevokeTrustGrant(f.ctx, f.org, 1<<40, "boss@example.test", ""); !errors.Is(err, ErrTrustRequestNotFound) {
		t.Errorf("revoke of an unknown id = %v", err)
	}
	reqs, _ := f.d.ListVisitorTrustAccessRequests(f.ctx, f.org, f.v.ID)
	if reqs[0].Status != TrustRequestRevoked {
		t.Errorf("request status = %s", reqs[0].Status)
	}
}

// f. At most five open requests; a pending or granted item is dropped from a new
// request; the index refuses a second pending row for one item.
func TestTrustRequestLimitsAndMerge(t *testing.T) {
	f := newReqFx(t, "rq-lim", 8)
	var first *TrustAccessRequestResult
	for i := 0; i < TrustRequestOpenLimit; i++ {
		res := f.request(f.v.ID, i)
		if res.Status != TrustRequestCreated {
			t.Fatalf("request %d = %s", i, res.Status)
		}
		if i == 0 {
			first = res
		}
	}
	_, err := f.d.CreateTrustAccessRequest(f.ctx, f.org, f.v.ID, TrustReasonOther, "", f.in(5), "")
	if !errors.Is(err, ErrTrustRequestLimit) {
		t.Fatalf("sixth request = %v, want ErrTrustRequestLimit", err)
	}
	if n := f.count(`SELECT count(*) FROM trust_access_requests WHERE organization_id = $1`, f.org); n != 5 {
		t.Fatalf("requests = %d", n)
	}
	// An item already pending merges, even at the limit; nothing is written.
	logs := f.count(`SELECT count(*) FROM trust_access_log WHERE organization_id = $1 AND action = 'requested'`, f.org)
	res := f.request(f.v.ID, 0)
	if res.Status != TrustRequestMerged || res.Request != nil || len(res.Skipped) != 1 || res.Skipped[0] != f.items[0].PublicID ||
		len(res.ExistingRequestIDs) != 1 || res.ExistingRequestIDs[0] != first.Request.ID {
		t.Fatalf("merge = %+v", res)
	}
	if f.count(`SELECT count(*) FROM trust_access_requests WHERE organization_id = $1`, f.org) != 5 ||
		f.count(`SELECT count(*) FROM trust_access_log WHERE organization_id = $1 AND action = 'requested'`, f.org) != logs {
		t.Error("a merge wrote something")
	}
	// A duplicate inside one call counts once.
	if _, err := f.d.CreateTrustAccessRequest(f.ctx, f.org, f.v.ID, TrustReasonOther, "", f.in(5, 5), ""); !errors.Is(err, ErrTrustRequestLimit) {
		t.Errorf("duplicate ids at the limit = %v", err)
	}
	// Approving one request frees a slot; its item is now "already granted".
	if _, err := f.decide(true, nil, first.Request.Items[0].ID); err != nil {
		t.Fatal(err)
	}
	if res := f.request(f.v.ID, 0); res.Status != TrustRequestAlreadyGranted || res.Request != nil || len(res.Skipped) != 1 {
		t.Fatalf("already granted = %+v", res)
	}
	// Mixed: a pending item is dropped, the new one makes a request.
	res = f.request(f.v.ID, 1, 5)
	if res.Status != TrustRequestCreated || len(res.Request.Items) != 1 || res.Request.Items[0].ItemPublicID != f.items[5].PublicID ||
		len(res.Skipped) != 1 || res.Skipped[0] != f.items[1].PublicID {
		t.Fatalf("mixed = %+v", res)
	}
	// The sixth open one is refused again.
	if _, err := f.d.CreateTrustAccessRequest(f.ctx, f.org, f.v.ID, TrustReasonOther, "", f.in(6), ""); !errors.Is(err, ErrTrustRequestLimit) {
		t.Errorf("request over the limit again = %v", err)
	}
	// The cap is per visitor.
	other, _ := signIn(t, f.d, f.org, "rq-lim-2@example.test")
	if res := f.request(other.ID, 6); res.Status != TrustRequestCreated {
		t.Errorf("another visitor = %+v", res)
	}
	// The index refuses a second pending row for one (visitor, item), under the code too.
	_, err = f.d.pool.Exec(f.ctx, `INSERT INTO trust_access_request_items (request_id, organization_id, visitor_id, item_id)
		VALUES ($1, $2, $3, $4)`, first.Request.ID, f.org, f.v.ID, f.items[1].ID)
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "23505" || pe.ConstraintName != "uq_trust_access_request_items_pending" {
		t.Errorf("second pending row = %v", err)
	}
}

// Everything that cannot be requested refuses the whole request and writes nothing.
func TestTrustRequestValidation(t *testing.T) {
	f := newReqFx(t, "rq-val", 2)
	gated := trustPublish(t, f.d, f.org, TrustKindDocument, "gated-1", TrustAccessGated)
	public := trustPublish(t, f.d, f.org, TrustKindDocument, "public-1", TrustAccessPublic)
	hidden := trustPublish(t, f.d, f.org, TrustKindDocument, "hidden-1", TrustAccessRestricted)
	if err := f.d.HideTrustCenterItem(f.ctx, f.org, hidden.ID, TrustHiddenRetired, "mgr@example.test"); err != nil {
		t.Fatal(err)
	}
	otherOrg := trustTestOrg(t, f.d, "rq-val-b")
	foreign := trustPublish(t, f.d, otherOrg, TrustKindDocument, "pol-1", TrustAccessRestricted)
	sub := trustPublish(t, f.d, f.org, TrustKindSubprocessor, "99", TrustAccessRestricted)
	in := func(ids ...string) []TrustRequestItemInput {
		var out []TrustRequestItemInput
		for _, id := range ids {
			out = append(out, TrustRequestItemInput{PublicID: id, Title: "T"})
		}
		return out
	}
	good := f.items[0].PublicID
	for name, ids := range map[string][]string{
		"gated": {gated.PublicID}, "public": {public.PublicID}, "hidden": {hidden.PublicID}, "another org": {foreign.PublicID},
		"subprocessor": {sub.PublicID}, "unknown": {"00000000-0000-4000-8000-000000000000"}, "not a uuid": {"nope"},
		"one bad among good": {good, gated.PublicID},
	} {
		if _, err := f.d.CreateTrustAccessRequest(f.ctx, f.org, f.v.ID, TrustReasonAuditor, "", in(ids...), ""); !errors.Is(err, ErrTrustRequestItemNotRequestable) {
			t.Errorf("%s: err = %v, want ErrTrustRequestItemNotRequestable", name, err)
		}
	}
	var many []string
	for i := 0; i < TrustRequestMaxItems+1; i++ {
		many = append(many, good)
	}
	for name, c := range map[string]struct {
		reason, msg string
		items       []TrustRequestItemInput
	}{
		"bad reason":     {"friend", "", in(good)},
		"empty reason":   {"", "", in(good)},
		"no items":       {TrustReasonOther, "", nil},
		"too many items": {TrustReasonOther, "", in(many...)},
		"long message":   {TrustReasonOther, strings.Repeat("x", TrustRequestMaxMessage+1), in(good)},
		"NUL message":    {TrustReasonOther, "a\x00b", in(good)},
	} {
		if _, err := f.d.CreateTrustAccessRequest(f.ctx, f.org, f.v.ID, c.reason, c.msg, c.items, ""); !errors.Is(err, ErrTrustCenterInvalid) {
			t.Errorf("%s: err = %v, want ErrTrustCenterInvalid", name, err)
		}
	}
	// A 2000-character message of multi-byte characters is fine.
	if _, err := f.d.CreateTrustAccessRequest(f.ctx, f.org, f.v.ID, TrustReasonOther, strings.Repeat("é", TrustRequestMaxMessage), in(good), ""); err != nil {
		t.Errorf("2000 characters: %v", err)
	}
	if _, err := f.d.CreateTrustAccessRequest(f.ctx, f.org, 1<<40, TrustReasonOther, "", in(f.items[1].PublicID), ""); !errors.Is(err, ErrTrustVisitorNotFound) {
		t.Errorf("unknown visitor = %v", err)
	}
	if n := f.count(`SELECT count(*) FROM trust_access_requests WHERE organization_id = $1`, f.org); n != 1 {
		t.Errorf("requests = %d, want only the 2000-character one", n)
	}
	// Another organization's visitor id is unknown here.
	v2, _ := signIn(t, f.d, otherOrg, "rq-val-v@example.test")
	if _, err := f.d.CreateTrustAccessRequest(f.ctx, f.org, v2.ID, TrustReasonOther, "", in(f.items[1].PublicID), ""); !errors.Is(err, ErrTrustVisitorNotFound) {
		t.Errorf("another org's visitor = %v", err)
	}
}

// g. An unpublished item orphans its request item: derived "unavailable", not
// counted toward the limit, cannot be approved, can be denied; publishing the
// same document again never revives an old grant.
func TestTrustRequestUnavailableItems(t *testing.T) {
	f := newReqFx(t, "rq-unav", 7)
	var reqs []*TrustAccessRequestResult
	for i := 0; i < TrustRequestOpenLimit; i++ {
		reqs = append(reqs, f.request(f.v.ID, i))
	}
	if _, err := f.d.CreateTrustAccessRequest(f.ctx, f.org, f.v.ID, TrustReasonOther, "", f.in(5), ""); !errors.Is(err, ErrTrustRequestLimit) {
		t.Fatalf("at the limit = %v", err)
	}
	// Item 0 is unpublished, item 1 is hidden, item 2 drops to gated.
	if err := f.d.UnpublishTrustCenterItem(f.ctx, f.org, f.items[0].ID, "mgr@example.test"); err != nil {
		t.Fatal(err)
	}
	if err := f.d.HideTrustCenterItem(f.ctx, f.org, f.items[1].ID, TrustHiddenRetired, "mgr@example.test"); err != nil {
		t.Fatal(err)
	}
	if err := f.d.SetTrustCenterItemAccessLevel(f.ctx, f.org, f.items[2].ID, TrustAccessGated, "mgr@example.test"); err != nil {
		t.Fatal(err)
	}
	list, err := f.d.ListVisitorTrustAccessRequests(f.ctx, f.org, f.v.ID)
	if err != nil || len(list) != 5 {
		t.Fatalf("list = %d %v", len(list), err)
	}
	byRef := map[string]TrustAccessRequestItem{}
	for _, r := range list {
		for _, it := range r.Items {
			byRef[it.Ref] = it
		}
	}
	if it := byRef["pol-1"]; it.ItemID != nil || it.ItemPublicID != "" || it.Status != TrustItemPending || it.EffectiveStatus != TrustItemUnavailable || it.Title != "Policy 1" {
		t.Errorf("unpublished item = %+v", it)
	}
	for _, ref := range []string{"pol-2", "pol-3"} {
		if byRef[ref].EffectiveStatus != TrustItemUnavailable {
			t.Errorf("%s = %+v", ref, byRef[ref])
		}
	}
	if byRef["pol-4"].EffectiveStatus != TrustItemPending {
		t.Errorf("pol-4 = %+v", byRef["pol-4"])
	}
	for _, r := range list {
		if r.ID == reqs[0].Request.ID && r.Status != TrustRequestUnavailable {
			t.Errorf("request status = %s", r.Status)
		}
	}
	// Three of the five are no longer open: three more fit.
	for _, i := range []int{5, 6} {
		if res := f.request(f.v.ID, i); res.Status != TrustRequestCreated {
			t.Errorf("request %d after unavailable ones = %+v", i, res)
		}
	}
	open, err := f.d.ListTrustAccessRequests(f.ctx, f.org, TrustAccessRequestFilter{VisitorID: f.v.ID, OpenOnly: true})
	if err != nil || len(open) != 4 {
		t.Errorf("open requests = %d %v, want 4 (pol-4, pol-5, pol-6, pol-7)", len(open), err)
	}
	// Approve refuses an unavailable item and writes nothing; deny closes it.
	for _, r := range reqs[:3] {
		it := r.Request.Items[0]
		if _, err := f.decide(true, nil, it.ID); !errors.Is(err, ErrTrustRequestItemUnavailable) {
			t.Errorf("approve of %s = %v", it.Ref, err)
		}
		if f.itemStatus(it.ID) != TrustItemPending {
			t.Errorf("a refused approval changed %s", it.Ref)
		}
	}
	if got, err := f.decide(false, nil, reqs[0].Request.Items[0].ID); err != nil || len(got) != 1 || got[0].Status != TrustItemDenied {
		t.Errorf("deny of an unavailable item = %v %v", got, err)
	}

	// Republishing: a grant for the old item never applies to the new one.
	f2 := newReqFx(t, "rq-unav2", 1)
	it := f2.request(f2.v.ID, 0).Request.Items[0]
	if _, err := f2.decide(true, nil, it.ID); err != nil {
		t.Fatal(err)
	}
	if err := f2.d.UnpublishTrustCenterItem(f2.ctx, f2.org, f2.items[0].ID, "mgr@example.test"); err != nil {
		t.Fatal(err)
	}
	if g, _ := f2.d.ActiveTrustGrants(f2.ctx, f2.org, f2.v.ID); len(g) != 0 {
		t.Errorf("grants after an unpublish = %v", g)
	}
	again := trustPublish(t, f2.d, f2.org, TrustKindDocument, "pol-1", TrustAccessRestricted)
	g, _ := f2.d.ActiveTrustGrants(f2.ctx, f2.org, f2.v.ID)
	if _, ok := g[again.ID]; ok || len(g) != 0 {
		t.Errorf("the republished item inherits a grant: %v", g)
	}
	// And the visitor can ask again for the new item.
	res, err := f2.d.CreateTrustAccessRequest(f2.ctx, f2.org, f2.v.ID, TrustReasonOther, "", []TrustRequestItemInput{{PublicID: again.PublicID, Title: "P"}}, "")
	if err != nil || res.Status != TrustRequestCreated {
		t.Errorf("asking for the republished item = %+v %v", res, err)
	}
}

// Decisions are all or nothing, on one request, with a sane end date.
func TestTrustRequestDecideRules(t *testing.T) {
	f := newReqFx(t, "rq-dec", 3)
	r1 := f.request(f.v.ID, 0, 1).Request
	r2 := f.request(f.v.ID, 2).Request
	a, b := r1.Items[0], r1.Items[1]
	if _, err := f.decide(true, nil, a.ID, r2.Items[0].ID); err == nil || errors.Is(err, ErrTrustRequestNotFound) {
		t.Errorf("decisions on two requests = %v", err)
	}
	past := time.Now().Add(-time.Minute)
	if _, err := f.decide(true, &past, a.ID); !errors.Is(err, ErrTrustCenterInvalid) {
		t.Errorf("end date in the past = %v", err)
	}
	if _, _, err := f.d.DecideTrustAccessItems(f.ctx, f.org, nil, "mgr@example.test", ""); !errors.Is(err, ErrTrustCenterInvalid) {
		t.Errorf("no decisions = %v", err)
	}
	if _, _, err := f.d.DecideTrustAccessItems(f.ctx, f.org, []TrustRequestDecision{{ItemID: a.ID, Approve: true}, {ItemID: a.ID}}, "mgr@example.test", ""); !errors.Is(err, ErrTrustCenterInvalid) {
		t.Errorf("the same item twice = %v", err)
	}
	if _, err := f.decide(true, nil, 1<<40); !errors.Is(err, ErrTrustRequestNotFound) {
		t.Errorf("unknown item = %v", err)
	}
	// Another organization's request item is not found here.
	if _, _, err := f.d.DecideTrustAccessItems(f.ctx, f.org+1000000, []TrustRequestDecision{{ItemID: a.ID, Approve: true}}, "mgr@example.test", ""); !errors.Is(err, ErrTrustRequestNotFound) {
		t.Errorf("another organization = %v", err)
	}
	if _, err := f.decide(false, nil, b.ID); err != nil {
		t.Fatal(err)
	}
	// One decided item among two: nothing of the batch is written.
	if _, err := f.decide(true, nil, a.ID, b.ID); !errors.Is(err, ErrTrustRequestItemNotPending) {
		t.Fatalf("deciding a decided item = %v", err)
	}
	if f.itemStatus(a.ID) != TrustItemPending || f.itemStatus(b.ID) != TrustItemDenied {
		t.Errorf("a refused batch wrote: %s %s", f.itemStatus(a.ID), f.itemStatus(b.ID))
	}
	if n := len(f.logRows(TrustLogApproved)); n != 0 {
		t.Errorf("approved rows after a refused batch = %d", n)
	}
	if _, err := f.decide(true, nil, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.decide(false, nil, a.ID); !errors.Is(err, ErrTrustRequestItemNotPending) {
		t.Errorf("deciding twice = %v", err)
	}
}

// Request status from the items' effective statuses; precedence documented on
// DeriveTrustRequestStatus. No database needed.
func TestDeriveTrustRequestStatus(t *testing.T) {
	mk := func(s ...string) []TrustAccessRequestItem {
		var out []TrustAccessRequestItem
		for _, e := range s {
			out = append(out, TrustAccessRequestItem{EffectiveStatus: e})
		}
		return out
	}
	P, A, D, R, E, U := TrustItemPending, TrustItemApproved, TrustItemDenied, TrustItemRevoked, TrustItemExpired, TrustItemUnavailable
	for _, c := range []struct {
		items []string
		want  string
	}{
		{[]string{P}, TrustRequestPending},
		{[]string{P, A}, TrustRequestPending},
		{[]string{P, D}, TrustRequestPending},
		{[]string{P, U}, TrustRequestPending},
		{[]string{A}, TrustRequestApproved},
		{[]string{A, A}, TrustRequestApproved},
		{[]string{A, D}, TrustRequestPartlyApproved},
		{[]string{A, R}, TrustRequestPartlyApproved},
		{[]string{A, E}, TrustRequestPartlyApproved},
		{[]string{A, U}, TrustRequestPartlyApproved},
		{[]string{D}, TrustRequestDenied},
		{[]string{D, D}, TrustRequestDenied},
		{[]string{R}, TrustRequestRevoked},
		{[]string{R, D}, TrustRequestRevoked},
		{[]string{R, E}, TrustRequestRevoked},
		{[]string{E}, TrustRequestExpired},
		{[]string{E, D}, TrustRequestExpired},
		{[]string{U}, TrustRequestUnavailable},
		{[]string{U, U}, TrustRequestUnavailable},
		{[]string{U, D}, TrustRequestDenied},
		{[]string{U, E}, TrustRequestExpired},
		{nil, TrustRequestUnavailable},
	} {
		if got := DeriveTrustRequestStatus(mk(c.items...)); got != c.want {
			t.Errorf("%v = %s, want %s", c.items, got, c.want)
		}
	}
}

// h. Erasing a visitor removes their requests and items; the log rows stay.
func TestTrustRequestErasureCascades(t *testing.T) {
	f := newReqFx(t, "rq-erase", 2)
	f.request(f.v.ID, 0)
	res := f.request(f.v.ID, 1)
	if _, err := f.decide(true, nil, res.Request.Items[0].ID); err != nil {
		t.Fatal(err)
	}
	other, _ := signIn(t, f.d, f.org, "rq-erase-2@example.test")
	f.request(other.ID, 0)
	if err := f.d.EraseTrustVisitor(f.ctx, f.org, f.v.ID, "mgr@example.test"); err != nil {
		t.Fatalf("erase with requests present: %v", err)
	}
	if n := f.count(`SELECT count(*) FROM trust_access_requests WHERE organization_id = $1 AND visitor_id = $2`, f.org, f.v.ID); n != 0 {
		t.Errorf("requests left = %d", n)
	}
	if n := f.count(`SELECT count(*) FROM trust_access_request_items WHERE organization_id = $1 AND visitor_id = $2`, f.org, f.v.ID); n != 0 {
		t.Errorf("request items left = %d", n)
	}
	if n := f.count(`SELECT count(*) FROM trust_access_requests WHERE organization_id = $1 AND visitor_id = $2`, f.org, other.ID); n != 1 {
		t.Errorf("another visitor's requests = %d", n)
	}
	if n := len(f.logRows(TrustLogRequested)); n != 3 {
		t.Errorf("requested log rows = %d, want the log kept", n)
	}
}

// h. A decision racing an erasure neither deadlocks nor writes: it waits for the
// visitor lock the erasure holds, then finds the visitor gone. The lock is held
// by hand (what the erasure does), so there is no reliance on deadlock detection.
func TestTrustRequestDecideWaitsForAnErasure(t *testing.T) {
	f := newReqFx(t, "rq-race", 1)
	it := f.request(f.v.ID, 0).Request.Items[0]
	tx, err := f.d.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	var id int64
	if err := tx.QueryRow(f.ctx, `SELECT id FROM trust_visitors WHERE organization_id = $1 AND id = $2 FOR UPDATE`, f.org, f.v.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := f.decide(true, nil, it.ID)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the decision did not wait for the visitor lock: %v", err)
	case <-time.After(400 * time.Millisecond):
	}
	if _, err := tx.Exec(f.ctx, `DELETE FROM trust_visitors WHERE organization_id = $1 AND id = $2`, f.org, f.v.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrTrustVisitorNotFound) {
			t.Errorf("decision after the erasure = %v, want ErrTrustVisitorNotFound", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the decision never finished")
	}
	if n := len(f.logRows(TrustLogApproved)); n != 0 {
		t.Errorf("approved rows = %d after an erased visitor", n)
	}
}

// Requests from many goroutines at the cap never exceed it (the visitor lock
// serialises them).
func TestTrustRequestLimitHoldsInParallel(t *testing.T) {
	f := newReqFx(t, "rq-par", 9)
	var wg sync.WaitGroup
	var mu sync.Mutex
	created, refused := 0, 0
	for i := 0; i < 9; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := f.d.CreateTrustAccessRequest(f.ctx, f.org, f.v.ID, TrustReasonOther, "", f.in(i), "")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				created++
			case errors.Is(err, ErrTrustRequestLimit):
				refused++
			default:
				t.Errorf("request %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	if created != TrustRequestOpenLimit || refused != 9-TrustRequestOpenLimit {
		t.Errorf("created %d refused %d", created, refused)
	}
}

// A request outlives nothing it should not: deleting the organization removes it.
func TestTrustRequestTablesFollowTheOrganization(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	org := trustTestOrg(t, d, "rq-org")
	v, _ := signIn(t, d, org, "rq-org@example.test")
	it := trustPublish(t, d, org, TrustKindDocument, "pol-1", TrustAccessRestricted)
	if _, err := d.CreateTrustAccessRequest(ctx, org, v.ID, TrustReasonOther, "", []TrustRequestItemInput{{PublicID: it.PublicID, Title: "P"}}, ""); err != nil {
		t.Fatal(err)
	}
	// The access log keeps its rows past an organization delete only through the
	// cascade, so delete the organization and look at the request tables.
	if _, err := d.pool.Exec(ctx, `DELETE FROM organizations WHERE id = $1`, org); err != nil {
		t.Fatal(err)
	}
	for _, tbl := range []string{"trust_access_requests", "trust_access_request_items", "trust_access_request_drafts"} {
		var n int
		if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM `+tbl+` WHERE organization_id = $1`, org).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s rows = %d %v", tbl, n, err)
		}
	}
}

func (f *reqFx) draft(items ...string) *TrustAccessDraft {
	return &TrustAccessDraft{Name: "Neo", Company: "Newbie Co", Reason: TrustReasonAuditor, Message: "hi", ItemPublicIDs: items}
}

func (f *reqFx) drafts(email string) int {
	return f.count(`SELECT count(*) FROM trust_access_request_drafts WHERE organization_id = $1 AND email = $2`, f.org, email)
}

// A draft lives exactly as long as its link: a refused link stores none, an
// invalid draft stores no link, the link prune and an erasure (which deletes
// links by address) take it along.
func TestTrustRequestDraftFollowsItsLink(t *testing.T) {
	f := newReqFx(t, "rq-draft", 1)
	pid := f.items[0].PublicID
	caps := TrustLinkCaps{PerEmail: 1, EmailWindow: time.Hour}

	h1 := visitorHash(t)
	created, _, err := f.d.CreateTrustVisitorLinkCappedWithDraft(f.ctx, f.org, "Draft@Example.test", h1, linkTTL, caps, f.draft(pid, strings.ToUpper(pid)))
	if err != nil || !created {
		t.Fatalf("create = %v %v", created, err)
	}
	if f.drafts("draft@example.test") != 1 {
		t.Fatal("no draft stored with the link")
	}
	dr, err := f.d.PeekTrustVisitorLinkDraft(f.ctx, f.org, h1)
	if err != nil || dr == nil || dr.Name != "Neo" || len(dr.ItemPublicIDs) != 1 || dr.ItemPublicIDs[0] != pid {
		t.Fatalf("peek = %+v %v", dr, err)
	}
	if dr, _ := f.d.PeekTrustVisitorLinkDraft(f.ctx, f.org, visitorHash(t)); dr != nil {
		t.Error("peek of an unknown link returned a draft")
	}

	// A cap refuses the second link: no draft.
	created, reason, err := f.d.CreateTrustVisitorLinkCappedWithDraft(f.ctx, f.org, "draft@example.test", visitorHash(t), linkTTL, caps, f.draft(pid))
	if err != nil || created || reason != TrustLinkCapEmail {
		t.Fatalf("capped = %v %q %v", created, reason, err)
	}
	if f.drafts("draft@example.test") != 1 {
		t.Error("a refused link stored a draft")
	}
	// An invalid draft stores neither.
	for name, bad := range map[string]*TrustAccessDraft{
		"reason":       {Name: "N", Company: "C", Reason: "friend", ItemPublicIDs: []string{pid}},
		"no name":      {Company: "C", Reason: TrustReasonOther, ItemPublicIDs: []string{pid}},
		"no items":     {Name: "N", Company: "C", Reason: TrustReasonOther},
		"21 items":     {Name: "N", Company: "C", Reason: TrustReasonOther, ItemPublicIDs: manyUUIDs(21)},
		"not a uuid":   {Name: "N", Company: "C", Reason: TrustReasonOther, ItemPublicIDs: []string{"x"}},
		"long message": {Name: "N", Company: "C", Reason: TrustReasonOther, Message: strings.Repeat("m", 2001), ItemPublicIDs: []string{pid}},
	} {
		h := visitorHash(t)
		if _, _, err := f.d.CreateTrustVisitorLinkCappedWithDraft(f.ctx, f.org, "bad@example.test", h, linkTTL, TrustLinkCaps{}, bad); !errors.Is(err, ErrTrustCenterInvalid) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if f.count(`SELECT count(*) FROM trust_visitor_links WHERE organization_id = $1 AND email = 'bad@example.test'`, f.org) != 0 {
		t.Error("an invalid draft left a link")
	}
	// A draft cannot reference a link twice.
	if _, err := f.d.pool.Exec(f.ctx, `INSERT INTO trust_access_request_drafts (organization_id, link_id, email, reason, item_public_ids)
		SELECT organization_id, id, email, 'other', ARRAY[gen_random_uuid()] FROM trust_visitor_links WHERE token_hash = $1`, h1); err == nil {
		t.Error("two drafts for one link")
	}

	// The link goes (the prune deletes it by id like this; the cascade is under
	// test, and the shared database's other rows are not touched).
	if _, err := f.d.pool.Exec(f.ctx, `DELETE FROM trust_visitor_links WHERE token_hash = $1`, h1); err != nil {
		t.Fatal(err)
	}
	if f.drafts("draft@example.test") != 0 {
		t.Error("deleting the link left its draft")
	}

	// Erasure deletes the visitor's links by address; their drafts go too.
	v, _ := signIn(t, f.d, f.org, "draft-erase@example.test")
	if created, _, err := f.d.CreateTrustVisitorLinkCappedWithDraft(f.ctx, f.org, "draft-erase@example.test", visitorHash(t), linkTTL, TrustLinkCaps{}, f.draft(pid)); err != nil || !created {
		t.Fatalf("create = %v %v", created, err)
	}
	if f.drafts("draft-erase@example.test") != 1 {
		t.Fatal("no draft")
	}
	if err := f.d.EraseTrustVisitor(f.ctx, f.org, v.ID, "mgr@example.test"); err != nil {
		t.Fatal(err)
	}
	if f.drafts("draft-erase@example.test") != 0 {
		t.Error("an erasure left the draft of the visitor's link")
	}
}

func manyUUIDs(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
	}
	return out
}

// A redeem that is refused (blocked visitor) rolls the draft back with the link.
func TestTrustRequestDraftSurvivesARefusedRedeem(t *testing.T) {
	f := newReqFx(t, "rq-draft2", 1)
	if _, err := f.d.SetTrustVisitorBlocked(f.ctx, f.org, f.v.ID, true, "mgr@example.test", ""); err != nil {
		t.Fatal(err)
	}
	h := visitorHash(t)
	if created, _, err := f.d.CreateTrustVisitorLinkCappedWithDraft(f.ctx, f.org, f.v.Email, h, linkTTL, TrustLinkCaps{}, f.draft(f.items[0].PublicID)); err != nil || !created {
		t.Fatal(created, err)
	}
	servable := map[string]string{f.items[0].PublicID: "Policy 1"}
	if _, _, err := f.d.RedeemTrustVisitorLinkWithDraft(f.ctx, f.org, h, "", "", visitorHash(t), sessionTTL, "10.0.0.1", servable); !errors.Is(err, ErrTrustVisitorBlocked) {
		t.Fatalf("redeem = %v", err)
	}
	if f.drafts(f.v.Email) != 1 {
		t.Error("a refused redeem removed the draft")
	}
	if dr, _ := f.d.PeekTrustVisitorLinkDraft(f.ctx, f.org, h); dr == nil {
		t.Error("the link was consumed by a refused redeem")
	}
	if n := f.count(`SELECT count(*) FROM trust_access_requests WHERE organization_id = $1`, f.org); n != 0 {
		t.Errorf("requests = %d", n)
	}
}

// The sweep the manager cron runs per organization marks only that
// organization's grants.
func TestTrustRequestExpireTrustGrantsIsPerOrganization(t *testing.T) {
	a := newReqFx(t, "rq-expa", 1)
	b := newReqFx(t, "rq-expb", 1)
	for _, f := range []*reqFx{a, b} {
		it := f.request(f.v.ID, 0).Request.Items[0]
		if _, err := f.decide(true, nil, it.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.d.pool.Exec(f.ctx, `UPDATE trust_access_request_items SET expires_at = now() - interval '1 minute' WHERE id = $1`, it.ID); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := a.d.ExpireTrustGrants(a.ctx, a.org); err != nil || n != 1 {
		t.Fatalf("sweep of the first organization = %d %v", n, err)
	}
	if got := b.count(`SELECT count(*) FROM trust_access_request_items WHERE organization_id = $1 AND status = 'approved'`, b.org); got != 1 {
		t.Errorf("the other organization's grant was marked: approved items = %d", got)
	}
	if len(b.logRows(TrustLogExpired)) != 0 || len(a.logRows(TrustLogExpired)) != 1 {
		t.Errorf("expired rows: first %d, other %d", len(a.logRows(TrustLogExpired)), len(b.logRows(TrustLogExpired)))
	}
	if n, err := b.d.ExpireTrustGrants(b.ctx, b.org); err != nil || n != 1 {
		t.Errorf("sweep of the other organization = %d %v", n, err)
	}
}

// A decision and a level change on one item, in either order, never leave an
// approved grant on an item that is not restricted. The level change is held at
// the point after it locked the item row (what SetTrustCenterItemAccessLevel
// does), so the decision must wait for it and then see the new level.
func TestTrustRequestDecideWaitsForALevelChange(t *testing.T) {
	f := newReqFx(t, "rq-race2", 1)
	it := f.request(f.v.ID, 0).Request.Items[0]
	tx, err := f.d.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	if _, err := tx.Exec(f.ctx, `SELECT 1 FROM trust_center_items WHERE id = $1 FOR UPDATE`, f.items[0].ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := f.decide(true, nil, it.ID)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the decision did not wait for the level change that holds the item: %v", err)
	case <-time.After(400 * time.Millisecond):
	}
	if _, err := tx.Exec(f.ctx, `UPDATE trust_center_items SET access_level = 'gated' WHERE id = $1`, f.items[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrTrustRequestItemUnavailable) {
			t.Errorf("decision after the level change = %v, want ErrTrustRequestItemUnavailable", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the decision never finished")
	}
	if f.itemStatus(it.ID) != TrustItemPending || len(f.logRows(TrustLogApproved)) != 0 {
		t.Error("a refused approval wrote something")
	}

	// The other order: the approval commits first, the level change then ends it.
	g := newReqFx(t, "rq-race3", 1)
	it2 := g.request(g.v.ID, 0).Request.Items[0]
	if _, err := g.decide(true, nil, it2.ID); err != nil {
		t.Fatal(err)
	}
	if err := g.d.SetTrustCenterItemAccessLevel(g.ctx, g.org, g.items[0].ID, TrustAccessGated, "mgr@example.test"); err != nil {
		t.Fatal(err)
	}
	if g.itemStatus(it2.ID) != TrustItemRevoked || len(g.logRows(TrustLogRevoked)) != 1 {
		t.Errorf("the grant approved just before the level change: %s, %d revoked rows", g.itemStatus(it2.ID), len(g.logRows(TrustLogRevoked)))
	}
}

// An approved item whose trust item was unpublished is no grant: it reads
// unavailable and cannot be revoked. A hidden one is a temporary state and keeps
// reading approved.
func TestTrustRequestApprovedOrphanReadsUnavailable(t *testing.T) {
	f := newReqFx(t, "rq-orph", 2)
	res := f.request(f.v.ID, 0, 1)
	a, b := res.Request.Items[0], res.Request.Items[1]
	if _, err := f.decide(true, nil, a.ID, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.d.UnpublishTrustCenterItem(f.ctx, f.org, f.items[0].ID, "mgr@example.test"); err != nil {
		t.Fatal(err)
	}
	if err := f.d.HideTrustCenterItem(f.ctx, f.org, f.items[1].ID, TrustHiddenRetired, "mgr@example.test"); err != nil {
		t.Fatal(err)
	}
	reqs, err := f.d.ListVisitorTrustAccessRequests(f.ctx, f.org, f.v.ID)
	if err != nil || len(reqs) != 1 {
		t.Fatal(reqs, err)
	}
	if it := reqs[0].Items[0]; it.Status != TrustItemApproved || it.EffectiveStatus != TrustItemUnavailable {
		t.Errorf("unpublished approved item = %s / %s", it.Status, it.EffectiveStatus)
	}
	if it := reqs[0].Items[1]; it.EffectiveStatus != TrustItemApproved {
		t.Errorf("hidden approved item = %s, want approved", it.EffectiveStatus)
	}
	if reqs[0].Status != TrustRequestApproved && reqs[0].Status != TrustRequestPartlyApproved {
		t.Errorf("request status = %s", reqs[0].Status)
	}
	if _, err := f.d.RevokeTrustGrant(f.ctx, f.org, a.ID, "mgr@example.test", ""); !errors.Is(err, ErrTrustGrantNotActive) {
		t.Errorf("revoking an orphaned grant = %v, want ErrTrustGrantNotActive", err)
	}
	if _, err := f.d.RevokeTrustGrant(f.ctx, f.org, b.ID, "mgr@example.test", ""); err != nil {
		t.Errorf("revoking a hidden item's grant: %v", err)
	}
}

// A name or company with a control character is refused at the sign-in too, not
// stored or turned into a 500.
func TestTrustRequestRedeemRefusesControlCharacters(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	org := trustTestOrg(t, d, "rq-ctl")
	for _, bad := range []string{"N\x00x", "N\x1fx", "N\tx", "N\nx"} {
		h := visitorHash(t)
		if err := d.CreateTrustVisitorLink(ctx, org, "ctl@example.test", h, linkTTL); err != nil {
			t.Fatal(err)
		}
		if _, err := d.RedeemTrustVisitorLink(ctx, org, h, bad, "Co", visitorHash(t), sessionTTL, ""); !errors.Is(err, ErrTrustCenterInvalid) {
			t.Errorf("name %q: err = %v, want ErrTrustCenterInvalid", bad, err)
		}
		if _, err := d.RedeemTrustVisitorLink(ctx, org, h, "Name", bad, visitorHash(t), sessionTTL, ""); !errors.Is(err, ErrTrustCenterInvalid) {
			t.Errorf("company %q: err = %v, want ErrTrustCenterInvalid", bad, err)
		}
	}
}

// The context of a cancelled request cannot be told apart from "not an agent" by
// a lookup that swallows errors; the error-returning one reports it.
func TestIsUserAgentErrReportsFailures(t *testing.T) {
	d := testDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.IsUserAgentErr(ctx, "nobody@example.test"); err == nil {
		t.Error("a cancelled context was not an error")
	}
	if isAgent, err := d.IsUserAgentErr(context.Background(), "nobody-at-all@example.test"); err != nil || isAgent {
		t.Errorf("unknown user = %v %v", isAgent, err)
	}
}
