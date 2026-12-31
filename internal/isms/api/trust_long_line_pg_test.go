package api

// Postgres-gated test for a document with a line over 64 KB. Run with:
//
//	ISMS_TEST_DATABASE_URL=... go test ./internal/isms/api/ -run TrustDocLongLine

import (
	"bufio"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestTrustDocLongLine(t *testing.T) {
	f := newTDFx(t, "tll", "pol-long")
	text := strings.Repeat("long cell text ", 40)
	var rows []string
	for range 60 {
		rows = append(rows, editorRow(editorTd("<p>"+text+"</p>"), editorTd("<p>"+text+"</p>")))
	}
	rows = append(rows, editorRow(editorTd("<p>LastRowMarker</p>"), editorTd("<p>end</p>")))
	table := editorTable(rows...)
	if len(table) <= bufio.MaxScanTokenSize || strings.Contains(table, "\n") {
		t.Fatalf("fixture must be one line over 64 KB, got %d bytes", len(table))
	}
	f.save("Before.\n\n" + table + "\n\nAfter.\n")

	r := f.mustOK(f.docCall(f.s.handleGetDocumentBody, http.MethodGet, "", "reader", f.read), "body")
	var got struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal([]byte(r.body), &got); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Body, "LastRowMarker") || !strings.Contains(got.Body, "After.") {
		t.Errorf("document body is cut off: %d bytes", len(got.Body))
	}

	f.approve()
	doc := f.publicDoc(f.publishOK("public"))
	for _, want := range []string{"Before.", "LastRowMarker", "After."} {
		if !strings.Contains(doc.HTML, want) {
			t.Errorf("public document lacks %q (%d bytes of HTML)", want, len(doc.HTML))
		}
	}
}
