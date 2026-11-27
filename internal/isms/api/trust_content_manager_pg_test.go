package api

// Postgres-gated tests for the manager side of cards, FAQ and updates (#523):
// create, remove, level change, the content summary of a manager row and the
// order. Run with:
//
//	ISMS_TEST_DATABASE_URL=... go test ./internal/isms/api/ -run TrustContentMgr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"isms.sh/internal/isms/db"
)

const tcmContent = tcAPI + "/content"

func (x *tcFx) asMgr(method, path, body string) trustResp {
	return vdo(x.s, method, path, body, withBearer(x.jwt))
}

func (x *tcFx) create(kind, folder, title, extra string) trustResp {
	body := fmt.Sprintf(`{"kind":%q,"folder":%q,"title":%q%s}`, kind, folder, title, extra)
	return x.asMgr(http.MethodPost, tcmContent, body)
}

func (x *tcFx) createOK(kind, title, extra string) map[string]any {
	x.t.Helper()
	r := x.create(kind, "test", title, extra)
	if r.code != http.StatusCreated {
		x.t.Fatalf("create %s: %d %s", kind, r.code, r.body)
	}
	var row map[string]any
	if err := json.Unmarshal([]byte(r.body), &row); err != nil {
		x.t.Fatal(err)
	}
	return row
}

func (x *tcFx) managerRows(t *testing.T) []map[string]any {
	t.Helper()
	return decodeRows(t, x.asMgr(http.MethodGet, tcAPI+"/items", ""))
}

func (x *tcFx) hasItem(kind, ref string) bool {
	_, err := x.s.db.GetTrustCenterItemByReference(context.Background(), x.o.id, kind, ref)
	return err == nil
}

func (x *tcFx) roleJWT(t *testing.T, role string) string {
	t.Helper()
	u := contractTestUser(t, x.s, x.o.id, role+"-"+x.o.slug+"@content.test", role)
	jwt, err := x.s.createSessionJWT(u, x.o.id, role, x.o.slug, "Org")
	if err != nil {
		t.Fatal(err)
	}
	return jwt
}

func contentOf(row map[string]any) map[string]any {
	c, _ := row["content"].(map[string]any)
	return c
}

// AC-5: the document is in the picked folder, a draft with the starter body, and
// visitors see nothing until a version is approved.
func TestTrustContentMgrCreateIsADraftInThePickedFolder(t *testing.T) {
	x := newTCFx(t, "tmc1")
	row := x.createOK(db.TrustKindCard, "Our Promises", `,"access_level":"public"`)
	c := contentOf(row)
	if row["kind"] != "card" || row["access_level"] != "public" || c == nil || c["document_id"] != "our-promises" ||
		c["served_version"] != nil || c["status"] != "cannot_publish" || c["title"] != "Our Promises" || c["document_status"] != "draft" {
		t.Fatalf("row = %v", row)
	}
	abs := x.st.FindDocumentByID("our-promises")
	if !strings.Contains(abs, "/documents/test/our-promises.md") {
		t.Fatalf("document path = %q", abs)
	}
	doc, err := x.st.LoadDocument(abs)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Frontmatter.Status != "draft" || doc.Frontmatter.Title != "Our Promises" || doc.Frontmatter.Author == "" || doc.Frontmatter.Author != doc.Frontmatter.Owner ||
		strings.TrimSpace(doc.Body) != "# Our Promises\n\n- First point\n- Second point" {
		t.Errorf("document = %+v body %q", doc.Frontmatter, doc.Body)
	}
	if len(x.rows(t)) != 0 {
		t.Errorf("a draft is visible to visitors: %s", x.items().body)
	}
	d := x.withDocRef("our-promises")
	d.approve()
	rows := x.rows(t)
	if len(rows) != 1 || rows[0]["title"] != "Our Promises" || len(list(rows[0], "items")) != 2 {
		t.Errorf("after approval: %s", x.items().body)
	}
	if c := contentOf(x.managerRows(t)[0]); c["served_version"] == nil || c["status"] != "published" || c["entry_count"] != float64(2) {
		t.Errorf("manager content after approval = %v", c)
	}
	// The other starters.
	if r := x.createOK(db.TrustKindFAQ, "FAQ", ""); contentOf(r)["document_id"] != "faq" {
		t.Errorf("faq row = %v", r)
	}
}

