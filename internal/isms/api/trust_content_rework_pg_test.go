package api

// Postgres-gated tests for the review round on cards, FAQ and updates (#523):
// document ids with history, path overwrite, derived ids, the in-transaction
// re-check, the classification confirm on the served version, showing a hidden
// item again, and what a read costs. Run with:
//
//	ISMS_TEST_DATABASE_URL=... go test ./internal/isms/api/ -run TrustContentRework

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"isms.sh/internal/isms/db"
)

func (x *tcFx) deleteDoc(d *tdFx) {
	x.t.Helper()
	d.mustOK(d.docCall(d.s.handleDeleteDocument, http.MethodDelete, "", "manager", d.mgr), "delete")
}

func (x *tcFx) itemRef(kind, ref string) (*db.TrustCenterItem, error) {
	return x.s.db.GetTrustCenterItemByReference(context.Background(), x.o.id, kind, ref)
}

func (x *tcFx) docIDOf(row map[string]any) string { return contentOf(row)["document_id"].(string) }

// R1: a deleted document's versions are archived, so a new card may take its
// id and starts with no history; active versions under an id with no document
// still make the id taken.
func TestTrustContentReworkDeletedIdIsNotReused(t *testing.T) {
	x := newTCFx(t, "tw1")
	old := x.doc("old-pol", "Old Pol", "- OLD APPROVED BULLET\n")
	x.deleteDoc(old)

	// The derived id is the slug: the deleted document's versions are archived.
	row := x.createOK("card", "Old Pol", `,"access_level":"public"`)
	if id := x.docIDOf(row); id != "old-pol" {
		t.Fatalf("derived id = %s, want old-pol", id)
	}
	if sv := contentOf(row)["served_version"]; sv != nil {
		t.Fatalf("new card served_version = %v, want none", sv)
	}
	if body := x.items().body; strings.Contains(body, "OLD APPROVED BULLET") {
		t.Fatalf("the deleted document's text reached visitors: %s", body)
	}
	// Even once the new draft is approved, only its own text is served.
	x.withDocRef("old-pol").save("- NEW BULLET\n")
	x.withDocRef("old-pol").approve()
	if body := x.items().body; strings.Contains(body, "OLD APPROVED") || !strings.Contains(body, "NEW BULLET") {
		t.Errorf("items = %s", body)
	}

	// Active versions left under an id that no document has (written before
	// archiving existed, say): not free, explicit or derived.
	ctx := context.Background()
	if err := x.s.db.RecordVersion(ctx, x.o.id, &db.DocumentVersion{
		DocumentID: "ghost-pol", Version: "1.0", CommitHash: "0000000000000000000000000000000000000000",
		FilePath: "documents/test/ghost-pol.md", ContentHash: "x", CreatedBy: x.mgr,
	}); err != nil {
		t.Fatal(err)
	}
	r := x.create("card", "test", "Anything", `,"document_id":"ghost-pol"`)
	if r.code != http.StatusConflict || !strings.Contains(r.body, "already exists") {
		t.Fatalf("explicit id with active versions = %d %s", r.code, r.body)
	}
	if x.hasItem("card", "ghost-pol") || x.st.FindDocumentByID("ghost-pol") != "" {
		t.Error("a refused create wrote something")
	}
	if id := x.docIDOf(x.createOK("card", "Ghost Pol", "")); id != "ghost-pol-2" {
		t.Fatalf("derived id = %s, want ghost-pol-2", id)
	}
}

func TestTrustContentReworkIdWithAnItemIsNotFree(t *testing.T) {
	x := newTCFx(t, "tw1b")
	x.item(db.TrustKindCard, "ref-only", "gated") // an item with no document and no versions
	if r := x.create("card", "test", "X", `,"document_id":"ref-only"`); r.code != http.StatusConflict {
		t.Errorf("id with a card item = %d %s", r.code, r.body)
	}
	x.item(db.TrustKindFAQ, "ref-faq", "gated")
	if r := x.create("card", "test", "X", `,"document_id":"ref-faq"`); r.code != http.StatusConflict {
		t.Errorf("id with an item of another kind = %d %s", r.code, r.body)
	}
	pol := x.doc("pol-doc", "P", "# P\n\nBody.\n")
	pol.publishOK("public")
	x.deleteDoc(pol) // hides the document item and keeps its row
	if r := x.create("card", "test", "X", `,"document_id":"pol-doc"`); r.code != http.StatusConflict {
		t.Errorf("id of a deleted, hidden document item = %d %s", r.code, r.body)
	}
}

