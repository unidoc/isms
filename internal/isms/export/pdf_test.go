package export

import (
	"errors"
	"strings"
	"testing"

	"github.com/unidoc/unipdf/v5/creator"
)

func TestLinkAllowed(t *testing.T) {
	cases := []struct {
		href string
		want bool
	}{
		{"https://example.com/a?b=1", true},
		{"http://example.com", true},
		{"HTTPS://EXAMPLE.COM", true},
		{"mailto:a@example.com", true},
		{"  https://example.com ", true},
		{"javascript:alert(1)", false},
		{"JavaScript:alert(1)", false},
		{"file:///etc/passwd", false},
		{"data:text/html,x", false},
		{"/risks/RISK-12", false},
		{"../a/b.md#c", false},
		{"#frag", false},
		{"", false},
		{"https://", false},
		{"https:///path", false},
		{"ftp://example.com", false},
		{"//example.com/x", false},
		{"https://exa mple.com", false},
		{"https://example.com/\nx", false},
		{"mailto:", false},
	}
	for _, c := range cases {
		if got := linkAllowed(c.href); got != c.want {
			t.Errorf("linkAllowed(%q) = %v, want %v", c.href, got, c.want)
		}
	}
}

func TestHeaderAndFooterParts(t *testing.T) {
	d := richDoc("draft")
	l, c, r, draft := headerParts(d)
	if l != "Acme Corp" || c != "CONFIDENTIAL" || r != "iso27001-4-1 v1.1" || draft != "DRAFT - not approved" {
		t.Errorf("draft header = %q %q %q %q", l, c, r, draft)
	}
	d = richDoc("approved")
	d.VersionLabel = ""
	d.Meta.Classification = ""
	l, c, r, draft = headerParts(d)
	if c != "" || r != "iso27001-4-1" || draft != "" {
		t.Errorf("approved header = %q %q %q %q", l, c, r, draft)
	}
	fl, fr := footerParts(d, 1, 7)
	if fl != "Generated 2026-11-18" || fr != "Page 1 of 7" {
		t.Errorf("footer = %q %q", fl, fr)
	}
}

func TestBrandColorValidation(t *testing.T) {
	for s, want := range map[string]bool{"#0a5fb4": true, "#FFFFFF": true, "0a5fb4": false, "#0a5fb": false, "#gggggg": false, "": false, "red": false} {
		if validHexColor(s) != want {
			t.Errorf("validHexColor(%q) != %v", s, want)
		}
	}
}

func TestColumnWidthsSumToOne(t *testing.T) {
	tb := richDoc("draft").Blocks[len(richDoc("draft").Blocks)-2].(Table)
	var sum float64
	for _, w := range columnWidths(tb, 3) {
		sum += w
	}
	if sum < 0.999 || sum > 1.001 {
		t.Errorf("sum = %v", sum)
	}
}

// ---- layout without a licence: Finalize needs none, only Write does ---------

func buildWith(t *testing.T, fontDir string, d *ExportDoc) *pdfRender {
	t.Helper()
	t.Setenv(envExportFontDir, fontDir)
	r, err := buildPDF(d)
	if err != nil {
		t.Fatalf("buildPDF: %v", err)
	}
	return r
}

func TestLayoutRichDocStandardFontsHasNoEncodingErrors(t *testing.T) {
	for _, status := range []string{"draft", "approved"} {
		r := buildWith(t, "", richDoc(status)) // Polish and Japanese included
		if len(r.c.Errors) > 0 {
			t.Errorf("%s: %d layout errors, first: %v", status, len(r.c.Errors), r.c.Errors[0])
		}
		if !r.f.regular.std {
			t.Error("expected the standard fonts")
		}
	}
}

func TestLayoutRichDocEmbeddedFonts(t *testing.T) {
	r := buildWith(t, goFontDir(t), richDoc("draft"))
	if len(r.c.Errors) > 0 {
		t.Errorf("%d layout errors, first: %v", len(r.c.Errors), r.c.Errors[0])
	}
	if !r.f.embedded {
		t.Error("expected embedded fonts")
	}
}

func TestLayoutEdgeCases(t *testing.T) {
	d := &ExportDoc{} // empty everything
	if r := buildWith(t, "", d); len(r.c.Errors) > 0 {
		t.Errorf("empty doc: %v", r.c.Errors[0])
	}
	d = &ExportDoc{Meta: richDoc("approved").Meta, Blocks: []Block{
		Table{}, // no header, no rows
		Table{Header: []Cell{{}}, Rows: [][]Cell{{}, {{}, {}}}}, // ragged
		List{}, CodeBlock{}, Quote{}, Paragraph{}, Heading{Level: 9},
		Quote{Blocks: []Block{Quote{Blocks: []Block{para(txt("nested"))}}}},
	}}
	if _, err := buildPDF(d); err != nil {
		t.Errorf("edge cases: %v", err)
	}
	if _, err := buildPDF(&ExportDoc{Org: OrgInfo{LogoPNG: []byte("not a png"), BrandColor: "bogus"}}); err != nil {
		t.Errorf("bad logo and colour must not fail the export: %v", err)
	}
}

