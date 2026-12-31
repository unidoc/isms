package api

import (
	"bytes"
	"net/url"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	"isms.sh/internal/isms/export"
)

// The document editor stores every table as an HTML <table> block, which the
// trust center omits like all raw HTML. trustTableTransformer reads such a
// block with the export's table parser and puts goldmark nodes in its place, so
// the link transformer, trustPlainText and sourceOf see a table like any other
// text. Nothing of the HTML itself is output: only the parsed model, with all
// text escaped, spans as numbers and links that pass the link policy. A block
// that is not exactly one well-formed table stays omitted.

// trustTableMaxSlots bounds the grid positions of all tables of one text, so a
// few bytes of spans and empty rows cannot grow into a huge page.
const trustTableMaxSlots = 50_000

// trustTableMaxSkipped bounds the work on tables that are not shown: after this
// many too large ones, no more tables of the text are read.
const trustTableMaxSkipped = 5

// trustLeftOutAttr marks the block of a table that is too large to be shown, or
// that was not read after too many of those.
const trustLeftOutAttr = "trust-left-out"

type trustTableTransformer struct{ policy trustLinkPolicy }

func (t *trustTableTransformer) Transform(doc *ast.Document, reader text.Reader, _ parser.Context) {
	src := reader.Source()
	var nodes []*ast.HTMLBlock
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if h, ok := n.(*ast.HTMLBlock); ok && entering {
			nodes = append(nodes, h)
		}
		return ast.WalkContinue, nil
	})
	budget, skipped := trustTableMaxSlots, 0
	for _, n := range nodes {
		var raw strings.Builder
		for i := range n.Lines().Len() {
			line := n.Lines().At(i)
			raw.Write(line.Value(src))
		}
		if n.HasClosure() {
			raw.Write(n.ClosureLine.Value(src))
		}
		if skipped >= trustTableMaxSkipped {
			if startsLikeTable(raw.String()) {
				n.SetAttributeString(trustLeftOutAttr, true)
			}
			continue
		}
		blocks, tooLarge, ok := export.HTMLTable(raw.String(), true, budget)
		if tooLarge {
			skipped++
			n.SetAttributeString(trustLeftOutAttr, true)
		}
		if !ok {
			continue
		}
		for _, b := range blocks {
			// A table of empty rows has no columns and is still drawn with one.
			if tb, ok := b.(export.Table); ok {
				rows := len(tb.Rows)
				if len(tb.Header) > 0 {
					rows++
				}
				budget -= rows * max(tb.Cols, 1)
			}
		}
		wrap := &trustElement{}
		t.addBlocks(wrap, blocks)
		n.Parent().ReplaceChild(n.Parent(), n, wrap)
	}
}

// startsLikeTable reports whether the source of an HTML block begins a table.
func startsLikeTable(src string) bool {
	s := strings.TrimSpace(src)
	return len(s) > 6 && strings.EqualFold(s[:6], "<table") && strings.IndexByte(" \t\n\r\f>", s[6]) >= 0
}

// hasLeftOutTable reports whether a table in nodes is too large to be shown.
func hasLeftOutTable(nodes []ast.Node) bool {
	found := false
	for _, n := range nodes {
		_ = ast.Walk(n, func(c ast.Node, _ bool) (ast.WalkStatus, error) {
			if h, ok := c.(*ast.HTMLBlock); ok {
				if _, out := h.AttributeString(trustLeftOutAttr); out {
					found = true
				}
			}
			return ast.WalkContinue, nil
		})
	}
	return found
}

