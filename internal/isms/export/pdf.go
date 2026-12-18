package export

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/png"
	"log"
	"net/url"
	"strings"
	"unicode"

	pdflic "github.com/unidoc/unipdf/v5/common/license"
	"github.com/unidoc/unipdf/v5/core"
	"github.com/unidoc/unipdf/v5/creator"
	"github.com/unidoc/unipdf/v5/model"
)

// The PDF renderer: a walk over the ExportDoc blocks, one function per block
// kind. Layout is in points; creator.PPMM converts millimetres.
//
// The renderer never fetches or reads an image's src: an inline image prints as
// "[image: alt]". Only the organisation logo (already bytes in the ExportDoc) is
// embedded.

const (
	pageMarginMM = 20.0
	baseSize     = 10.5
	lineSpacing  = 1.35
	indentMM     = 6.0
	paraGap      = 6.0 // points after a paragraph
)

var (
	colText   = creator.ColorRGBFromHex("#222222")
	colGrey   = creator.ColorRGBFromHex("#666666")
	colLight  = creator.ColorRGBFromHex("#f1f1f1")
	colBorder = creator.ColorRGBFromHex("#bbbbbb")
	colHead   = creator.ColorRGBFromHex("#e6e6e6")
	colLink   = creator.ColorRGBFromHex("#1a56c4")
	colDraft  = creator.ColorRGBFromHex("#b42318")
)

// renderPDF renders d to PDF bytes. Errors from the vendor library that mean
// "not licensed" are wrapped as ErrUnlicensed.
func renderPDF(d *ExportDoc) ([]byte, Report, error) {
	if !pdfLicensed() {
		return nil, Report{}, fmt.Errorf("%w: unipdf is not licensed", ErrUnlicensed)
	}
	r, err := buildPDF(d)
	if err != nil {
		return nil, Report{}, err
	}
	var buf bytes.Buffer
	if err := r.c.Write(&buf); err != nil {
		return nil, Report{}, mapPDFErr(err)
	}
	if buf.Len() == 0 {
		return nil, Report{}, errors.New("export: the PDF library produced no output")
	}
	return buf.Bytes(), r.report(), nil
}

// report is what the render could not reproduce faithfully.
func (r *pdfRender) report() Report {
	return Report{Unprintable: r.f.miss.count(), DiagramsNotDrawn: len(r.notDrawn)}
}

func pdfLicensed() bool {
	k := pdflic.GetLicenseKey()
	return k != nil && k.Tier != pdflic.LicenseTierUnlicensed
}

// mapPDFErr wraps the vendor's "not licensed" failures as ErrUnlicensed. The
// vendor has no exported sentinel, so the messages are matched; a CI test pins
// the unlicensed one against the real library.
func mapPDFErr(err error) error {
	if isPDFLicenseErr(err) {
		return fmt.Errorf("%w: %v", ErrUnlicensed, err)
	}
	return err
}

