// Package export turns a document into a renderer-neutral model (ExportDoc)
// that the PDF and DOCX renderers walk. This file and markdown.go import no
// vendor library: the model and the markdown parsing are tested without a
// licence.
package export

import (
	"strconv"
	"strings"
	"time"

	"isms.sh/internal/isms/model"
)

// OrgInfo is the organisation branding printed on an export.
type OrgInfo struct {
	Name       string
	BrandColor string // "#rrggbb" or ""
	LogoPNG    []byte // nil when the organisation has no raster logo
}

// ExportDoc is everything a renderer needs; renderers read no other source.
type ExportDoc struct {
	Meta         model.DocumentFrontmatter
	Org          OrgInfo
	VersionLabel string
	GeneratedAt  time.Time // UTC
	Blocks       []Block
}

// Draft reports whether the export must be stamped as a draft: anything that is
// not approved (draft, in_review, retired, unknown), compared case-insensitively.
func (d ExportDoc) Draft() bool {
	return !strings.EqualFold(d.Meta.Status, "approved")
}

// RevisionRows returns the changelog in file order, as a copy.
func (d ExportDoc) RevisionRows() []model.DocumentChange {
	out := make([]model.DocumentChange, len(d.Meta.Changelog))
	copy(out, d.Meta.Changelog)
	return out
}

// Block is a block-level element: Heading, Paragraph, List, CodeBlock, Diagram,
// Table, Quote or Rule.
type Block interface{ isBlock() }

// Inline is an inline element: Text, Link, LineBreak or Image.
type Inline interface{ isInline() }

type (
	Heading struct {
		Level   int // 1-6
		Inlines []Inline
	}
	Paragraph struct{ Inlines []Inline }
	List      struct {
		Ordered bool
		Start   int // first number of an ordered list
		Items   []ListItem
	}
	// CodeBlock is preformatted text. Any fence language stays text: there is no
	// highlighting. A Mermaid fence is a Diagram, not a CodeBlock.
	CodeBlock struct {
		Lang string
		Text string // no trailing newline
	}
	// Diagram is a Mermaid fence. PNG is the picture the browser drew for it;
	// without one the renderers print DiagramPlaceholder, never the source.
	Diagram struct {
		Source string // no trailing newline
		PNG    []byte
	}
	// Table is a grid of Cols columns. A pipe table always has a header row; an
	// HTML table (the editor's output) has one only when its first row is all
	// header cells, so Header may be empty and Cols is the column count.
	Table struct {
		Cols   int // column count; 0 in a hand-built Table means len(Header)
		Header []Cell
		Rows   [][]Cell // every row has Cols cells
		Align  []Align  // one per column; empty for an HTML table
	}
	Quote struct{ Blocks []Block }
	Rule  struct{}
)

func (Heading) isBlock()   {}
func (Paragraph) isBlock() {}
func (List) isBlock()      {}
func (CodeBlock) isBlock() {}
func (Diagram) isBlock()   {}
func (Table) isBlock()     {}
func (Quote) isBlock()     {}
func (Rule) isBlock()      {}

// TaskState is the checkbox of a task list item.
type TaskState int

const (
	TaskNone TaskState = iota
	TaskChecked
	TaskUnchecked
)

// ListItem is one list entry; Blocks may contain nested lists and quotes.
type ListItem struct {
	Task   TaskState
	Blocks []Block
}

// Cell is one table cell. A pipe-table cell holds Inlines; an HTML-table cell
// holds Blocks (paragraphs, lists, code, quotes), never both. Use cellInlines to
// read either as one inline list.
//
// ColSpan and RowSpan are the cell's extent in columns and rows (0 or 1 means
// none). A spanned cell sits in its first slot; the slots it covers are empty
// cells in the grid, so every row still has Cols cells.
type Cell struct {
	Inlines          []Inline
	Blocks           []Block
	ColSpan, RowSpan int
}

// cols is the column count of the table: Cols, else the header's width, else 1.
func (t Table) cols() int {
	switch {
	case t.Cols > 0:
		return t.Cols
	case len(t.Header) > 0:
		return len(t.Header)
	}
	return 1
}

// slot is one grid position of a table, as the renderers draw it.
type slot struct {
	Cell
	Covered bool // taken by the span of a cell above or to the left: draw nothing
	Cols    int  // effective column span of the cell, at least 1
	Rows    int  // effective row span, at least 1
}

