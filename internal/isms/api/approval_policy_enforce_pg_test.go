package api

// Postgres-gated tests for enforcing approval policies on every way a review
// publishes (#591): accept-and-merge, the merge and policy-status details, and
// refusing (not allowing) when the policy check itself fails. Run with:
//
//	ISMS_TEST_DATABASE_URL=... go test ./internal/isms/api/ -run ApprovalPolicyEnforce

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"isms.sh/internal/isms/db"
)

func (f *tdFx) addPolicyRow(p db.ApprovalPolicy) {
	f.t.Helper()
	if p.RequiredRoles == nil {
		p.RequiredRoles = []string{}
	}
	if p.RequiredUsers == nil {
		p.RequiredUsers = []string{}
	}
	p.Name, p.Active = "p "+p.PathPattern, true
	if err := f.s.db.CreateApprovalPolicy(context.Background(), f.o.id, &p); err != nil {
		f.t.Fatalf("CreateApprovalPolicy: %v", err)
	}
}

func (f *tdFx) approvedRecords(rid string) (n int) {
	f.t.Helper()
	rawQuery(f.t, `SELECT count(*) FROM approvals WHERE review_id = $1::int AND decision = 'approved'`, []any{rid}, &n)
	return
}

// proposedRevisionReview sends the document to f.rev, who edits the review
// branch and proposes the revision: the review is changes_requested.
func (f *tdFx) proposedRevisionReview() string {
	f.t.Helper()
	f.save("text\n")
	rid := mustReviewID(f.t, f.sendReviewers(f.rev))
	b, _ := json.Marshal(map[string]string{"content": "---\ndocument_id: " + f.docID + "\ntitle: Test Doc\nversion: \"1.0\"\nstatus: draft\n---\nrevised by the reviewer\n"})
	f.mustOK(f.call(f.s.handleUpdateReviewContent, http.MethodPut, "/api/v1/reviews/"+rid+"/content", string(b), "contributor", f.rev, "id", rid), "reviewer edits")
	f.mustOK(f.decide(rid, f.rev, "proposed_revision"), "propose")
	if st := f.reviewStatus(rid); st != "changes_requested" {
		f.t.Fatalf("precondition: review is %s", st)
	}
	return rid
}

func TestApprovalPolicyEnforceAcceptAndMerge(t *testing.T) {
	f := newTDFx(t, "pol591e", "enf-doc")
	f.addPolicyRow(db.ApprovalPolicy{PathPattern: "*", MinApprovals: 2})
	rid := f.proposedRevisionReview()

	r := f.acceptAndMerge(rid)
	if r.code != http.StatusForbidden || !strings.Contains(r.body, "approval policy requirements not met") || !strings.Contains(r.body, "need 2 approval(s), have 1") {
		t.Fatalf("accept-and-merge with one of two approvals = %d %s, want the merge 403 body", r.code, r.body)
	}
	if st := f.reviewStatus(rid); st != "changes_requested" {
		t.Errorf("review is %s after the refusal, want changes_requested", st)
	}
	if a := f.assignment(rid, f.rev); a != "proposed_revision" {
		t.Errorf("assignment is %s after the refusal, want proposed_revision", a)
	}
	if n := f.approvedRecords(rid); n != 0 {
		t.Errorf("%d approved records after the refusal", n)
	}

	// A manager without an assignment adds the second approval; the proposer counts as the first.
	f.mustOK(f.call(f.s.handleReviewApprove, http.MethodPost, "/api/v1/reviews/"+rid+"/approve",
		`{"decision":"approved","comment":"second"}`, "manager", f.mgr, "id", rid), "unassigned manager approves")
	f.mustOK(f.acceptAndMerge(rid), "accept-and-merge with both")
	if st := f.reviewStatus(rid); st != "merged" {
		t.Errorf("review is %s, want merged", st)
	}
}