// withDocRef is the fixture for a document created through the API.
func (x *tcFx) withDocRef(docID string) *tdFx {
	g := *x.tdFx
	g.docID = docID
	return &g
}

func TestTrustContentMgrStarterBodies(t *testing.T) {
	x := newTCFx(t, "tmc2")
	x.createOK(db.TrustKindFAQ, "Questions", "")
	x.createOK(db.TrustKindUpdate, "News", "")
	for id, want := range map[string]string{
		"questions": "# Questions\n\n## A question?\n\nThe answer.\n",
	} {
		doc, err := x.st.LoadDocument(x.st.FindDocumentByID(id))
		if err != nil || strings.TrimSpace(doc.Body) != strings.TrimSpace(want) {
			t.Errorf("%s body = %q, %v", id, doc.Body, err)
		}
	}
	doc, _ := x.st.LoadDocument(x.st.FindDocumentByID("news"))
	today := time.Now().UTC().Format("2006-01-02")
	if !strings.HasPrefix(strings.TrimSpace(doc.Body), "# News\n\n## "+today+" First update\n\nWhat changed.") {
		t.Errorf("updates body = %q", doc.Body)
	}
	// The parsed starter is itself valid content.
	if c, _, reason := parseTrustUpdates(doc.Body, trustLinkPolicy{}); reason != "" || len(c.Notices) != 1 || c.Notices[0].Date != today {
		t.Errorf("starter did not parse: %v %v", reason, c)
	}
}

// The updates starter uses the UTC date, not the server's local one.
func TestTrustContentMgrStarterDateIsUTC(t *testing.T) {
	x := newTCFx(t, "tmc3")
	old := trustNow
	defer func() { trustNow = old }()
	// 23:30 on 1 January at UTC-8 is 2 January in UTC.
	trustNow = func() time.Time { return time.Date(2026, 1, 1, 23, 30, 0, 0, time.FixedZone("x", -8*3600)) }
	x.createOK(db.TrustKindUpdate, "News", "")
	doc, _ := x.st.LoadDocument(x.st.FindDocumentByID("news"))
	if !strings.Contains(doc.Body, "## 2026-01-02 First update") {
		t.Errorf("body = %q", doc.Body)
	}
}

func TestTrustContentMgrRefusalsWriteNothing(t *testing.T) {
	x := newTCFx(t, "tmc4")
	pol := x.doc("pol-role", "Policy", "# P\n\nBody.\n")
	pol.publishOK("public") // a document item

	cases := []struct {
		name, kind, folder, title, extra string
		code                             int
		ref                              string
	}{
		{"unknown folder", "card", "nope", "T One", "", 400, "t-one"},
		{"folder traversal", "card", "../x", "T Two", "", 400, "t-two"},
		{"hidden folder", "card", ".git", "T Three", "", 400, "t-three"},
		{"unknown kind", "document", "test", "T Four", "", 400, "t-four"},
		{"empty title", "card", "test", "  ", `,"document_id":"t-five"`, 400, "t-five"},
		{"long title", "card", "test", strings.Repeat("a", 201), `,"document_id":"t-six"`, 400, "t-six"},
		{"restricted", "card", "test", "T Seven", `,"access_level":"restricted"`, 400, "t-seven"},
		{"bad level", "card", "test", "T Eight", `,"access_level":"secret"`, 400, "t-eight"},
		{"bad id", "card", "test", "T Nine", `,"document_id":"Bad Id!"`, 400, "bad id!"},
		{"existing id", "card", "test", "T Ten", `,"document_id":"base-tmc4"`, 409, "base-tmc4"},
		{"id of a document item", "card", "test", "T Eleven", `,"document_id":"pol-role"`, 409, "pol-role"},
	}
	for _, c := range cases {
		before := len(x.managerRows(t))
		r := x.create(c.kind, c.folder, c.title, c.extra)
		if r.code != c.code {
			t.Errorf("%s: %d %s, want %d", c.name, r.code, r.body, c.code)
		}
		if got := len(x.managerRows(t)); got != before {
			t.Errorf("%s: left an item behind (%d -> %d)", c.name, before, got)
		}
		if x.hasItem(c.kind, c.ref) {
			t.Errorf("%s: item row exists", c.name)
		}
		if c.name != "existing id" && c.name != "id of a document item" && x.st.FindDocumentByID(c.ref) != "" {
			t.Errorf("%s: a document was written", c.name)
		}
	}
	if !strings.Contains(x.create("card", "test", "T", `,"document_id":"base-tmc4"`).body, `already exists`) {
		t.Error("the 409 for an existing id does not say so")
	}
	// The document item is untouched and no card took the document over.
	if x.hasItem(db.TrustKindCard, "pol-role") || !x.hasItem(db.TrustKindDocument, "pol-role") {
		t.Error("one role per document broken")
	}
}