func (t *trustTableTransformer) addBlocks(parent ast.Node, blocks []export.Block) {
	for _, b := range blocks {
		switch b := b.(type) {
		case export.Paragraph:
			p := ast.NewParagraph()
			t.policy.dropInternalURLs(b.Inlines)
			addInlines(p, b.Inlines)
			parent.AppendChild(parent, p)
		case export.List:
			marker := byte('-')
			if b.Ordered {
				marker = '.'
			}
			l := ast.NewList(marker)
			l.Start = b.Start
			for _, it := range b.Items {
				li := ast.NewListItem(0)
				t.addBlocks(li, it.Blocks)
				l.AppendChild(l, li)
			}
			parent.AppendChild(parent, l)
		case export.Quote:
			q := ast.NewBlockquote()
			t.addBlocks(q, b.Blocks)
			parent.AppendChild(parent, q)
		case export.CodeBlock:
			pre := &trustPre{}
			pre.AppendChild(pre, rawString(b.Text))
			parent.AppendChild(parent, pre)
		case export.Rule:
			parent.AppendChild(parent, ast.NewThematicBreak())
		case export.Table:
			t.addTable(parent, b)
		}
	}
}

func (t *trustTableTransformer) addTable(parent ast.Node, tb export.Table) {
	element := func(parent ast.Node, tag string) *trustElement {
		e := &trustElement{tag: tag}
		parent.AppendChild(parent, e)
		return e
	}
	table := element(parent, "table")
	grid := tb.Grid()
	// A rowspan cannot reach from thead into tbody: a header row with one goes
	// into the body with the rest.
	ownHead := len(tb.Header) > 0
	if ownHead {
		for _, s := range grid[0] {
			ownHead = ownHead && s.Rows == 1
		}
	}
	var body *trustElement
	for r, row := range grid {
		header := r == 0 && len(tb.Header) > 0
		cell := "td"
		if header {
			cell = "th"
		}
		section := body
		if header && ownHead {
			section = element(table, "thead")
		} else if body == nil {
			body = element(table, "tbody")
			section = body
		}
		tr := element(section, "tr")
		for _, s := range row {
			if s.Covered {
				continue
			}
			td := element(tr, cell)
			td.cols, td.rows = s.Cols, s.Rows
			t.addBlocks(td, s.Blocks)
		}
	}
}

// trustLiteralAttr marks a link from a table: its destination has been decoded
// by the HTML parser already and must not be decoded again.
const trustLiteralAttr = "trust-literal"

func addInlines(parent ast.Node, inlines []export.Inline) {
	for _, in := range inlines {
		switch in := in.(type) {
		case export.Text:
			if in.Text == "" {
				continue
			}
			var n ast.Node = rawString(in.Text)
			wrap := func(w ast.Node) {
				w.AppendChild(w, n)
				n = w
			}
			if in.Code {
				wrap(&trustCode{})
			}
			if in.Strike {
				wrap(extast.NewStrikethrough())
			}
			if in.Italic {
				wrap(ast.NewEmphasis(1))
			}
			if in.Bold {
				wrap(ast.NewEmphasis(2))
			}
			parent.AppendChild(parent, n)
		case export.LineBreak:
			br := ast.NewTextSegment(text.NewSegment(0, 0))
			br.SetHardLineBreak(true)
			parent.AppendChild(parent, br)
		case export.Link:
			dest := strings.TrimSpace(in.Href)
			if !oneReading(dest) {
				addInlines(parent, in.Inlines)
				continue
			}
			l := ast.NewLink()
			l.Destination = []byte(dest)
			l.SetAttributeString(trustLiteralAttr, true)
			addInlines(l, in.Inlines)
			parent.AppendChild(parent, l)
		}
	}
}

// rawString is a text node whose value is literal: it is only HTML-escaped,
// with no markdown backslashes or entities read in it.
func rawString(s string) *ast.String {
	n := ast.NewString([]byte(s))
	n.SetRaw(true)
	return n
}

