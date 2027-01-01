package api

// Postgres-gated: the manager side resolves the version visitors are served.
//
//	ISMS_TEST_DATABASE_URL=... go test ./internal/isms/api/ -run TrustManagerPolicy

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"isms.sh/internal/isms/db"
)

// A card whose newest version is, for a visitor, nothing but an own address shows
// nothing. An older version does not come back, whatever else is published or
// not, and the manager is told and asked about the version that counts.
func TestTrustManagerPolicyIsTheVisitors(t *testing.T) {
	x := newTCFx(t, "tmp1")
	x.s.apexHost = "isms.test"
	id := x.createOK(db.TrustKindCard, "Pol", `,"access_level":"gated"`)["id"].(string)
	d := x.withDocRef("pol")
	version := func(v, extra, body string) {
		t.Helper()
		raw := fmt.Sprintf("---\ndocument_id: pol\ntitle: Pol\nversion: %q\nstatus: draft\n%s---\n%s\n", v, extra, body)
		if _, err := x.st.CommitFile(x.st.FindDocumentByID("pol"), []byte(raw), "Seed", "seed@example.com", v); err != nil {
			t.Fatal(err)
		}
		d.approve()
	}
	public := false
	served := func(want string, failed bool) {
		t.Helper()
		c := contentOf(rowOf(x.managerRows(t), id))
		got := ""
		if v, _ := c["served_version"].(map[string]any); v != nil {
			got = v["version"].(string)
		}
		if got != want || (c["parse_error"] != nil) != failed {
			t.Errorf("manager content = %v, want version %q", c, want)
		}
		if strings.Contains(x.items().body, "a confidential point") {
			t.Errorf("visitors get the older version: %s", x.items().body)
		}
		if row := rowOf(x.rows(t), id); public && (row != nil) != (want != "") || row != nil && row["version"] != want {
			t.Errorf("visitors get %v, want version %q", row, want)
		}
	}
	patch := func(body string) trustResp { return x.asMgr(http.MethodPatch, tcAPI+"/items/"+id, body) }
	confirm := func(what string, r trustResp) {
		t.Helper()
		if r.code != http.StatusConflict || !strings.Contains(r.body, "trust_classification_confirm") {
			t.Errorf("%s without confirm = %d %s", what, r.code, r.body)
		}
	}
	const linked = "- [https://isms.test/documents/other](https://isms.test/documents/other)"

	version("0.1", "classification: confidential\n", "- a confidential point")
	version("0.2", "", "- [https://isms.test/risks/R-1](https://isms.test/risks/R-1)")
	served("", true)

	// An address of a published document shows that document's title, so it is
	// a bullet; this depends on what else is published.
	version("0.3", "", linked)
	served("", true)
	other := x.doc("other", "Other", "# O\n\nBody.\n")
	other.publishOK("public")
	if r := patch(`{"access_level":"public"}`); r.code != http.StatusOK {
		t.Fatalf("public = %d %s", r.code, r.body)
	}
	public = true
	served("0.3", false)
	other.mustOK(other.docCall(other.s.handleUnpublishDocumentTrust, http.MethodDelete, "", "manager", other.mgr), "unpublish")
	served("", true)
	other.publishOK("public")
	served("0.3", false)
	other.mustOK(other.docCall(other.s.handleUnpublishDocumentTrust, http.MethodDelete, "", "manager", other.mgr), "unpublish")

	// The other way round: the version that shows nothing now is the sensitive
	// one. It is asked about, for it shows once the other document does.
	if r := patch(`{"access_level":"gated"}`); r.code != http.StatusOK {
		t.Fatalf("gated = %d %s", r.code, r.body)
	}
	public = false
	version("0.4", "classification: confidential\n", linked)
	raw := "---\ndocument_id: pol\ntitle: Pol\nversion: \"0.5\"\nstatus: draft\n---\n- a draft\n"
	if _, err := x.st.CommitFile(x.st.FindDocumentByID("pol"), []byte(raw), "Seed", "seed@example.com", "0.5"); err != nil {
		t.Fatal(err)
	}
	confirm("public", patch(`{"access_level":"public"}`))
	if r := patch(`{"access_level":"public","confirm_classification":true}`); r.code != http.StatusOK {
		t.Fatalf("public = %d %s", r.code, r.body)
	}
	public = true
	served("", true)

	// Shown again, the same version counts.
	status := func(s string) {
		t.Helper()
		d.mustOK(d.docCall(d.s.handleUpdateDocumentMetadata, http.MethodPut, `{"fields":{"status":"`+s+`"}}`, "manager", d.mgr), s)
	}
	status("retired")
	status("draft")
	confirm("republish", x.asMgr(http.MethodPost, tcAPI+"/items/"+id+"/republish", ""))
}
