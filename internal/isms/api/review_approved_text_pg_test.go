package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"isms.sh/internal/isms/db"
)

// Postgres-gated tests: a review publishes only the text its approvals were
// given on. Requires a migrated Postgres — see id_resolution_pg_test.go.

func (f *tdFx) sendTo(reviewers ...string) string {
	f.t.Helper()
	b, _ := jsonMarshal(map[string]any{"reviewers": reviewers})
	r := f.docCall(f.s.handleReviewSend, http.MethodPost, string(b), "admin", f.admin)
	if r.code != http.StatusCreated && r.code != http.StatusOK {
		f.t.Fatalf("send: %d %s", r.code, r.body)
	}
	return reviewIDOf(f.t, r.body)
}

func (f *tdFx) decideAs(rid, who, role, decision string) tdResp {
	return f.call(f.s.handleReviewApprove, http.MethodPost, "/api/v1/reviews/"+rid+"/approve",
		`{"decision":"`+decision+`","comment":"c"}`, role, who, "id", rid)
}

func (f *tdFx) editReview(rid, who, role, body string) tdResp {
	b, _ := jsonMarshal(map[string]string{"content": body})
	return f.call(f.s.handleUpdateReviewContent, http.MethodPut, "/api/v1/reviews/"+rid+"/content", string(b), role, who, "id", rid)
}

// docText is the working file of the fixture's document.
func (f *tdFx) docText() string {
	f.t.Helper()
	raw, err := f.st.ReadFile(resolveDocPathFromStore(f.st, f.docID))
	if err != nil {
		f.t.Fatalf("reading the document: %v", err)
	}
	return string(raw)
}

func wantCode(t *testing.T, what string, r tdResp, status int, code string) {
	t.Helper()
	if r.code != status || (code != "" && !strings.Contains(r.body, `"code":"`+code+`"`)) {
		t.Fatalf("%s = %d %s, want %d %s", what, r.code, r.body, status, code)
	}
}

func approvedTextFx(t *testing.T, tag string) *tdFx {
	t.Helper()
	f := newTDFx(t, tag, "doc-"+tag)
	st, err := f.s.storeForOrg(context.Background(), f.o.id)
	if err != nil {
		t.Fatal(err)
	}
	f.st = st
	return f
}

// An approved review's text cannot be edited, and it still publishes as approved.
func TestApprovedTextEditOnApprovedReviewRefused(t *testing.T) {
	f := approvedTextFx(t, "atx1")
	rid := f.sendTo(f.rev)
	f.mustOK(f.decideAs(rid, f.rev, "contributor", "approved"), "approve")

	for _, who := range []struct{ email, role string }{{f.admin, "admin"}, {f.rev, "contributor"}} {
		wantCode(t, "edit by "+who.email, f.editReview(rid, who.email, who.role, "Changed after approval\n"), http.StatusConflict, CodeReviewApprovedNoEdits)
	}
	f.mustOK(f.mergeReviewID(rid), "merge")
	if strings.Contains(f.docText(), "Changed after approval") {
		t.Errorf("published text holds the refused edit:\n%s", f.docText())
	}
}

// An edit after a partial approval is not published with that approval; a new
// round makes the reviewers approve the current text, which then publishes.
func TestApprovedTextEditAfterPartialApprovalNeedsNewRound(t *testing.T) {
	f := approvedTextFx(t, "atx2")
	rid := f.sendTo(f.rev, f.contr)
	f.mustOK(f.decideAs(rid, f.rev, "contributor", "approved"), "first approval")
	f.mustOK(f.editReview(rid, f.admin, "admin", "Edited after the first approval\n"), "author edit while open")
	f.mustOK(f.decideAs(rid, f.contr, "contributor", "approved"), "second approval")
	if st := f.reviewStatus(rid); st != "approved" {
		t.Fatalf("status = %s, want approved", st)
	}
	before := f.docText()

	wantCode(t, "merge", f.mergeReviewID(rid), http.StatusConflict, CodeReviewChangedSinceApproval)
	if f.docText() != before || f.reviewStatus(rid) != "approved" {
		t.Fatalf("a refused merge changed something: status %s, text\n%s", f.reviewStatus(rid), f.docText())
	}

	// Send again: the approved review whose approvals are stale starts a new round.
	if again := f.sendTo(f.rev, f.contr); again != rid {
		t.Fatalf("resend made review %s, want a new round of %s", again, rid)
	}
	if st := f.reviewStatus(rid); st != "open" {
		t.Fatalf("status after resend = %s, want open", st)
	}
	f.mustOK(f.decideAs(rid, f.rev, "contributor", "approved"), "round 2 first approval")
	f.mustOK(f.decideAs(rid, f.contr, "contributor", "approved"), "round 2 second approval")
	f.mustOK(f.mergeReviewID(rid), "merge after the new round")
	if !strings.Contains(f.docText(), "Edited after the first approval") {
		t.Errorf("published text lacks the approved edit:\n%s", f.docText())
	}
}