func isPDFLicenseErr(err error) bool {
	if err == nil {
		return false
	}
	m := strings.ToLower(err.Error())
	for _, s := range []string{"unipdf license code required", "license code required", "unlicensed", "credits"} {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}

// pdfRender holds one render's state.
type pdfRender struct {
	d     *ExportDoc
	c     *creator.Creator
	f     *pdfFonts
	brand creator.Color
	w     float64 // content width in points

	// Counters for tests: pages given a running header, and pages given the draft
	// header line; diagram pictures made since the last drawable was drawn, and
	// the most there were when one was drawn.
	pages, draftLines     int
	pictures, maxPictures int
	made                  int // diagram pictures made, in all
	cachedPx, maxCachedPx int // pixels of the pictures held for repeats, now and at most

	// Diagram pictures. uses counts the occurrences of each diagram with a
	// picture that are still to come; cache holds the pictures made for a diagram
	// that occurs again, until its last occurrence; madePx is the pixels of the
	// pictures made so far, against the budget; notDrawn is the diagrams with a
	// picture that printed the placeholder.
	uses     map[string]int
	cache    map[string]*pdfPicture
	madePx   int
	notDrawn map[string]bool
}

// pdfPicture is a picture made for a diagram, with its size in pixels: the
// creator's own width and height are in points once a size is set.
type pdfPicture struct {
	img      *creator.Image
	pxW, pxH int
}

// The pixels of the pictures one PDF render makes in all, past which a diagram
// prints the placeholder: 20 pictures that fill a page, roughly half a second
// each. And the pixels it holds for the later repeats of a diagram: 4 such
// pictures.
var (
	pdfDiagramMadeBudgetPx  = 20 * diagramBoxArea()
	pdfDiagramCacheBudgetPx = 4 * diagramBoxArea()
)

func diagramBoxArea() int {
	w, h := DiagramBoxPx()
	return w * h
}

// buildPDF lays the document out and finalises it. It needs no licence; Write
// is what the vendor library gates.
func buildPDF(d *ExportDoc) (*pdfRender, error) {
	f := fontsForRender()
	c := creator.New()
	c.SetPageSize(creator.PageSizeA4)
	m := pageMarginMM * creator.PPMM
	c.SetPageMargins(m, m, m, m)
	c.SetDefaultFont(f.regular.font, f.bold.font)
	if f.embedded {
		for _, fc := range []face{f.regular, f.bold, f.italic, f.boldItalic, f.mono} {
			c.EnableFontSubsetting(fc.font)
		}
	}
	c.SetLanguage("en")
	c.SetPdfWriterAccessFunc(func(w *model.PdfWriter) error {
		if err := setDocInfo(w, d); err != nil {
			return err
		}
		return nil
	})

	if d.Draft() {
		// Behind the content of every page, cover included, in this same pass.
		c.SetOptimizer(&watermarkOptimizer{pageW: c.Width(), pageH: c.Height(), next: c.GetOptimizer()})
	}
	r := &pdfRender{d: d, c: c, f: f, brand: brandColor(d.Org.BrandColor), w: c.Width() - 2*m,
		uses: diagramUses(d.Blocks), cache: map[string]*pdfPicture{}, notDrawn: map[string]bool{}}
	r.hooks()
	r.cover()
	r.revisions()
	// Each drawable is drawn as soon as it is made, so at most one diagram
	// picture is held at a time (see eachBlock).
	if err := r.eachBlock(d.Blocks, ctx{}, func(v creator.VectorDrawable) error {
		r.maxPictures = max(r.maxPictures, r.pictures)
		if err := c.Draw(v); err != nil {
			return fmt.Errorf("export: drawing: %w", err)
		}
		r.pictures = 0
		return nil
	}); err != nil {
		return nil, err
	}
	if err := c.Finalize(); err != nil {
		return nil, fmt.Errorf("export: layout: %w", err)
	}
	if len(c.Errors) > 0 {
		// Text is cleaned for the font before drawing, so this is unexpected;
		// log it but still produce the document.
		log.Printf("export: %d layout warnings, first: %v", len(c.Errors), c.Errors[0])
	}
	return r, nil
}

func setDocInfo(w *model.PdfWriter, d *ExportDoc) error {
	info := &model.PdfInfo{
		Title:   core.MakeString(d.Meta.Title),
		Subject: core.MakeString(d.Meta.DocumentID),
		Creator: core.MakeString("isms"),
	}
	if !d.GeneratedAt.IsZero() {
		if pd, err := model.NewPdfDateFromTime(d.GeneratedAt.UTC()); err == nil {
			info.CreationDate = &pd
		}
	}
	w.SetDocInfo(info)
	return nil
}

// brandColor returns the accent colour: a valid #rrggbb, else dark grey.
func brandColor(s string) creator.Color {
	if validHexColor(s) {
		return creator.ColorRGBFromHex(s)
	}
	return creator.ColorRGBFromHex("#333333")
}

func validHexColor(s string) bool {
	if len(s) != 7 || s[0] != '#' {
		return false
	}
	for _, r := range s[1:] {
		if !unicode.Is(unicode.ASCII_Hex_Digit, r) {
			return false
		}
	}
	return true
}

// linkAllowed says which hrefs become clickable annotations: absolute http and
// https URLs with a host, and mailto. Everything else (relative or internal
// paths, fragments, javascript:, file:, data:, ...) is printed as plain text.
func linkAllowed(href string) bool {
	href = strings.TrimSpace(href)
	if href == "" || strings.ContainsAny(href, "\x00\r\n\t ") {
		return false
	}
	u, err := url.Parse(href)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return u.Host != ""
	case "mailto":
		return u.Opaque != "" || u.Path != ""
	}
	return false
}

// headerParts is the text of the running header of every page after the cover.
func headerParts(d *ExportDoc) (left, centre, right, draft string) {
	left = d.Org.Name
	right = d.Meta.DocumentID
	if d.VersionLabel != "" {
		right += " v" + d.VersionLabel
	}
	centre = strings.ToUpper(d.Meta.Classification)
	if d.Draft() {
		draft = "DRAFT - not approved"
	}
	return
}

// footerParts is the text of the running footer; page is 1-based after the cover.
func footerParts(d *ExportDoc, page, pages int) (left, right string) {
	return "Generated " + d.GeneratedAt.UTC().Format("2006-01-02"), fmt.Sprintf("Page %d of %d", page, pages)
}

// ---- header, footer, watermark -------------------------------------------

func (r *pdfRender) hooks() {
	m := pageMarginMM * creator.PPMM
	r.c.DrawHeader(func(b *creator.Block, a creator.HeaderFunctionArgs) {
		r.pages++
		if a.PageNum <= 1 {
			return // the cover has no running header
		}
		left, centre, right, draft := headerParts(r.d)
		y := m/2 - 6
		r.hfText(b, left, m, y, r.w, creator.TextAlignmentLeft, colGrey, false)
		r.hfText(b, centre, m, y, r.w, creator.TextAlignmentCenter, colGrey, true)
		r.hfText(b, right, m, y, r.w, creator.TextAlignmentRight, colGrey, false)
		if draft != "" {
			r.draftLines++
			r.hfText(b, draft, m, y+10, r.w, creator.TextAlignmentCenter, colDraft, true)
		}
	})
	r.c.DrawFooter(func(b *creator.Block, a creator.FooterFunctionArgs) {
		if a.PageNum <= 1 {
			return
		}
		left, right := footerParts(r.d, a.PageNum-1, a.TotalPages-1)
		y := m / 2
		r.hfText(b, left, m, y, r.w, creator.TextAlignmentLeft, colGrey, false)
		r.hfText(b, right, m, y, r.w, creator.TextAlignmentRight, colGrey, false)
	})
}

