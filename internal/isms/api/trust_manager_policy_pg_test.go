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

// A card whose newest version is, for a visitor, nothing but an own address is
// served in its older version, and the manager is told and asked about that one.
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
	served := func(want string, failed bool) {
		t.Helper()
		c := contentOf(rowOf(x.managerRows(t), id))
		v, _ := c["served_version"].(map[string]any)
		if v == nil || v["version"] != want || (c["parse_error"] != nil) != failed {
			t.Errorf("manager content = %v, want version %s", c, want)
		}
	}
	version("0.1", "classification: confidential\n", "- a confidential point")
	version("0.2", "", "- [https://isms.test/risks/R-1](https://isms.test/risks/R-1)")
	served("0.1", true)

	patch := func(body string) trustResp { return x.asMgr(http.MethodPatch, tcAPI+"/items/"+id, body) }
	if r := patch(`{"access_level":"public"}`); r.code != http.StatusConflict || !strings.Contains(r.body, "trust_classification_confirm") {
		t.Fatalf("public without confirm = %d %s", r.code, r.body)
	}
	if r := patch(`{"access_level":"public","confirm_classification":true}`); r.code != http.StatusOK {
		t.Fatalf("public = %d %s", r.code, r.body)
	}
	if row := rowOf(x.rows(t), id); row == nil || row["version"] != "0.1" {
		t.Errorf("visitors get %v", row)
	}

	// Shown again, the same version counts.
	status := func(s string) {
		t.Helper()
		d.mustOK(d.docCall(d.s.handleUpdateDocumentMetadata, http.MethodPut, `{"fields":{"status":"`+s+`"}}`, "manager", d.mgr), s)
	}
	status("retired")
	status("approved")
	if r := x.asMgr(http.MethodPost, tcAPI+"/items/"+id+"/republish", ""); r.code != http.StatusConflict || !strings.Contains(r.body, "trust_classification_confirm") {
		t.Errorf("republish without confirm = %d %s", r.code, r.body)
	}

	// An address of a published document shows that document's title, so it is
	// a bullet; this depends on what else is published.
	version("0.3", "", "- [https://isms.test/documents/other](https://isms.test/documents/other)")
	served("0.1", true)
	x.published(db.TrustKindDocument, "other", "Other", "# O\n\nBody.\n", "public")
	served("0.3", false)
}