// A review whose approvals match the text still gets awaiting_publication on a
// resend: only stale approvals open a new round.
func TestApprovedTextResendOfValidApprovalStillRefused(t *testing.T) {
	f := approvedTextFx(t, "atx3")
	rid := f.sendTo(f.rev)
	f.mustOK(f.decideAs(rid, f.rev, "contributor", "approved"), "approve")
	b, _ := jsonMarshal(map[string]any{"reviewers": []string{f.rev}})
	wantCode(t, "resend", f.docCall(f.s.handleReviewSend, http.MethodPost, string(b), "admin", f.admin), http.StatusConflict, CodeReviewAwaitingPublication)
}

// A proposed revision publishes when accepted as proposed, and not after the
// author edited it.
func TestApprovedTextAcceptProposal(t *testing.T) {
	t.Run("as proposed", func(t *testing.T) {
		f := approvedTextFx(t, "atx4")
		rid := f.sendTo(f.rev)
		f.mustOK(f.editReview(rid, f.rev, "contributor", "Reviewer proposal\n"), "reviewer edit")
		f.mustOK(f.decideAs(rid, f.rev, "contributor", "proposed_revision"), "propose")
		f.mustOK(f.acceptAndMerge(rid), "accept")
		if !strings.Contains(f.docText(), "Reviewer proposal") {
			t.Errorf("published text lacks the proposal:\n%s", f.docText())
		}
	})
	t.Run("edited by the author afterwards", func(t *testing.T) {
		f := approvedTextFx(t, "atx5")
		rid := f.sendTo(f.rev)
		f.mustOK(f.editReview(rid, f.rev, "contributor", "Reviewer proposal\n"), "reviewer edit")
		f.mustOK(f.decideAs(rid, f.rev, "contributor", "proposed_revision"), "propose")
		f.mustOK(f.editReview(rid, f.admin, "admin", "Author rewrote the proposal\n"), "author edit")
		before := f.docText()
		wantCode(t, "accept", f.acceptAndMerge(rid), http.StatusConflict, CodeReviewChangedSinceApproval)
		if f.reviewStatus(rid) != "changes_requested" || f.docText() != before {
			t.Fatalf("a refused accept changed something: status %s", f.reviewStatus(rid))
		}
		var asg string
		rawQuery(t, `SELECT status FROM review_assignments WHERE review_id = $1::int`, []any{rid}, &asg)
		if asg != "proposed_revision" {
			t.Errorf("assignment = %s after a refused accept, want proposed_revision", asg)
		}
	})
	t.Run("an approval given before the proposal", func(t *testing.T) {
		f := approvedTextFx(t, "atx6")
		rid := f.sendTo(f.rev, f.contr)
		f.mustOK(f.decideAs(rid, f.contr, "contributor", "approved"), "approval of the sent text")
		f.mustOK(f.editReview(rid, f.rev, "contributor", "Reviewer proposal\n"), "reviewer edit")
		f.mustOK(f.decideAs(rid, f.rev, "contributor", "proposed_revision"), "propose")
		wantCode(t, "accept", f.acceptAndMerge(rid), http.StatusConflict, CodeReviewChangedSinceApproval)
	})
}

func (f *tdFx) suggest(rid, who, text string) string {
	f.t.Helper()
	b, _ := jsonMarshal(map[string]any{"body": "suggestion", "quote": "body", "paragraph_index": 0, "suggestion_body": text})
	r := f.mustOK(f.call(f.s.handleAddReviewComment, http.MethodPost, "/api/v1/reviews/"+rid+"/comment", string(b), "contributor", who, "id", rid), "suggest")
	var c struct {
		ID int `json:"id"`
	}
	if err := json.Unmarshal([]byte(r.body), &c); err != nil || c.ID == 0 {
		f.t.Fatalf("comment response %s: %v", r.body, err)
	}
	return itoa(c.ID)
}

