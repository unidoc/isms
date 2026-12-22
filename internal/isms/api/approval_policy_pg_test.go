package api

// Postgres-gated tests for approval policies matching documents (#591): the
// documented folder pattern (iso27001/clauses) must apply to a document whose
// repo path is documents/iso27001/clauses/..., and the create/update handlers
// store a normalized pattern. Run with:
//
//	ISMS_TEST_DATABASE_URL=... go test ./internal/isms/api/ -run ApprovalPolicy

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"isms.sh/internal/isms/db"
)

// policyDocFx is a document in documents/iso27001/clauses/ with one assigned
// reviewer, sent for review.
func policyDocFx(t *testing.T, tag string) *tdFx {
	t.Helper()
	f := newTDFx(t, tag, "seed-"+tag)
	body := `{"folder":"iso27001/clauses","filename":"4-1.md","document_id":"iso-4-1","title":"Context"}`
	f.mustOK(f.call(f.s.handleCreateDocument, http.MethodPost, "/api/v1/documents", body, "manager", f.mgr, "", ""), "create document")
	g := f.doc("iso-4-1")
	g.save("clause text\n")
	return g
}

func (f *tdFx) addPolicy(pattern string, min int) {
	f.t.Helper()
	p := &db.ApprovalPolicy{Name: "p " + pattern, PathPattern: pattern, MinApprovals: min, RequiredRoles: []string{}, RequiredUsers: []string{}, Active: true}
	if err := f.s.db.CreateApprovalPolicy(context.Background(), f.o.id, p); err != nil {
		f.t.Fatalf("CreateApprovalPolicy: %v", err)
	}
}

func (f *tdFx) policyStatus(rid string) (code int, out struct {
	Policies []struct {
		PolicyName string `json:"policy_name"`
	} `json:"policies"`
	AllSatisfied bool `json:"all_satisfied"`
}) {
	f.t.Helper()
	r := f.call(f.s.handleReviewPolicyStatus, http.MethodGet, "/api/v1/reviews/"+rid+"/policy-status", "", "manager", f.mgr, "id", rid)
	if err := json.Unmarshal([]byte(r.body), &out); err != nil {
		f.t.Fatalf("policy-status %d %s: %v", r.code, r.body, err)
	}
	return r.code, out
}

func TestApprovalPolicyAppliesToTheDocumentedFolderPattern(t *testing.T) {
	for i, pattern := range []string{"iso27001/clauses", "documents/iso27001/clauses", "ISO27001/Clauses/"} {
		t.Run(pattern, func(t *testing.T) {
			f := policyDocFx(t, "pol591a"+string(rune('a'+i)))
			f.addPolicy(pattern, 2)

			b, _ := jsonMarshal(map[string]any{"reviewers": []string{f.rev}})
			r := f.mustOK(f.docCall(f.s.handleReviewSend, http.MethodPost, string(b), "admin", f.admin), "send")
			rid := reviewIDOf(t, r.body)
			f.mustOK(f.call(f.s.handleReviewApprove, http.MethodPost, "/api/v1/reviews/"+rid+"/approve",
				`{"decision":"approved","comment":"ok"}`, "contributor", f.rev, "id", rid), "assigned reviewer approves")

			code, st := f.policyStatus(rid)
			if code != http.StatusOK || len(st.Policies) != 1 || st.AllSatisfied {
				t.Fatalf("policy-status = %d, policies %d, all_satisfied %v; want the policy listed and unmet", code, len(st.Policies), st.AllSatisfied)
			}
			if m := f.mergeReviewID(rid); m.code != http.StatusForbidden {
				t.Fatalf("merge with one of two approvals = %d %s, want 403", m.code, m.body)
			}

			// A manager without an assignment gives the second approval.
			f.mustOK(f.call(f.s.handleReviewApprove, http.MethodPost, "/api/v1/reviews/"+rid+"/approve",
				`{"decision":"approved","comment":"second"}`, "manager", f.mgr, "id", rid), "unassigned manager approves")
			if _, st := f.policyStatus(rid); !st.AllSatisfied {
				t.Errorf("policy-status after the second approval: all_satisfied false")
			}
			if m := f.mergeReviewID(rid); m.code != http.StatusOK {
				t.Fatalf("merge with both approvals = %d %s, want 200", m.code, m.body)
			}
		})
	}
}

