package export

// Key-gated PDF tests. They render real documents, so they need a UniDoc key
// and are skipped without one. Either a metered key (each render costs one
// credit):
//
//	ISMS_TEST_UNIDOC_API_KEY=... go test ./internal/isms/export -run Keyed
//
// or an offline key read from a file (no credits):
//
//	ISMS_TEST_UNIDOC_LICENSE_KEY_FILE=<path> ISMS_TEST_UNIDOC_CUSTOMER_NAME=... \
//		go test ./internal/isms/export -run Keyed
//
// ISMS_TEST_EXPORT_OUT=<dir> also writes the four PDFs for a visual check.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	docxlic "github.com/unidoc/unioffice/v2/common/license"
	"github.com/unidoc/unioffice/v2/document"
	pdflic "github.com/unidoc/unipdf/v5/common/license"
	"github.com/unidoc/unipdf/v5/core"
	"github.com/unidoc/unipdf/v5/extractor"
	"github.com/unidoc/unipdf/v5/model"
)

var (
	keyedReady   bool
	keyedMetered bool // the metered key licensed both libraries (an offline key keeps no state)
)

func TestMain(m *testing.M) {
	if file := os.Getenv("ISMS_TEST_UNIDOC_LICENSE_KEY_FILE"); file != "" {
		// An offline key. Neither the key nor the file name is ever printed.
		b, err := os.ReadFile(file)
		if err != nil {
			fmt.Fprintln(os.Stderr, "key-gated export tests: licensing failed: the key file is not readable")
		} else {
			key, name := strings.TrimSpace(string(b)), os.Getenv("ISMS_TEST_UNIDOC_CUSTOMER_NAME")
			errPDF := pdflic.SetLicenseKey(key, name)
			errDOCX := docxlic.SetLicenseKey(key, name)
			if errPDF != nil || errDOCX != nil {
				fmt.Fprintln(os.Stderr, "key-gated export tests: licensing failed:", errPDF, errDOCX)
			} else {
				keyedReady = true
			}
		}
	}
	if key := os.Getenv("ISMS_TEST_UNIDOC_API_KEY"); key != "" {
		// Both libraries are licensed: the PDF and the DOCX tests share this package.
		errPDF := pdflic.SetMeteredKey(key)
		errDOCX := docxlic.SetMeteredKey(key)
		if errPDF != nil || errDOCX != nil {
			fmt.Fprintln(os.Stderr, "key-gated export tests: licensing failed:", errPDF, errDOCX)
		} else {
			keyedReady, keyedMetered = true, true
		}
	}
	os.Exit(m.Run())
}

func needKey(t *testing.T) {
	t.Helper()
	if !keyedReady {
		t.Skip("neither ISMS_TEST_UNIDOC_API_KEY nor ISMS_TEST_UNIDOC_LICENSE_KEY_FILE is set (or it did not license)")
	}
}

type parsedPDF struct {
	pages   []string // extracted text per page
	links   []string // URIs of link annotations
	content []string // decoded page content (all streams, in drawing order)

	texts []string                   // same as pages
	marks []*extractor.TextMarkArray // text runs with positions, per page
}

// bbox is the bounding box of the first occurrence of s on any page.
func (p *parsedPDF) bbox(s string) (model.PdfRectangle, bool) {
	for i, txt := range p.texts {
		if k := strings.Index(txt, s); k >= 0 {
			sub, err := p.marks[i].RangeOffset(len(txt[:k]), len(txt[:k])+len(s))
			if err != nil {
				continue
			}
			if b, ok := sub.BBox(); ok {
				return b, true
			}
		}
	}
	return model.PdfRectangle{}, false
}