// ---- licence mapping --------------------------------------------------------

func TestIsPDFLicenseErr(t *testing.T) {
	if !isPDFLicenseErr(errors.New("unipdf license code required")) {
		t.Error("the pinned vendor message is not recognised")
	}
	if isPDFLicenseErr(errors.New("some other failure")) || isPDFLicenseErr(nil) {
		t.Error("false positive")
	}
	if !errors.Is(mapPDFErr(errors.New("unipdf license code required")), ErrUnlicensed) {
		t.Error("not wrapped as ErrUnlicensed")
	}
}

// The real library, with no licence: Render must say ErrUnlicensed, and the
// message the vendor really sends must still be the one we match. Licence state
// is process-global, so this skips when a key is active.
func TestRenderUnlicensedPDF(t *testing.T) {
	if pdfLicensed() {
		t.Skip("UniPDF is licensed in this process")
	}
	if _, err := Render("pdf", richDoc("draft")); !errors.Is(err, ErrUnlicensed) {
		t.Fatalf("Render = %v, want ErrUnlicensed", err)
	}
	// Pin the vendor's own message against the real Write.
	c := creator.New()
	p := c.NewStyledParagraph()
	p.Append("x")
	_ = c.Draw(p)
	var sb strings.Builder
	err := c.Write(&sb)
	if err == nil || !isPDFLicenseErr(err) {
		t.Fatalf("vendor Write error %v is not recognised as a licence error", err)
	}
	if sb.Len() != 0 {
		t.Errorf("unlicensed Write produced %d bytes", sb.Len())
	}
}

// The draft header line is on every page after the cover for a draft and on none
// for an approved document. Header callbacks run in Finalize, so this needs no
// licence. (The watermark is added to the writer, see pdf_watermark_test.go.)
func TestDraftHeaderLineOnEveryPage(t *testing.T) {
	dr := buildWith(t, "", richDoc("draft"))
	if dr.pages < 3 {
		t.Fatalf("pages = %d, want a multi-page document", dr.pages)
	}
	if dr.draftLines != dr.pages-1 {
		t.Errorf("draft header line on %d pages, want %d (every page after the cover)", dr.draftLines, dr.pages-1)
	}
	ap := buildWith(t, "", richDoc("approved"))
	if ap.draftLines != 0 {
		t.Errorf("an approved export has %d draft lines", ap.draftLines)
	}
	for _, status := range []string{"retired", "in_review", ""} {
		if r := buildWith(t, "", richDoc(status)); r.draftLines == 0 {
			t.Errorf("status %q is not approved and must be marked draft", status)
		}
	}
}

// An editor table (HTML in the markdown) is drawn as a table of its own size,
// not printed as markup. The extracted text is checked in the keyed test.
func TestLayoutHTMLTable(t *testing.T) {
	bs, err := Parse([]byte(tiptapTable))
	if err != nil {
		t.Fatal(err)
	}
	d := &ExportDoc{Meta: richDoc("approved").Meta, Blocks: bs}
	r := buildWith(t, "", d)
	if len(r.c.Errors) > 0 {
		t.Errorf("layout errors, first: %v", r.c.Errors[0])
	}
	vs := r.blocks(d.Blocks, ctx{})
	if len(vs) != 1 {
		t.Fatalf("drawables = %d, want 1 table", len(vs))
	}
	tb, ok := vs[0].(*creator.Table)
	if !ok {
		t.Fatalf("drawable is %T, want a table", vs[0])
	}
	if tb.Cols() != 3 || tb.Rows() != 2 || !tb.HasHeader() {
		t.Errorf("table is %d cols x %d rows, header %v; want 3 x 2 with a header", tb.Cols(), tb.Rows(), tb.HasHeader())
	}
	// A table with no header row keeps all its columns.
	nb, _ := Parse([]byte(tbl("<tr><td>a</td><td>b</td></tr><tr><td>c</td><td>d</td><td>e</td></tr>")))
	nr := buildWith(t, "", &ExportDoc{Blocks: nb})
	if nt := nr.blocks(nb, ctx{})[0].(*creator.Table); nt.Cols() != 3 || nt.HasHeader() {
		t.Errorf("headerless table: %d cols, header %v", nt.Cols(), nt.HasHeader())
	}
}

