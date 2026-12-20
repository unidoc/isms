package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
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