func parsePDF(t *testing.T, b []byte) *parsedPDF {
	t.Helper()
	if !bytes.HasPrefix(b, []byte("%PDF")) {
		t.Fatalf("not a PDF: %q", b[:min(len(b), 20)])
	}
	r, err := model.NewPdfReader(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("reading the PDF back: %v", err)
	}
	n, err := r.GetNumPages()
	if err != nil {
		t.Fatal(err)
	}
	out := &parsedPDF{}
	for i := 1; i <= n; i++ {
		pg, err := r.GetPage(i)
		if err != nil {
			t.Fatal(err)
		}
		ex, err := extractor.New(pg)
		if err != nil {
			t.Fatal(err)
		}
		txt, err := ex.ExtractText()
		if err != nil {
			t.Fatal(err)
		}
		out.pages = append(out.pages, txt)
		if pt, _, _, err := ex.ExtractPageText(); err == nil {
			out.texts = append(out.texts, pt.Text())
			out.marks = append(out.marks, pt.Marks())
		} else {
			out.texts = append(out.texts, "")
			out.marks = append(out.marks, &extractor.TextMarkArray{})
		}
		cs, _ := pg.GetAllContentStreams()
		out.content = append(out.content, cs)
		anns, _ := pg.GetAnnotations()
		for _, a := range anns {
			l, ok := a.GetContext().(*model.PdfAnnotationLink)
			if !ok {
				continue
			}
			// The /A dictionary is read directly: GetAction returns nil for the
			// reader's lazily loaded objects.
			if d, ok := core.TraceToDirectObject(l.A).(*core.PdfObjectDictionary); ok {
				if u, ok := core.GetString(d.Get("URI")); ok {
					out.links = append(out.links, u.Str())
				}
			}
		}
	}
	return out
}

func (p *parsedPDF) pagesWith(s string) int {
	n := 0
	for _, pg := range p.pages {
		if strings.Contains(pg, s) {
			n++
		}
	}
	return n
}