func TestApprovalPolicyEnforceDetailsAndPattern(t *testing.T) {
	f := newTDFx(t, "pol591d", "det-doc")
	f.addPolicyRow(db.ApprovalPolicy{PathPattern: "*", MinApprovals: 1, RequiredUsers: []string{"Nobody@Pol591d.Test"}, RequiredRoles: []string{"admin"}})
	f.save("text\n")
	rid := f.sendAndApprove()

	m := f.mergeReviewID(rid)
	if m.code != http.StatusForbidden || !strings.Contains(m.body, "approval required from nobody@pol591d.test") || !strings.Contains(m.body, "approval required from role admin") {
		t.Errorf("merge = %d %s, want details naming the missing user and role", m.code, m.body)
	}
	r := f.call(f.s.handleReviewPolicyStatus, http.MethodGet, "/api/v1/reviews/"+rid+"/policy-status", "", "manager", f.mgr, "id", rid)
	var out struct {
		DocumentPath string `json:"document_path"`
		Policies     []struct {
			PathPattern      string   `json:"path_pattern"`
			Details          []string `json:"details"`
			MinApprovals     int      `json:"min_approvals"`
			CurrentApprovals int      `json:"current_approvals"`
			MissingUsers     []string `json:"missing_users"`
			MissingRoles     []string `json:"missing_roles"`
		} `json:"policies"`
	}
	if err := json.Unmarshal([]byte(r.body), &out); err != nil || len(out.Policies) != 1 {
		t.Fatalf("policy-status = %d %s (%v)", r.code, r.body, err)
	}
	if out.Policies[0].PathPattern != "*" {
		t.Errorf("path_pattern = %q, want the policy's pattern *", out.Policies[0].PathPattern)
	}
	// The review page renders these fields.
	if p := out.Policies[0]; p.MinApprovals != 1 || p.CurrentApprovals != 1 ||
		strings.Join(p.MissingUsers, ",") != "nobody@pol591d.test" || strings.Join(p.MissingRoles, ",") != "admin" {
		t.Errorf("policy-status counts = min %d, current %d, missing users %v, roles %v", p.MinApprovals, p.CurrentApprovals, p.MissingUsers, p.MissingRoles)
	}
	if !strings.HasPrefix(out.DocumentPath, "documents/") {
		t.Errorf("document_path = %q, want the document path", out.DocumentPath)
	}
	if d := strings.Join(out.Policies[0].Details, "|"); !strings.Contains(d, "approval required from nobody@pol591d.test") || !strings.Contains(d, "approval required from role admin") {
		t.Errorf("policy-status details = %q", d)
	}
}

func TestApprovalPolicyEnforceFailsClosed(t *testing.T) {
	f := newTDFx(t, "pol591f", "fc-doc")
	f.addPolicyRow(db.ApprovalPolicy{PathPattern: "*", MinApprovals: 1, AutoMerge: true})
	f.save("text\n")
	b, _ := jsonMarshal(map[string]any{"reviewers": []string{f.rev}})
	r := f.mustOK(f.docCall(f.s.handleReviewSend, http.MethodPost, string(b), "admin", f.admin), "send")
	rid := reviewIDOf(t, r.body)
	// A second review for accept-and-merge, on another document.
	g := f.doc("fc-doc2")
	f.mustOK(f.createDocument("fc-doc2", "Two"), "create")
	pid := g.proposedRevisionReview()

	f.s.checkPolicy = func(context.Context, int, string, []db.ReviewAssignment, ...db.Approval) (*db.PolicyStatus, error) {
		return nil, errors.New("policy lookup down")
	}
	t.Cleanup(func() { f.s.checkPolicy = nil })

	// The decision is recorded, the auto-merge is skipped.
	f.mustOK(f.decide(rid, f.rev, "approved"), "approve")
	if st := f.reviewStatus(rid); st != "approved" {
		t.Errorf("review is %s after the approve, want approved (not auto-merged)", st)
	}
	if n := f.approvedRecords(rid); n != 1 {
		t.Errorf("%d approved records, want the decision recorded", n)
	}
	if m := f.mergeReviewID(rid); m.code < 500 {
		t.Errorf("merge with a failing policy check = %d %s, want 5xx", m.code, m.body)
	}
	if st := f.reviewStatus(rid); st != "approved" {
		t.Errorf("review is %s after the refused merge", st)
	}
	if ps := f.call(f.s.handleReviewPolicyStatus, http.MethodGet, "/api/v1/reviews/"+rid+"/policy-status", "", "manager", f.mgr, "id", rid); ps.code < 500 {
		t.Errorf("policy-status with a failing check = %d %s, want 5xx", ps.code, ps.body)
	}
	if a := f.acceptAndMerge(pid); a.code < 500 {
		t.Errorf("accept-and-merge with a failing check = %d %s, want 5xx", a.code, a.body)
	}
	if st := f.reviewStatus(pid); st != "changes_requested" {
		t.Errorf("review is %s after the refused accept-and-merge", st)
	}
}