// R2: never write over another document's file.
func TestTrustContentReworkDoesNotOverwriteAFile(t *testing.T) {
	x := newTCFx(t, "tw2")
	abs := x.st.FindDocumentByID("base-tw2")
	other := strings.Replace(abs, "base-tw2.md", "encryption.md", 1)
	raw := "---\ndocument_id: other-policy\ntitle: Other Policy\nversion: \"1.0\"\nstatus: approved\n---\nOTHER POLICY TEXT\n"
	if _, err := x.st.CommitFile(other, []byte(raw), "Seed", "seed@example.com", "seed"); err != nil {
		t.Fatal(err)
	}
	if r := x.create("card", "test", "Encryption", `,"document_id":"encryption"`); r.code != http.StatusConflict {
		t.Fatalf("explicit id whose path is taken = %d %s", r.code, r.body)
	}
	row := x.createOK("card", "Encryption", "")
	if id := x.docIDOf(row); id != "encryption-2" {
		t.Errorf("derived id = %s, want encryption-2", id)
	}
	if p := x.st.FindDocumentByID("other-policy"); p == "" {
		t.Fatal("the other policy is gone")
	}
	doc, err := x.st.LoadDocument(x.st.FindDocumentByID("other-policy"))
	if err != nil || !strings.Contains(doc.Body, "OTHER POLICY TEXT") {
		t.Errorf("the other policy was changed: %v %+v", err, doc)
	}
	if x.hasItem("card", "encryption") {
		t.Error("an item was left for the refused id")
	}
}

// R3: derived ids.
func TestTrustContentReworkDerivedIds(t *testing.T) {
	x := newTCFx(t, "tw3")
	// A title with no Latin letters or digits.
	row := x.createOK("faq", "よくある質問", "")
	if id := x.docIDOf(row); id != "trust-faq" {
		t.Errorf("ja-JP faq id = %s", id)
	}
	if id := x.docIDOf(x.createOK("update", "セキュリティ更新", "")); id != "trust-update" {
		t.Errorf("ja-JP updates id = %s", id)
	}
	if id := x.docIDOf(x.createOK("card", "暗号化", "")); id != "trust-card" {
		t.Errorf("ja-JP card id = %s", id)
	}
	if id := x.docIDOf(x.createOK("card", "暗号化 (二)", "")); id != "trust-card-2" {
		t.Errorf("second non-Latin card id = %s", id)
	}
	// A taken slug.
	x.doc("access-control", "Access control", "# A\n\nBody.\n")
	if id := x.docIDOf(x.createOK("card", "Access control", "")); id != "access-control-2" {
		t.Errorf("taken slug id = %s", id)
	}
	if id := x.docIDOf(x.createOK("card", "Access control", "")); id != "access-control-3" {
		t.Errorf("next id = %s", id)
	}
	// Nothing free: 409, and nothing written.
	x.item(db.TrustKindCard, "many", "gated")
	for i := 2; i <= 20; i++ {
		x.item(db.TrustKindCard, fmt.Sprintf("many-%d", i), "gated")
	}
	before := len(x.managerRows(t))
	if r := x.create("card", "test", "Many", ""); r.code != http.StatusConflict {
		t.Errorf("no free candidate = %d %s", r.code, r.body)
	}
	if got := len(x.managerRows(t)); got != before {
		t.Error("a refused create left an item")
	}
}

