package api

// Postgres-gated tests for the card, FAQ and updates items of the trust center
// (#523): the served version, what a viewer may read, the hide rules, the
// overview guard and the one-role rule. Documents are created and approved
// through the real handlers; the item is inserted with the DB layer. Run with:
//
//	ISMS_TEST_DATABASE_URL=... go test ./internal/isms/api/ -run TrustContent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"

	"isms.sh/internal/isms/db"
)

const (
	tcCardBody   = "# Promises\n\n- We encrypt everything\n- We follow the [policy](/documents/%s) closely\n- We read [a secret](/documents/secret-doc)\n"
	tcFAQBody    = "# FAQ\n\nIgnored intro.\n\n## Where is data stored?\n\nIn the **EU**.\n\n## Empty?\n\n## Do you encrypt?\n\nYes.\n"
	tcUpdateBody = "# Updates\n\n## 2026-01-05 Older\n\nOne.\n\n## not a date\n\nBad.\n\n## 2026-03-01 Newest A\n\nTwo.\n\n## 2026-03-01 Newest B\n\nThree.\n"
)

type tcFx struct {
	*tdFx
	e      visitorEnv
	cookie string
	jwt    string
}

func newTCFx(t *testing.T, tag string) *tcFx {
	t.Helper()
	purgeTestLinks(t)
	t.Setenv("ISMS_BASE_URL", "http://"+trustTestBase)
	t.Setenv("ISMS_RATE_LIMIT", "")
	t.Setenv("ISMS_TRUST_RATE_LIMIT", "100000")
	f := newTDFx(t, tag, "base-"+tag)
	sink := newSMTPSink(t)
	f.s.mailer = sink.mailer()
	x := &tcFx{tdFx: f, e: visitorEnv{s: f.s, sink: sink, org: f.o}}
	u := contractTestUser(t, f.s, f.o.id, "mgr-"+tag+"@content.test", "manager")
	jwt, err := f.s.createSessionJWT(u, f.o.id, "manager", f.o.slug, "Org")
	if err != nil {
		t.Fatal(err)
	}
	x.jwt = jwt
	return x
}

func (x *tcFx) signIn(t *testing.T) string {
	t.Helper()
	x.cookie = x.e.signIn(t, "reader@auditco.test")
	return x.cookie
}

// doc creates a document, writes body and approves it; the item is not created.
func (x *tcFx) doc(docID, title, body string) *tdFx {
	x.t.Helper()
	d := x.withDoc(docID, title)
	d.save(body)
	d.approve()
	return d
}

// item inserts the trust item of kind for the document and returns its public id.
func (x *tcFx) item(kind, docID, level string) string {
	x.t.Helper()
	it := &db.TrustCenterItem{Kind: kind, Reference: docID, AccessLevel: level}
	if err := x.s.db.PublishTrustCenterItem(context.Background(), x.o.id, it, x.mgr); err != nil {
		x.t.Fatalf("publish %s item: %v", kind, err)
	}
	return it.PublicID
}

// published = doc + approve + item.
func (x *tcFx) published(kind, docID, title, body, level string) (*tdFx, string) {
	x.t.Helper()
	d := x.doc(docID, title, body)
	return d, x.item(kind, docID, level)
}

func (x *tcFx) rows(t *testing.T, mods ...func(*http.Request)) []map[string]any {
	t.Helper()
	r := vdo(x.s, http.MethodGet, x.e.path("/items"), "", mods...)
	return decodeRows(t, r)
}

func decodeRows(t *testing.T, r trustResp) []map[string]any {
	t.Helper()
	if r.code != http.StatusOK {
		t.Fatalf("items = %d %s", r.code, r.body)
	}
	var rows []map[string]any
	if err := json.Unmarshal([]byte(r.body), &rows); err != nil {
		t.Fatalf("decode %q: %v", r.body, err)
	}
	return rows
}

func (x *tcFx) previewRows(t *testing.T) []map[string]any {
	t.Helper()
	return decodeRows(t, vdo(x.s, http.MethodGet, tcAPI+"/preview/items", "", withBearer(x.jwt)))
}

func rowOf(rows []map[string]any, id string) map[string]any {
	for _, r := range rows {
		if r["id"] == id {
			return r
		}
	}
	return nil
}

func jsonKeys(m map[string]any) string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return strings.Join(ks, ",")
}