// A review whose document id the repository index cannot resolve must not be
// checked against the bare id, which only a "*" policy matches: the check cannot
// run, so publishing is refused like any other failed check.
func TestApprovalPolicyEnforceUnresolvedDocumentFailsClosed(t *testing.T) {
	f := newTDFx(t, "pol591u", "unres-doc")
	f.addPolicyRow(db.ApprovalPolicy{PathPattern: "test", MinApprovals: 2})
	pid := f.proposedRevisionReview()
	// An approved review, for the plain merge, on a second document.
	g := f.doc("unres-doc2")
	f.mustOK(f.createDocument("unres-doc2", "Two"), "create")
	rid := g.sendAndApprove()

	// The index reads only the first 500 bytes of a file, so an id further down
	// is not indexed: the document stays in the repository but cannot be found by id.
	hideID := func(docID string) {
		t.Helper()
		abs := f.st.FindDocumentByID(docID)
		if abs == "" {
			t.Fatalf("precondition: %s not indexed", docID)
		}
		content := "---\ndescription: " + strings.Repeat("x", 600) + "\ndocument_id: " + docID + "\ntitle: Test Doc\nversion: \"1.0\"\nstatus: draft\n---\ntext\n"
		if _, err := f.st.CommitFile(abs, []byte(content), "Test", "test@example.com", "move id down"); err != nil {
			t.Fatal(err)
		}
		if f.st.FindDocumentByID(docID) != "" {
			t.Fatalf("precondition: %s still indexed", docID)
		}
	}
	hideID(f.docID)
	hideID(g.docID)

	n, _ := strconv.Atoi(pid)
	review, err := f.s.db.GetReview(context.Background(), f.o.id, n)
	if err != nil {
		t.Fatal(err)
	}
	// Merge and auto-merge run this same check.
	if _, _, err := f.s.reviewPolicy(context.Background(), f.o.id, review, nil, nil); !errors.Is(err, errReviewDocumentNotFound) {
		t.Errorf("policy check for an unresolved document = %v, want errReviewDocumentNotFound", err)
	}
	// The document's state, not a server failure: 409, as before the policy check
	// refused it (the incarnation check answered the merge the same way).
	const gone = "the document no longer exists"
	if ps := f.call(f.s.handleReviewPolicyStatus, http.MethodGet, "/api/v1/reviews/"+pid+"/policy-status", "", "manager", f.mgr, "id", pid); ps.code != http.StatusConflict || !strings.Contains(ps.body, gone) {
		t.Errorf("policy-status for an unresolved document = %d %s, want 409", ps.code, ps.body)
	}
	if m := f.mergeReviewID(rid); m.code != http.StatusConflict || !strings.Contains(m.body, gone) {
		t.Errorf("merge for an unresolved document = %d %s, want 409", m.code, m.body)
	}
	if st := f.reviewStatus(rid); st != "approved" {
		t.Errorf("review is %s after the refused merge, want approved", st)
	}
	if a := f.acceptAndMerge(pid); a.code != http.StatusConflict || !strings.Contains(a.body, gone) {
		t.Errorf("accept-and-merge for an unresolved document = %d %s, want 409", a.code, a.body)
	}
	if st := f.reviewStatus(pid); st != "changes_requested" {
		t.Errorf("review is %s after the refused accept-and-merge, want changes_requested", st)
	}
	if n := f.approvedRecords(pid); n != 0 {
		t.Errorf("%d approved records after the refused accept-and-merge", n)
	}
}