func TestTrustContentMgrOneFAQOneUpdatesFiftyCards(t *testing.T) {
	x := newTCFx(t, "tmc5")
	x.createOK(db.TrustKindFAQ, "FAQ", "")
	r := x.create("faq", "test", "Second", "")
	if r.code != http.StatusConflict || !strings.Contains(r.body, "trust_content_exists") || x.st.FindDocumentByID("second") != "" {
		t.Errorf("second FAQ = %d %s", r.code, r.body)
	}
	x.createOK(db.TrustKindUpdate, "News", "")
	if r := x.create("update", "test", "News Two", ""); r.code != http.StatusConflict || !strings.Contains(r.body, "trust_content_exists") {
		t.Errorf("second updates = %d %s", r.code, r.body)
	}
	// Removing the FAQ makes room again.
	faq := x.managerRows(t)[0]
	if r := x.asMgr(http.MethodDelete, tcAPI+"/items/"+faq["id"].(string), ""); r.code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", r.code, r.body)
	}
	if r := x.create("faq", "test", "Second", ""); r.code != http.StatusCreated {
		t.Errorf("FAQ after removal = %d %s", r.code, r.body)
	}

	for i := 1; i <= db.TrustMaxCards; i++ {
		x.item(db.TrustKindCard, fmt.Sprintf("bulk-card-%d", i), "public")
	}
	r = x.create("card", "test", "Card 51", "")
	if r.code != http.StatusConflict || !strings.Contains(r.body, "trust_card_limit") || x.st.FindDocumentByID("card-51") != "" || x.hasItem("card", "card-51") {
		t.Errorf("51st card = %d %s", r.code, r.body)
	}
}

func TestTrustContentMgrDefaultLevelFollowsTheSetting(t *testing.T) {
	x := newTCFx(t, "tmc6")
	for i, c := range []struct{ setting, want string }{{"public", "public"}, {"gated", "gated"}, {"restricted", "gated"}} {
		lv := c.setting
		if _, err := x.s.db.UpdateTrustCenterSettings(context.Background(), x.o.id, db.TrustCenterSettingsPatch{DefaultAccessLevel: &lv}, x.mgr); err != nil {
			t.Fatal(err)
		}
		row := x.createOK(db.TrustKindCard, fmt.Sprintf("Card %d", i), "")
		if row["access_level"] != c.want {
			t.Errorf("default %s: level %v, want %s", c.setting, row["access_level"], c.want)
		}
	}
}

