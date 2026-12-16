package api

// Postgres-gated tests for forwarding a review (#554): forwarding only adds
// reviewers and never changes the review's status. Run with:
//
//	ISMS_TEST_DATABASE_URL=... go test ./internal/isms/api/ -run ReviewForward

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func (f *tdFx) forward(rid, reviewer string) tdResp {
	f.t.Helper()
	body := fmt.Sprintf(`{"reviewers":[%q]}`, reviewer)
	return f.call(f.s.handleForwardReview, http.MethodPost, "/api/v1/reviews/"+rid+"/forward", body, "manager", f.mgr, "id", rid)
}

func (f *tdFx) decide(rid, who, decision string) tdResp {
	f.t.Helper()
	body := fmt.Sprintf(`{"decision":%q,"comment":"c"}`, decision)
	return f.call(f.s.handleReviewApprove, http.MethodPost, "/api/v1/reviews/"+rid+"/approve", body, "contributor", who, "id", rid)
}

// assignment returns the status of reviewer's assignment, or "" when none.
func (f *tdFx) assignment(rid, reviewer string) string {
	f.t.Helper()
	var n int
	rawQuery(f.t, `SELECT count(*) FROM review_assignments ra JOIN users u ON u.id = ra.reviewer_id WHERE ra.review_id = $1::int AND u.email = $2`, []any{rid, reviewer}, &n)
	if n == 0 {
		return ""
	}
	var st string
	rawQuery(f.t, `SELECT ra.status FROM review_assignments ra JOIN users u ON u.id = ra.reviewer_id WHERE ra.review_id = $1::int AND u.email = $2`, []any{rid, reviewer}, &st)
	return st
}

func (f *tdFx) approvalRows(rid string) int {
	f.t.Helper()
	var n int
	rawQuery(f.t, `SELECT count(*) FROM approvals WHERE review_id = $1::int`, []any{rid}, &n)
	return n
}

func (f *tdFx) reviewRound(rid string) int {
	f.t.Helper()
	var n int
	rawQuery(f.t, `SELECT round FROM reviews WHERE id = $1::int`, []any{rid}, &n)
	return n
}

func (f *tdFx) sendReviewers(reviewers ...string) tdResp {
	f.t.Helper()
	b, _ := jsonMarshal(map[string]any{"reviewers": reviewers})
	return f.docCall(f.s.handleReviewSend, http.MethodPost, string(b), "admin", f.admin)
}

func TestReviewForwardApprovedReviewIsRefused(t *testing.T) {
	f := newTDFx(t, "fw1", "fw-appr")
	newRev := "new@fw1.test"
	seedReviewUser(t, f.s, f.o.id, newRev, "contributor")
	f.save("text\n")
	rid := f.sendAndApprove()
	if st := f.reviewStatus(rid); st != "approved" {
		t.Fatalf("precondition: review is %s", st)
	}
	approvals := f.approvalRows(rid)

	r := f.forward(rid, newRev)
	if r.code != http.StatusConflict || !strings.Contains(r.body, CodeReviewAwaitingPublication) {
		t.Errorf("forward an approved review = %d %s, want 409 %s", r.code, r.body, CodeReviewAwaitingPublication)
	}
	if st := f.reviewStatus(rid); st != "approved" {
		t.Errorf("forwarding changed the review to %s, want approved", st)
	}
	if a := f.assignment(rid, newRev); a != "" {
		t.Errorf("the new reviewer got an assignment (%s)", a)
	}
	if a := f.assignment(rid, f.rev); a != "approved" {
		t.Errorf("the existing assignment is %q, want approved", a)
	}
	if n := f.approvalRows(rid); n != approvals {
		t.Errorf("approvals changed: %d -> %d", approvals, n)
	}
	var acts int
	rawQuery(t, `SELECT count(*) FROM activity WHERE review_id = $1::int AND action = 'review_forwarded'`, []any{rid}, &acts)
	if acts != 0 {
		t.Errorf("a refused forward wrote %d activity rows", acts)
	}
}

