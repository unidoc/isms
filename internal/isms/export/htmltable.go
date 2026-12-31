package export

import (
	"io"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// The document editor stores every table as one HTML <table> in the markdown.
// htmlTable reads such a table into the Table model through a fixed allowlist.
// It never renders HTML: no tag, attribute or style can add a link, an image or
// formatting beyond bold, italic, strike and code, and nothing is fetched. The
// one exception is HTMLTable with keepLinks, which reports <a href> as a Link.
//
// Only a complete, well-formed block that is exactly one table is converted;
// anything else (a div, text around the table, a table cut by a blank line, an
// unclosed or mis-nested one) keeps its source as plain text. x/net/html follows
// HTML5 and never reports an error, so it would silently close a truncated table
// and move stray text out of it; the guards below catch both before it is used.

// A column span beyond this is clamped: a hostile colspan cannot allocate a huge
// grid. A row span is only clamped to the table's rows, which maxGridCells
// bounds: a lower limit would shift the rows below into the cell's column.
const maxColSpan = 50

// maxCols and maxGridCells bound the grid of one table.
const (
	maxCols      = 200
	maxGridCells = 200_000
)

// maxFlowDepth bounds the recursion on nested elements; deeper content is kept
// as its plain text.
const maxFlowDepth = 100

// structural tags whose start and end must balance and nest.
var tableTags = map[string]bool{
	"table": true, "thead": true, "tbody": true, "tfoot": true, "tr": true, "th": true, "td": true,
}

// HTMLTable reads src like htmlTable, for callers outside the export. With
// keepLinks an <a href> becomes a Link holding the href as HTML reads it
// (decoded once); the caller decides which destinations may be shown.
//
// The table may take at most maxCells grid positions (rows times columns, at
// least one column). A larger one, or one over the export's own limits, is
// refused before its grid grows: ok is false and tooLarge says why.
func HTMLTable(src string, keepLinks bool, maxCells int) (blocks []Block, tooLarge, ok bool) {
	return parseHTMLTable(src, keepLinks, maxCells)
}

// htmlTable returns the blocks for src (an HTML block's source), or false when
// src is not exactly one well-formed table. Links are reduced to their text.
func htmlTable(src string) ([]Block, bool) {
	blocks, _, ok := parseHTMLTable(src, false, maxGridCells)
	return blocks, ok
}

func parseHTMLTable(src string, keepLinks bool, maxCells int) (blocks []Block, tooLarge, ok bool) {
	s := strings.TrimSpace(src)
	if len(s) < len("<table></table>") || !strings.EqualFold(s[:6], "<table") ||
		!strings.ContainsRune(" \t\n\r\f>", rune(s[6])) || !strings.EqualFold(s[len(s)-8:], "</table>") {
		return nil, false, false
	}
	if !tagsBalanced(s) {
		return nil, false, false
	}
	body := &html.Node{Type: html.ElementNode, DataAtom: atom.Body, Data: "body"}
	nodes, err := html.ParseFragment(strings.NewReader(s), body)
	if err != nil || len(nodes) != 1 || nodes[0].Type != html.ElementNode || nodes[0].DataAtom != atom.Table {
		return nil, false, false
	}
	return buildTable(nodes[0], hstyle{links: keepLinks}, min(maxCells, maxGridCells))
}

// tagsBalanced reports whether the structural tags are balanced and properly
// nested and the first table closes exactly at the end of s.
func tagsBalanced(s string) bool {
	z := html.NewTokenizer(strings.NewReader(s))
	var stack []string
	closed := false // the outer table has been closed
	for {
		switch tt := z.Next(); tt {
		case html.ErrorToken:
			return z.Err() == io.EOF && closed && len(stack) == 0
		case html.TextToken:
			if closed && strings.TrimSpace(string(z.Text())) != "" {
				return false
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			if closed {
				return false
			}
			name, _ := z.TagName()
			n := string(name)
			if !tableTags[n] {
				continue
			}
			if tt == html.SelfClosingTagToken {
				return false
			}
			if len(stack) == 0 && n != "table" {
				return false
			}
			stack = append(stack, n)
		case html.EndTagToken:
			if closed {
				return false
			}
			name, _ := z.TagName()
			n := string(name)
			if !tableTags[n] {
				continue
			}
			if len(stack) == 0 || stack[len(stack)-1] != n {
				return false
			}
			stack = stack[:len(stack)-1]
			closed = len(stack) == 0
		default: // comment, doctype
			if closed {
				return false
			}
		}
	}
}

// hcell is a cell element and its row.
type hcell struct {
	n  *html.Node
	th bool
}

func buildTable(t *html.Node, base hstyle, maxCells int) (blocks []Block, tooLarge, ok bool) {
	var out []Block
	var rows [][]hcell
	var walkRows func(n *html.Node)
	walkRows = func(n *html.Node) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != html.ElementNode {
				continue
			}
			switch c.DataAtom {
			case atom.Caption:
				var f flow
				f.children(c, base, 0)
				out = append(out, f.done()...)
			case atom.Thead, atom.Tbody, atom.Tfoot:
				walkRows(c)
			case atom.Tr:
				var row []hcell
				for d := c.FirstChild; d != nil; d = d.NextSibling {
					if d.Type == html.ElementNode && (d.DataAtom == atom.Td || d.DataAtom == atom.Th) {
						row = append(row, hcell{d, d.DataAtom == atom.Th})
					}
				}
				rows = append(rows, row)
			}
		}
	}
	walkRows(t)
	if len(rows) == 0 {
		return nil, false, false // nothing to draw: the source stays as text
	}
	if len(rows) > maxCells {
		return nil, true, false
	}

	// Occupancy grid: a cell takes the first free slot of its row, and its
	// column and row spans mark the slots it covers as taken.
	grid := make([][]Cell, len(rows))
	taken := make([][]bool, len(rows))
	cols := 0
	type placed struct {
		r, c int
		cell Cell
	}
	var cells []placed
	for r, row := range rows {
		c := 0
		for _, hc := range row {
			for c < len(taken[r]) && taken[r][c] {
				c++
			}
			// A cell never covers a slot that is already taken: its column span
			// stops at the first one in its row, and its row span at the first
			// row where one of its slots is taken. So no two cells overlap.
			cs := min(spanAttr(hc.n, "colspan"), maxColSpan)
			for k := 1; k < cs; k++ {
				if c+k < len(taken[r]) && taken[r][c+k] {
					cs = k
					break
				}
			}
			rs := min(spanAttr(hc.n, "rowspan"), len(rows)-r)
			for rr := r + 1; rr < r+rs; rr++ {
				for cc := c; cc < c+cs && cc < len(taken[rr]); cc++ {
					if taken[rr][cc] {
						rs = rr - r
						break
					}
				}
			}
			// Refuse an oversized grid before growing anything for it.
			if c+cs > maxCols || max(cols, c+cs)*len(rows) > maxCells {
				return nil, true, false
			}
			for rr := r; rr < r+rs; rr++ {
				for len(taken[rr]) < c+cs {
					taken[rr] = append(taken[rr], false)
				}
				for cc := c; cc < c+cs; cc++ {
					taken[rr][cc] = true
				}
			}
			var f flow
			st := base
			st.bold = hc.th && !(r == 0 && allTh(rows[0]))
			f.children(hc.n, st, 0)
			cells = append(cells, placed{r, c, Cell{Blocks: f.done(), ColSpan: cs, RowSpan: rs}})
			c += cs
			cols = max(cols, c)
		}
	}
	for r := range grid {
		grid[r] = make([]Cell, cols)
	}
	for _, p := range cells {
		grid[p.r][p.c] = p.cell
	}

	tb := Table{Cols: cols}
	if len(rows) > 0 && allTh(rows[0]) {
		tb.Header = grid[0]
		grid = grid[1:]
	}
	tb.Rows = grid
	return append(out, tb), false, true
}