func (r *pdfRender) hfText(b *creator.Block, text string, x, y, width float64, align creator.TextAlignment, col creator.Color, bold bool) {
	if text == "" {
		return
	}
	p := r.c.NewStyledParagraph()
	fc := r.f.regular
	if bold {
		fc = r.f.bold
	}
	ch := p.Append(fc.clean(text))
	ch.Style.Font, ch.Style.FontSize, ch.Style.Color = fc.font, 8, col
	p.SetWidth(width)
	p.SetTextAlignment(align)
	p.SetPos(x, y)
	if err := b.Draw(p); err != nil {
		log.Printf("export: header/footer: %v", err)
	}
}

// ---- cover and revision history -------------------------------------------

func (r *pdfRender) para() *creator.StyledParagraph {
	p := r.c.NewStyledParagraph()
	p.SetLineHeight(lineSpacing)
	return p
}

// text appends one styled run to p.
func (r *pdfRender) text(p *creator.StyledParagraph, fc face, s string, size float64, col creator.Color) *creator.TextChunk {
	ch := p.Append(fc.clean(s))
	ch.Style.Font, ch.Style.FontSize, ch.Style.Color = fc.font, size, col
	return ch
}

func (r *pdfRender) draw(v creator.Drawable) {
	if err := r.c.Draw(v); err != nil {
		log.Printf("export: cover: %v", err)
	}
}