func TestReviewForwardChangesRequestedKeepsStatus(t *testing.T) {
	f := newTDFx(t, "fw2", "fw-cr")
	newRev := "new@fw2.test"
	seedReviewUser(t, f.s, f.o.id, newRev, "contributor")
	f.save("text\n")
	rid := mustReviewID(t, f.sendReviewers(f.rev))
	f.mustOK(f.decide(rid, f.rev, "changes_requested"), "request changes")
	if st := f.reviewStatus(rid); st != "changes_requested" {
		t.Fatalf("precondition: review is %s", st)
	}

	f.mustOK(f.forward(rid, newRev), "forward")
	if st := f.reviewStatus(rid); st != "changes_requested" {
		t.Errorf("forwarding changed the review to %s, want changes_requested", st)
	}
	if a := f.assignment(rid, newRev); a != "pending" {
		t.Errorf("the new reviewer's assignment is %q, want pending", a)
	}
	if a := f.assignment(rid, f.rev); a != "changes_requested" {
		t.Errorf("the requester's assignment is %q, want changes_requested", a)
	}

	// The new reviewer approves: the other assignment still blocks, so the
	// review stays changes_requested.
	f.mustOK(f.decide(rid, newRev, "approved"), "new reviewer approves")
	if st := f.reviewStatus(rid); st != "changes_requested" {
		t.Errorf("after the new reviewer approved the review is %s, want changes_requested", st)
	}

	// The author resubmits: a new round, every assignment pending again.
	round := f.reviewRound(rid)
	f.mustOK(f.sendReviewers(), "resubmit")
	if st := f.reviewStatus(rid); st != "open" {
		t.Errorf("after resubmit the review is %s, want open", st)
	}
	if got := f.reviewRound(rid); got != round+1 {
		t.Errorf("round = %d, want %d", got, round+1)
	}
	for _, who := range []string{f.rev, newRev} {
		if a := f.assignment(rid, who); a != "pending" {
			t.Errorf("after resubmit %s's assignment is %q, want pending", who, a)
		}
	}
}

func TestReviewForwardOpenReviewAddsReviewer(t *testing.T) {
	f := newTDFx(t, "fw3", "fw-open")
	newRev := "new@fw3.test"
	seedReviewUser(t, f.s, f.o.id, newRev, "contributor")
	f.save("text\n")
	rid := mustReviewID(t, f.sendReviewers(f.rev))

	f.mustOK(f.forward(rid, newRev), "forward")
	if st := f.reviewStatus(rid); st != "open" {
		t.Errorf("review is %s, want open", st)
	}
	if a := f.assignment(rid, newRev); a != "pending" {
		t.Errorf("the new reviewer's assignment is %q, want pending", a)
	}
	if a := f.assignment(rid, f.rev); a != "pending" {
		t.Errorf("the existing assignment is %q, want pending", a)
	}
}

func mustReviewID(t *testing.T, r tdResp) string {
	t.Helper()
	if r.code < 200 || r.code > 299 {
		t.Fatalf("send: %d %s", r.code, r.body)
	}
	return reviewIDOf(t, r.body)
}