// R4: the checks under the advisory lock.
func TestTrustContentReworkRecheckInsideTheTransaction(t *testing.T) {
	x := newTCFx(t, "tw4")
	ctx := context.Background()

	// The id gained history after the caller looked: refused inside the tx, with
	// the callback never called and no item left.
	d := x.doc("late-doc", "Late", "- point\n")
	called := false
	it := &db.TrustCenterItem{Kind: db.TrustKindCard, Reference: "late-doc", AccessLevel: db.TrustAccessGated}
	err := x.s.db.CreateTrustContentItem(ctx, x.o.id, it, x.mgr, func(context.Context) error { called = true; return nil })
	if !errors.Is(err, db.ErrTrustContentIDTaken) || called || x.hasItem("card", "late-doc") {
		t.Errorf("id with versions: err %v, called %v", err, called)
	}
	_ = d

	// The target path was taken after the caller looked: the callback-level check
	// the handler runs under the lock sees it, whatever the file's document_id.
	abs := x.st.FindDocumentByID("base-tw4")
	target := strings.Replace(abs, "base-tw4.md", "racer.md", 1)
	if free, err := trustContentPathFree(x.st, "test", "racer"); err != nil || !free {
		t.Fatalf("before: free %v err %v", free, err)
	}
	raw := "---\ndocument_id: someone-else\ntitle: S\nversion: \"1.0\"\nstatus: draft\n---\nx\n"
	if _, err := x.st.CommitFile(target, []byte(raw), "Seed", "seed@example.com", "race"); err != nil {
		t.Fatal(err)
	}
	if free, err := trustContentPathFree(x.st, "test", "racer"); err != nil || free {
		t.Errorf("after: free %v err %v", free, err)
	}
	// An error from the callback rolls the item back (nothing left behind).
	it2 := &db.TrustCenterItem{Kind: db.TrustKindCard, Reference: "rolled-back", AccessLevel: db.TrustAccessGated}
	boom := errors.New("boom")
	if err := x.s.db.CreateTrustContentItem(ctx, x.o.id, it2, x.mgr, func(context.Context) error { return boom }); !errors.Is(err, boom) || x.hasItem("card", "rolled-back") {
		t.Errorf("callback error: %v", err)
	}
}

// R5: the confirm looks at the version visitors are served.
func TestTrustContentReworkConfirmUsesTheServedVersion(t *testing.T) {
	x := newTCFx(t, "tw5")
	row := x.createOK("card", "Cls", `,"access_level":"gated"`)
	id := row["id"].(string)
	abs := x.st.FindDocumentByID("cls")
	v1 := "---\ndocument_id: cls\ntitle: Cls\nversion: \"0.1\"\nstatus: draft\nclassification: confidential\n---\n- a confidential point\n"
	if _, err := x.st.CommitFile(abs, []byte(v1), "Seed", "seed@example.com", "v1"); err != nil {
		t.Fatal(err)
	}
	d := x.withDocRef("cls")
	d.approve()
	// A newer approved version that does not parse and carries no classification.
	v2 := "---\ndocument_id: cls\ntitle: Cls\nversion: \"0.2\"\nstatus: draft\n---\nJust prose now.\n"
	if _, err := x.st.CommitFile(abs, []byte(v2), "Seed", "seed@example.com", "v2"); err != nil {
		t.Fatal(err)
	}
	d.approve()
	res, err := x.s.trustServedContent(context.Background(), x.st, x.o.id, "cls", "card", trustLinkPolicy{})
	if err != nil || res.Served == nil || res.Failed == nil || res.Served.Classification != "confidential" {
		t.Fatalf("setup: %+v %v", res, err)
	}
	r := x.asMgr(http.MethodPatch, tcAPI+"/items/"+id, `{"access_level":"public"}`)
	if r.code != http.StatusConflict || !strings.Contains(r.body, "trust_classification_confirm") {
		t.Fatalf("public without confirm = %d %s", r.code, r.body)
	}
	if r := x.asMgr(http.MethodPatch, tcAPI+"/items/"+id, `{"access_level":"public","confirm_classification":true}`); r.code != http.StatusOK {
		t.Errorf("with confirm = %d %s", r.code, r.body)
	}
}

