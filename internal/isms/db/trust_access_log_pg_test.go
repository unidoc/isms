package db

// Access log of the trust center (#526): the append-only table, its trigger and
// the write points inside the visitor transactions. Run with:
//
//	ISMS_TEST_DATABASE_URL=... go test ./internal/isms/db/ -run TrustAccessLog
//
// Young log rows cannot be deleted, so these tests never clean them up: the
// organization's cascade does. Rows are backdated by INSERT only, and every
// assertion is on the test's own organization.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// accessLogRow inserts a bare log row for the visitor, optionally backdated
// (an interval such as "4 years", "" for now), and returns its id.
func accessLogRow(t *testing.T, d *DB, orgID int, visitorID int64, action, age string) int64 {
	t.Helper()
	q := `INSERT INTO trust_access_log (organization_id, visitor_id, action, item_title, ip, created_at)
	      VALUES ($1, $2, $3, 'Title', '10.0.0.1', now()` + ifAge(age) + `) RETURNING id`
	var id int64
	if err := d.pool.QueryRow(context.Background(), q, orgID, visitorID, action).Scan(&id); err != nil {
		t.Fatalf("insert log row: %v", err)
	}
	return id
}

func ifAge(age string) string {
	if age == "" {
		return ""
	}
	return " - interval '" + age + "'"
}