func list(row map[string]any, key string) []map[string]any {
	var out []map[string]any
	if arr, ok := row[key].([]any); ok {
		for _, v := range arr {
			out = append(out, v.(map[string]any))
		}
	}
	return out
}

// a. The bullets come out as items; a link to a published document is a source.
func TestTrustContentCardServed(t *testing.T) {
	x := newTCFx(t, "tca")
	pol := x.doc("pol-pub", "Public Policy", "# P\n\nBody.\n")
	polID := pol.publishOK("public")
	_, id := x.published(db.TrustKindCard, "card-a", "Our promises", fmt.Sprintf(tcCardBody, "pol-pub"), "public")

	row := rowOf(x.rows(t), id)
	if row == nil {
		t.Fatalf("card row missing: %s", x.items().body)
	}
	if row["title"] != "Our promises" {
		t.Errorf("title = %v, want the served version's title", row["title"])
	}
	items := list(row, "items")
	if len(items) != 3 {
		t.Fatalf("items = %v", row["items"])
	}
	if !strings.Contains(items[0]["html"].(string), "We encrypt everything") || items[0]["source"] != nil {
		t.Errorf("item 0 = %v", items[0])
	}
	src, _ := items[1]["source"].(map[string]any)
	if src == nil || src["id"] != polID || src["title"] != "Public Policy" {
		t.Errorf("item 1 source = %v, want id %s", items[1]["source"], polID)
	}
	if h := items[2]["html"].(string); items[2]["source"] != nil || strings.Contains(h, "secret-doc") || strings.Contains(h, "<a") || !strings.Contains(h, "a secret") {
		t.Errorf("item 2 = %v", items[2])
	}
}

// b. FAQ: questions and answers in order, the empty answer skipped with a warning.
func TestTrustContentFAQServed(t *testing.T) {
	x := newTCFx(t, "tcb")
	d, id := x.published(db.TrustKindFAQ, "faq-b", "FAQ", tcFAQBody, "public")
	row := rowOf(x.rows(t), id)
	if row == nil {
		t.Fatalf("faq row missing: %s", x.items().body)
	}
	entries := list(row, "entries")
	if len(entries) != 2 || entries[0]["question"] != "Where is data stored?" || entries[1]["question"] != "Do you encrypt?" ||
		!strings.Contains(entries[0]["html"].(string), "<strong>EU</strong>") || strings.Contains(x.items().body, "Ignored intro") {
		t.Fatalf("entries = %v", row["entries"])
	}
	res, err := x.s.trustServedContent(context.Background(), d.st, x.o.id, "faq-b", db.TrustKindFAQ, trustLinkPolicy{})
	if err != nil || res.Content == nil {
		t.Fatalf("resolver: %v %+v", err, res)
	}
	if !hasWarning(res.Warnings, trustWarning{Code: "faq_empty_answer", Index: 2}) {
		t.Errorf("warnings = %+v", res.Warnings)
	}
}

// c. Updates: newest first, a bad heading skipped, an equal date keeps document order.
func TestTrustContentUpdatesServed(t *testing.T) {
	x := newTCFx(t, "tcc")
	_, id := x.published(db.TrustKindUpdate, "upd-c", "Updates", tcUpdateBody, "public")
	row := rowOf(x.rows(t), id)
	if row == nil {
		t.Fatalf("updates row missing: %s", x.items().body)
	}
	var got []string
	for _, n := range list(row, "notices") {
		got = append(got, n["date"].(string)+" "+n["title"].(string))
	}
	if want := "[2026-03-01 Newest A 2026-03-01 Newest B 2026-01-05 Older]"; fmt.Sprint(got) != want {
		t.Errorf("notices = %v, want %s", got, want)
	}
}

// d. AC-1: a draft on top of the approved version changes nothing for visitors.
func TestTrustContentDraftEditsInvisibleUntilApproved(t *testing.T) {
	x := newTCFx(t, "tcd")
	d, id := x.published(db.TrustKindCard, "card-d", "Card", "- Original point\n", "public")
	v1 := rowOf(x.rows(t), id)["version"]

	d.save("- DRAFT POINT\n")
	d.save("- SECOND DRAFT POINT\n")
	if body := x.items().body; strings.Contains(body, "DRAFT POINT") || !strings.Contains(body, "Original point") {
		t.Fatalf("a draft reached visitors: %s", body)
	}
	if rowOf(x.rows(t), id)["version"] != v1 {
		t.Errorf("version changed with a draft")
	}
	d.approve()
	row := rowOf(x.rows(t), id)
	if body := x.items().body; !strings.Contains(body, "SECOND DRAFT POINT") || strings.Contains(body, "Original point") || row["version"] == v1 {
		t.Errorf("approved content not served: %s", body)
	}
}