// allTh reports whether a row is non-empty and made of header cells only.
func allTh(row []hcell) bool {
	for _, c := range row {
		if !c.th {
			return false
		}
	}
	return len(row) > 0
}

// spanAttr reads colspan or rowspan: a whole number of at least 1; anything
// else is 1. The caller clamps it.
func spanAttr(n *html.Node, key string) int {
	for _, a := range n.Attr {
		if a.Key == key {
			v, err := strconv.Atoi(strings.TrimSpace(a.Val))
			if err != nil || v < 1 {
				return 1
			}
			return v
		}
	}
	return 1
}

// hstyle is the inline style carried down the tree; href is the enclosing
// link's destination, only set when links are kept.
type hstyle struct {
	bold, italic, strike, code bool

	links bool
	href  string
}

// run is an inline of the paragraph being built and the link it is in.
type run struct {
	in   Inline
	href string
}

// flow collects the content of a cell (or caption) into blocks. Inline content
// that is not inside a block element accumulates in one paragraph.
type flow struct {
	blocks []Block
	runs   []run
	space  bool // the last run ended in a space, or there is none yet
	fresh  bool // set once any inline was added (so "start of paragraph" holds)
	// The text run being built is held here and added to runs when the style
	// changes or the paragraph ends, so many small text nodes cost linear time.
	pend    strings.Builder
	pendSt  Text
	pendRef string
	hasPend bool
}