// slots returns the grid, the header row first when there is one, every row
// padded to cols() slots. A cell's spans are clamped to the grid, and a header
// cell never spans rows: the header repeats on each page, so a body row below
// it keeps its own (empty) cell there. A genuinely empty cell is not Covered;
// only a slot inside another cell's span is. Both renderers use this one rule.
func (t Table) slots() [][]slot { return t.grid(true) }

// grid is slots; repeatedHeader says whether header cells are kept to one row.
func (t Table) grid(repeatedHeader bool) [][]slot {
	cols := t.cols()
	var rows [][]Cell
	if len(t.Header) > 0 {
		rows = append(rows, t.Header)
	}
	rows = append(rows, t.Rows...)
	out := make([][]slot, len(rows))
	for r := range out {
		out[r] = make([]slot, cols)
		for c := range out[r] {
			out[r][c].Cols, out[r][c].Rows = 1, 1
			if c < len(rows[r]) {
				out[r][c].Cell = rows[r][c]
			}
		}
	}
	for r := range out {
		for c := range out[r] {
			s := &out[r][c]
			if s.Covered {
				continue
			}
			s.Cols = max(1, min(s.ColSpan, cols-c))
			s.Rows = max(1, min(s.RowSpan, len(out)-r))
			if repeatedHeader && r == 0 && len(t.Header) > 0 {
				s.Rows = 1
			}
			for rr := r; rr < r+s.Rows; rr++ {
				for cc := c; cc < c+s.Cols; cc++ {
					if rr != r || cc != c {
						out[rr][cc].Covered = true
					}
				}
			}
		}
	}
	return out
}

// Slot is one position of Table.Grid.
type Slot = slot

// Grid is slots for callers that draw the table once: the same rule for spans,
// covered positions and short rows, but a header cell keeps its row span.
func (t Table) Grid() [][]Slot { return t.grid(false) }

// cellInlines returns the cell's content as one inline list: Inlines for a pipe
// cell; for a cell with Blocks, the blocks' text with a hard line break between
// blocks, list items marked "• " (ordered "1. ") and code kept as text. The
// renderers draw a cell's blocks natively; they use this for a cell holding one
// paragraph, as the fallback when a PDF cell is too narrow for its blocks, and
// to measure column widths.
func cellInlines(c Cell) []Inline {
	if len(c.Blocks) == 0 {
		return c.Inlines
	}
	return flattenBlocks(c.Blocks)
}

func flattenBlocks(bs []Block) []Inline {
	var out []Inline
	add := func(in []Inline) {
		if len(in) == 0 {
			return
		}
		if len(out) > 0 {
			out = append(out, LineBreak{Hard: true})
		}
		out = append(out, in...)
	}
	for _, b := range bs {
		switch b := b.(type) {
		case Paragraph:
			add(b.Inlines)
		case Heading:
			add(b.Inlines)
		case CodeBlock:
			for _, l := range strings.Split(b.Text, "\n") {
				add([]Inline{Text{Text: l, Code: true}})
			}
		case Diagram:
			add([]Inline{Text{Text: DiagramPlaceholder}})
		case Quote:
			add(flattenBlocks(b.Blocks))
		case List:
			for i, it := range b.Items {
				marker := "\u2022 "
				if b.Ordered {
					n := b.Start
					if n == 0 {
						n = 1
					}
					marker = strconv.Itoa(n+i) + ". "
				}
				in := flattenBlocks(it.Blocks)
				if len(in) == 0 {
					continue
				}
				add(append([]Inline{Text{Text: marker}}, in...))
			}
		}
	}
	return out
}

// Align is a table column alignment.
type Align int

const (
	AlignNone Align = iota
	AlignLeft
	AlignCenter
	AlignRight
)

type (
	// Text is a run of text with its styles. Adjacent runs with equal styles
	// are merged.
	Text struct {
		Text                       string
		Bold, Italic, Strike, Code bool
	}
	// Link keeps its destination exactly as written, relative or internal
	// hrefs included; rewriting is not the parser's job.
	Link struct {
		Inlines []Inline
		Href    string
	}
	// LineBreak is a hard (two spaces or backslash) or soft (newline) break.
	LineBreak struct{ Hard bool }
	// Image carries only alt and src. Nothing in this package or the renderers
	// ever fetches src (no network, no file read): a server that fetched
	// author-controlled URLs would be an SSRF hole. Renderers print the alt.
	Image struct{ Alt, Src string }
)

func (Text) isInline()      {}
func (Link) isInline()      {}
func (LineBreak) isInline() {}
func (Image) isInline()     {}