func accessLogRows(t *testing.T, d *DB, orgID int, action string) int {
	t.Helper()
	var n int
	if err := d.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM trust_access_log WHERE organization_id = $1 AND action = $2`, orgID, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func wantRefused(t *testing.T, what string, err error) {
	t.Helper()
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "42501" || !strings.Contains(pe.Message, "append-only") {
		t.Errorf("%s: err = %v, want an append-only refusal (42501)", what, err)
	}
}

func TestTrustAccessLogTriggerIsAppendOnly(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	orgID := trustTestOrg(t, d, "alog-trg")
	var vid int64
	if err := d.pool.QueryRow(ctx, `INSERT INTO trust_visitors (organization_id, email) VALUES ($1, 'trg@example.test') RETURNING id`, orgID).Scan(&vid); err != nil {
		t.Fatal(err)
	}
	id := accessLogRow(t, d, orgID, vid, TrustLogViewed, "")

	for _, set := range []string{"action = 'downloaded'", "created_at = created_at - interval '5 years'", "item_title = 'Other'",
		"visitor_id = NULL", "organization_id = organization_id + 1", "actor = 'x'"} {
		_, err := d.pool.Exec(ctx, `UPDATE trust_access_log SET `+set+` WHERE id = $1`, id)
		wantRefused(t, "UPDATE "+set, err)
	}
	// ip may only be blanked, and only to ''.
	_, err := d.pool.Exec(ctx, `UPDATE trust_access_log SET ip = '10.9.9.9' WHERE id = $1`, id)
	wantRefused(t, "UPDATE ip to a value", err)
	_, err = d.pool.Exec(ctx, `UPDATE trust_access_log SET ip = '', item_title = 'Other' WHERE id = $1`, id)
	wantRefused(t, "UPDATE ip and a title together", err)
	if _, err := d.pool.Exec(ctx, `UPDATE trust_access_log SET ip = '' WHERE id = $1`, id); err != nil {
		t.Errorf("blanking the ip: %v", err)
	}
	var ip, title string
	if err := d.pool.QueryRow(ctx, `SELECT ip, item_title FROM trust_access_log WHERE id = $1`, id).Scan(&ip, &title); err != nil || ip != "" || title != "Title" {
		t.Errorf("after blanking: ip %q title %q err %v", ip, title, err)
	}

	// A fresh row cannot be deleted.
	_, err = d.pool.Exec(ctx, `DELETE FROM trust_access_log WHERE id = $1`, id)
	wantRefused(t, "DELETE of a fresh row", err)
}

func TestTrustAccessLogTriggerDeleteFollowsTheRetention(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	orgID := trustTestOrg(t, d, "alog-ret")
	var vid int64
	if err := d.pool.QueryRow(ctx, `INSERT INTO trust_visitors (organization_id, email) VALUES ($1, 'ret@example.test') RETURNING id`, orgID).Scan(&vid); err != nil {
		t.Fatal(err)
	}
	// No settings row: 3 years. Sanity-check the function itself too.
	var def bool
	if err := d.pool.QueryRow(ctx, `SELECT trust_access_log_cutoff($1) BETWEEN now() - interval '3 years 1 day' AND now() - interval '2 years 364 days'`, orgID).Scan(&def); err != nil || !def {
		t.Fatalf("default cutoff is not 3 years: %v %v", def, err)
	}
	old := accessLogRow(t, d, orgID, vid, TrustLogViewed, "4 years")
	young := accessLogRow(t, d, orgID, vid, TrustLogViewed, "2 years")

	// Retention 5 years: the 4-year-old row is inside it.
	if _, err := d.pool.Exec(ctx, `INSERT INTO trust_center_settings (organization_id, access_log_retention_years) VALUES ($1, 5)
		ON CONFLICT (organization_id) DO UPDATE SET access_log_retention_years = 5`, orgID); err != nil {
		t.Fatal(err)
	}
	_, err := d.pool.Exec(ctx, `DELETE FROM trust_access_log WHERE id = $1`, old)
	wantRefused(t, "DELETE of a 4-year-old row with retention 5", err)

	// Back to the default: now it is past the retention, the 2-year-old one is not.
	if _, err := d.pool.Exec(ctx, `UPDATE trust_center_settings SET access_log_retention_years = 3 WHERE organization_id = $1`, orgID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `DELETE FROM trust_access_log WHERE id = $1`, old); err != nil {
		t.Errorf("DELETE of a 4-year-old row with retention 3: %v", err)
	}
	_, err = d.pool.Exec(ctx, `DELETE FROM trust_access_log WHERE id = $1`, young)
	wantRefused(t, "DELETE of a 2-year-old row with retention 3", err)

	// The retention is bounded.
	if _, err := d.pool.Exec(ctx, `UPDATE trust_center_settings SET access_log_retention_years = 0 WHERE organization_id = $1`, orgID); err == nil {
		t.Error("retention 0 accepted")
	}
	if _, err := d.pool.Exec(ctx, `UPDATE trust_center_settings SET access_log_retention_years = 11 WHERE organization_id = $1`, orgID); err == nil {
		t.Error("retention 11 accepted")
	}
}

// Deleting an organization cascades into its log rows, trigger or not.
func TestTrustAccessLogOrganizationDeleteCascades(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	orgID := trustTestOrg(t, d, "alog-casc")
	var vid int64
	if err := d.pool.QueryRow(ctx, `INSERT INTO trust_visitors (organization_id, email) VALUES ($1, 'casc@example.test') RETURNING id`, orgID).Scan(&vid); err != nil {
		t.Fatal(err)
	}
	accessLogRow(t, d, orgID, vid, TrustLogViewed, "")
	accessLogRow(t, d, orgID, vid, TrustLogSignedIn, "10 years")
	if _, err := d.pool.Exec(ctx, `DELETE FROM organizations WHERE id = $1`, orgID); err != nil {
		t.Fatalf("deleting an organization that has log rows: %v", err)
	}
	var n int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM trust_access_log WHERE organization_id = $1`, orgID).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows left after the cascade = %d (%v)", n, err)
	}
}