// ---- spanned cells and block cells ------------------------------------------

// htmlTableDrawable parses an HTML table and returns its drawn table.
func htmlTableDrawable(t *testing.T, html string) *creator.Table {
	t.Helper()
	bs, err := Parse([]byte(html))
	if err != nil {
		t.Fatal(err)
	}
	r := buildWith(t, "", &ExportDoc{Meta: richDoc("approved").Meta, Blocks: bs})
	vs := r.blocks(bs, ctx{})
	if len(vs) != 1 {
		t.Fatalf("drawables = %d, want 1 table", len(vs))
	}
	tb, ok := vs[0].(*creator.Table)
	if !ok {
		t.Fatalf("drawable is %T, want a table", vs[0])
	}
	if len(r.c.Errors) > 0 {
		t.Errorf("layout errors, first: %v", r.c.Errors[0])
	}
	return tb
}

// cellAt finds the drawn cell at (row, col), zero-based (the library counts from 1).
func cellAt(tb *creator.Table, row, col int) *creator.TableCell {
	for _, c := range tb.GetCells() {
		if r, k := c.GetPosition(); r == row+1 && k == col+1 {
			return c
		}
	}
	return nil
}

const spanFixture = `<table><tbody>` +
	`<tr><th>A</th><th>B</th><th>C</th></tr>` +
	`<tr><td><p>one</p><p>two</p><ul><li>x</li><li>y</li></ul></td><td>b1</td><td>c1</td></tr>` +
	`<tr><td colspan="2">wide</td><td rowspan="2">tall</td></tr>` +
	`<tr><td>l3</td><td>m3</td></tr>` +
	`</tbody></table>`

func TestLayoutSpannedAndBlockCells(t *testing.T) {
	tb := htmlTableDrawable(t, spanFixture)
	if tb.Cols() != 3 {
		t.Errorf("cols = %d", tb.Cols())
	}
	// 3 header + 3 + 2 (wide, tall) + 2 = 10 drawn cells: covered slots are skipped.
	if n := len(tb.GetCells()); n != 10 {
		t.Errorf("drawn cells = %d, want 10", n)
	}
	wide := cellAt(tb, 2, 0)
	if wide == nil || wide.GetColspan() != 2 || wide.GetRowspan() != 1 {
		t.Errorf("wide cell is not 2x1 (found: %v)", wide != nil)
	}
	tall := cellAt(tb, 2, 2)
	if tall == nil || tall.GetRowspan() != 2 || tall.GetColspan() != 1 {
		t.Errorf("tall cell is not 1x2 (found: %v)", tall != nil)
	}
	if c := cellAt(tb, 3, 0); c == nil {
		t.Error("the row below the wide cell has no cell at column 0")
	}
	if c := cellAt(tb, 3, 1); c == nil {
		t.Error("the row below the wide cell has no cell at column 1")
	}
	if cellAt(tb, 3, 2) != nil {
		t.Error("the slot under the rowspan cell is drawn")
	}
	multi := cellAt(tb, 1, 0)
	if multi == nil {
		t.Fatal("no multi-block cell")
	}
	if _, ok := multi.GetContent().(*creator.Division); !ok {
		t.Errorf("a multi-block cell holds %T, want a Division", multi.GetContent())
	}
	if _, ok := cellAt(tb, 1, 1).GetContent().(*creator.StyledParagraph); !ok {
		t.Errorf("a one-paragraph cell holds %T, want a StyledParagraph", cellAt(tb, 1, 1).GetContent())
	}
}

func TestLayoutHeaderCellNeverSpansRows(t *testing.T) {
	tb := htmlTableDrawable(t, `<table><tbody><tr><th rowspan="2">H</th><th>I</th></tr><tr><td>a</td><td>b</td></tr></tbody></table>`)
	for _, c := range tb.GetCells() {
		if c.GetRowspan() != 1 {
			r, k := c.GetPosition()
			t.Errorf("cell (%d,%d) rowspan = %d, want 1", r-1, k-1, c.GetRowspan())
		}
	}
	// 3 columns: H, I and the padding in the header; the body row has its own
	// empty cell under H.
	if n := len(tb.GetCells()); n != 6 {
		t.Errorf("drawn cells = %d, want 6", n)
	}
	if cellAt(tb, 1, 0) == nil {
		t.Error("no drawn cell under the header cell")
	}
	if tb.Rows() != 2 {
		t.Errorf("rows = %d", tb.Rows())
	}
}

func TestLayoutEmptyCellIsDrawn(t *testing.T) {
	tb := htmlTableDrawable(t, `<table><tbody><tr><td><p></p></td><td>x</td></tr><tr><td>y</td><td></td></tr></tbody></table>`)
	if n := len(tb.GetCells()); n != 4 {
		t.Errorf("drawn cells = %d, want 4 (empty cells included)", n)
	}
}