func TestApprovalPolicyMixedCaseRequiredUserIsSatisfied(t *testing.T) {
	f := policyDocFx(t, "pol591m")
	// A row stored before the handlers normalized, and a mixed-case user email.
	p := &db.ApprovalPolicy{Name: "mixed", PathPattern: "iso27001/clauses", MinApprovals: 1, RequiredRoles: []string{}, RequiredUsers: []string{"Rev@Pol591m.Test"}, Active: true}
	if err := f.s.db.CreateApprovalPolicy(context.Background(), f.o.id, p); err != nil {
		t.Fatal(err)
	}
	b, _ := jsonMarshal(map[string]any{"reviewers": []string{f.rev}})
	r := f.mustOK(f.docCall(f.s.handleReviewSend, http.MethodPost, string(b), "admin", f.admin), "send")
	rid := reviewIDOf(t, r.body)
	f.mustOK(f.call(f.s.handleReviewApprove, http.MethodPost, "/api/v1/reviews/"+rid+"/approve",
		`{"decision":"approved","comment":"ok"}`, "contributor", f.rev, "id", rid), "approve")
	if code, st := f.policyStatus(rid); code != http.StatusOK || len(st.Policies) != 1 || !st.AllSatisfied {
		t.Errorf("policy-status = %d, policies %d, all_satisfied %v; want the required user satisfied", code, len(st.Policies), st.AllSatisfied)
	}
}