func TestKeyedRenderPDF(t *testing.T) {
	needKey(t)
	gofonts := goFontDir(t)
	out := os.Getenv("ISMS_TEST_EXPORT_OUT")
	if out != "" {
		if err := os.MkdirAll(out, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	type run struct {
		name, status, fonts string
		draft, std          bool
	}
	runs := []run{
		{"draft-gofont", "draft", gofonts, true, false},
		{"approved-gofont", "approved", gofonts, false, false},
		{"draft-std", "draft", "", true, true},
		{"approved-std", "approved", "", false, true},
	}
	parsed := map[string]*parsedPDF{}
	for _, rn := range runs {
		t.Run(rn.name, func(t *testing.T) {
			t.Setenv(envExportFontDir, rn.fonts)
			d := richDoc(rn.status)
			b, err := Render("pdf", d)
			if err != nil {
				t.Fatalf("Render: %v", err)
			}
			if out != "" {
				if err := os.WriteFile(filepath.Join(out, rn.name+".pdf"), b, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			p := parsePDF(t, b)
			parsed[rn.name] = p

			if len(p.pages) < 3 {
				t.Fatalf("pages = %d, want at least 3", len(p.pages))
			}
			cover := p.pages[0]
			for _, want := range []string{"Context of the Organization", "iso27001-4-1", "Generated", "Acme Corp"} {
				if !strings.Contains(cover, want) {
					t.Errorf("cover lacks %q:\n%s", want, cover)
				}
			}
			// DRAFT: on every page for a draft, on none for an approved document.
			if n := p.pagesWith("DRAFT"); rn.draft && n != len(p.pages) {
				t.Errorf("DRAFT on %d of %d pages", n, len(p.pages))
			} else if !rn.draft && n != 0 {
				t.Errorf("an approved export has DRAFT on %d pages", n)
			}
			// The watermark is Helvetica-Bold text in a stream that comes before
			// every body content stream, on each page of a draft and on none of an
			// approved export; the body text it overlaps still extracts.
			for i, c := range p.content {
				k := strings.Index(c, "/GSWM gs")
				if !rn.draft {
					if k >= 0 {
						t.Errorf("approved page %d has a watermark", i+1)
					}
					continue
				}
				if k < 0 {
					t.Errorf("draft page %d has no watermark", i+1)
					continue
				}
				end := k + strings.Index(c[k:], "\nQ\n")
				if before := c[:k]; strings.Contains(before, "Tj") || strings.Contains(before, "TJ") {
					t.Errorf("page %d: text is drawn before the watermark, so the watermark is on top of it", i+1)
				}
				if rest := c[end:]; !strings.Contains(rest, "Tj") && !strings.Contains(rest, "TJ") {
					t.Errorf("page %d: no body text after the watermark", i+1)
				}
				// The header line or cover banner is real extractable text too; the
				// watermark's own text is large and rotated, which the extractor
				// does not return, so its presence is asserted from the content.
				if !strings.Contains(p.pages[i], "DRAFT") {
					t.Errorf("page %d has no DRAFT header line or banner", i+1)
				}
			}
			if !strings.Contains(strings.Join(p.pages, "\n"), "line 003 := compute(3)") {
				t.Error("code text under the watermark does not extract")
			}
			if p.pagesWith("CONFIDENTIAL") < len(p.pages)-1 {
				t.Errorf("CONFIDENTIAL in %d pages, want every page after the cover", p.pagesWith("CONFIDENTIAL"))
			}
			if p.pagesWith("Page 1 of") == 0 {
				t.Error(`no "Page 1 of" footer`)
			}
			all := strings.Join(p.pages, "\n")
			for _, want := range []string{"Revision history", "First release", "Added scope", "Cy"} {
				if !strings.Contains(all, want) {
					t.Errorf("missing %q", want)
				}
			}
			if n := p.pagesWith("Control ID"); n < 2 {
				t.Errorf("table header on %d pages, want it repeated (>= 2)", n)
			}
			// Lists: each marker is on its text's baseline, with a gap of about
			// 2 mm (4 to 14 points here), and the numbering continues from Start.
			for _, pair := range [][2]string{{"3.", "nested three"}, {"4.", "nested four"}, {"[x]", "done task"}, {"[ ]", "open task"}} {
				m, ok1 := p.bbox(pair[0])
				x, ok2 := p.bbox(pair[1])
				if !ok1 || !ok2 {
					t.Errorf("list item %q %q not found (marker %v, text %v)", pair[0], pair[1], ok1, ok2)
					continue
				}
				if d := m.Lly - x.Lly; d > 1.5 || d < -1.5 {
					t.Errorf("marker %q is %.1f pt off the baseline of %q", pair[0], d, pair[1])
				}
				if gap := x.Llx - m.Urx; gap < 2 || gap > 14 {
					t.Errorf("gap between marker %q and %q is %.1f pt", pair[0], pair[1], gap)
				}
			}
			// The last column is right-aligned: it must still print, header and
			// last row included, and every header cell must be on each table page.
			if !strings.Contains(all, "Score") || !strings.Contains(all, "1043") {
				t.Errorf("right-aligned column missing: Score=%v 1043=%v", strings.Contains(all, "Score"), strings.Contains(all, "1043"))
			}
			for i, pg := range p.pages {
				if strings.Contains(pg, "Control ID") {
					for _, h := range []string{"Description", "Score"} {
						if !strings.Contains(pg, h) {
							t.Errorf("table page %d lacks the header cell %q", i+1, h)
						}
					}
				}
			}
			if !strings.Contains(all, "[image: network diagram]") {
				t.Error("image placeholder missing")
			}
			if strings.Contains(all, "evil.example") {
				t.Error("an image src leaked into the document")
			}
			if !rn.std && !strings.Contains(all, polish) {
				t.Errorf("Polish text does not extract exactly in the embedded-font render")
			}
			if rn.std && !strings.Contains(all, "Za") {
				t.Error("standard-font render lost the Polish line entirely")
			}
			// Links: only http, https and mailto are clickable.
			want := map[string]bool{"https://example.com/a": true, "http://example.com/b": true, "mailto:a@example.com": true}
			if len(p.links) != len(want) {
				t.Errorf("link annotations = %v, want exactly %v", p.links, want)
			}
			for _, l := range p.links {
				if !want[l] {
					t.Errorf("unexpected link annotation %q", l)
				}
			}
			if !strings.Contains(all, "js link") || !strings.Contains(all, "relative link") {
				t.Error("non-clickable link text must still be printed")
			}
		})
	}
}

// A table written by the editor (HTML in the markdown) comes out as a table in
// both formats: the cell text is there and no markup is.
func TestKeyedRenderHTMLTable(t *testing.T) {
	needKey(t)
	bs, err := Parse([]byte(tiptapTable + "\n\n" + olderTable))
	if err != nil {
		t.Fatal(err)
	}
	d := &ExportDoc{Meta: richDoc("approved").Meta, Org: OrgInfo{Name: "Acme Corp"}, Blocks: bs}
	want := []string{"H1", "H2", "H3", "Internal Issue", "Risk Ref. on Risk Register", "Issue 1", "Overview text", "R-1"}
	bad := []string{"<table", "<td", "<th", "colspan", "style="}

	pdf, err := Render("pdf", d)
	if err != nil {
		t.Fatalf("Render pdf: %v", err)
	}
	var texts []string
	texts = append(texts, parsePDF(t, pdf).pages...)

	dx, err := Render("docx", d)
	if err != nil {
		t.Fatalf("Render docx: %v", err)
	}
	doc, err := document.Read(bytes.NewReader(dx), int64(len(dx)))
	if err != nil {
		t.Fatalf("reading the DOCX back: %v", err)
	}
	var sb strings.Builder
	for _, tb := range doc.Tables() {
		for _, r := range tb.Rows() {
			for _, c := range r.Cells() {
				sb.WriteString(cellText(c) + "\n")
			}
		}
	}
	for _, p := range doc.Paragraphs() {
		sb.WriteString(paraText(p) + "\n")
	}
	for name, all := range map[string]string{"pdf": strings.Join(texts, "\n"), "docx": sb.String()} {
		for _, w := range want {
			if !strings.Contains(all, w) {
				t.Errorf("%s lacks %q", name, w)
			}
		}
		for _, b := range bad {
			if strings.Contains(all, b) {
				t.Errorf("%s has markup %q", name, b)
			}
		}
	}
}

func writeKeyedOut(t *testing.T, name string, b []byte) {
	t.Helper()
	if out := os.Getenv("ISMS_TEST_EXPORT_OUT"); out != "" {
		if err := os.MkdirAll(out, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Merged cells and block cells in a real PDF: the text is all there, a colspan
// cell's text runs across both of its columns without reaching the third, and
// a rowspan cell is as tall as the rows it covers.
func TestKeyedRenderSpannedTable(t *testing.T) {
	needKey(t)
	const wideText = "wide cell text that is long enough to need more than the first column"
	html := `<table><tbody>` +
		`<tr><th>HeadA</th><th>HeadB</th><th>HeadC</th></tr>` +
		`<tr><td><p>one1</p><p>two2</p><ul><li>bulx1</li><li>buly2</li></ul></td><td>b1x</td><td>c1x</td></tr>` +
		`<tr><td colspan="2">` + wideText + `</td><td rowspan="2"><p>tall1</p><p>tall2</p><p>tall3</p><p>tall4</p></td></tr>` +
		`<tr><td>left3</td><td>mid3</td></tr>` +
		`</tbody></table>`
	bs, err := Parse([]byte(html))
	if err != nil {
		t.Fatal(err)
	}
	d := &ExportDoc{Meta: richDoc("approved").Meta, Org: OrgInfo{Name: "Acme Corp"}, Blocks: bs}
	b, err := Render("pdf", d)
	if err != nil {
		t.Fatal(err)
	}
	writeKeyedOut(t, "spanned.pdf", b)
	p := parsePDF(t, b)
	all := strings.Join(p.pages, "\n")
	for _, w := range []string{"HeadA", "HeadB", "HeadC", "one1", "two2", "bulx1", "buly2", "b1x", "c1x", "tall1", "tall4", "left3", "mid3"} {
		if strings.Count(all, w) != 1 {
			t.Errorf("%q appears %d times, want 1", w, strings.Count(all, w))
		}
	}
	for _, bad := range []string{"<table", "<td", "<th", "colspan"} {
		if strings.Contains(all, bad) {
			t.Errorf("markup %q in the PDF", bad)
		}
	}
	box := func(s string) model.PdfRectangle {
		bb, ok := p.bbox(s)
		if !ok {
			t.Fatalf("no box for %q", s)
		}
		return bb
	}
	headB, headC := box("HeadB"), box("HeadC")
	// The wide text is longer than column 1, so only a merged cell lets it go
	// past where column 2 starts; it stops before column 3.
	wide := box(wideText)
	if wide.Urx <= headB.Llx {
		t.Errorf("colspan text ends at %.0f, not past column 2 (starts %.0f): it was not merged", wide.Urx, headB.Llx)
	}
	if wide.Urx >= headC.Llx {
		t.Errorf("colspan text ends at %.0f, reaching column 3 (starts %.0f)", wide.Urx, headC.Llx)
	}
	// The rowspan cell has four lines, and the row under the wide cell starts
	// beside them: left3 sits above the last of them. Unmerged, the wide row
	// would be four lines tall and left3 would sit below them.
	left3, tall4, tall1 := box("left3"), box("tall4"), box("tall1")
	if left3.Lly <= tall4.Lly {
		t.Errorf("left3 (y %.0f) is not beside the rowspan cell's text (last line y %.0f)", left3.Lly, tall4.Lly)
	}
	if left3.Lly >= wide.Lly {
		t.Errorf("left3 (y %.0f) is not below the wide cell (y %.0f)", left3.Lly, wide.Lly)
	}
	if tall1.Llx < headC.Llx-1 {
		t.Errorf("the rowspan cell is not in column 3")
	}
}

// A long table with merged and block cells across page breaks: no error, the
// header on every page the table spans, every cell's text once.
func TestKeyedRenderLongSpannedTable(t *testing.T) {
	needKey(t)
	var sb strings.Builder
	sb.WriteString(`<table><tbody><tr><th>Item</th><th>Detail</th><th>Notes</th></tr>`)
	var want []string
	add := func(s ...string) { want = append(want, s...) }
	for i := 1; i <= 80; i++ {
		a, bcell, c := fmt.Sprintf("R%03da", i), fmt.Sprintf("R%03db", i), fmt.Sprintf("R%03dc", i)
		switch {
		case i == 29 || i == 39 || i == 49: // rowspan 3 in the first column; the first break falls after row 30
			fmt.Fprintf(&sb, `<tr><td rowspan="3">SPAN%d</td><td>%s</td><td>%s</td></tr>`, i, bcell, c)
			add(fmt.Sprintf("SPAN%d", i), bcell, c)
		case i == 30 || i == 31 || i == 40 || i == 41 || i == 50 || i == 51:
			fmt.Fprintf(&sb, `<tr><td>%s</td><td>%s</td></tr>`, bcell, c)
			add(bcell, c)
		case i == 28 || i == 45 || i == 53: // block cell
			fmt.Fprintf(&sb, `<tr><td>%s</td><td><p>BLK%dp1</p><p>BLK%dp2</p><ul><li>BLK%dl1</li><li>BLK%dl2</li></ul></td><td>%s</td></tr>`, a, i, i, i, i, c)
			add(a, fmt.Sprintf("BLK%dp1", i), fmt.Sprintf("BLK%dp2", i), fmt.Sprintf("BLK%dl1", i), fmt.Sprintf("BLK%dl2", i), c)
		case i == 60: // a tall multi-paragraph cell
			fmt.Fprintf(&sb, `<tr><td>%s</td><td>`, a)
			for k := 1; k <= 12; k++ {
				fmt.Fprintf(&sb, `<p>LONG%02d some words to make the paragraph wrap inside its cell</p>`, k)
				add(fmt.Sprintf("LONG%02d", k))
			}
			fmt.Fprintf(&sb, `</td><td>%s</td></tr>`, c)
			add(a, c)
		default:
			fmt.Fprintf(&sb, `<tr><td>%s</td><td>%s</td><td>%s</td></tr>`, a, bcell, c)
			add(a, bcell, c)
		}
	}
	sb.WriteString(`</tbody></table>`)
	bs, err := Parse([]byte(sb.String()))
	if err != nil {
		t.Fatal(err)
	}
	d := &ExportDoc{Meta: richDoc("approved").Meta, Org: OrgInfo{Name: "Acme Corp"}, Blocks: bs}
	r, err := buildPDF(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.c.Errors) > 0 {
		t.Errorf("%d layout errors, first: %v", len(r.c.Errors), r.c.Errors[0])
	}
	b, err := Render("pdf", d)
	if err != nil {
		t.Fatal(err)
	}
	writeKeyedOut(t, "long-spanned.pdf", b)
	p := parsePDF(t, b)
	all := strings.Join(p.pages, "\n")
	for _, w := range want {
		if n := strings.Count(all, w); n != 1 {
			t.Errorf("%q appears %d times, want 1", w, n)
		}
	}
	tablePages := 0
	for _, pg := range p.pages {
		if strings.Contains(pg, "R0") {
			tablePages++
			for _, h := range []string{"Item", "Detail", "Notes"} {
				if !strings.Contains(pg, h) {
					t.Errorf("a table page lacks the header cell %q", h)
				}
			}
		}
	}
	if tablePages < 2 {
		t.Errorf("the table spans %d pages, want at least 2", tablePages)
	}
	t.Logf("pages: %d, table pages: %d", len(p.pages), tablePages)
}

// Page breaks through a merged group and through a cell taller than a page: no
// text is lost, doubled or reported as a layout error.
func TestKeyedRenderTablePageBreaks(t *testing.T) {
	needKey(t)
	paras := func(prefix string, n int) (string, []string) {
		var sb strings.Builder
		var tokens []string
		for k := 1; k <= n; k++ {
			tok := fmt.Sprintf("%s%02d", prefix, k)
			fmt.Fprintf(&sb, "<p>%s words that make the paragraph a little longer</p>", tok)
			tokens = append(tokens, tok)
		}
		return sb.String(), tokens
	}
	var group strings.Builder
	var want []string
	group.WriteString(`<table><tbody><tr><th>Item</th><th>Detail</th><th>Notes</th></tr>`)
	for i := 1; i <= 24; i++ {
		fmt.Fprintf(&group, `<tr><td>Q%02da</td><td>Q%02db</td><td>Q%02dc</td></tr>`, i, i, i)
		want = append(want, fmt.Sprintf("Q%02da", i), fmt.Sprintf("Q%02db", i), fmt.Sprintf("Q%02dc", i))
	}
	for g := 1; g <= 4; g++ {
		body, toks := paras(fmt.Sprintf("G%d_", g), 4)
		want = append(want, toks...)
		if g == 1 {
			fmt.Fprintf(&group, `<tr><td rowspan="4">GROUP</td><td>%s</td><td>GN%d</td></tr>`, body, g)
			want = append(want, "GROUP")
		} else {
			fmt.Fprintf(&group, `<tr><td>%s</td><td>GN%d</td></tr>`, body, g)
		}
		want = append(want, fmt.Sprintf("GN%d", g))
	}
	group.WriteString(`<tr><td>END1a</td><td>END1b</td><td>END1c</td></tr></tbody></table>`)
	want = append(want, "END1a", "END1b", "END1c")

	big, bigToks := paras("BIG", 80)
	huge := `<table><tbody><tr><th>Item</th><th>Detail</th></tr><tr><td>HUGEa</td><td>` + big + `</td></tr><tr><td>AFTERa</td><td>AFTERb</td></tr></tbody></table>`
	wantBig := append(bigToks, "HUGEa", "AFTERa", "AFTERb")

	for _, c := range []struct {
		name, html string
		want       []string
	}{{"group", group.String(), want}, {"taller-than-a-page", huge, wantBig}} {
		t.Run(c.name, func(t *testing.T) {
			bs, err := Parse([]byte(c.html))
			if err != nil {
				t.Fatal(err)
			}
			d := &ExportDoc{Meta: richDoc("approved").Meta, Org: OrgInfo{Name: "Acme Corp"}, Blocks: bs}
			r, err := buildPDF(d)
			if err != nil {
				t.Fatal(err)
			}
			if len(r.c.Errors) > 0 {
				t.Errorf("%d layout errors, first: %v", len(r.c.Errors), r.c.Errors[0])
			}
			b, err := Render("pdf", d)
			if err != nil {
				t.Fatal(err)
			}
			writeKeyedOut(t, "pagebreak-"+c.name+".pdf", b)
			p := parsePDF(t, b)
			all := strings.Join(p.pages, "\n")
			for _, w := range c.want {
				if n := strings.Count(all, w); n != 1 {
					t.Errorf("%q appears %d times, want 1", w, n)
				}
			}
			t.Logf("%s: %d pages", c.name, len(p.pages))
		})
	}
}

// A list in a narrow column stays inside its cell: it is wrapped as text when
// the cell is too narrow for a bullet and a text column.
func TestKeyedRenderNarrowBlockCells(t *testing.T) {
	needKey(t)
	for _, n := range []int{12, 6} {
		t.Run(fmt.Sprintf("%d-columns", n), func(t *testing.T) {
			var sb strings.Builder
			sb.WriteString(`<table><tbody><tr><td><ul><li>Alpha beta gamma delta</li></ul></td>`)
			for i := 1; i < n; i++ {
				fmt.Fprintf(&sb, `<td>N%dstart word word word word word word word word word word word word</td>`, i)
			}
			sb.WriteString(`</tr></tbody></table>`)
			bs, err := Parse([]byte(sb.String()))
			if err != nil {
				t.Fatal(err)
			}
			d := &ExportDoc{Meta: richDoc("approved").Meta, Org: OrgInfo{Name: "Acme Corp"}, Blocks: bs}
			b, err := Render("pdf", d)
			if err != nil {
				t.Fatal(err)
			}
			writeKeyedOut(t, fmt.Sprintf("narrow-%d.pdf", n), b)
			p := parsePDF(t, b)
			all := strings.Join(p.pages, "\n")
			for i := 1; i < n && i < 10; i++ { // longer names wrap in a 12-column table
				if w := fmt.Sprintf("N%dstart", i); !strings.Contains(all, w) {
					t.Errorf("%q is missing (its cell was overprinted or lost)", w)
				}
			}
			if n == 6 {
				// The cell is too narrow for a list, so it is wrapped text; either way it
				// stays left of the next cell.
				delta, ok1 := p.bbox("delta")
				next, ok2 := p.bbox("N1start")
				if !ok1 || !ok2 {
					t.Fatal("list text or the next cell not found")
				}
				if delta.Urx > next.Llx {
					t.Errorf("the list text ends at %.0f, past the next cell's start at %.0f", delta.Urx, next.Llx)
				}
			}
		})
	}
}

// diagramFixture holds a wide picture, a diagram with no picture, a picture in a
// list item and a diagram whose picture cannot be read. The sources carry
// words that must never reach the file.
func diagramFixture() *ExportDoc {
	return &ExportDoc{Meta: richDoc("approved").Meta, Org: OrgInfo{Name: "Acme Corp"}, Blocks: []Block{
		para(txt("Before the diagrams.")),
		Diagram{Source: "graph TD\n  SECRETWIDE-->B", PNG: diagramPNG(1600, 800)},
		Diagram{Source: "graph TD\n  SECRETNONE-->B"},
		List{Items: []ListItem{{Blocks: []Block{para(txt("item")), Diagram{Source: "graph TD\n  SECRETLIST-->B", PNG: diagramPNG(400, 300)}}}}},
		Diagram{Source: "graph TD\n  SECRETBAD-->B", PNG: []byte("not a png")},
		para(txt("After the diagrams.")),
	}}
}

// pdfImages is the number of image XObjects on the pages of a PDF.
func pdfImages(t *testing.T, b []byte) int {
	t.Helper()
	r, err := model.NewPdfReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	n, _ := r.GetNumPages()
	count := 0
	for i := 1; i <= n; i++ {
		pg, err := r.GetPage(i)
		if err != nil {
			t.Fatal(err)
		}
		if pg.Resources == nil || pg.Resources.XObject == nil {
			continue
		}
		xo, ok := core.TraceToDirectObject(pg.Resources.XObject).(*core.PdfObjectDictionary)
		if !ok {
			continue
		}
		for _, k := range xo.Keys() {
			if d, ok := core.TraceToDirectObject(xo.Get(k)).(*core.PdfObjectStream); ok {
				if st, _ := core.GetName(d.Get("Subtype")); st != nil && st.String() == "Image" {
					count++
				}
			}
		}
	}
	return count
}

// A diagram with a picture is an image in the PDF; one without (or with a bad
// picture) is the placeholder; the Mermaid source is never printed.
func TestKeyedRenderPDFDiagrams(t *testing.T) {
	needKey(t)
	b, err := Render("pdf", diagramFixture())
	if err != nil {
		t.Fatalf("Render pdf: %v", err)
	}
	writeKeyedOut(t, "diagrams.pdf", b)
	if n := pdfImages(t, b); n != 2 {
		t.Errorf("image XObjects = %d, want 2", n)
	}
	all := strings.Join(strings.Fields(strings.Join(parsePDF(t, b).pages, " ")), " ")
	if n := strings.Count(all, DiagramPlaceholder); n != 2 {
		t.Errorf("placeholders = %d, want 2", n)
	}
	for _, bad := range []string{"graph TD", "SECRET", "-->"} {
		if strings.Contains(all, bad) {
			t.Errorf("the PDF prints diagram source %q", bad)
		}
	}
	for _, want := range []string{"Before the diagrams.", "item", "After the diagrams."} {
		if !strings.Contains(all, want) {
			t.Errorf("the PDF lacks %q", want)
		}
	}
}

// pdfImageBox is where an image is drawn: its page (from 1) and box in points.
type pdfImageBox struct {
	page          int
	x, y, w, h    float64
	right, bottom float64
}

var imageBoxRe = regexp.MustCompile(`1 0 0 1 ([\d.-]+) ([\d.-]+) cm\s+([\d.-]+) 0 0 ([\d.-]+) 0 0 cm\s+/\S+ Do`)

// imageBoxes reads every drawn image's box from the page content streams.
func (p *parsedPDF) imageBoxes(t *testing.T) []pdfImageBox {
	t.Helper()
	var out []pdfImageBox
	for i, c := range p.content {
		for _, m := range imageBoxRe.FindAllStringSubmatch(c, -1) {
			var v [4]float64
			for k := range v {
				f, err := strconv.ParseFloat(m[k+1], 64)
				if err != nil {
					t.Fatal(err)
				}
				v[k] = f
			}
			out = append(out, pdfImageBox{page: i + 1, x: v[0], y: v[1], w: v[2], h: v[3], right: v[0] + v[2], bottom: v[1]})
		}
	}
	return out
}

// A wide diagram stays inside the right margin at the top level, in a quote and
// in a quote inside a list, and in a quote starts right of the quote's bar.
func TestKeyedDiagramFitsItsContainer(t *testing.T) {
	needKey(t)
	wide := func(src string) Diagram { return Diagram{Source: src, PNG: diagramPNG(1600, 800)} }
	d := &ExportDoc{Meta: richDoc("approved").Meta, Blocks: []Block{
		para(txt("Top")), wide("a"),
		Quote{Blocks: []Block{para(txt("quoted")), wide("b")}},
		List{Items: []ListItem{{Blocks: []Block{para(txt("item")), Quote{Blocks: []Block{wide("c")}}}}}},
	}}
	b, err := Render("pdf", d)
	if err != nil {
		t.Fatal(err)
	}
	boxes := parsePDF(t, b).imageBoxes(t)
	if len(boxes) != 3 {
		t.Fatalf("images = %d, want 3", len(boxes))
	}
	const left, pageW = pageMarginMM * 72 / 25.4, 595.2756
	bodyRight := pageW - left
	// The quote bar is 3 pt wide at the container's left edge: the page margin,
	// plus the list's indent in the third case.
	barRight := []float64{0, left + 3, left + indentMM*72/25.4 + 3}
	for i, bx := range boxes {
		if bx.right > bodyRight+0.1 {
			t.Errorf("image %d: right edge %.2f is past the body's %.2f", i, bx.right, bodyRight)
		}
		if bx.x < left-0.1 {
			t.Errorf("image %d: left edge %.2f is left of the margin", i, bx.x)
		}
		if i > 0 && bx.x < barRight[i]-0.01 {
			t.Errorf("image %d: left edge %.2f covers the quote bar (ends at %.2f)", i, bx.x, barRight[i])
		}
	}
}

// A picture clamped to the page height, as the first body block, is drawn on the
// first body page: it must not push itself to the next one and leave a blank.
func TestKeyedTallDiagramFirstOnItsPage(t *testing.T) {
	needKey(t)
	d := &ExportDoc{Meta: richDoc("approved").Meta, Blocks: []Block{Diagram{Source: "tall", PNG: diagramPNG(400, 4000)}, para(txt("After"))}}
	b, err := Render("pdf", d)
	if err != nil {
		t.Fatal(err)
	}
	p := parsePDF(t, b)
	boxes := p.imageBoxes(t)
	if len(boxes) != 1 {
		t.Fatalf("images = %d, want 1", len(boxes))
	}
	rev := 0 // the page of the revision table: the body starts on the next one
	for i, pg := range p.pages {
		if strings.Contains(pg, "Revision history") {
			rev = i + 1
		}
	}
	if rev == 0 || boxes[0].page != rev+1 {
		t.Errorf("the picture is on page %d, want %d (the first body page)", boxes[0].page, rev+1)
	}
}

// A page-tall picture in a quote inside a quote still fits a fresh page: the
// outer quote's margin is part of the row.
func TestKeyedTallDiagramInNestedQuote(t *testing.T) {
	needKey(t)
	tall := Diagram{Source: "tall", PNG: diagramPNG(400, 4000)}
	for name, blocks := range map[string][]Block{
		"one quote":  {Quote{Blocks: []Block{tall}}},
		"two quotes": {Quote{Blocks: []Block{Quote{Blocks: []Block{tall}}}}},
		"three":      {Quote{Blocks: []Block{Quote{Blocks: []Block{Quote{Blocks: []Block{tall}}}}}}},
	} {
		d := &ExportDoc{Meta: richDoc("approved").Meta, Blocks: append(blocks, para(txt("After")))}
		b, err := Render("pdf", d)
		if err != nil {
			t.Fatal(err)
		}
		p := parsePDF(t, b)
		boxes := p.imageBoxes(t)
		rev := 0
		for i, pg := range p.pages {
			if strings.Contains(pg, "Revision history") {
				rev = i + 1
			}
		}
		if len(boxes) != 1 || rev == 0 || boxes[0].page != rev+1 {
			t.Errorf("%s: images %d, on page %v, want the first body page %d", name, len(boxes), boxes, rev+1)
		}
	}
}