// R6: a hidden item comes back only when the manager shows it again.
func TestTrustContentReworkRepublish(t *testing.T) {
	x := newTCFx(t, "tw6")
	d, id := x.published(db.TrustKindCard, "card-r", "R", "- point\n", "public")
	pol := x.doc("pol-r", "P", "# P\n\nBody.\n")
	docItem := pol.publishOK("public")
	path := func(i string) string { return tcAPI + "/items/" + i + "/republish" }

	if r := x.asMgr(http.MethodPost, path(docItem), ""); r.code != http.StatusBadRequest {
		t.Errorf("a document item = %d %s", r.code, r.body)
	}
	for _, bad := range []string{"00000000-0000-0000-0000-000000000000", "nope"} {
		if r := x.asMgr(http.MethodPost, path(bad), ""); r.code != http.StatusNotFound {
			t.Errorf("%s = %d", bad, r.code)
		}
	}
	for _, role := range []string{"reader", "contributor"} {
		if r := vdo(x.s, http.MethodPost, path(id), "", withBearer(x.roleJWT(t, role))); r.code != http.StatusForbidden {
			t.Errorf("%s = %d", role, r.code)
		}
	}
	// Not hidden: answered as it is.
	if r := x.asMgr(http.MethodPost, path(id), ""); r.code != http.StatusOK {
		t.Errorf("visible item = %d %s", r.code, r.body)
	}

	d.mustOK(d.docCall(d.s.handleUpdateDocumentMetadata, http.MethodPut, `{"fields":{"status":"retired"}}`, "manager", d.mgr), "retire")
	if r := x.asMgr(http.MethodPost, path(id), ""); r.code != http.StatusConflict || !strings.Contains(r.body, "trust_document_retired") {
		t.Fatalf("still retired = %d %s", r.code, r.body)
	}
	d.mustOK(d.docCall(d.s.handleUpdateDocumentMetadata, http.MethodPut, `{"fields":{"status":"approved"}}`, "manager", d.mgr), "restore")
	if rowOf(x.rows(t), id) != nil {
		t.Fatal("a restore showed the item again by itself")
	}
	r := x.asMgr(http.MethodPost, path(id), "")
	if r.code != http.StatusOK {
		t.Fatalf("republish = %d %s", r.code, r.body)
	}
	if rowOf(x.rows(t), id) == nil {
		t.Errorf("not shown again: %s", x.items().body)
	}
	if it, _ := x.itemRef("card", "card-r"); it.HiddenAt != nil || it.AccessLevel != "public" {
		t.Errorf("item = %+v", it)
	}
	// A deleted document stays a 409.
	f, fid := x.published(db.TrustKindFAQ, "faq-r", "F", "## Q?\n\nA\n", "public")
	x.deleteDoc(f)
	if r := x.asMgr(http.MethodPost, path(fid), ""); r.code != http.StatusConflict {
		t.Errorf("deleted = %d %s", r.code, r.body)
	}
}

// R7: a read pays only for what it serves.
func TestTrustContentReworkReadCost(t *testing.T) {
	x := newTCFx(t, "tw7")
	gated, _ := x.published(db.TrustKindCard, "card-g", "G", "- g\n", "gated")
	pub, _ := x.published(db.TrustKindFAQ, "faq-p", "P", "## Q?\n\nA\n", "public")
	pol := x.doc("pol-doc7", "P", "# P\n\nBody.\n")
	polID := pol.publishOK("public")
	retire := func(d *tdFx, ref, title string) {
		raw := fmt.Sprintf("---\ndocument_id: %s\ntitle: %s\nversion: \"1.0\"\nstatus: retired\n---\n- x\n", ref, title)
		if _, err := d.st.CommitFile(d.st.FindDocumentByID(ref), []byte(raw), "Seed", "seed@example.com", "retire"); err != nil {
			t.Fatal(err)
		}
	}
	hidden := func(kind, ref string) bool { it, _ := x.itemRef(kind, ref); return it.HiddenAt != nil }

	retire(gated, "card-g", "G")
	retire(pub, "faq-p", "P")
	// The public document page, the overview and the NDA never read content items.
	if r := vdo(x.s, http.MethodGet, x.e.path("/documents/"+polID), ""); r.code != http.StatusOK {
		t.Fatalf("document = %d %s", r.code, r.body)
	}
	vdo(x.s, http.MethodGet, "/api/v1/trust/"+x.o.slug, "")
	if hidden("card", "card-g") || hidden("faq", "faq-p") {
		t.Error("the document page or the overview read content items")
	}
	// An anonymous /items reads the public one, and not the gated one.
	vdo(x.s, http.MethodGet, x.e.path("/items"), "")
	if !hidden("faq", "faq-p") {
		t.Error("the public item was not checked")
	}
	if hidden("card", "card-g") {
		t.Error("an anonymous visitor paid for a gated item")
	}
	// A visitor who may read the gated one does.
	cookie := x.signIn(t)
	vdo(x.s, http.MethodGet, x.e.path("/items"), "", withCookie(cookie))
	if !hidden("card", "card-g") {
		t.Error("a visitor who may read it did not get it checked")
	}
}