func TestApprovalPolicyHandlersNormalizeAndValidate(t *testing.T) {
	f := newTDFx(t, "pol591h", "seed-h")
	post := func(body string) tdResp {
		return f.call(f.s.handleAdminCreatePolicy, http.MethodPost, "/api/v1/admin/policies", body, "admin", f.admin, "", "")
	}
	create := post(`{"name":"n","path_pattern":" ./Documents/ISO27001\\Clauses/* ","min_approvals":1,"required_users":[" Alice@Example.com ","","BOB@example.com"]}`)
	f.mustOK(create, "create")
	var p db.ApprovalPolicy
	if err := json.Unmarshal([]byte(create.body), &p); err != nil {
		t.Fatal(err)
	}
	if p.PathPattern != "iso27001/clauses" {
		t.Errorf("stored pattern = %q, want iso27001/clauses", p.PathPattern)
	}
	if got := strings.Join(p.RequiredUsers, ","); got != "alice@example.com,bob@example.com" {
		t.Errorf("stored required_users = %q", got)
	}
	if w := post(`{"name":"n","path_pattern":"documents/*","min_approvals":1}`); w.code != http.StatusCreated || !strings.Contains(w.body, `"path_pattern":"*"`) {
		t.Errorf("documents/* = %d %s, want stored as *", w.code, w.body)
	}

	for _, bad := range []string{"/", "./", "documents/../x", "a/../b", "iso*", "iso27001/*/x", "*/x", "**", "a/**", "   ", "documents/documents", "documents/documents/x"} {
		want := CodePolicyPatternInvalid
		switch {
		case strings.TrimSpace(strings.Trim(bad, "./")) == "":
			want = CodeRequired
		case strings.HasPrefix(bad, "documents/documents"):
			want = CodePolicyPatternDocumentsFolder
		}
		if w := post(`{"name":"n","path_pattern":"` + bad + `","min_approvals":1}`); w.code != http.StatusBadRequest || !strings.Contains(w.body, `"code":"`+want+`"`) {
			t.Errorf("create with pattern %q = %d %s, want 400 %s", bad, w.code, w.body, want)
		}
	}

	put := func(pattern string) tdResp {
		return f.call(f.s.handleAdminUpdatePolicy, http.MethodPut, "/api/v1/admin/policies/"+itoa(p.ID),
			`{"path_pattern":"`+pattern+`","required_users":["Carol@Example.com"]}`, "admin", f.admin, "id", itoa(p.ID))
	}
	if w := put("Documents/Policies/"); w.code != http.StatusOK || !strings.Contains(w.body, `"path_pattern":"policies"`) || !strings.Contains(w.body, `"carol@example.com"`) {
		t.Errorf("update = %d %s, want the normalized pattern and user", w.code, w.body)
	}
	for _, bad := range []string{"..", "a/*/b", "x*"} {
		if w := put(bad); w.code != http.StatusBadRequest || !strings.Contains(w.body, `"code":"`+CodePolicyPatternInvalid+`"`) {
			t.Errorf("update with pattern %q = %d %s, want 400 %s", bad, w.code, w.body, CodePolicyPatternInvalid)
		}
	}

	// Required roles are stored trimmed, lowercase and once each; a role no member
	// can have is refused on create and on update, naming the role.
	roles := post(`{"name":"r","path_pattern":"policies","min_approvals":1,"required_roles":[" Manager ","manager","","ADMIN"]}`)
	if roles.code != http.StatusCreated || !strings.Contains(roles.body, `"required_roles":["manager","admin"]`) {
		t.Errorf("create with roles = %d %s, want stored as [manager admin]", roles.code, roles.body)
	}
	if w := post(`{"name":"r","path_pattern":"policies","min_approvals":1,"required_roles":["Managers"]}`); w.code != http.StatusBadRequest ||
		!strings.Contains(w.body, `"code":"`+CodePolicyRoleInvalid+`"`) || !strings.Contains(w.body, `managers`) {
		t.Errorf("create with role Managers = %d %s, want 400 %s naming managers", w.code, w.body, CodePolicyRoleInvalid)
	}
	if w := f.call(f.s.handleAdminUpdatePolicy, http.MethodPut, "/api/v1/admin/policies/"+itoa(p.ID),
		`{"required_roles":["manager","owner"]}`, "admin", f.admin, "id", itoa(p.ID)); w.code != http.StatusBadRequest ||
		!strings.Contains(w.body, `"code":"`+CodePolicyRoleInvalid+`"`) {
		t.Errorf("update with role owner = %d %s, want 400 %s", w.code, w.body, CodePolicyRoleInvalid)
	}

	// The refused updates left the stored policy alone.
	got, err := f.s.db.GetApprovalPolicy(context.Background(), f.o.id, p.ID)
	if err != nil || got.PathPattern != "policies" || len(got.RequiredRoles) != 0 {
		t.Errorf("stored policy after refused updates: %+v (%v)", got, err)
	}
}