// commit moves the pending text run into runs.
func (f *flow) commit() {
	if f.hasPend {
		t := f.pendSt
		t.Text = f.pend.String()
		f.runs = append(f.runs, run{t, f.pendRef})
		f.pend.Reset()
		f.hasPend = false
	}
}

func (f *flow) done() []Block {
	f.flush()
	return f.blocks
}

// flush ends the current paragraph. Surrounding spaces and hard breaks are
// trimmed, and a paragraph with no text at all (the editor's empty <p></p>) is
// dropped.
func (f *flow) flush() {
	f.commit()
	runs := f.runs
	f.runs, f.space, f.fresh = nil, false, false
	for len(runs) > 0 {
		if _, ok := runs[len(runs)-1].in.(LineBreak); !ok {
			break
		}
		runs = runs[:len(runs)-1]
	}
	for len(runs) > 0 {
		if _, ok := runs[0].in.(LineBreak); !ok {
			break
		}
		runs = runs[1:]
	}
	if len(runs) > 0 {
		if t, ok := runs[len(runs)-1].in.(Text); ok {
			t.Text = strings.TrimRight(t.Text, " ")
			runs[len(runs)-1].in = t
		}
		if t, ok := runs[0].in.(Text); ok {
			t.Text = strings.TrimLeft(t.Text, " ")
			runs[0].in = t
		}
	}
	var kept []Inline
	href := "" // destination of the Link at the end of kept, when there is one
	for _, r := range runs {
		if t, ok := r.in.(Text); ok && t.Text == "" {
			continue
		}
		switch {
		case r.href == "":
			kept = append(kept, r.in)
		case r.href == href:
			l := kept[len(kept)-1].(Link)
			l.Inlines = append(l.Inlines, r.in)
			kept[len(kept)-1] = l
		default:
			kept = append(kept, Link{Inlines: []Inline{r.in}, Href: r.href})
		}
		href = r.href
	}
	if len(kept) > 0 {
		f.blocks = append(f.blocks, Paragraph{Inlines: kept})
	}
}

// add appends text with HTML whitespace collapsed: any run of space, tab, line
// feed, form feed or carriage return is one space, and no space follows another
// or starts a paragraph.
func (f *flow) add(s string, st hstyle, verbatim bool) {
	if !verbatim {
		s = collapseSpace(s)
		if f.space || !f.fresh {
			s = strings.TrimPrefix(s, " ")
		}
	}
	if s == "" {
		return
	}
	f.fresh = true
	f.space = strings.HasSuffix(s, " ")
	t := Text{Bold: st.bold, Italic: st.italic, Strike: st.strike, Code: st.code}
	if f.hasPend && (!sameStyle(f.pendSt, t) || f.pendRef != st.href) {
		f.commit()
	}
	f.pendSt, f.pendRef, f.hasPend = t, st.href, true
	f.pend.WriteString(s)
}

func collapseSpace(s string) string {
	var sb strings.Builder
	sp := false
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\n' || r == '\f' || r == '\r' {
			if !sp {
				sb.WriteByte(' ')
			}
			sp = true
			continue
		}
		sp = false
		sb.WriteRune(r)
	}
	return sb.String()
}

func (f *flow) children(n *html.Node, st hstyle, depth int) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		f.node(c, st, depth)
	}
}