// e. AC-4: a newer approved version that does not parse is not served; the
// previous parsed version stays, and the resolver names the failed version.
func TestTrustContentUnparseableNewestKeepsPrevious(t *testing.T) {
	x := newTCFx(t, "tce")
	d, id := x.published(db.TrustKindCard, "card-e", "Card", "- Good point\n", "public")
	v1 := rowOf(x.rows(t), id)["version"].(string)

	d.save("# Card\n\nJust prose now, no bullets.\n")
	d.approve()
	newest, err := x.s.trustServed(context.Background(), d.st, x.o.id, "card-e")
	if err != nil || newest == nil || newest.Version == v1 {
		t.Fatalf("newest approved version = %+v (v1 %s), %v", newest, v1, err)
	}
	row := rowOf(x.rows(t), id)
	if row == nil || row["version"] != v1 || !strings.Contains(x.items().body, "Good point") {
		t.Fatalf("visitors lost the previous version: %v", row)
	}
	res, err := x.s.trustServedContent(context.Background(), d.st, x.o.id, "card-e", db.TrustKindCard, trustLinkPolicy{})
	if err != nil || res.Served == nil || res.Served.Version != v1 || res.Failed == nil ||
		res.Failed.Version != newest.Version || res.Failed.Reason != trustUnparseableNoBullets {
		t.Fatalf("resolver = %+v, %v (newest %s, served %s)", res, err, newest.Version, v1)
	}
}

// f. D2: a viewer who may not read a gated item gets no row at all.
func TestTrustContentGatedIsOmittedForViewersWhoMayNotRead(t *testing.T) {
	x := newTCFx(t, "tcf")
	_, pub := x.published(db.TrustKindCard, "card-pub", "Pub", "- public point\n", "public")
	_, gc := x.published(db.TrustKindCard, "card-gated", "Gated card", "- GATED CARD TEXT\n", "gated")
	_, gf := x.published(db.TrustKindFAQ, "faq-gated", "Gated faq", "## GATED QUESTION?\n\nGATED ANSWER\n", "gated")
	_, gu := x.published(db.TrustKindUpdate, "upd-gated", "Gated upd", "## 2026-01-01 GATED NOTICE\n\nGATED NOTICE TEXT\n", "gated")
	gated := []string{gc, gf, gu}
	cookie := x.signIn(t)

	assertGated := func(why string, rows []map[string]any, want bool) {
		t.Helper()
		for _, id := range gated {
			if present := rowOf(rows, id) != nil; present != want {
				t.Errorf("%s: gated item %s present=%v, want %v", why, id, present, want)
			}
		}
		if rowOf(rows, pub) == nil {
			t.Errorf("%s: the public card is missing", why)
		}
	}
	anon := vdo(x.s, http.MethodGet, x.e.path("/items"), "")
	if strings.Contains(anon.body, "GATED") || strings.Contains(anon.body, "Gated") {
		t.Errorf("anonymous items leak gated content: %s", anon.body)
	}
	assertGated("anonymous", decodeRows(t, anon), false)
	assertGated("preview", x.previewRows(t), false)
	assertGated("signed in, no NDA", x.rows(t, withCookie(cookie)), true)

	// Set an NDA: a signed-in visitor who has not accepted it loses the rows.
	nda := x.doc("nda-doc", "NDA", "# NDA\n\nKeep it secret.\n")
	id := nda.docID
	if _, err := x.s.db.UpdateTrustCenterSettings(context.Background(), x.o.id, db.TrustCenterSettingsPatch{SetNDA: true, NDADocumentID: &id}, x.mgr); err != nil {
		t.Fatal(err)
	}
	assertGated("signed in, NDA not accepted", x.rows(t, withCookie(cookie)), false)
	assertGated("anonymous, NDA set", x.rows(t), false)

	n := vdo(x.s, http.MethodGet, x.e.path("/nda"), "", withCookie(cookie))
	var nj struct {
		ContentHash string `json:"content_hash"`
	}
	if n.code != http.StatusOK || json.Unmarshal([]byte(n.body), &nj) != nil || nj.ContentHash == "" {
		t.Fatalf("GET nda = %d %s", n.code, n.body)
	}
	if r := vdo(x.s, http.MethodPost, x.e.path("/nda/accept"), fmt.Sprintf(`{"content_hash":%q}`, nj.ContentHash), withCookie(cookie)); r.code != http.StatusOK {
		t.Fatalf("accept = %d %s", r.code, r.body)
	}
	assertGated("signed in, NDA accepted", x.rows(t, withCookie(cookie)), true)
	assertGated("preview after accept", x.previewRows(t), false)
}