// matched_documents counts the org's documents each pattern matches, whatever
// the form of the pattern, for active and inactive policies alike.
func TestApprovalPolicyListCountsMatchedDocuments(t *testing.T) {
	f := newTDFx(t, "pol591c", "seed-c") // one document under documents/test/
	for _, d := range []struct{ folder, id string }{
		{"iso27001/clauses", "c-4-1"}, {"iso27001/clauses", "c-4-2"}, {"iso27001/clauses/sub", "c-4-3"},
		{"iso27001/policies", "c-pol"}, {"elsewhere", "c-else"},
	} {
		body := `{"folder":"` + d.folder + `","filename":"` + d.id + `.md","document_id":"` + d.id + `","title":"T"}`
		f.mustOK(f.call(f.s.handleCreateDocument, http.MethodPost, "/api/v1/documents", body, "manager", f.mgr, "", ""), "create "+d.id)
	}
	for _, pattern := range []string{"iso27001/clauses", "documents/iso27001/clauses", "*", "nonexistent/folder", "ISO27001/"} {
		f.addPolicyRow(db.ApprovalPolicy{PathPattern: pattern, MinApprovals: 1})
	}
	inactive := &db.ApprovalPolicy{Name: "off", PathPattern: "iso27001/policies", MinApprovals: 1, RequiredRoles: []string{}, RequiredUsers: []string{}, Active: true}
	if err := f.s.db.CreateApprovalPolicy(context.Background(), f.o.id, inactive); err != nil {
		t.Fatal(err)
	}
	inactive.Active = false
	if err := f.s.db.UpdateApprovalPolicy(context.Background(), f.o.id, inactive); err != nil {
		t.Fatal(err)
	}

	r := f.mustOK(f.call(f.s.handleAdminListPolicies, http.MethodGet, "/api/v1/admin/policies", "", "admin", f.admin, "", ""), "list")
	var out struct {
		Data []struct {
			PathPattern      string `json:"path_pattern"`
			Active           bool   `json:"active"`
			MatchedDocuments *int   `json:"matched_documents"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(r.body), &out); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"iso27001/clauses": 3, "documents/iso27001/clauses": 3, "*": 6, "nonexistent/folder": 0, "ISO27001/": 4}
	if len(out.Data) != 6 {
		t.Fatalf("listed %d policies, want 6: %s", len(out.Data), r.body)
	}
	for _, p := range out.Data {
		w, ok := want[p.PathPattern]
		if !p.Active {
			w, ok = 1, true
		}
		if !ok {
			continue
		}
		if p.MatchedDocuments == nil || *p.MatchedDocuments != w {
			t.Errorf("policy %q (active %v): matched_documents = %v, want %d", p.PathPattern, p.Active, p.MatchedDocuments, w)
		}
	}
}

// An approval record whose author has no users row is an unknown identity: it
// counts as an approval, not as a human one.
func TestApprovalPolicyUnknownApproverIsNotHuman(t *testing.T) {
	f := newTDFx(t, "pol591u", "unk-doc")
	f.addPolicyRow(db.ApprovalPolicy{PathPattern: "*", MinApprovals: 1, RequireHuman: true})
	f.save("text\n")
	rid := mustReviewID(t, f.sendReviewers(f.rev))
	rv, err := f.s.db.GetReview(context.Background(), f.o.id, atoiT(t, rid))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.db.AddApproval(context.Background(), f.o.id, &db.Approval{ReviewID: &rv.ID, DocumentID: rv.DocumentID, Version: rv.Version, Round: rv.Round, Decision: "approved", ApprovedBy: "ghost@nowhere.test"}); err != nil {
		t.Fatal(err)
	}
	if code, st := f.policyStatus(rid); code != http.StatusOK || len(st.Policies) != 1 || st.AllSatisfied {
		t.Errorf("policy-status = %d, policies %d, all_satisfied %v; want unmet (no human approved)", code, len(st.Policies), st.AllSatisfied)
	}
}

// Control for the fail-closed test: with a working check the same review
// auto-merges.
func TestApprovalPolicyEnforceAutoMergeControl(t *testing.T) {
	f := newTDFx(t, "pol591g", "am-doc")
	f.addPolicyRow(db.ApprovalPolicy{PathPattern: "*", MinApprovals: 1, AutoMerge: true})
	f.save("text\n")
	rid := mustReviewID(t, f.sendReviewers(f.rev))
	f.mustOK(f.decide(rid, f.rev, "approved"), "approve")
	if st := f.reviewStatus(rid); st != "merged" {
		t.Errorf("review is %s, want merged by the auto-merge policy", st)
	}
}

// Two policies match a document under iso27001/clauses: the deeper pattern applies.
// A document elsewhere only matches the wildcard.
func TestApprovalPolicyMostSpecificAppliesThroughTheAPI(t *testing.T) {
	f := policyDocFx(t, "pol591s")
	f.addPolicyRow(db.ApprovalPolicy{PathPattern: "*", MinApprovals: 1})
	f.addPolicyRow(db.ApprovalPolicy{PathPattern: "iso27001/clauses", MinApprovals: 2})
	rid := f.sendAndApprove()
	_, st := f.policyStatus(rid)
	if len(st.Policies) != 1 || st.Policies[0].PolicyName != "p iso27001/clauses" || st.AllSatisfied {
		t.Fatalf("policy-status = %+v, want the iso27001/clauses policy, unmet", st)
	}
	if m := f.mergeReviewID(rid); m.code != http.StatusForbidden {
		t.Errorf("merge with one of two approvals = %d %s, want 403", m.code, m.body)
	}

	g := f.doc("seed-pol591s") // documents/test/..., only the wildcard matches
	g.save("elsewhere\n")
	rid2 := g.sendAndApprove()
	if _, st := g.policyStatus(rid2); len(st.Policies) != 1 || st.Policies[0].PolicyName != "p *" || !st.AllSatisfied {
		t.Fatalf("policy-status elsewhere = %+v, want the wildcard policy, met", st)
	}
	g.mustOK(g.mergeReviewID(rid2), "merge elsewhere")
}

func atoiT(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// Approvals of an earlier round do not count for the rewritten content: the
// required user has to approve again after a resubmit.
func TestApprovalPolicyOnlyCurrentRoundApprovalsCount(t *testing.T) {
	f := newTDFx(t, "pol591r", "rnd-doc")
	f.addPolicyRow(db.ApprovalPolicy{PathPattern: "*", MinApprovals: 1, RequiredUsers: []string{f.mgr}})
	f.save("v1\n")
	rid := mustReviewID(t, f.sendReviewers(f.rev))
	f.mustOK(f.call(f.s.handleReviewApprove, http.MethodPost, "/api/v1/reviews/"+rid+"/approve",
		`{"decision":"approved","comment":"round 1"}`, "manager", f.mgr, "id", rid), "manager approves round 1")
	f.mustOK(f.decide(rid, f.rev, "changes_requested"), "reviewer requests changes")
	f.save("v2\n")
	f.mustOK(f.sendReviewers(f.rev), "author resubmits")
	if r, err := f.s.db.GetReview(context.Background(), f.o.id, atoiT(t, rid)); err != nil || r.Round != 2 {
		t.Fatalf("precondition: review %+v (%v), want round 2", r, err)
	}
	f.mustOK(f.decide(rid, f.rev, "approved"), "reviewer approves round 2")

	_, st := f.policyStatus(rid)
	if len(st.Policies) != 1 || st.AllSatisfied {
		t.Fatalf("policy-status = %+v, want the required manager unmet in round 2", st)
	}
	if m := f.mergeReviewID(rid); m.code != http.StatusForbidden || !strings.Contains(m.body, "approval required from "+f.mgr) {
		t.Errorf("merge = %d %s, want 403 naming %s", m.code, m.body, f.mgr)
	}
	f.mustOK(f.call(f.s.handleReviewApprove, http.MethodPost, "/api/v1/reviews/"+rid+"/approve",
		`{"decision":"approved","comment":"round 2"}`, "manager", f.mgr, "id", rid), "manager approves round 2")
	f.mustOK(f.mergeReviewID(rid), "merge after the fresh approval")
}

// An approval record in the author's name never counts, whatever its round.
func TestApprovalPolicyAuthorRecordDoesNotCount(t *testing.T) {
	f := newTDFx(t, "pol591t", "auth-doc")
	f.addPolicyRow(db.ApprovalPolicy{PathPattern: "*", MinApprovals: 2})
	f.save("v1\n")
	rid := mustReviewID(t, f.sendReviewers(f.rev))
	f.mustOK(f.decide(rid, f.rev, "approved"), "reviewer approves")
	rv, err := f.s.db.GetReview(context.Background(), f.o.id, atoiT(t, rid))
	if err != nil {
		t.Fatal(err)
	}
	// What a failed accept-and-merge leaves behind: an approved record by the author.
	if err := f.s.db.AddApproval(context.Background(), f.o.id, &db.Approval{ReviewID: &rv.ID, DocumentID: rv.DocumentID, Version: rv.Version, Round: rv.Round, Decision: "approved", ApprovedBy: strings.ToUpper(f.admin)}); err != nil {
		t.Fatal(err)
	}
	if _, st := f.policyStatus(rid); len(st.Policies) != 1 || st.AllSatisfied {
		t.Errorf("policy-status = %+v, want unmet: the author does not count", st)
	}
	if m := f.mergeReviewID(rid); m.code != http.StatusForbidden {
		t.Errorf("merge = %d %s, want 403", m.code, m.body)
	}
}