func (r *pdfRender) cover() {
	d := r.d
	if len(d.Org.LogoPNG) > 0 {
		if img, err := r.c.NewImageFromData(d.Org.LogoPNG); err == nil && img.Height() > 0 {
			maxH := 40 * creator.PPMM
			if img.Height() > maxH {
				img.ScaleToHeight(maxH)
			}
			img.SetMargins(0, 0, 0, 14)
			r.draw(img)
		}
	}
	if d.Org.Name != "" {
		p := r.para()
		r.text(p, r.f.bold, d.Org.Name, 12, colGrey)
		p.SetMargins(0, 0, 30, 6)
		r.draw(p)
	}
	t := r.para()
	title := d.Meta.Title
	if title == "" {
		title = d.Meta.DocumentID
	}
	r.text(t, r.f.bold, title, 26, r.brand)
	t.SetLineHeight(1.2)
	t.SetMargins(0, 0, 6, 8)
	r.draw(t)
	r.draw(r.rule(r.brand, 2, 0, 12))
	if d.Draft() {
		p := r.para()
		r.text(p, r.f.bold, "DRAFT - not approved", 12, colDraft)
		p.SetMargins(0, 0, 0, 12)
		r.draw(p)
	}

	rows := [][2]string{
		{"Document ID", d.Meta.DocumentID},
		{"Version", orDash(d.VersionLabel)},
		{"Status", d.Meta.Status},
		{"Classification", d.Meta.Classification},
		{"Owner", d.Meta.Owner},
		{"Author", d.Meta.Author},
		{"Approved by", d.Meta.ApprovedBy},
		{"Approved date", d.Meta.ApprovedDate},
		{"Effective date", d.Meta.EffectiveDate},
		{"Next review", d.Meta.NextReview},
	}
	required := map[string]bool{"Document ID": true, "Version": true, "Status": true}
	tbl := r.c.NewTable(2)
	_ = tbl.SetColumnWidths(0.3, 0.7)
	for _, row := range rows {
		if row[1] == "" && !required[row[0]] {
			continue
		}
		r.cell(tbl, r.textPara(row[0], r.f.bold, 10, colText), creator.CellHorizontalAlignmentLeft, colHead, true)
		r.cell(tbl, r.textPara(orDash(row[1]), r.f.regular, 10, colText), creator.CellHorizontalAlignmentLeft, nil, true)
	}
	r.draw(tbl)

	g := r.para()
	r.text(g, r.f.regular, "Generated "+d.GeneratedAt.UTC().Format("2006-01-02 15:04")+" UTC", 9, colGrey)
	g.SetMargins(0, 0, 14, 0)
	r.draw(g)
	r.draw(r.c.NewPageBreak())
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func (r *pdfRender) textPara(s string, fc face, size float64, col creator.Color) *creator.StyledParagraph {
	p := r.para()
	r.text(p, fc, s, size, col)
	return p
}

// rule is a horizontal line: a one-cell table with a bottom border.
func (r *pdfRender) rule(col creator.Color, width, top, bottom float64) *creator.Table {
	t := r.c.NewTable(1)
	cell := t.NewCell()
	p := r.para()
	r.text(p, r.f.regular, " ", 1, colText)
	_ = cell.SetContent(p)
	cell.SetBorder(creator.CellBorderSideBottom, creator.CellBorderStyleSingle, width)
	cell.SetSideBorderColor(creator.CellBorderSideBottom, col)
	t.SetMargins(0, 0, top, bottom)
	return t
}

// cell adds a bordered table cell holding p.
func (r *pdfRender) cell(t *creator.Table, p *creator.StyledParagraph, h creator.CellHorizontalAlignment, bg creator.Color, border bool) {
	c := t.NewCell()
	p.SetMargins(3, 3, 2, 2)
	_ = c.SetContent(p)
	c.SetHorizontalAlignment(h)
	if bg != nil {
		c.SetBackgroundColor(bg)
	}
	if border {
		c.SetBorder(creator.CellBorderSideAll, creator.CellBorderStyleSingle, 0.5)
		c.SetBorderColor(colBorder)
	}
}

func (r *pdfRender) revisions() {
	rows := r.d.RevisionRows()
	if len(rows) == 0 {
		return
	}
	h := r.textPara("Revision history", r.f.bold, 16, colText)
	h.SetMargins(0, 0, 0, 8)
	r.draw(h)
	heads := []string{"Version", "Date", "Author", "Approved by", "Description"}
	t := r.c.NewTable(len(heads))
	_ = t.SetColumnWidths(0.1, 0.14, 0.17, 0.17, 0.42)
	for _, s := range heads {
		r.cell(t, r.textPara(s, r.f.bold, 9, colText), creator.CellHorizontalAlignmentLeft, colHead, true)
	}
	for _, ch := range rows {
		for _, s := range []string{ch.Version, ch.Date, ch.Author, ch.ApprovedBy, ch.Description} {
			r.cell(t, r.textPara(orDash(s), r.f.regular, 9, colText), creator.CellHorizontalAlignmentLeft, nil, true)
		}
	}
	_ = t.SetHeaderRows(1, 1)
	r.draw(t)
	r.draw(r.c.NewPageBreak())
}

// ---- body ------------------------------------------------------------------

// ctx is the position of a block in the tree.
type ctx struct {
	indent float64 // left indent in points
	inList bool    // inside a list item: only what a list can hold is drawn natively
	// Set inside a table cell, where blocks are drawn at the cell's size.
	width float64 // width in points the block sits in; 0 is the page width
	size  float64 // body text size; 0 is baseSize
	bold  bool    // body text is bold (a header cell)
	// inset is the width in points that quotes take from the right of the
	// container on the page (their bar and text margin), which indent does not
	// count: it is what a block of fixed size, a picture, must also leave.
	inset float64
	// inQuote is set inside a quote; vinset is the height in points that the
	// quotes around add below a block (each nested quote's bottom margin), which
	// a picture as tall as a page must leave too.
	inQuote bool
	vinset  float64
}

// avail is the width in points of the container the block sits in.
func (r *pdfRender) avail(cx ctx) float64 {
	if cx.width > 0 {
		return cx.width
	}
	return r.w
}

// body is the running inline style of body text at this position.
func (r *pdfRender) body(cx ctx) inl {
	s := inl{face: r.f.regular, size: baseSize, col: colText}
	if cx.size > 0 {
		s.size = cx.size
	}
	if cx.bold {
		s.face, s.bold = r.f.bold, true
	}
	return s
}

// margined is what every drawable of this renderer can do.
type margined interface {
	SetMargins(left, right, top, bottom float64)
}

// blocks converts blocks to drawables, in order, all at once: what a table
// cell needs. The page body uses eachBlock.
func (r *pdfRender) blocks(bs []Block, cx ctx) []creator.VectorDrawable {
	var out []creator.VectorDrawable
	_ = r.eachBlock(bs, cx, func(v creator.VectorDrawable) error {
		out = append(out, v)
		return nil
	})
	return out
}

// eachBlock converts blocks to drawables, in order, and hands each to emit as
// soon as it is made, also inside a list or a quote; it stops at emit's first
// error. The page body draws each drawable there and then, so a diagram's
// decoded picture (about 16 MB for one that fills a page) is gone before the
// next is decoded: building the whole document first held every picture at
// once, gigabytes for a document of large or repeated diagrams. A diagram is
// never in a table cell (cells hold inline text or HTML), which is drawn whole.
func (r *pdfRender) eachBlock(bs []Block, cx ctx, emit func(creator.VectorDrawable) error) error {
	for _, b := range bs {
		var err error
		switch b := b.(type) {
		case Heading:
			err = emit(r.heading(b, cx))
		case Paragraph:
			err = emit(r.paragraph(b, cx))
		case List:
			err = r.list(b, cx, emit)
		case CodeBlock:
			err = emit(r.codeBlock(b, cx))
		case Diagram:
			err = emit(r.diagram(b, cx))
		case Table:
			err = emit(r.table(b, cx))
		case Quote:
			err = r.quote(b, cx, emit)
		case Rule:
			err = emit(r.rule(colBorder, 0.7, 6, 8))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

var headingSizes = [...]float64{0, 20, 16, 13.5, 12, 11, 10.5}

func (r *pdfRender) heading(h Heading, cx ctx) *creator.StyledParagraph {
	lv := h.Level
	if lv < 1 || lv > 6 {
		lv = 6
	}
	p := r.para()
	p.SetLineHeight(1.2)
	r.inlines(p, h.Inlines, inl{face: r.f.bold, size: headingSizes[lv], col: colText, bold: true})
	p.SetMargins(cx.indent, 0, headingSizes[lv]*0.7, 4)
	return p
}

func (r *pdfRender) paragraph(pb Paragraph, cx ctx) *creator.StyledParagraph {
	p := r.para()
	r.inlines(p, pb.Inlines, r.body(cx))
	p.SetMargins(cx.indent, 0, 0, paraGap)
	return p
}

// inl is the running inline style.
type inl struct {
	face         face
	size         float64
	col          creator.Color
	bold, italic bool
	underline    bool
}

func (r *pdfRender) variant(s inl, code bool) face {
	switch {
	case code:
		return r.f.mono
	case s.bold && s.italic:
		return r.f.boldItalic
	case s.bold:
		return r.f.bold
	case s.italic:
		return r.f.italic
	}
	return r.f.regular
}

// inlines appends inline content to p. Strike-through has no vector API in the
// library, so struck text prints plain.
func (r *pdfRender) inlines(p *creator.StyledParagraph, ins []Inline, s inl) {
	for _, in := range ins {
		switch in := in.(type) {
		case Text:
			st := s
			st.bold = st.bold || in.Bold
			st.italic = st.italic || in.Italic
			fc := r.variant(st, in.Code)
			size := st.size
			if in.Code {
				size *= 0.92
			}
			ch := r.text(p, fc, in.Text, size, st.col)
			ch.Style.Underline = st.underline
		case Link:
			if linkAllowed(in.Href) {
				r.link(p, in, s)
				continue
			}
			r.inlines(p, in.Inlines, s)
		case LineBreak:
			if in.Hard {
				r.text(p, r.f.regular, "\n", s.size, s.col)
			} else {
				r.text(p, r.f.regular, " ", s.size, s.col)
			}
		case Image:
			alt := strings.TrimSpace(in.Alt)
			label := "[image]"
			if alt != "" {
				label = "[image: " + alt + "]"
			}
			r.text(p, r.f.italic, label, s.size, colGrey)
		}
	}
}

// link adds a clickable external link, blue and underlined.
func (r *pdfRender) link(p *creator.StyledParagraph, l Link, s inl) {
	label := plainText(l.Inlines)
	if strings.TrimSpace(label) == "" {
		label = l.Href
	}
	fc := r.variant(s, false)
	ch := p.AddExternalLink(fc.clean(label), strings.TrimSpace(l.Href))
	ch.Style.Font, ch.Style.FontSize, ch.Style.Color, ch.Style.Underline = fc.font, s.size, colLink, true
}

// plainText flattens inlines to their text.
func plainText(ins []Inline) string {
	var sb strings.Builder
	for _, in := range ins {
		switch in := in.(type) {
		case Text:
			sb.WriteString(in.Text)
		case Link:
			sb.WriteString(plainText(in.Inlines))
		case LineBreak:
			sb.WriteString(" ")
		case Image:
			sb.WriteString(in.Alt)
		}
	}
	return sb.String()
}

// listMarkerMM is the width of the marker column of a list item.
const listMarkerMM = 8.0

// list draws a list as one row per item: a marker cell and a text cell side by
// side, so the marker shares the text's baseline whatever the font. The rest of
// an item (further paragraphs, nested lists, code, tables, quotes) follows the
// row, indented one level; numbering continues across them.
func (r *pdfRender) list(l List, cx ctx, emit func(creator.VectorDrawable) error) error {
	n := l.Start
	if n == 0 && l.Ordered {
		n = 1
	}
	inner := cx
	inner.indent, inner.inList = cx.indent+indentMM*creator.PPMM, true
	for _, it := range l.Items {
		marker := "\u2022"
		if l.Ordered {
			marker = fmt.Sprintf("%d.", n)
			n++
		}
		switch it.Task {
		case TaskChecked:
			marker = "[x]"
		case TaskUnchecked:
			marker = "[ ]"
		}
		rest := it.Blocks
		first := r.para()
		if len(rest) > 0 {
			if p, ok := rest[0].(Paragraph); ok {
				r.inlines(first, p.Inlines, r.body(cx))
				rest = rest[1:]
			}
		}
		if len(first.GetChunks()) == 0 {
			r.text(first, r.f.regular, " ", r.body(cx).size, colText)
		}
		if err := emit(r.listRow(marker, first, cx)); err != nil {
			return err
		}
		if err := r.eachBlock(rest, inner, emit); err != nil {
			return err
		}
	}
	return nil
}

// listRow is one list item's first line: marker and text.
func (r *pdfRender) listRow(marker string, text *creator.StyledParagraph, cx ctx) *creator.Table {
	t := r.c.NewTable(2)
	frac := clampFrac(listMarkerMM * creator.PPMM / (r.avail(cx) - cx.indent))
	_ = t.SetColumnWidths(frac, 1-frac)
	t.SetMargins(cx.indent, 0, 0, 0)
	mp := r.textPara(marker, r.body(cx).face, r.body(cx).size, colText)
	mc := t.NewCell()
	mp.SetMargins(0, 0, 0, 2)
	mc.SetIndent(0)
	_ = mc.SetContent(mp)
	tc := t.NewCell()
	text.SetMargins(0, 0, 0, 2)
	tc.SetIndent(0)
	_ = tc.SetContent(text)
	return t
}

// codeBlock is mono text on a light grey background, one paragraph per line so
// whitespace is kept and the block can break across pages.
func (r *pdfRender) codeBlock(cb CodeBlock, cx ctx) *creator.Division {
	div := r.c.NewDivision()
	div.SetMargins(cx.indent, 0, 2, paraGap+2)
	div.SetPadding(5, 5, 4, 4)
	div.SetBackground(&creator.Background{FillColor: colLight, BorderColor: colBorder, BorderSize: 0.5})
	if lang := strings.TrimSpace(cb.Lang); lang != "" {
		p := r.para()
		r.text(p, r.f.mono, lang, 6.5, colGrey)
		_ = div.Add(p)
	}
	codeSize := 8.5
	if cx.size > 0 {
		codeSize = cx.size * 8.5 / baseSize
	}
	for _, line := range strings.Split(cb.Text, "\n") {
		p := r.c.NewStyledParagraph()
		p.SetLineHeight(1.25)
		line = r.f.mono.clean(line)
		// Leading blanks become non-breaking spaces (only where the font really
		// has one: the standard fonts do not) so indentation survives.
		nb := " "
		if !r.f.mono.std && r.f.mono.has('\u00a0') {
			nb = "\u00a0"
		}
		trimmed := strings.TrimLeft(line, " ")
		line = strings.Repeat(nb, len(line)-len(trimmed)) + trimmed
		if line == "" {
			line = nb
		}
		ch := p.Append(line)
		ch.Style.Font, ch.Style.FontSize, ch.Style.Color = r.f.mono.font, codeSize, colText
		_ = div.Add(p)
	}
	return div
}

// The space a diagram picture keeps above and below it, in points.
const (
	diagramMarginTop    = 2.0
	diagramMarginBottom = paraGap + 2
)

// diagram is the picture of a diagram, centred and scaled down to fit the
// container and a page. Without a picture, or with one that cannot be read, it
// is the placeholder: the source is never printed. A diagram that occurs again
// keeps its picture until its last occurrence, since making one is what costs
// the time. The pictures one render makes are capped: a diagram that would go
// past the cap is the placeholder as well.
func (r *pdfRender) diagram(d Diagram, cx ctx) creator.VectorDrawable {
	if len(d.PNG) == 0 {
		return r.diagramPlaceholder(cx)
	}
	hash := DiagramHash(d.Source)
	left := max(r.uses[hash]-1, 0)
	r.uses[hash] = left
	p := r.cache[hash]
	if p == nil {
		var ok bool
		if p, ok = r.makePicture(d.PNG); !ok {
			r.notDrawn[hash] = true
			return r.diagramPlaceholder(cx)
		}
		if px := p.pxW * p.pxH; left > 0 && r.cachedPx+px <= pdfDiagramCacheBudgetPx {
			r.cache[hash] = p
			r.cachedPx += px
			r.maxCachedPx = max(r.maxCachedPx, r.cachedPx)
		}
	}
	if left == 0 && r.cache[hash] != nil {
		delete(r.cache, hash)
		r.cachedPx -= p.pxW * p.pxH
	}
	// The picture must fit the container beside its margins, and the page body
	// with them: a block taller than a fresh page would only move to the next one.
	maxW := r.avail(cx) - cx.indent - cx.inset
	maxH := r.c.Height() - 2*pageMarginMM*creator.PPMM - diagramMarginTop - diagramMarginBottom - cx.vinset
	w, h := diagramSize(p.pxW, p.pxH, maxW, maxH)
	if w <= 0 || h <= 0 {
		log.Printf("export: diagram: empty picture")
		r.notDrawn[hash] = true
		return r.diagramPlaceholder(cx)
	}
	// Everything a placement sets is set again, for a picture made for an earlier
	// placement may have been given another size, margins and alignment (a quote
	// sets its own).
	p.img.SetWidth(w)
	p.img.SetHeight(h)
	p.img.SetHorizontalAlignment(creator.HorizontalAlignmentCenter)
	p.img.SetMargins(cx.indent, 0, diagramMarginTop, diagramMarginBottom)
	return p.img
}

// makePicture makes the picture of a diagram from its PNG, unless the pictures
// made so far plus this one would go past the budget. The size is read from the
// PNG header first, so a picture past the budget costs nothing.
func (r *pdfRender) makePicture(png []byte) (*pdfPicture, bool) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(png))
	if err != nil {
		log.Printf("export: diagram: %v", err)
		return nil, false
	}
	if cfg.Width*cfg.Height+r.madePx > pdfDiagramMadeBudgetPx {
		log.Printf("export: diagram: past the picture budget of one export")
		return nil, false
	}
	img, err := r.c.NewImageFromData(png)
	if err != nil {
		log.Printf("export: diagram: %v", err)
		return nil, false
	}
	p := &pdfPicture{img: img, pxW: int(img.Width()), pxH: int(img.Height())}
	r.madePx += p.pxW * p.pxH
	r.pictures++
	r.made++
	return p, true
}

// diagramPlaceholder is a box like a code block with DiagramPlaceholder in grey
// italics.
func (r *pdfRender) diagramPlaceholder(cx ctx) *creator.Division {
	div := r.c.NewDivision()
	div.SetMargins(cx.indent, 0, 2, paraGap+2)
	div.SetPadding(5, 5, 4, 4)
	div.SetBackground(&creator.Background{FillColor: colLight, BorderColor: colBorder, BorderSize: 0.5})
	p := r.para()
	r.text(p, r.f.italic, DiagramPlaceholder, baseSize, colGrey)
	_ = div.Add(p)
	return div
}

// table is a bordered table with a shaded bold header row that repeats on every
// page the table spans. A cell with a column or row span is one merged cell; a
// cell holding more than one paragraph (or a list, code, a quote) draws those
// blocks at the cell's width and size.
func (r *pdfRender) table(tb Table, cx ctx) *creator.Table {
	cols := tb.cols()
	t := r.c.NewTable(cols)
	widths := columnWidths(tb, cols)
	_ = t.SetColumnWidths(widths...)
	t.SetMargins(cx.indent, 0, 2, paraGap+2)
	al := func(i int) creator.CellHorizontalAlignment {
		if i < len(tb.Align) {
			switch tb.Align[i] {
			case AlignCenter:
				return creator.CellHorizontalAlignmentCenter
			case AlignRight:
				return creator.CellHorizontalAlignmentRight
			}
		}
		return creator.CellHorizontalAlignmentLeft
	}
	tableW := r.avail(cx) - cx.indent
	for ri, row := range tb.slots() {
		head := ri == 0 && len(tb.Header) > 0
		for i, sl := range row {
			// A covered slot is taken by a spanning cell; the table skips it when
			// the next cell is added, so nothing is added for it.
			if sl.Covered {
				continue
			}
			var bg creator.Color
			if head {
				bg = colHead
			}
			var c *creator.TableCell
			if sl.Cols > 1 || sl.Rows > 1 {
				c = t.MultiCell(sl.Rows, sl.Cols)
			} else {
				c = t.NewCell()
			}
			w := 0.0
			for _, v := range widths[i : i+sl.Cols] {
				w += v
			}
			content := r.cellContent(sl.Cell, head, al(i), (w*tableW)-cellMarginX-2)
			p, isPara := content.(*creator.StyledParagraph)
			if isPara {
				p.SetMargins(3, 3, 2, 2)
			}
			if err := c.SetContent(content); err != nil {
				log.Printf("export: table cell: %v", err)
				fp := r.cellPara(sl.Cell, head, al(i))
				fp.SetMargins(3, 3, 2, 2)
				_ = c.SetContent(fp)
			}
			// Alignment is the paragraph's; the cell stays left. Both together hid
			// right-aligned text.
			c.SetHorizontalAlignment(creator.CellHorizontalAlignmentLeft)
			if bg != nil {
				c.SetBackgroundColor(bg)
			}
			c.SetBorder(creator.CellBorderSideAll, creator.CellBorderStyleSingle, 0.5)
			c.SetBorderColor(colBorder)
		}
	}
	if len(tb.Header) > 0 {
		_ = t.SetHeaderRows(1, 1)
	}
	return t
}

// cellMarginX is the left and right margin inside a table cell.
const cellMarginX = 6.0

// cellPara is a cell's content as one paragraph, flattening any blocks.
func (r *pdfRender) cellPara(c Cell, head bool, al creator.CellHorizontalAlignment) *creator.StyledParagraph {
	p := r.para()
	st := inl{face: r.f.regular, size: 9.5, col: colText}
	if head {
		st.bold = true
		st.face = r.f.bold
	}
	r.inlines(p, cellInlines(c), st)
	if len(p.GetChunks()) == 0 {
		r.text(p, r.f.regular, " ", 9.5, colText)
	}
	p.SetTextAlignment(textAlign(al))
	return p
}

// minTextWidth is the narrowest text column, in points, that blocks are drawn
// in; a cell narrower than its blocks need is drawn as a wrapping paragraph.
const minTextWidth = 30.0

// clampFrac keeps a marker or bar column's share of its row inside (0, 1), so a
// narrow container never gets a negative or oversized column.
func clampFrac(f float64) float64 {
	if f != f || f <= 0 {
		return 0.01
	}
	return min(f, 0.6)
}

// widthNeeded is the width in points the blocks need to be drawn natively: a
// list needs its marker column, an indent per level and some text, a quote its
// bar. Paragraphs and code wrap at any width.
func widthNeeded(bs []Block) float64 {
	need := 0.0
	for _, b := range bs {
		switch b := b.(type) {
		case List:
			inner := 0.0
			for _, it := range b.Items {
				inner = max(inner, widthNeeded(it.Blocks))
			}
			need = max(need, listMarkerMM*creator.PPMM+max(minTextWidth, inner+indentMM*creator.PPMM))
		case Quote:
			need = max(need, 9+max(minTextWidth, widthNeeded(b.Blocks)))
		}
	}
	return need
}

// cellContent is the drawable for a cell of the given width in points: a
// paragraph for a pipe cell or a cell holding one paragraph, else a Division of
// its blocks at the cell's size. A cell too narrow for its blocks is drawn as a
// wrapping paragraph instead.
func (r *pdfRender) cellContent(c Cell, head bool, al creator.CellHorizontalAlignment, width float64) creator.VectorDrawable {
	one := len(c.Blocks) == 0
	if len(c.Blocks) == 1 {
		_, one = c.Blocks[0].(Paragraph)
	}
	if one {
		return r.cellPara(c, head, al)
	}
	if width < widthNeeded(c.Blocks) {
		return r.cellPara(c, head, al) // too narrow for the blocks: wrap as text
	}
	cx := ctx{width: width, size: 9.5, bold: head}
	vs := r.blocks(c.Blocks, cx)
	if len(vs) == 0 {
		return r.cellPara(c, head, al)
	}
	div := r.c.NewDivision()
	div.SetMargins(3, 3, 2, 2)
	for i, v := range vs {
		if i == len(vs)-1 {
			trimBottom(v)
		}
		if err := div.Add(v); err != nil {
			log.Printf("export: table cell block: %v", err)
			return r.cellPara(c, head, al)
		}
	}
	return div
}

// trimBottom drops the space after a cell's last block, so a cell with blocks
// is no taller than a one-paragraph cell.
func trimBottom(v creator.VectorDrawable) {
	switch v := v.(type) {
	case *creator.StyledParagraph:
		l, r, t, _ := v.GetMargins()
		v.SetMargins(l, r, t, 0)
	case *creator.Division:
		l, r, t, _ := v.Margins()
		v.SetMargins(l, r, t, 0)
	case *creator.Table:
		l, r, t, _ := v.GetMargins()
		v.SetMargins(l, r, t, 0)
	}
}

func textAlign(a creator.CellHorizontalAlignment) creator.TextAlignment {
	switch a {
	case creator.CellHorizontalAlignmentCenter:
		return creator.TextAlignmentCenter
	case creator.CellHorizontalAlignmentRight:
		return creator.TextAlignmentRight
	}
	return creator.TextAlignmentLeft
}

// columnWidths weights columns by their longest text (bounded), so a narrow ID
// column is not as wide as a description column. A spanned cell's text is spread
// over the columns it covers, and a covered slot counts for nothing. The result
// sums to 1.
func columnWidths(tb Table, cols int) []float64 {
	w := make([]float64, cols)
	for i := range w {
		w[i] = 8
	}
	limit := 200 // body rows measured
	if len(tb.Header) > 0 {
		limit++
	}
	for ri, row := range tb.slots() {
		if ri >= limit {
			break
		}
		for i, s := range row {
			if s.Covered || i >= cols {
				continue
			}
			n := float64(len([]rune(plainText(cellInlines(s.Cell)))))
			if n > 48 {
				n = 48
			}
			n /= float64(s.Cols)
			for k := i; k < i+s.Cols && k < cols; k++ {
				if n > w[k] {
					w[k] = n
				}
			}
		}
	}
	var sum float64
	for _, v := range w {
		sum += v
	}
	for i := range w {
		w[i] /= sum
	}
	return w
}

// quoteTakesPt is the width a quote takes from its text: the bar (3 pt) and the
// text's left margin (6 pt).
const quoteTakesPt = 9.0

// cellPaddingPt is the left space a table cell keeps before its content, which a
// picture inside a quote's cell must leave as well.
const cellPaddingPt = 5.0

// quoteCtx is the position of the blocks inside a quote: no indent of their own
// (the quote's table carries it), and less room, as the bar, the text margin and
// the cell's padding come out of the container. Inside a table cell that is the
// cell's width; on the page it is the inset a picture leaves.
func quoteCtx(cx ctx) ctx {
	inner := cx
	inner.indent = 0
	if cx.inQuote {
		inner.vinset = cx.vinset + paraGap
	}
	inner.inQuote = true
	if cx.width > 0 {
		inner.width = max(cx.width-cx.indent-quoteTakesPt, minTextWidth)
	} else {
		inner.inset = cx.inset + cx.indent + quoteTakesPt + cellPaddingPt
	}
	return inner
}

// quote draws each child with a grey bar on its left and grey text.
func (r *pdfRender) quote(q Quote, cx ctx, emit func(creator.VectorDrawable) error) error {
	inner := quoteCtx(cx)
	return r.eachBlock(q.Blocks, inner, func(v creator.VectorDrawable) error {
		t := r.c.NewTable(2)
		barW := clampFrac(3.0 / (r.avail(cx) - cx.indent))
		_ = t.SetColumnWidths(barW, 1-barW)
		t.SetMargins(cx.indent, 0, 0, 0)
		bar := t.NewCell()
		bp := r.para()
		r.text(bp, r.f.regular, " ", 2, colText)
		_ = bar.SetContent(bp)
		bar.SetBackgroundColor(colBorder)
		body := t.NewCell()
		if sp, ok := v.(*creator.StyledParagraph); ok {
			for _, ch := range sp.GetChunks() {
				ch.Style.Color = colGrey
			}
			sp.SetMargins(6, 0, 0, paraGap)
		} else if img, ok := v.(*creator.Image); ok {
			// Left-aligned: in a cell the library centres a picture in the whole
			// cell and then adds the margin, which would push it past the edge.
			img.SetHorizontalAlignment(creator.HorizontalAlignmentLeft)
			img.SetMargins(6, 0, diagramMarginTop, paraGap)
		} else if m, ok := v.(margined); ok {
			m.SetMargins(6, 0, 0, paraGap)
		}
		if err := body.SetContent(v); err != nil {
			log.Printf("export: quote: %v", err)
			return nil
		}
		return emit(t)
	})
}