// g. A retired or deleted document hides its item, at once and at read time.
func TestTrustContentRetiredAndDeletedHide(t *testing.T) {
	x := newTCFx(t, "tcg")
	itemOf := func(kind, doc string) *db.TrustCenterItem {
		it, err := x.s.db.GetTrustCenterItemByReference(context.Background(), x.o.id, kind, doc)
		if err != nil {
			t.Fatal(err)
		}
		return it
	}
	card, _ := x.published(db.TrustKindCard, "card-g", "C", "- point\n", "public")
	faq, _ := x.published(db.TrustKindFAQ, "faq-g", "F", "## Q?\n\nA\n", "public")
	upd, _ := x.published(db.TrustKindUpdate, "upd-g", "U", "## 2026-01-01 N\n\nT\n", "public")
	if len(x.rows(t)) != 3 {
		t.Fatalf("setup: %s", x.items().body)
	}

	// API retire: hidden before any visitor read.
	card.mustOK(card.docCall(card.s.handleUpdateDocumentMetadata, http.MethodPut, `{"fields":{"status":"retired"}}`, "manager", card.mgr), "retire")
	if it := itemOf(db.TrustKindCard, "card-g"); it.HiddenAt == nil || it.HiddenReason != db.TrustHiddenRetired {
		t.Errorf("retired card item after the API call = %+v", it)
	}
	// API delete.
	faq.mustOK(faq.docCall(faq.s.handleDeleteDocument, http.MethodDelete, "", "manager", faq.mgr), "delete")
	if it := itemOf(db.TrustKindFAQ, "faq-g"); it.HiddenAt == nil || it.HiddenReason != db.TrustHiddenDeleted {
		t.Errorf("deleted faq item after the API call = %+v", it)
	}
	// Read time: retired behind the handler's back.
	abs := upd.st.FindDocumentByID("upd-g")
	raw := "---\ndocument_id: upd-g\ntitle: U\nversion: \"1.0\"\nstatus: retired\n---\n## 2026-01-01 N\n\nT\n"
	if _, err := upd.st.CommitFile(abs, []byte(raw), "Seed", "seed@example.com", "retire behind the back"); err != nil {
		t.Fatal(err)
	}
	if it := itemOf(db.TrustKindUpdate, "upd-g"); it.HiddenAt != nil {
		t.Fatal("precondition: not hidden yet")
	}
	rows := x.rows(t)
	if len(rows) != 0 {
		t.Errorf("hidden items still listed: %s", x.items().body)
	}
	if it := itemOf(db.TrustKindUpdate, "upd-g"); it.HiddenAt == nil || it.HiddenReason != db.TrustHiddenRetired {
		t.Errorf("read path did not hide the updates item: %+v", it)
	}
}

// h. A gated card document chosen as the overview is withheld.
func TestTrustContentOverviewGuard(t *testing.T) {
	x := newTCFx(t, "tch")
	_, _ = x.published(db.TrustKindCard, "card-ov", "OV", "- OVERVIEW CARD TEXT\n", "gated")
	put := func(doc string) trustResp {
		return vdo(x.s, http.MethodPut, tcAPI+"/settings", `{"overview_document_id":"`+doc+`"}`, withBearer(x.jwt))
	}
	if r := put("card-ov"); r.code != http.StatusConflict || !strings.Contains(r.body, "trust_overview_not_public") {
		t.Errorf("PUT overview = %d %s, want 409 trust_overview_not_public", r.code, r.body)
	}
	// Chosen before it was published as a gated card (or by another route): withheld at read time.
	id := "card-ov"
	if _, err := x.s.db.UpdateTrustCenterSettings(context.Background(), x.o.id, db.TrustCenterSettingsPatch{SetOverview: true, OverviewDocumentID: &id}, x.mgr); err != nil {
		t.Fatal(err)
	}
	for name, r := range map[string]trustResp{
		"public":  vdo(x.s, http.MethodGet, "/api/v1/trust/"+x.o.slug, ""),
		"preview": vdo(x.s, http.MethodGet, tcAPI+"/preview", "", withBearer(x.jwt)),
	} {
		if r.code != 200 || strings.Contains(r.body, "OVERVIEW CARD TEXT") || !strings.Contains(r.body, `"overview":null`) {
			t.Errorf("%s overview = %d %s", name, r.code, r.body)
		}
	}
	// A public FAQ document may be the overview.
	x.published(db.TrustKindFAQ, "faq-ov", "OV2", "## Q?\n\nPUBLIC FAQ OVERVIEW\n", "public")
	if r := put("faq-ov"); r.code != http.StatusOK {
		t.Errorf("PUT public faq overview = %d %s", r.code, r.body)
	}
}