// R8: nothing is announced for a document that was not created.
func TestTrustContentReworkNoActivityForARefusedCreate(t *testing.T) {
	x := newTCFx(t, "tw8")
	x.createOK("faq", "FAQ", "")
	count := func(doc string) int {
		var n int
		rawQuery(t, `SELECT count(*) FROM activity WHERE organization_id = $1 AND document_id = $2 AND action = 'document_created'`, []any{x.o.id, doc}, &n)
		return n
	}
	if count("faq") != 1 {
		t.Fatalf("created document activity = %d", count("faq"))
	}
	if r := x.create("faq", "test", "Second", `,"document_id":"second-faq"`); r.code != http.StatusConflict {
		t.Fatalf("second faq = %d %s", r.code, r.body)
	}
	if count("second-faq") != 0 || x.st.FindDocumentByID("second-faq") != "" {
		t.Error("a refused create was logged or written")
	}
}

// Showing a public item again asks for the classification confirmation.
func TestTrustContentReworkRepublishNeedsTheClassificationConfirm(t *testing.T) {
	x := newTCFx(t, "tw9")
	d, id := x.published(db.TrustKindCard, "card-cf", "C", "- point\n", "public")
	path := tcAPI + "/items/" + id + "/republish"
	d.mustOK(d.docCall(d.s.handleUpdateDocumentMetadata, http.MethodPut, `{"fields":{"status":"retired"}}`, "manager", d.mgr), "retire")
	// Reclassified while retired, then restored.
	abs := x.st.FindDocumentByID("card-cf")
	raw := "---\ndocument_id: card-cf\ntitle: C\nversion: \"1.0\"\nstatus: approved\nclassification: confidential\n---\n- point\n"
	if _, err := x.st.CommitFile(abs, []byte(raw), "Seed", "seed@example.com", "reclassify"); err != nil {
		t.Fatal(err)
	}
	r := x.asMgr(http.MethodPost, path, "")
	if r.code != http.StatusConflict || !strings.Contains(r.body, "trust_classification_confirm") || !strings.Contains(r.body, "confidential") {
		t.Fatalf("republish without confirm = %d %s", r.code, r.body)
	}
	if it, _ := x.itemRef("card", "card-cf"); it.HiddenAt == nil {
		t.Fatal("a refused republish showed the item")
	}
	if r := x.asMgr(http.MethodPost, path, `{"confirm_classification":true}`); r.code != http.StatusOK {
		t.Fatalf("with confirm = %d %s", r.code, r.body)
	}
	if rowOf(x.rows(t), id) == nil {
		t.Error("not shown after the confirm")
	}
	// A gated item needs no confirmation.
	g, gid := x.published(db.TrustKindFAQ, "faq-cf", "F", "## Q?\n\nA\n", "gated")
	g.mustOK(g.docCall(g.s.handleUpdateDocumentMetadata, http.MethodPut, `{"fields":{"status":"retired"}}`, "manager", g.mgr), "retire")
	g.mustOK(g.docCall(g.s.handleUpdateDocumentMetadata, http.MethodPut, `{"fields":{"status":"approved","classification":"confidential"}}`, "manager", g.mgr), "restore")
	if r := x.asMgr(http.MethodPost, tcAPI+"/items/"+gid+"/republish", ""); r.code != http.StatusOK {
		t.Errorf("gated republish = %d %s", r.code, r.body)
	}
}
