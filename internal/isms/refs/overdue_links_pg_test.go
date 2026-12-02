package refs

import (
	"context"
	"testing"

	"isms.sh/internal/isms/db"
	"isms.sh/internal/isms/store"
)

// "Create Tasks" links each review task to the record it reviews. Both ends of
// every link it writes must be ids the shared rule resolves, and already in
// their canonical form, or the Links tab would show a raw id and the checker
// would later report a broken or non-canonical row.
//
// Requires a migrated Postgres; skipped otherwise.
func TestOverdueReviewTaskLinksAreCanonical(t *testing.T) {
	d := testDB(t)
	orgID := newTestOrg(t, d, "refs-overdue")
	ctx := context.Background()
	s := seeder{t: t, d: d, org: checkOrg{ID: orgID}}
	member := s.user()

	risk := s.risk("Overdue risk")
	legal := s.legal("Overdue legal")
	sup := &db.Supplier{Name: "Overdue Supplier", SupplierType: "saas", Criticality: "medium", Status: "active"}
	if err := d.CreateSupplier(ctx, orgID, sup); err != nil {
		t.Fatalf("CreateSupplier: %v", err)
	}
	sys := &db.System{Name: "Overdue System", Classification: "internal", Criticality: "high", Status: "active"}
	if err := d.CreateSystem(ctx, orgID, sys); err != nil {
		t.Fatalf("CreateSystem: %v", err)
	}
	prog := s.program("OVL")
	obj := &db.Objective{ProgramID: prog.ID, Title: "Overdue objective", Status: "active", CheckinCycle: 1}
	if err := d.CreateObjective(ctx, orgID, obj); err != nil {
		t.Fatalf("CreateObjective: %v", err)
	}

	execSQL(t, d, orgID, `UPDATE risks SET next_review = CURRENT_DATE - 20 WHERE id = $1`, risk.ID)
	execSQL(t, d, orgID, `UPDATE legal_requirements SET next_review = CURRENT_DATE - 3 WHERE id = $1`, legal.ID)
	execSQL(t, d, orgID, `UPDATE systems SET next_review = CURRENT_DATE - 5 WHERE id = $1`, sys.ID)
	// One supplier that is due for review, whose contract expires in 10 days and
	// which has an evidence link expiring in 12: three tasks, all on the supplier.
	execSQL(t, d, orgID, `UPDATE suppliers SET next_review = CURRENT_DATE - 10, contract_expiry = CURRENT_DATE + 10 WHERE id = $1`, sup.ID)
	execSQL(t, d, orgID, `
		INSERT INTO external_links (organization_id, entity_type, entity_id, url, label, link_type, valid_until, created_by)
		VALUES ($1, 'supplier', $2, 'https://trust.example/iso', 'ISO certificate', 'certificate', CURRENT_DATE + 12, $3)`,
		orgID, sup.ID, member)
	execSQL(t, d, orgID, `UPDATE objectives SET started_at = now() - interval '3 months' WHERE id = $1`, obj.ID)
	// A document past its review cycle: a version row plus the file in the repo.
	execSQL(t, d, orgID, `
		INSERT INTO document_versions (organization_id, document_id, version, commit_hash, file_path, owner, review_cycle_months, created_by, created_at)
		VALUES ($1, 'overdue-links-doc', '1.0', 'abc', 'documents/test/overdue-links-doc.md', $2, 12, $2, now() - interval '14 months')`, orgID, member)
	st := newBareStoreWithDoc(t, "overdue-links-doc", "Overdue document")
	r := &Resolver{DB: d, Store: func(context.Context, int) (*store.Store, error) { return st, nil }}

	res, err := d.CreateOverdueReviewTasks(ctx, orgID, member, member)
	if err != nil {
		t.Fatalf("CreateOverdueReviewTasks: %v", err)
	}
	const want = 8 // risk, legal, system, supplier, contract, link, document, objective
	if len(res.Created) != want || res.Failed != 0 {
		t.Fatalf("created %d failed %d, want %d/0", len(res.Created), res.Failed, want)
	}

	viewer := db.TaskViewer{CanSeeAll: true}
	check := func(task db.Task, typ, id string) {
		t.Helper()
		_, canonical, found, err := r.Lookup(ctx, orgID, viewer, typ, id)
		if err != nil || !found {
			t.Errorf("%q: %s %q: found=%v err=%v, want a resolvable record", task.Title, typ, id, found, err)
			return
		}
		if canonical != id {
			t.Errorf("%q: %s %q is not canonical, want %q", task.Title, typ, id, canonical)
		}
	}
	rows := 0
	for _, task := range res.Created {
		from, err := d.ListReferencesFrom(ctx, orgID, "task", task.Identifier)
		if err != nil {
			t.Fatalf("ListReferencesFrom: %v", err)
		}
		to, err := d.ListReferencesTo(ctx, orgID, "task", task.Identifier)
		if err != nil {
			t.Fatalf("ListReferencesTo: %v", err)
		}
		if len(from) != 1 || len(to) != 1 {
			t.Errorf("%q: %d forward and %d reverse links, want 1 and 1", task.Title, len(from), len(to))
		}
		for _, row := range append(from, to...) {
			rows++
			check(task, row.SourceType, row.SourceID)
			check(task, row.TargetType, row.TargetID)
		}
	}
	if rows != 2*want {
		t.Errorf("checked %d link rows, want %d", rows, 2*want)
	}
}
