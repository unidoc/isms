package export

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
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

// A diagram with a picture is a w:drawing in the DOCX no wider than the text; one
// without (or with a bad picture) is the placeholder; the Mermaid source is never
// written.
func TestKeyedRenderDOCXDiagrams(t *testing.T) {
	needKey(t)
	b, err := Render("docx", diagramFixture())
	if err != nil {
		t.Fatalf("Render docx: %v", err)
	}
	writeKeyedOut(t, "diagrams.docx", b)
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	var xml string
	for _, f := range zr.File {
		if f.Name == "word/document.xml" {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				t.Fatal(err)
			}
			xml = string(raw)
		}
	}
	if n := strings.Count(xml, "<w:drawing"); n != 2 {
		t.Errorf("w:drawing = %d, want 2", n)
	}
	if n := strings.Count(xml, DiagramPlaceholder); n != 2 {
		t.Errorf("placeholders = %d, want 2", n)
	}
	for _, bad := range []string{"graph TD", "SECRET", "--&gt;"} {
		if strings.Contains(xml, bad) {
			t.Errorf("the DOCX writes diagram source %q", bad)
		}
	}
	// The 1600 px wide picture is 211 mm at natural size: it must be clamped to
	// the 170 mm text width (6120000 EMU, give or take the library's rounding).
	m := regexp.MustCompile(`<wp:extent cx="(\d+)" cy="(\d+)"`).FindAllStringSubmatch(xml, -1)
	if len(m) != 2 {
		t.Fatalf("wp:extent = %d, want 2", len(m))
	}
	if cx, _ := strconv.Atoi(m[0][1]); cx <= 0 || cx > 6120000+100 {
		t.Errorf("wide picture cx = %d EMU, want 1..6120100", cx)
	}
}
