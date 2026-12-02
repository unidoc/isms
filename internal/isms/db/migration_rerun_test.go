package db

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// The runner records migrations by file name, and every append to the unreleased
// v1.0.0 file renames it, so a database that already ran an earlier name runs
// the whole file again on top of rows written since. The file must therefore
// never re-add a CHECK with a narrower value set than the rows it can meet: one
// violated row rolls back the whole file and the server will not boot.
//
// This applies the file a second time, the way Migrate does (one Exec of the
// whole file), over a database holding a row for every value the widened CHECKs
// allow. Requires a migrated Postgres, like the other tests here.
func TestV100MigrationReRunsOnPopulatedData(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	files, err := filepath.Glob(filepath.Join("..", "..", "..", "migrations", "*_v1.0.0.sql"))
	if err != nil || len(files) != 1 {
		t.Fatalf("want exactly one *_v1.0.0.sql, got %v (%v)", files, err)
	}
	sqlText, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	orgID, _ := newTestOrgUser(t, d, "migration-rerun")

	for _, et := range []string{"trust_center_item", "trust_center_settings", "trust_center_certification"} {
		if _, err := d.pool.Exec(ctx, `
			INSERT INTO entity_changelog (organization_id, entity_type, entity_id, action, changed_by)
			VALUES ($1, $2, 1, 'update', 'migration-test@example.test')`, orgID, et); err != nil {
			t.Fatalf("precondition: entity_changelog row for %s: %v (is the test database migrated?)", et, err)
		}
	}
	for i, reason := range []string{"retired", "deleted", "terminated", "no_data_access"} {
		if _, err := d.pool.Exec(ctx, `
			INSERT INTO trust_center_items (organization_id, kind, reference, access_level, published_by, hidden_at, hidden_reason)
			VALUES ($1, 'subprocessor', $2, 'public', 'migration-test@example.test', now(), $3)`,
			orgID, fmt.Sprint(900+i), reason); err != nil {
			t.Fatalf("precondition: item hidden as %s: %v", reason, err)
		}
	}

	// An NDA acceptance (#525): its table, foreign key and unique key must
	// survive the file running again with a row in place.
	var visitorID int64
	if err := d.pool.QueryRow(ctx, `
		INSERT INTO trust_visitors (organization_id, email) VALUES ($1, 'migration-test@example.test')
		RETURNING id`, orgID).Scan(&visitorID); err != nil {
		t.Fatalf("precondition: visitor: %v", err)
	}
	if _, err := d.pool.Exec(ctx, `
		INSERT INTO trust_nda_acceptances (organization_id, visitor_id, document_id, version_id, version, content_hash, commit_hash, file_path, method)
		VALUES ($1, $2, 'nda', 1, '1.0', 'abc', 'c0ffee', 'documents/nda.md', 'accepted'), ($1, $2, 'nda', 1, '1.0', 'abc', 'c0ffee', 'documents/nda.md', 'domain_skip')`,
		orgID, visitorID); err != nil {
		t.Fatalf("precondition: NDA acceptances: %v", err)
	}

	// An archived and an active version that share (organization, document,
	// version): the partial unique key must let both exist and survive the file
	// running again.
	for i, archived := range []string{"now()", "NULL"} {
		if _, err := d.pool.Exec(ctx, `
			INSERT INTO document_versions (organization_id, document_id, version, commit_hash, file_path, created_by, archived_at)
			VALUES ($1, 'rerun-doc', '1.0', $2, 'documents/rerun-doc.md', 'migration-test@example.test', `+archived+`)`,
			orgID, fmt.Sprint("c", i)); err != nil {
			t.Fatalf("precondition: version with archived_at %s: %v", archived, err)
		}
	}

	// The access log (#526): rows of several actions (one with a visitor), and a
	// non-default retention, must survive the file running again. The file may
	// not touch the rows (the trigger would refuse), and the cutoff function and
	// trigger are replaced under them.
	if _, err := d.pool.Exec(ctx, `
		INSERT INTO trust_center_settings (organization_id, access_log_retention_years) VALUES ($1, 7)
		ON CONFLICT (organization_id) DO UPDATE SET access_log_retention_years = 7`, orgID); err != nil {
		t.Fatalf("precondition: retention setting: %v", err)
	}
	if _, err := d.pool.Exec(ctx, `
		INSERT INTO trust_access_log (organization_id, visitor_id, action, actor, item_kind, item_ref, item_title, ip)
		VALUES ($1, $2, 'viewed', NULL, 'document', 'pol-1', 'Policy', '192.0.2.1'),
		       ($1, $2, 'signed_in', NULL, '', '', '', '192.0.2.1'),
		       ($1, $2, 'blocked', 'mgr@example.test', '', '', '', ''),
		       ($1, NULL, 'erased', 'mgr@example.test', '', '', '', ''),
		       ($1, $2, 'requested', NULL, 'document', 'pol-1', 'Policy', '')`,
		orgID, visitorID); err != nil {
		t.Fatalf("precondition: access log rows: %v", err)
	}

	if _, err := d.pool.Exec(ctx, string(sqlText)); err != nil {
		t.Fatalf("re-running %s on a populated database: %v", filepath.Base(files[0]), err)
	}
	var total, archived int
	if err := d.pool.QueryRow(ctx, `SELECT count(*), count(archived_at) FROM document_versions WHERE organization_id = $1 AND document_id = 'rerun-doc'`, orgID).Scan(&total, &archived); err != nil || total != 2 || archived != 1 {
		t.Errorf("after the re-run: %d rows, %d archived (%v); want 2 and 1", total, archived, err)
	}
	// A second ACTIVE row with the same label is still refused.
	if _, err := d.pool.Exec(ctx, `
		INSERT INTO document_versions (organization_id, document_id, version, commit_hash, file_path, created_by)
		VALUES ($1, 'rerun-doc', '1.0', 'c9', 'documents/rerun-doc.md', 'migration-test@example.test')`, orgID); err == nil {
		t.Error("two active versions with the same label were accepted")
	}
	var rows, years int
	if err := d.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM trust_access_log WHERE organization_id = $1),
		(SELECT access_log_retention_years FROM trust_center_settings WHERE organization_id = $1)`, orgID).Scan(&rows, &years); err != nil || rows != 5 || years != 7 {
		t.Errorf("after the re-run: %d access log rows (want 5), retention %d (want 7), err %v", rows, years, err)
	}
}