// A reviewer added by a concurrent forward (held open here in a second
// transaction that locked the review row) must count: the last approval may not
// approve the review while that assignment is pending. Without the lock in
// handleReviewApprove the approval listed the assignments, then waited on the
// row and set approved. The delay only decides how far the handler gets before
// the other transaction commits; on correct code the outcome is the same either way.
func TestReviewApproveWaitsForConcurrentReviewerAdd(t *testing.T) {
	f := newTDFx(t, "fw5", "fw-race")
	newRev := "new@fw5.test"
	seedReviewUser(t, f.s, f.o.id, newRev, "contributor")
	f.save("text\n")
	rid := mustReviewID(t, f.sendReviewers(f.rev))

	ctx := context.Background()
	conn := rawConn(t)
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT 1 FROM reviews WHERE id = $1::int FOR NO KEY UPDATE`, rid); err != nil {
		t.Fatal(err)
	}

	done := make(chan tdResp, 1)
	go func() { done <- f.decide(rid, f.rev, "approved") }()
	time.Sleep(500 * time.Millisecond)
	if _, err := tx.Exec(ctx, `INSERT INTO review_assignments (organization_id, review_id, reviewer_id, status)
		VALUES ($1, $2::int, (SELECT id FROM users WHERE email = $3), 'pending')`, f.o.id, rid, newRev); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	f.mustOK(<-done, "approve")
	if st := f.reviewStatus(rid); st != "open" {
		t.Errorf("review is %s with a pending reviewer, want open", st)
	}
	if a := f.assignment(rid, newRev); a != "pending" {
		t.Errorf("the added reviewer's assignment is %q, want pending", a)
	}
}

func (f *tdFx) acceptAndMerge(rid string) tdResp {
	f.t.Helper()
	return f.call(f.s.handleAcceptAndMerge, http.MethodPost, "/api/v1/reviews/"+rid+"/accept-and-merge", `{}`, "admin", f.admin, "id", rid)
}

func (f *tdFx) forwardedRows(rid string) int {
	f.t.Helper()
	var n int
	rawQuery(f.t, `SELECT count(*) FROM activity WHERE review_id = $1::int AND action = 'review_forwarded'`, []any{rid}, &n)
	return n
}

// holdReviewRow opens a second transaction that locks the review row FOR UPDATE
// and runs stmts in it. The caller commits it while a handler waits on the lock.
func holdReviewRow(t *testing.T, rid string, stmts ...string) (context.Context, pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	conn := rawConn(t)
	t.Cleanup(func() { conn.Close(ctx) })
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tx.Rollback(ctx) })
	if _, err := tx.Exec(ctx, `SELECT 1 FROM reviews WHERE id = $1::int FOR UPDATE`, rid); err != nil {
		t.Fatal(err)
	}
	for _, q := range stmts {
		if _, err := tx.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return ctx, tx
}

// A changes_requested review that holds a proposed revision cannot be
// forwarded: the author may accept and publish it at once, and accept-and-merge
// does not wait for pending reviewers, so the new reviewer would be skipped.
func TestReviewForwardProposedRevisionIsRefused(t *testing.T) {
	f := newTDFx(t, "fw6", "fw-prop")
	newRev := "new@fw6.test"
	seedReviewUser(t, f.s, f.o.id, newRev, "contributor")
	f.save("text\n")
	rid := mustReviewID(t, f.sendReviewers(f.rev))
	f.mustOK(f.decide(rid, f.rev, "proposed_revision"), "propose a revision")
	if st := f.reviewStatus(rid); st != "changes_requested" {
		t.Fatalf("precondition: review is %s", st)
	}

	r := f.forward(rid, newRev)
	if r.code != http.StatusConflict || !strings.Contains(r.body, CodeReviewHasProposedRevision) {
		t.Errorf("forward with a proposed revision = %d %s, want 409 %s", r.code, r.body, CodeReviewHasProposedRevision)
	}
	if a := f.assignment(rid, newRev); a != "" {
		t.Errorf("the new reviewer got an assignment (%s)", a)
	}
	if st := f.reviewStatus(rid); st != "changes_requested" {
		t.Errorf("forwarding changed the review to %s, want changes_requested", st)
	}
	if n := f.forwardedRows(rid); n != 0 {
		t.Errorf("a refused forward wrote %d activity rows", n)
	}

	// The author can still accept the proposal and publish.
	f.mustOK(f.acceptAndMerge(rid), "accept and merge")
	if st := f.reviewStatus(rid); st != "merged" {
		t.Errorf("after accept-and-merge the review is %s, want merged", st)
	}
}

// A proposed revision that lands while forward waits on the review row (held
// here by a second transaction, as a concurrent approve holds it) must be seen:
// forward checks the assignments under the lock, not before it. The old forward
// wrote the status back unchanged, so its UPDATE matched and it added the reviewer.
func TestReviewForwardWaitsForConcurrentProposal(t *testing.T) {
	f := newTDFx(t, "fw7", "fw-prop-race")
	rev2, newRev := "rev2@fw7.test", "new@fw7.test"
	seedReviewUser(t, f.s, f.o.id, rev2, "contributor")
	seedReviewUser(t, f.s, f.o.id, newRev, "contributor")
	f.save("text\n")
	rid := mustReviewID(t, f.sendReviewers(f.rev, rev2))
	f.mustOK(f.decide(rid, f.rev, "changes_requested"), "request changes")
	if st := f.reviewStatus(rid); st != "changes_requested" {
		t.Fatalf("precondition: review is %s", st)
	}

	ctx, tx := holdReviewRow(t, rid, fmt.Sprintf(`UPDATE review_assignments SET status = 'proposed_revision'
		WHERE review_id = %s AND reviewer_id = (SELECT id FROM users WHERE email = '%s')`, rid, rev2))
	done := make(chan tdResp, 1)
	go func() { done <- f.forward(rid, newRev) }()
	time.Sleep(500 * time.Millisecond)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.code != http.StatusConflict || !strings.Contains(r.body, CodeReviewHasProposedRevision) {
		t.Errorf("forward = %d %s, want 409 %s", r.code, r.body, CodeReviewHasProposedRevision)
	}
	if a := f.assignment(rid, newRev); a != "" {
		t.Errorf("the new reviewer got an assignment (%s)", a)
	}
}

// A review closed while a decision waits on its row records nothing. Before the
// approve handler read the locked status, an approval that left the status
// unchanged (another reviewer still pending) was written and answered 200.
func TestReviewApproveOnReviewClosedMeanwhileRecordsNothing(t *testing.T) {
	f := newTDFx(t, "fw8", "fw-closed-race")
	rev2 := "rev2@fw8.test"
	seedReviewUser(t, f.s, f.o.id, rev2, "contributor")
	f.save("text\n")
	rid := mustReviewID(t, f.sendReviewers(f.rev, rev2))

	ctx, tx := holdReviewRow(t, rid, fmt.Sprintf(`UPDATE reviews SET status = 'closed' WHERE id = %s`, rid))
	done := make(chan tdResp, 1)
	go func() { done <- f.decide(rid, f.rev, "approved") }()
	time.Sleep(500 * time.Millisecond)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.code != http.StatusConflict || !strings.Contains(r.body, CodeReviewAlreadyStatus) {
		t.Errorf("approve = %d %s, want 409 %s", r.code, r.body, CodeReviewAlreadyStatus)
	}
	if n := f.approvalRows(rid); n != 0 {
		t.Errorf("a decision on a closed review wrote %d approval rows", n)
	}
	if a := f.assignment(rid, f.rev); a != "pending" {
		t.Errorf("the reviewer's assignment is %q, want pending", a)
	}
	if st := f.reviewStatus(rid); st != "closed" {
		t.Errorf("review is %s, want closed", st)
	}
}

// A plain change request that lands while forward waits on the review row is
// not a reason to refuse: forwarding is allowed on a changes_requested review.
// The old forward wrote back the status it had read (open), so it failed with
// 409 review_already_status.
func TestReviewForwardAfterConcurrentChangeRequest(t *testing.T) {
	f := newTDFx(t, "fw9", "fw-cr-race")
	newRev := "new@fw9.test"
	seedReviewUser(t, f.s, f.o.id, newRev, "contributor")
	f.save("text\n")
	rid := mustReviewID(t, f.sendReviewers(f.rev))

	ctx, tx := holdReviewRow(t, rid,
		fmt.Sprintf(`UPDATE reviews SET status = 'changes_requested' WHERE id = %s`, rid),
		fmt.Sprintf(`UPDATE review_assignments SET status = 'changes_requested'
			WHERE review_id = %s AND reviewer_id = (SELECT id FROM users WHERE email = '%s')`, rid, f.rev))
	done := make(chan tdResp, 1)
	go func() { done <- f.forward(rid, newRev) }()
	time.Sleep(500 * time.Millisecond)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	f.mustOK(<-done, "forward")
	if a := f.assignment(rid, newRev); a != "pending" {
		t.Errorf("the new reviewer's assignment is %q, want pending", a)
	}
	if st := f.reviewStatus(rid); st != "changes_requested" {
		t.Errorf("review is %s, want changes_requested", st)
	}
}