func TestColumnWidthsWithSpans(t *testing.T) {
	long := Cell{Inlines: []Inline{Text{Text: strings.Repeat("x", 40)}}}
	long.ColSpan = 2
	tb := Table{Cols: 3, Rows: [][]Cell{{long, {}, {Inlines: []Inline{Text{Text: "s"}}}}}}
	w := columnWidths(tb, 3)
	var sum float64
	for _, v := range w {
		sum += v
	}
	if sum < 0.999 || sum > 1.001 {
		t.Errorf("sum = %v", sum)
	}
	if w[0] != w[1] {
		t.Errorf("a spanned cell's text is charged to one column: %v", w)
	}
	if w[0] > 0.55 || w[0] < w[2] {
		t.Errorf("widths = %v", w)
	}
	// Pipe tables have no spans: 10 and 20 characters give 1/3 and 2/3.
	bs, _ := Parse([]byte("| aaaaaaaaaa | b |\n|--|--|\n| c | dddddddddddddddddddd |"))
	pw := columnWidths(bs[0].(Table), 2)
	if d := pw[0] - 1.0/3; d > 0.001 || d < -0.001 {
		t.Errorf("pipe widths = %v, want 1/3 and 2/3", pw)
	}
}

// No two drawn cells cover the same slot, even when a colspan meets a rowspan.
func TestLayoutOverlappingSpansDoNotOverlap(t *testing.T) {
	for _, html := range []string{
		`<table><tbody><tr><td>a</td><td rowspan="2">b</td></tr><tr><td colspan="2">c</td></tr><tr><td>d</td><td>e</td></tr></tbody></table>`,
		`<table><tbody><tr><td>a</td><td>b</td><td rowspan="2">r</td></tr><tr><td colspan="3">c</td></tr></tbody></table>`,
	} {
		tb := htmlTableDrawable(t, html)
		seen := map[[2]int]bool{}
		for _, c := range tb.GetCells() {
			r, k := c.GetPosition()
			for rr := r; rr < r+c.GetRowspan(); rr++ {
				for kk := k; kk < k+c.GetColspan(); kk++ {
					if seen[[2]int{rr, kk}] {
						t.Errorf("%s: slot (%d,%d) is covered twice", html, rr, kk)
					}
					seen[[2]int{rr, kk}] = true
				}
			}
		}
	}
}

// A list or quote in a cell too narrow for it never gets a negative or oversized
// column fraction, and the cell falls back to a wrapping paragraph.
func TestLayoutNarrowCellsNeverOverflow(t *testing.T) {
	r := buildWith(t, "", &ExportDoc{})
	list := List{Items: []ListItem{{Blocks: []Block{para(txt("Alpha beta gamma delta"))}}}}
	quote := Quote{Blocks: []Block{para(txt("quoted text"))}}
	for _, w := range []float64{5, 12.95, 40} {
		for _, v := range r.blocks([]Block{list, quote}, ctx{width: w, size: 9.5}) {
			tb, ok := v.(*creator.Table)
			if !ok {
				continue
			}
			var sum float64
			for _, f := range tb.GetColumnWidths() {
				if f <= 0 || f >= 1 {
					t.Errorf("width %.1f: column fraction %v outside (0,1)", w, f)
				}
				sum += f
			}
			if sum < 0.999 || sum > 1.001 {
				t.Errorf("width %.1f: fractions sum to %v", w, sum)
			}
		}
	}
	// 12 columns: the list cell is about 13 pt wide, so it is drawn as a paragraph.
	var sb strings.Builder
	sb.WriteString(`<table><tbody><tr><td><ul><li>Alpha beta gamma delta</li></ul></td>`)
	for i := 0; i < 11; i++ {
		sb.WriteString(`<td>word word word word word word word word word word word word</td>`)
	}
	sb.WriteString(`</tr></tbody></table>`)
	tb := htmlTableDrawable(t, sb.String())
	if _, ok := cellAt(tb, 0, 0).GetContent().(*creator.StyledParagraph); !ok {
		t.Errorf("a narrow list cell holds %T, want a wrapping StyledParagraph", cellAt(tb, 0, 0).GetContent())
	}
	// A roomy cell keeps its blocks.
	wide := htmlTableDrawable(t, `<table><tbody><tr><td><ul><li>a</li></ul></td><td>b</td></tr></tbody></table>`)
	if _, ok := cellAt(wide, 0, 0).GetContent().(*creator.Division); !ok {
		t.Errorf("a roomy list cell holds %T, want a Division", cellAt(wide, 0, 0).GetContent())
	}
}