// i. One trust role per document.
func TestTrustContentOneRolePerDocument(t *testing.T) {
	x := newTCFx(t, "tci")
	d, _ := x.published(db.TrustKindCard, "card-i", "C", "- point\n", "public")
	r := d.publish("public", "manager", d.mgr)
	if r.code != http.StatusConflict || !strings.Contains(r.body, "trust_document_has_other_role") {
		t.Fatalf("publish a card document as a document = %d %s", r.code, r.body)
	}
	if _, err := x.s.db.GetTrustCenterItemByReference(context.Background(), x.o.id, db.TrustKindDocument, "card-i"); err == nil {
		t.Error("a refused publish left a document item")
	}
	// A plain document still publishes.
	p := x.doc("pol-i", "P", "# P\n\nBody.\n")
	if r := p.publish("public", "manager", p.mgr); r.code != http.StatusCreated {
		t.Errorf("plain publish = %d %s", r.code, r.body)
	}
}

// k. The JSON keys of each kind are exactly these.
func TestTrustContentExactFields(t *testing.T) {
	x := newTCFx(t, "tck")
	_, c := x.published(db.TrustKindCard, "card-k", "C", "- point [p](/documents/x)\n", "public")
	_, f := x.published(db.TrustKindFAQ, "faq-k", "F", "## Q?\n\nA\n", "public")
	_, u := x.published(db.TrustKindUpdate, "upd-k", "U", "## 2026-01-01 N\n\nT\n", "public")
	rows := x.rows(t)
	base := "access_level,approved_at,id,kind,section,sort_order,title,version"
	for id, want := range map[string]string{
		c: base + ",items", f: base + ",entries", u: base + ",notices",
	} {
		row := rowOf(rows, id)
		if row == nil {
			t.Fatalf("row %s missing: %s", id, x.items().body)
		}
		ws := strings.Split(want, ",")
		sort.Strings(ws)
		if got := jsonKeys(row); got != strings.Join(ws, ",") {
			t.Errorf("%v keys = %s, want %s", row["kind"], got, want)
		}
	}
	if k := jsonKeys(list(rowOf(rows, c), "items")[0]); k != "html,source" {
		t.Errorf("card item keys = %s", k)
	}
	if k := jsonKeys(list(rowOf(rows, f), "entries")[0]); k != "html,question" {
		t.Errorf("faq entry keys = %s", k)
	}
	if k := jsonKeys(list(rowOf(rows, u), "notices")[0]); k != "date,html,title" {
		t.Errorf("notice keys = %s", k)
	}
}

// l. No row of these kinds is ever the bare generic row.
func TestTrustContentNeverABareRow(t *testing.T) {
	x := newTCFx(t, "tcl")
	// Approved, then a document that never was; and an approved one that never parses.
	x.published(db.TrustKindCard, "card-l1", "Good", "- point\n", "public")
	x.item(db.TrustKindCard, x.withDoc("card-l2", "Never approved").docID, "public")
	x.published(db.TrustKindFAQ, "faq-l", "Bad", "# only a title\n", "public")
	x.item(db.TrustKindUpdate, x.withDoc("upd-l", "Draft").docID, "gated")
	rows := x.rows(t)
	if len(rows) != 1 || rows[0]["kind"] != "card" {
		t.Fatalf("rows = %s", x.items().body)
	}
	for _, r := range rows {
		if _, ok := r["items"]; !ok {
			t.Errorf("a content row without content: %v", r)
		}
	}
}