func (f *tdFx) acceptSuggestion(cid string) tdResp {
	return f.call(f.s.handleAcceptSuggestion, http.MethodPost, "/api/v1/comments/"+cid+"/accept", `{}`, "admin", f.admin, "id", cid)
}

// Accepting a comment suggestion writes the review branch: refused on an
// approved review, and an accept after a partial approval is not published
// with that approval.
func TestApprovedTextSuggestionAccept(t *testing.T) {
	t.Run("on an approved review", func(t *testing.T) {
		f := approvedTextFx(t, "atx7")
		rid := f.sendTo(f.rev)
		cid := f.suggest(rid, f.rev, "Suggested body")
		f.mustOK(f.decideAs(rid, f.rev, "contributor", "approved"), "approve")
		wantCode(t, "accept suggestion", f.acceptSuggestion(cid), http.StatusConflict, CodeReviewApprovedNoEdits)
		f.mustOK(f.mergeReviewID(rid), "merge")
		if strings.Contains(f.docText(), "Suggested body") {
			t.Errorf("published text holds the refused suggestion:\n%s", f.docText())
		}
	})
	t.Run("after a partial approval", func(t *testing.T) {
		f := approvedTextFx(t, "atx8")
		rid := f.sendTo(f.rev, f.contr)
		cid := f.suggest(rid, f.contr, "Suggested body")
		f.mustOK(f.decideAs(rid, f.rev, "contributor", "approved"), "first approval")
		f.mustOK(f.acceptSuggestion(cid), "accept suggestion while open")
		f.mustOK(f.decideAs(rid, f.contr, "contributor", "approved"), "second approval")
		wantCode(t, "merge", f.mergeReviewID(rid), http.StatusConflict, CodeReviewChangedSinceApproval)
	})
}

// Auto-merge does not publish a review whose approvals are stale; the review
// stays approved and the failure is recorded.
func TestApprovedTextAutoMergeRefusesStale(t *testing.T) {
	f := approvedTextFx(t, "atx9")
	pol := &db.ApprovalPolicy{Name: "auto", PathPattern: "*", MinApprovals: 1, RequiredRoles: []string{}, RequiredUsers: []string{}, AutoMerge: true, Active: true}
	if err := f.s.db.CreateApprovalPolicy(context.Background(), f.o.id, pol); err != nil {
		t.Fatal(err)
	}
	rid := f.sendTo(f.rev, f.contr)
	f.mustOK(f.decideAs(rid, f.rev, "contributor", "approved"), "first approval")
	f.mustOK(f.editReview(rid, f.admin, "admin", "Edited after the first approval\n"), "author edit while open")
	before := f.docText()
	f.mustOK(f.decideAs(rid, f.contr, "contributor", "approved"), "last approval")
	if st := f.reviewStatus(rid); st != "approved" {
		t.Fatalf("status = %s, want approved (not auto-merged)", st)
	}
	if f.docText() != before {
		t.Errorf("auto-merge published stale text:\n%s", f.docText())
	}
	var n int
	rawQuery(t, `SELECT count(*) FROM activity WHERE review_id = $1::int AND action = 'auto_merge_failed'`, []any{rid}, &n)
	if n != 1 {
		t.Errorf("auto_merge_failed rows = %d, want 1", n)
	}

	// Control: approvals on the text auto-merge.
	g := approvedTextFx(t, "atx10")
	if err := g.s.db.CreateApprovalPolicy(context.Background(), g.o.id, &db.ApprovalPolicy{Name: "auto", PathPattern: "*", MinApprovals: 1, RequiredRoles: []string{}, RequiredUsers: []string{}, AutoMerge: true, Active: true}); err != nil {
		t.Fatal(err)
	}
	rid2 := g.sendTo(g.rev)
	g.mustOK(g.editReview(rid2, g.rev, "contributor", "Edited before approval\n"), "edit before approval")
	g.mustOK(g.decideAs(rid2, g.rev, "contributor", "approved"), "approve")
	if st := g.reviewStatus(rid2); st != "merged" {
		t.Errorf("status = %s, want merged by auto-merge", st)
	}
	if !strings.Contains(g.docText(), "Edited before approval") {
		t.Errorf("auto-merged text lacks the approved edit:\n%s", g.docText())
	}
}