func TestTrustContentMgrDeleteKeepsTheDocument(t *testing.T) {
	x := newTCFx(t, "tmc7")
	row := x.createOK(db.TrustKindCard, "Gone Soon", "")
	id := row["id"].(string)
	pol := x.doc("pol-del", "P", "# P\n\nBody.\n")
	polID := pol.publishOK("public")

	if r := x.asMgr(http.MethodDelete, tcAPI+"/items/"+polID, ""); r.code != http.StatusBadRequest {
		t.Errorf("delete a document item = %d %s", r.code, r.body)
	}
	if !x.hasItem(db.TrustKindDocument, "pol-del") {
		t.Error("the document item was removed")
	}
	other := trustNewOrg(t, x.s, "tmc7b", true)
	foreign := trustLiveItem(t, x.s, other, db.TrustKindCard, "card-o", "public")
	for _, bad := range []string{foreign.PublicID, "00000000-0000-0000-0000-000000000000", "nope"} {
		if r := x.asMgr(http.MethodDelete, tcAPI+"/items/"+bad, ""); r.code != http.StatusNotFound {
			t.Errorf("delete %s = %d %s", bad, r.code, r.body)
		}
	}
	if r := x.asMgr(http.MethodDelete, tcAPI+"/items/"+id, ""); r.code != http.StatusNoContent || r.body != "" {
		t.Fatalf("delete = %d %q", r.code, r.body)
	}
	if x.hasItem(db.TrustKindCard, "gone-soon") || x.st.FindDocumentByID("gone-soon") == "" {
		t.Error("the item must be gone and the document kept")
	}
	if _, err := x.s.db.GetTrustCenterItemByReference(context.Background(), other.id, db.TrustKindCard, "card-o"); err != nil {
		t.Errorf("the other organization's item was touched: %v", err)
	}
}

func TestTrustContentMgrPatchLevels(t *testing.T) {
	x := newTCFx(t, "tmc8")
	row := x.createOK(db.TrustKindCard, "Cls Card", `,"access_level":"gated"`)
	id := row["id"].(string)
	patch := func(body string) trustResp { return x.asMgr(http.MethodPatch, tcAPI+"/items/"+id, body) }
	if r := patch(`{"access_level":"restricted"}`); r.code != http.StatusBadRequest {
		t.Errorf("restricted = %d %s", r.code, r.body)
	}
	// A confidential document, approved.
	abs := x.st.FindDocumentByID("cls-card")
	raw := "---\ndocument_id: cls-card\ntitle: Cls Card\nversion: \"0.1\"\nstatus: draft\nclassification: confidential\n---\n- point\n"
	if _, err := x.st.CommitFile(abs, []byte(raw), "Seed", "seed@example.com", "classify"); err != nil {
		t.Fatal(err)
	}
	x.withDocRef("cls-card").approve()
	r := patch(`{"access_level":"public"}`)
	if r.code != http.StatusConflict || !strings.Contains(r.body, "trust_classification_confirm") {
		t.Fatalf("public without confirm = %d %s", r.code, r.body)
	}
	if it, _ := x.s.db.GetTrustCenterItemByReference(context.Background(), x.o.id, "card", "cls-card"); it.AccessLevel != "gated" {
		t.Error("a refused patch wrote")
	}
	if r := patch(`{"access_level":"public","confirm_classification":true}`); r.code != http.StatusOK || !strings.Contains(r.body, `"access_level":"public"`) {
		t.Errorf("public with confirm = %d %s", r.code, r.body)
	}
}