func (f *flow) node(n *html.Node, st hstyle, depth int) {
	switch n.Type {
	case html.TextNode:
		f.add(n.Data, st, false)
		return
	case html.ElementNode:
	default: // comments and the like
		return
	}
	if depth > maxFlowDepth {
		f.add(textOf(n), st, false)
		return
	}
	depth++
	switch n.DataAtom {
	case atom.Script, atom.Style:
		// Never interpreted and never printed.
	case atom.P, atom.Div, atom.Td, atom.Th, atom.Tr, atom.Tbody, atom.Thead, atom.Tfoot, atom.Table, atom.Caption,
		atom.Address, atom.Article, atom.Aside, atom.Dd, atom.Details, atom.Dl, atom.Dt, atom.Fieldset, atom.Figcaption,
		atom.Figure, atom.Footer, atom.Form, atom.Header, atom.Hgroup, atom.Legend, atom.Li, atom.Main, atom.Menu,
		atom.Nav, atom.Section, atom.Summary:
		// A block: ends the paragraph before and after. A nested table lands
		// here, so it is flattened into its cells' paragraphs; the HTML block
		// elements that are not otherwise read keep their words apart.
		f.flush()
		f.children(n, st, depth)
		f.flush()
	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		f.flush()
		b := st
		b.bold = true
		f.children(n, b, depth)
		f.flush()
	case atom.Ul, atom.Ol:
		f.flush()
		l := List{Ordered: n.DataAtom == atom.Ol}
		if l.Ordered {
			l.Start = 1
			for _, a := range n.Attr {
				if a.Key == "start" {
					if v, err := strconv.Atoi(strings.TrimSpace(a.Val)); err == nil && v >= 0 && v < 1_000_000 {
						l.Start = v
					}
				}
			}
		}
		// Items become the list; anything else inside it (text, paragraphs) is
		// kept, in order, around the list's pieces.
		var items []ListItem
		start := l.Start
		emit := func() {
			if len(items) > 0 {
				part := l
				part.Start, part.Items = start, items
				if l.Ordered {
					start += len(items)
				}
				f.blocks = append(f.blocks, part)
				items = nil
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.ElementNode && c.DataAtom == atom.Li {
				f.flush()
				var lf flow
				lf.children(c, st, depth)
				items = append(items, ListItem{Blocks: lf.done()})
				continue
			}
			if c.Type != html.ElementNode && strings.Trim(c.Data, " \t\n\f\r") == "" || c.Type == html.CommentNode {
				continue
			}
			emit()
			f.node(c, st, depth)
		}
		f.flush()
		emit()
	case atom.Blockquote:
		f.flush()
		var qf flow
		qf.children(n, st, depth)
		if qb := qf.done(); len(qb) > 0 {
			f.blocks = append(f.blocks, Quote{Blocks: qb})
		}
	case atom.Pre:
		f.flush()
		f.blocks = append(f.blocks, CodeBlock{Text: strings.TrimRight(textOf(n), "\n")})
	case atom.Hr:
		f.flush()
		f.blocks = append(f.blocks, Rule{})
	case atom.Br:
		f.commit()
		f.runs = append(f.runs, run{LineBreak{Hard: true}, st.href})
		f.space, f.fresh = true, true
	case atom.Img:
		for _, a := range n.Attr {
			if a.Key == "alt" {
				f.add(a.Val, st, false)
			}
		}
	case atom.Strong, atom.B:
		s := st
		s.bold = true
		f.children(n, s, depth)
	case atom.Em, atom.I:
		s := st
		s.italic = true
		f.children(n, s, depth)
	case atom.S, atom.Del, atom.Strike:
		s := st
		s.strike = true
		f.children(n, s, depth)
	case atom.Code:
		s := st
		s.code = true
		f.children(n, s, depth)
	case atom.A:
		if st.links {
			for _, a := range n.Attr {
				if a.Key == "href" {
					st.href = a.Val
				}
			}
		}
		f.children(n, st, depth)
	default:
		// span, mark, u, font, ...: no effect, the text stays.
		f.children(n, st, depth)
	}
}

// textOf is the text content of a node as plain text: scripts and styles are
// left out, an img gives its alt, a br a line feed, and a block element is set
// off by line feeds so its words do not run into its neighbours'.
func textOf(n *html.Node) string {
	var sb strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		switch {
		case n.Type == html.TextNode:
			sb.WriteString(n.Data)
		case n.Type != html.ElementNode:
		case n.DataAtom == atom.Script || n.DataAtom == atom.Style:
		case n.DataAtom == atom.Br:
			sb.WriteString("\n")
		case n.DataAtom == atom.Img:
			for _, a := range n.Attr {
				if a.Key == "alt" {
					sb.WriteString(a.Val)
				}
			}
		default:
			blk := isBlockAtom(n.DataAtom)
			if blk {
				sb.WriteString("\n")
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
			if blk {
				sb.WriteString("\n")
			}
		}
	}
	walk(n)
	return sb.String()
}

// isBlockAtom reports the elements that start and end a line of text.
func isBlockAtom(a atom.Atom) bool {
	switch a {
	case atom.P, atom.Div, atom.Td, atom.Th, atom.Tr, atom.Tbody, atom.Thead, atom.Tfoot, atom.Table, atom.Caption,
		atom.Address, atom.Article, atom.Aside, atom.Dd, atom.Details, atom.Dl, atom.Dt, atom.Fieldset, atom.Figcaption,
		atom.Figure, atom.Footer, atom.Form, atom.Header, atom.Hgroup, atom.Legend, atom.Li, atom.Main, atom.Menu,
		atom.Nav, atom.Section, atom.Summary, atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6,
		atom.Ul, atom.Ol, atom.Blockquote, atom.Hr:
		return true
	}
	return false
}