// oneReading refuses the addresses a browser reads differently from classify:
// backslashes are slashes to it, and an http or scheme-relative address without
// a host takes one from the path.
func oneReading(dest string) bool {
	if strings.Contains(dest, `\`) {
		return false
	}
	u, err := url.Parse(dest)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return u.Host != ""
	case "":
		return !strings.HasPrefix(dest, "//") || u.Host != ""
	}
	return true
}

// keepsLink reports whether a table link to href stays a link.
func (p trustLinkPolicy) keepsLink(href string) bool {
	dest := strings.TrimSpace(href)
	if !oneReading(dest) {
		return false
	}
	kind, docID := p.classify(dest)
	if kind == destDocument {
		_, ok := p.Docs[docID]
		return ok
	}
	return kind == destKeep
}

// trustLinkifier reads text with goldmark's linkify and nothing else, so the
// addresses found in typed cell text are the ones found in a paragraph.
var trustLinkifier = parser.NewParser(
	parser.WithBlockParsers(util.Prioritized(parser.NewParagraphParser(), 100)),
	parser.WithInlineParsers(util.Prioritized(extension.NewLinkifyParser(), 999)),
)

// internalAddresses are the byte ranges of the URLs in s that name this
// application, in order. Email addresses are left alone.
func (p trustLinkPolicy) internalAddresses(s string) [][2]int {
	src := []byte(s)
	var out [][2]int
	at := 0 // nodes come in text order; everything before at is read
	_ = ast.Walk(trustLinkifier.Parse(text.NewReader(src)), func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.Text:
			at = max(at, n.Segment.Stop)
		case *ast.AutoLink:
			label := n.Label(src)
			i := bytes.Index(src[at:], label)
			if i < 0 {
				break
			}
			start := at + i
			at = start + len(label)
			if n.AutoLinkType == ast.AutoLinkURL && !p.keepsTypedURL(string(n.URL(src))) {
				out = append(out, [2]int{start, at})
			}
		}
		return ast.WalkContinue, nil
	})
	return out
}

// keepsTypedURL reports whether a URL typed as text stays readable. One that
// does not parse stays unless its host is recognisably this application's.
// Only the host decides, so an external address of any scheme stays.
func (p trustLinkPolicy) keepsTypedURL(u string) bool {
	if parsed, err := url.Parse(u); err == nil {
		return !p.internalHost(parsed.Hostname())
	}
	_, host, _ := strings.Cut(u, "://")
	if i := strings.IndexAny(host, "/?#"); i >= 0 {
		host = host[:i]
	}
	host = host[strings.LastIndex(host, "@")+1:]
	host, _, _ = strings.Cut(host, ":")
	if plain, err := url.PathUnescape(host); err == nil {
		host = plain
	}
	return !p.internalHost(host)
}

// startsAddress reports the beginnings linkify knows an address by.
func startsAddress(s string) bool {
	for _, prefix := range []string{"http:", "https:", "ftp:", "www."} {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

// internalAddressesInRuns is internalAddresses over the runs' joined text s,
// where starts are the offsets the later runs begin at. In markdown the mark
// that opens or closes a style lets linkify start right after it, so a run that
// begins like an address is set off by a space in the text linkify reads.
func (p trustLinkPolicy) internalAddressesInRuns(s string, starts []int) [][2]int {
	var read strings.Builder
	var spaces []int // where they are in the text read
	done := 0
	for _, at := range starts {
		if startsAddress(s[at:]) {
			read.WriteString(s[done:at])
			spaces = append(spaces, read.Len())
			read.WriteByte(' ')
			done = at
		}
	}
	read.WriteString(s[done:])
	out := p.internalAddresses(read.String())
	// Back to offsets in s; no address holds one of the spaces.
	before := 0
	for i := range out {
		for before < len(spaces) && spaces[before] < out[i][0] {
			before++
		}
		out[i][0] -= before
		out[i][1] -= before
	}
	return out
}

// dropInternalURLs removes, in place, every bare URL of this application from
// the text of a paragraph, as the link transformer removes an internal
// autolink. A URL may be split over several styled runs, so adjacent runs are
// read together; the label of a link that goes is read by itself. Code and the
// labels of links that stay are left as written.
func (p trustLinkPolicy) dropInternalURLs(inlines []export.Inline) {
	var run []*export.Inline // adjacent text
	flush := func() {
		var b strings.Builder
		var starts []int
		for i, in := range run {
			if i > 0 {
				starts = append(starts, b.Len())
			}
			b.WriteString((*in).(export.Text).Text)
		}
		s := b.String()
		drop := p.internalAddressesInRuns(s, starts)
		start, next := 0, 0 // next is the first range not yet behind us
		for _, in := range run {
			t := (*in).(export.Text)
			end := start + len(t.Text)
			var kept strings.Builder
			at := start
			for next < len(drop) && drop[next][0] < end {
				d := drop[next]
				if d[0] > at {
					kept.WriteString(s[at:d[0]])
				}
				at = max(at, min(d[1], end))
				if d[1] > end {
					break // it goes on in the next run
				}
				next++
			}
			kept.WriteString(s[at:end])
			t.Text = kept.String()
			*in = t
			start = end
		}
		run = run[:0]
	}
	var walk func([]export.Inline)
	walk = func(in []export.Inline) {
		for i := range in {
			switch v := in[i].(type) {
			case export.Text:
				if v.Code {
					flush()
				} else {
					run = append(run, &in[i])
				}
			case export.Link:
				flush()
				if !p.keepsLink(v.Href) {
					walk(v.Inlines)
					flush()
				}
			default:
				flush()
			}
		}
	}
	walk(inlines)
	flush()
}

// trustElement is a table element; with no tag it only groups its children.
type trustElement struct {
	ast.BaseBlock
	tag        string
	cols, rows int // spans of a cell
	// hidden leaves the element and all in it out of the text and the output.
	hidden bool
}

// editorTables are the tables the transformer put into nodes, as the elements
// that wrap each of them.
func editorTables(nodes []ast.Node) []*trustElement {
	var out []*trustElement
	for _, n := range nodes {
		_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
			if e, ok := c.(*trustElement); ok && entering && e.tag == "" {
				out = append(out, e)
				return ast.WalkSkipChildren, nil
			}
			return ast.WalkContinue, nil
		})
	}
	return out
}

// trustPre is a code block and trustCode a code span; unlike goldmark's own
// they hold their text in a String child, not in segments of the source.
type trustPre struct{ ast.BaseBlock }

type trustCode struct{ ast.BaseInline }

var (
	kindTrustElement = ast.NewNodeKind("TrustElement")
	kindTrustPre     = ast.NewNodeKind("TrustPre")
	kindTrustCode    = ast.NewNodeKind("TrustCode")
)

func (n *trustElement) Kind() ast.NodeKind { return kindTrustElement }
func (n *trustPre) Kind() ast.NodeKind     { return kindTrustPre }
func (n *trustCode) Kind() ast.NodeKind    { return kindTrustCode }

func (n *trustElement) Dump(src []byte, level int) { ast.DumpHelper(n, src, level, nil, nil) }
func (n *trustPre) Dump(src []byte, level int)     { ast.DumpHelper(n, src, level, nil, nil) }
func (n *trustCode) Dump(src []byte, level int)    { ast.DumpHelper(n, src, level, nil, nil) }

type trustTableRenderer struct{}

func (trustTableRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(kindTrustElement, renderTrustElement)
	reg.Register(kindTrustPre, renderTrustTags("<pre><code>", "</code></pre>\n"))
	reg.Register(kindTrustCode, renderTrustTags("<code>", "</code>"))
}

func renderTrustTags(open, end string) renderer.NodeRendererFunc {
	return func(w util.BufWriter, _ []byte, _ ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			_, _ = w.WriteString(open)
		} else {
			_, _ = w.WriteString(end)
		}
		return ast.WalkContinue, nil
	}
}

func renderTrustElement(w util.BufWriter, _ []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	n := node.(*trustElement)
	if n.hidden {
		return ast.WalkSkipChildren, nil
	}
	if n.tag == "" {
		return ast.WalkContinue, nil
	}
	if !entering {
		_, _ = w.WriteString("</" + n.tag + ">\n")
		return ast.WalkContinue, nil
	}
	_, _ = w.WriteString("<" + n.tag)
	if n.cols > 1 {
		_, _ = w.WriteString(` colspan="` + strconv.Itoa(n.cols) + `"`)
	}
	if n.rows > 1 {
		_, _ = w.WriteString(` rowspan="` + strconv.Itoa(n.rows) + `"`)
	}
	_, _ = w.WriteString(">\n")
	return ast.WalkContinue, nil
}