func TestTrustContentMgrRowContent(t *testing.T) {
	x := newTCFx(t, "tmc9")
	// Warnings pass through: a FAQ with an empty answer.
	d, _ := x.published(db.TrustKindFAQ, "faq-m", "FAQ M", "## Q1?\n\nA1\n\n## Empty?\n\n## Q3?\n\nA3\n", "public")
	c := contentOf(x.managerRows(t)[0])
	sv, _ := c["served_version"].(map[string]any)
	if sv == nil || c["parse_error"] != nil || c["entry_count"] != float64(2) || c["newest_approved_version"] != sv["version"] ||
		sv["approved_at"] == nil || c["title"] != "FAQ M" || c["status"] != "published" {
		t.Fatalf("content = %v", c)
	}
	w := c["warnings"].([]any)
	if len(w) != 1 || w[0].(map[string]any)["code"] != "faq_empty_answer" || w[0].(map[string]any)["index"] != float64(2) {
		t.Errorf("warnings = %v", c["warnings"])
	}
	v1 := sv["version"]

	// A newer approved version that does not parse.
	d.save("# FAQ M\n\nNo questions any more.\n")
	d.approve()
	c = contentOf(x.managerRows(t)[0])
	pe, _ := c["parse_error"].(map[string]any)
	sv, _ = c["served_version"].(map[string]any)
	if pe == nil || pe["reason"] != "no_entries" || pe["version"] == v1 || sv == nil || sv["version"] != v1 ||
		c["newest_approved_version"] != pe["version"] || c["status"] != "draft_in_progress" {
		t.Errorf("content with an unparseable newest = %v", c)
	}
	// A draft only: nothing served, no error.
	x.createOK(db.TrustKindCard, "Draft Card", "")
	var dc map[string]any
	for _, r := range x.managerRows(t) {
		if r["kind"] == "card" {
			dc = contentOf(r)
		}
	}
	if dc["served_version"] != nil || dc["newest_approved_version"] != nil || dc["parse_error"] != nil || dc["entry_count"] != float64(0) {
		t.Errorf("draft-only content = %v", dc)
	}
	if ws, ok := dc["warnings"].([]any); !ok || len(ws) != 0 {
		t.Errorf("warnings must be [] = %v", dc["warnings"])
	}
	// Retire: hidden_reason, as for documents.
	d.mustOK(d.docCall(d.s.handleUpdateDocumentMetadata, http.MethodPut, `{"fields":{"status":"retired"}}`, "manager", d.mgr), "retire")
	for _, r := range x.managerRows(t) {
		if r["kind"] == "faq" && (r["hidden_reason"] != "retired" || contentOf(r)["status"] != "hidden") {
			t.Errorf("retired faq row = %v", r)
		}
	}
	// Documents and other kinds carry no content.
	x.doc("pol-m", "P", "# P\n\nBody.\n").publishOK("public")
	for _, r := range x.managerRows(t) {
		if r["kind"] == "document" && r["content"] != nil {
			t.Errorf("document row has content: %v", r)
		}
	}
}

func TestTrustContentMgrReorderCards(t *testing.T) {
	x := newTCFx(t, "tmc10")
	a := x.createOK(db.TrustKindCard, "Card A", "")["id"].(string)
	b := x.createOK(db.TrustKindCard, "Card B", "")["id"].(string)
	c := x.createOK(db.TrustKindCard, "Card C", "")["id"].(string)
	r := x.asMgr(http.MethodPut, tcAPI+"/items/order", fmt.Sprintf(`{"kind":"card","ids":["%s","%s","%s"]}`, c, a, b))
	if r.code != http.StatusOK {
		t.Fatalf("reorder = %d %s", r.code, r.body)
	}
	var order []string
	for _, row := range decodeRows(t, r) {
		order = append(order, row["id"].(string))
	}
	if fmt.Sprint(order) != fmt.Sprint([]string{c, a, b}) {
		t.Errorf("order = %v", order)
	}
	if r := x.asMgr(http.MethodPut, tcAPI+"/items/order", fmt.Sprintf(`{"kind":"card","ids":["%s"]}`, a)); r.code != http.StatusConflict {
		t.Errorf("stale reorder = %d", r.code)
	}
}

func TestTrustContentMgrRoles(t *testing.T) {
	x := newTCFx(t, "tmc11")
	row := x.createOK(db.TrustKindCard, "Role Card", "")
	id := row["id"].(string)
	for _, role := range []string{"reader", "contributor"} {
		jwt := x.roleJWT(t, role)
		if r := vdo(x.s, http.MethodPost, tcmContent, `{"kind":"card","folder":"test","title":"No"}`, withBearer(jwt)); r.code != http.StatusForbidden {
			t.Errorf("%s create = %d", role, r.code)
		}
		if r := vdo(x.s, http.MethodDelete, tcAPI+"/items/"+id, "", withBearer(jwt)); r.code != http.StatusForbidden {
			t.Errorf("%s delete = %d", role, r.code)
		}
	}
	if !x.hasItem("card", "role-card") || x.st.FindDocumentByID("no") != "" {
		t.Error("a forbidden call wrote")
	}
}