// An insert for a visitor that is gone writes nothing and says so.
func TestTrustAccessLogInsertNeedsTheVisitor(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	orgID := trustTestOrg(t, d, "alog-gone")
	otherOrg := trustTestOrg(t, d, "alog-gone2")
	v, _ := signIn(t, d, orgID, "gone@example.test")
	if n := accessLogRows(t, d, orgID, TrustLogSignedIn); n != 1 {
		t.Fatalf("signed_in rows after sign-in = %d, want 1", n)
	}

	e := &TrustAccessEntry{VisitorID: v.ID, Action: TrustLogViewed, ItemKind: "document", ItemRef: "doc-1", ItemTitle: "Doc",
		ItemPublicID: "6f1d3c52-0c0a-4a52-9d0e-5f1f6a2c9b11", VersionID: 7, Version: "2", ContentHash: "h", CommitHash: "c",
		FilePath: "documents/doc-1.md", IP: "10.1.1.1"}
	if err := d.RecordTrustAccess(ctx, orgID, e); err != nil {
		t.Fatalf("RecordTrustAccess: %v", err)
	}
	var kind, ref, title, pub, hash, commit, path, ip string
	var vid *int64
	var ver int64
	if err := d.pool.QueryRow(ctx, `SELECT item_kind, item_ref, item_title, item_public_id::text, content_hash, commit_hash, file_path, ip, version_id, visitor_id
		FROM trust_access_log WHERE organization_id = $1 AND action = 'viewed'`, orgID).Scan(&kind, &ref, &title, &pub, &hash, &commit, &path, &ip, &ver, &vid); err != nil {
		t.Fatal(err)
	}
	if kind != "document" || ref != "doc-1" || title != "Doc" || pub != e.ItemPublicID || hash != "h" || commit != "c" ||
		path != "documents/doc-1.md" || ip != "10.1.1.1" || ver != 7 || vid == nil || *vid != v.ID {
		t.Errorf("stored row = %s %s %s %s %s %s %s %s %d", kind, ref, title, pub, hash, commit, path, ip, ver)
	}

	// Another organization's visitor id is not this organization's visitor.
	if err := d.RecordTrustAccess(ctx, otherOrg, e); !errors.Is(err, ErrTrustAccessVisitorGone) {
		t.Errorf("foreign visitor err = %v, want ErrTrustAccessVisitorGone", err)
	}
	if _, err := d.pool.Exec(ctx, `DELETE FROM trust_visitors WHERE organization_id = $1 AND id = $2`, orgID, v.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.RecordTrustAccess(ctx, orgID, e); !errors.Is(err, ErrTrustAccessVisitorGone) {
		t.Errorf("erased visitor err = %v, want ErrTrustAccessVisitorGone", err)
	}
	if n := accessLogRows(t, d, orgID, TrustLogViewed); n != 1 {
		t.Errorf("viewed rows = %d, want the one from before the delete", n)
	}
}

func TestTrustAccessLogWritePointsInTheVisitorTransactions(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	orgID := trustTestOrg(t, d, "alog-wp")

	v, _ := signIn(t, d, orgID, "wp@example.test")
	if n := accessLogRows(t, d, orgID, TrustLogSignedIn); n != 1 {
		t.Errorf("signed_in rows = %d, want 1", n)
	}
	link, sess := visitorHash(t), visitorHash(t)
	if err := d.CreateTrustVisitorLink(ctx, orgID, "wp@example.test", link, linkTTL); err != nil {
		t.Fatal(err)
	}
	if _, err := d.RedeemTrustVisitorLink(ctx, orgID, link, "", "", sess, sessionTTL, "192.0.2.7"); err != nil {
		t.Fatal(err)
	}
	var ip string
	if err := d.pool.QueryRow(ctx, `SELECT ip FROM trust_access_log WHERE organization_id = $1 AND action = 'signed_in' ORDER BY id DESC LIMIT 1`, orgID).Scan(&ip); err != nil || ip != "192.0.2.7" {
		t.Errorf("signed_in ip = %q (%v)", ip, err)
	}

	// A refused redeem (blocked) leaves no row.
	if _, err := d.SetTrustVisitorBlocked(ctx, orgID, v.ID, true, "mgr@example.test", "192.0.2.9"); err != nil {
		t.Fatal(err)
	}
	link2 := visitorHash(t)
	if err := d.CreateTrustVisitorLink(ctx, orgID, "wp@example.test", link2, linkTTL); err != nil {
		t.Fatal(err)
	}
	if _, err := d.RedeemTrustVisitorLink(ctx, orgID, link2, "", "", visitorHash(t), sessionTTL, ""); !errors.Is(err, ErrTrustVisitorBlocked) {
		t.Fatalf("blocked redeem err = %v", err)
	}
	if n := accessLogRows(t, d, orgID, TrustLogSignedIn); n != 2 {
		t.Errorf("signed_in rows after a refused redeem = %d, want 2", n)
	}
	if _, err := d.SetTrustVisitorBlocked(ctx, orgID, v.ID, false, "mgr@example.test", ""); err != nil {
		t.Fatal(err)
	}
	// The block ended every session, so nothing is active: the action is still logged.
	for i := 0; i < 2; i++ {
		if n, err := d.RevokeTrustVisitorSessions(ctx, orgID, v.ID, "mgr@example.test", ""); err != nil || n != 0 {
			t.Fatalf("revoke %d = %d, %v", i, n, err)
		}
	}
	for action, want := range map[string]int{TrustLogBlocked: 1, TrustLogUnblocked: 1, TrustLogSessionsRevoked: 2} {
		var n int
		if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM trust_access_log WHERE organization_id = $1 AND action = $2 AND actor = 'mgr@example.test'`, orgID, action).Scan(&n); err != nil || n != want {
			t.Errorf("%s rows with the actor = %d (%v), want %d", action, n, err, want)
		}
	}

	// NDA: one row per inserted acceptance, none for a repeat.
	for i := 0; i < 2; i++ {
		in, err := d.RecordTrustNDAAcceptance(ctx, orgID, &TrustNDAAcceptance{VisitorID: v.ID, DocumentID: "nda", VersionID: 3, Version: "1",
			ContentHash: "nh", Title: "The NDA", CommitHash: "cc", FilePath: "documents/nda.md", Method: TrustNDAAccepted, IP: "192.0.2.1"})
		if err != nil || in != (i == 0) {
			t.Fatalf("accept %d: inserted %v, %v", i, in, err)
		}
	}
	if in, err := d.RecordTrustNDAAcceptance(ctx, orgID, &TrustNDAAcceptance{VisitorID: v.ID, DocumentID: "nda", VersionID: 3, Version: "1",
		ContentHash: "nh", Method: TrustNDADomainSkip}); err != nil || !in {
		t.Fatalf("skip: %v %v", in, err)
	}
	if a, s := accessLogRows(t, d, orgID, TrustLogNDAAccepted), accessLogRows(t, d, orgID, TrustLogNDASkipped); a != 1 || s != 1 {
		t.Errorf("nda_accepted %d nda_skipped %d, want 1 and 1", a, s)
	}
	var title, commit string
	if err := d.pool.QueryRow(ctx, `SELECT item_title, commit_hash FROM trust_access_log WHERE organization_id = $1 AND action = 'nda_accepted'`, orgID).Scan(&title, &commit); err != nil || title != "The NDA" || commit != "cc" {
		t.Errorf("nda_accepted snapshot = %q %q (%v)", title, commit, err)
	}

	// An acceptance for a visitor that is gone is refused as a whole.
	if in, err := d.RecordTrustNDAAcceptance(ctx, orgID, &TrustNDAAcceptance{VisitorID: v.ID + 999999, DocumentID: "nda", ContentHash: "x", Method: TrustNDAAccepted}); in || err == nil {
		t.Errorf("acceptance for an unknown visitor: inserted %v, err %v", in, err)
	}
}

func TestPruneTrustAccessLogUsesEachOrganizationsRetention(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	orgA := trustTestOrg(t, d, "alog-prune-a")
	orgB := trustTestOrg(t, d, "alog-prune-b")
	vis := func(org int, email string) int64 {
		var id int64
		if err := d.pool.QueryRow(ctx, `INSERT INTO trust_visitors (organization_id, email) VALUES ($1, $2) RETURNING id`, org, email).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	va, vb := vis(orgA, "pa@example.test"), vis(orgB, "pb@example.test")
	// Each row has its own action so the survivors can be told apart.
	a4 := accessLogRow(t, d, orgA, va, TrustLogViewed, "4 years")
	a2 := accessLogRow(t, d, orgA, va, TrustLogDownloaded, "2 years")
	aNew := accessLogRow(t, d, orgA, va, TrustLogSignedIn, "")
	b4 := accessLogRow(t, d, orgB, vb, TrustLogViewed, "4 years")
	if _, err := d.pool.Exec(ctx, `INSERT INTO trust_center_settings (organization_id, access_log_retention_years) VALUES ($1, 5)
		ON CONFLICT (organization_id) DO UPDATE SET access_log_retention_years = 5`, orgB); err != nil {
		t.Fatal(err)
	}
	exists := func(id int64) bool {
		var n int
		if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM trust_access_log WHERE id = $1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	check := func(why string, want map[int64]bool) {
		t.Helper()
		for id, w := range want {
			if exists(id) != w {
				t.Errorf("%s: row %d exists = %v, want %v", why, id, !w, w)
			}
		}
	}
	if _, err := d.PruneTrustAccessLog(ctx); err != nil {
		t.Fatal(err)
	}
	check("default retention 3", map[int64]bool{a4: false, a2: true, aNew: true, b4: true})

	if _, err := d.pool.Exec(ctx, `INSERT INTO trust_center_settings (organization_id, access_log_retention_years) VALUES ($1, 1)
		ON CONFLICT (organization_id) DO UPDATE SET access_log_retention_years = 1`, orgA); err != nil {
		t.Fatal(err)
	}
	if _, err := d.PruneTrustAccessLog(ctx); err != nil {
		t.Fatal(err)
	}
	check("retention 1", map[int64]bool{a2: false, aNew: true, b4: true})
}

func TestEraseTrustVisitor(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	orgID := trustTestOrg(t, d, "alog-erase")
	otherOrg := trustTestOrg(t, d, "alog-erase2")
	v, _ := signIn(t, d, orgID, "erase@example.test")
	other, _ := signIn(t, d, orgID, "keep@example.test")
	if _, err := d.RecordTrustNDAAcceptance(ctx, orgID, &TrustNDAAcceptance{VisitorID: v.ID, DocumentID: "nda", VersionID: 1, ContentHash: "h",
		Method: TrustNDAAccepted, IP: "192.0.2.5"}); err != nil {
		t.Fatal(err)
	}
	for _, rec := range []struct {
		id int64
		ip string
	}{{v.ID, "192.0.2.5"}, {v.ID, "192.0.2.6"}, {other.ID, "192.0.2.77"}} {
		if err := d.RecordTrustAccess(ctx, orgID, &TrustAccessEntry{VisitorID: rec.id, Action: TrustLogViewed, ItemKind: "document", ItemRef: "d", IP: rec.ip}); err != nil {
			t.Fatal(err)
		}
	}
	// A manager's action on the visitor carries the manager's address, which is not
	// the visitor's data and stays.
	if err := d.RecordTrustAccess(ctx, orgID, &TrustAccessEntry{VisitorID: v.ID, Action: TrustLogBlocked, Actor: "mgr@example.test", IP: "198.51.100.1"}); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateTrustVisitorLink(ctx, orgID, "erase@example.test", visitorHash(t), linkTTL); err != nil {
		t.Fatal(err)
	}
	// The same address in another organization is another visitor's link.
	if err := d.CreateTrustVisitorLink(ctx, otherOrg, "erase@example.test", visitorHash(t), linkTTL); err != nil {
		t.Fatal(err)
	}
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := d.pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// Unknown and foreign ids change nothing.
	if err := d.EraseTrustVisitor(ctx, orgID, v.ID+999999, "mgr@example.test"); !errors.Is(err, ErrTrustVisitorNotFound) {
		t.Errorf("unknown id err = %v", err)
	}
	if err := d.EraseTrustVisitor(ctx, otherOrg, v.ID, "mgr@example.test"); !errors.Is(err, ErrTrustVisitorNotFound) {
		t.Errorf("foreign id err = %v", err)
	}
	if n := count(`SELECT count(*) FROM trust_visitors WHERE organization_id = $1`, orgID); n != 2 {
		t.Fatalf("visitors after refused erasures = %d, want 2", n)
	}
	if n := count(`SELECT count(*) FROM trust_access_log WHERE organization_id = $1 AND action = 'erased'`, orgID); n != 0 {
		t.Fatalf("erased rows after refused erasures = %d", n)
	}

	if err := d.EraseTrustVisitor(ctx, orgID, v.ID, "mgr@example.test"); err != nil {
		t.Fatal(err)
	}
	for what, q := range map[string]string{
		"visitor":    `SELECT count(*) FROM trust_visitors WHERE organization_id = $1 AND id = $2`,
		"sessions":   `SELECT count(*) FROM trust_visitor_sessions WHERE organization_id = $1 AND visitor_id = $2`,
		"acceptance": `SELECT count(*) FROM trust_nda_acceptances WHERE organization_id = $1 AND visitor_id = $2`,
		"log ip":     `SELECT count(*) FROM trust_access_log WHERE organization_id = $1 AND visitor_id = $2 AND actor IS NULL AND ip <> ''`,
	} {
		if n := count(q, orgID, v.ID); n != 0 {
			t.Errorf("%s left after erasure: %d", what, n)
		}
	}
	if n := count(`SELECT count(*) FROM trust_visitor_links WHERE organization_id = $1 AND email = 'erase@example.test'`, orgID); n != 0 {
		t.Errorf("links left after erasure: %d", n)
	}
	if n := count(`SELECT count(*) FROM trust_visitor_links WHERE organization_id = $1 AND email = 'erase@example.test'`, otherOrg); n != 1 {
		t.Errorf("the other organization's link = %d, want 1", n)
	}
	// The visitor's rows are kept: sign-in, two views, the NDA acceptance, the manager's block, and the erasure.
	if n := count(`SELECT count(*) FROM trust_access_log WHERE organization_id = $1 AND visitor_id = $2`, orgID, v.ID); n != 6 {
		t.Errorf("log rows of the erased visitor = %d, want 6", n)
	}
	var actor, ip string
	var vid int64
	if err := d.pool.QueryRow(ctx, `SELECT actor, ip, visitor_id FROM trust_access_log WHERE organization_id = $1 AND action = 'erased'`, orgID).Scan(&actor, &ip, &vid); err != nil ||
		actor != "mgr@example.test" || ip != "" || vid != v.ID {
		t.Errorf("erased row = %q %q %d (%v)", actor, ip, vid, err)
	}
	if n := count(`SELECT count(*) FROM trust_access_log WHERE organization_id = $1 AND visitor_id = $2 AND action = 'blocked' AND ip = '198.51.100.1'`, orgID, v.ID); n != 1 {
		t.Errorf("the manager's address on the block row = %d rows, want it kept", n)
	}
	if n := count(`SELECT count(*) FROM trust_access_log WHERE organization_id = $1 AND visitor_id = $2 AND ip = '192.0.2.77'`, orgID, other.ID); n != 1 {
		t.Errorf("another visitor's row lost its ip: %d", n)
	}
	if n := count(`SELECT count(*) FROM trust_visitors WHERE organization_id = $1 AND id = $2`, orgID, other.ID); n != 1 {
		t.Errorf("another visitor affected")
	}
	// Nothing can be logged for the erased visitor any more.
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if ok, err := insertTrustAccess(ctx, tx, orgID, &TrustAccessEntry{VisitorID: v.ID, Action: TrustLogViewed, IP: "192.0.2.9"}); err != nil || ok {
		t.Errorf("insert for the erased visitor: wrote %v, err %v", ok, err)
	}
}

// Erasure takes its locks in the order a sign-in does (the link row, then the
// visitor), so the two cannot deadlock. A sign-in holds the link row and waits
// for the visitor; the erasure started meanwhile must not take the visitor first.
func TestEraseTrustVisitorDoesNotDeadlockWithARedeem(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	orgID := trustTestOrg(t, d, "alog-dl")
	v, _ := signIn(t, d, orgID, "dl@example.test")
	token := visitorHash(t)
	if err := d.CreateTrustVisitorLink(ctx, orgID, "dl@example.test", token, linkTTL); err != nil {
		t.Fatal(err)
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// What a redeem does first: consume the link row.
	if _, err := tx.Exec(ctx, `UPDATE trust_visitor_links SET used_at = now() WHERE organization_id = $1 AND token_hash = $2`, orgID, token); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- d.EraseTrustVisitor(ctx, orgID, v.ID, "mgr@example.test") }()
	time.Sleep(300 * time.Millisecond) // the erasure is now waiting on the link row
	// What a redeem does next: lock the visitor. It must not wait for the erasure.
	lockCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var id int64
	if err := tx.QueryRow(lockCtx, `SELECT id FROM trust_visitors WHERE organization_id = $1 AND id = $2 FOR UPDATE`, orgID, v.ID).Scan(&id); err != nil {
		t.Fatalf("locking the visitor while an erasure is waiting: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("erase: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the erasure never finished")
	}
}

// The log cannot be emptied with TRUNCATE either. The statement runs in a
// transaction that is always rolled back, with a lock timeout: the database is
// shared with other tests running in parallel, and TRUNCATE takes an exclusive
// lock even when it is then refused. Were the trigger ever missing, the rows
// would survive the rollback.
func TestTrustAccessLogRefusesTruncate(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '2s'`); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, `TRUNCATE trust_access_log`)
	wantRefused(t, "TRUNCATE", err)
}