// moveByPush renames a document file in a clone and pushes it: same bytes, new
// path. The review branch still holds the file at the old path.
func (p *pushFx) moveByPush(from, to string) {
	p.t.Helper()
	dir := p.clone()
	for _, args := range [][]string{{"mv", from, to}, {"commit", "-q", "-m", "move"}, {"push", "origin", "HEAD"}} {
		if out, err := p.git(dir, args...); err != nil {
			p.t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	p.reopen()
}

// wantMovedRefusal: a review with reviewer edits whose document a push moved
// is refused with the 409 that names the move, not a 500 from reading the
// review branch at the new path.
func wantMovedRefusal(t *testing.T, what string, r tdResp) {
	t.Helper()
	if r.code != http.StatusConflict || !strings.Contains(r.body, "the document moved and the review has reviewer edits") {
		t.Fatalf("%s = %d %s, want 409 naming the move", what, r.code, r.body)
	}
}

// A document moved by a push after the reviewer edited the review branch: all
// three ways to publish refuse with the 409 that names the move, and nothing
// changes.
func TestApprovedTextMovedDocumentWithReviewerEdits(t *testing.T) {
	t.Run("publish", func(t *testing.T) {
		p := newPushFx(t, "atx11", "base-doc")
		d := p.withDoc("mv-pub", "mv")
		rid := d.sendTo(p.rev)
		d.mustOK(d.editReview(rid, p.rev, "contributor", "Reviewer edit\n"), "reviewer edit")
		d.mustOK(d.decideAs(rid, p.rev, "contributor", "approved"), "approve")
		p.moveByPush("documents/test/mv-pub.md", "documents/test/mv-pub-moved.md")
		d = p.doc("mv-pub")
		before := d.docText()
		wantMovedRefusal(t, "merge", d.mergeReviewID(rid))
		if d.reviewStatus(rid) != "approved" || d.docText() != before {
			t.Fatalf("a refused merge changed something: status %s, text\n%s", d.reviewStatus(rid), d.docText())
		}
	})
	t.Run("accept and publish", func(t *testing.T) {
		p := newPushFx(t, "atx12", "base-doc")
		d := p.withDoc("mv-acc", "mv")
		rid := d.sendTo(p.rev)
		d.mustOK(d.editReview(rid, p.rev, "contributor", "Reviewer proposal\n"), "reviewer edit")
		d.mustOK(d.decideAs(rid, p.rev, "contributor", "proposed_revision"), "propose")
		p.moveByPush("documents/test/mv-acc.md", "documents/test/mv-acc-moved.md")
		d = p.doc("mv-acc")
		before := d.docText()
		wantMovedRefusal(t, "accept", d.acceptAndMerge(rid))
		if d.reviewStatus(rid) != "changes_requested" || d.docText() != before {
			t.Fatalf("a refused accept changed something: status %s, text\n%s", d.reviewStatus(rid), d.docText())
		}
		var asg string
		rawQuery(t, `SELECT status FROM review_assignments WHERE review_id = $1::int`, []any{rid}, &asg)
		if asg != "proposed_revision" {
			t.Errorf("assignment = %s after a refused accept, want proposed_revision", asg)
		}
	})
	t.Run("auto-publish", func(t *testing.T) {
		p := newPushFx(t, "atx13", "base-doc")
		pol := &db.ApprovalPolicy{Name: "auto", PathPattern: "*", MinApprovals: 1, RequiredRoles: []string{}, RequiredUsers: []string{}, AutoMerge: true, Active: true}
		if err := p.s.db.CreateApprovalPolicy(context.Background(), p.o.id, pol); err != nil {
			t.Fatal(err)
		}
		d := p.withDoc("mv-auto", "mv")
		rid := d.sendTo(p.rev)
		d.mustOK(d.editReview(rid, p.rev, "contributor", "Reviewer edit\n"), "reviewer edit")
		p.moveByPush("documents/test/mv-auto.md", "documents/test/mv-auto-moved.md")
		d = p.doc("mv-auto")
		before := d.docText()
		d.mustOK(d.decideAs(rid, p.rev, "contributor", "approved"), "approve")
		if d.reviewStatus(rid) != "approved" || d.docText() != before {
			t.Fatalf("auto-merge changed something: status %s, text\n%s", d.reviewStatus(rid), d.docText())
		}
		var detail string
		rawQuery(t, `SELECT detail FROM activity WHERE review_id = $1::int AND action = 'auto_merge_failed'`, []any{rid}, &detail)
		if !strings.Contains(detail, "the document moved and the review has reviewer edits") {
			t.Errorf("auto_merge_failed detail = %q, want the move named", detail)
		}
	})
}
