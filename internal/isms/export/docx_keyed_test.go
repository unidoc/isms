package export

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/unidoc/unioffice/v2/document"
)

// Key-gated DOCX test: two real renders (draft and approved), each read back with
// document.Read and checked with the same assertions as the in-memory model.
// ISMS_TEST_EXPORT_OUT=<dir> also writes draft.docx and approved.docx.
func TestKeyedRenderDOCX(t *testing.T) {
	needKey(t)
	out := os.Getenv("ISMS_TEST_EXPORT_OUT")
	if out != "" {
		if err := os.MkdirAll(out, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, rn := range []struct {
		name, status string
		draft        bool
	}{{"draft", "draft", true}, {"approved", "approved", false}} {
		t.Run(rn.name, func(t *testing.T) {
			b, err := Render("docx", richDoc(rn.status))
			if err != nil {
				t.Fatalf("Render: %v", err)
			}
			if !bytes.HasPrefix(b, []byte("PK")) {
				t.Fatalf("not a zip: %q", b[:min(len(b), 8)])
			}
			if out != "" {
				if err := os.WriteFile(filepath.Join(out, rn.name+".docx"), b, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			doc, err := document.Read(bytes.NewReader(b), int64(len(b)))
			if err != nil {
				t.Fatalf("reading the DOCX back: %v", err)
			}
			checkDOCX(t, doc, rn.draft)
		})
	}
}

// Merged cells and block cells in a real DOCX: the file reads back and validates,
// every cell's text is there once, and no markup is.
func TestKeyedRenderSpannedDOCX(t *testing.T) {
	needKey(t)
	bs, err := Parse([]byte(spanFixture))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Render("docx", &ExportDoc{Meta: richDoc("approved").Meta, Org: OrgInfo{Name: "Acme Corp"}, Blocks: bs})
	if err != nil {
		t.Fatal(err)
	}
	writeKeyedOut(t, "spanned.docx", b)
	doc, err := document.Read(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatalf("reading the DOCX back: %v", err)
	}
	if err := doc.Validate(); err != nil {
		t.Errorf("Validate: %v", err)
	}
	tabs := doc.Tables()
	tb := tabs[len(tabs)-1]
	var sb strings.Builder
	for _, r := range tb.Rows() {
		for _, c := range r.Cells() {
			sb.WriteString(cellText(c) + "\n")
		}
	}
	all := sb.String()
	for _, w := range []string{"A", "B", "C", "one", "two", "x", "y", "b1", "c1", "wide", "tall", "l3", "m3"} {
		n := 0
		for _, l := range strings.Split(all, "\n") {
			if l == w {
				n++
			}
		}
		if n != 1 {
			t.Errorf("cell text %q appears %d times, want 1", w, n)
		}
	}
	x := xmlOf(t, tb.X())
	for _, want := range []string{`<w:gridSpan w:val="2">`, `<w:vMerge w:val="restart">`, `<w:vMerge w:val="continue">`} {
		if !strings.Contains(x, want) {
			t.Errorf("the table lacks %s", want)
		}
	}
	if strings.Contains(all, "<t") {
		t.Error("markup in the cells")
	}
}
