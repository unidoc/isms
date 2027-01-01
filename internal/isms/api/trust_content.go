package api

import (
	"bytes"
	"context"
	"html"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
	"isms.sh/internal/isms/db"
	"isms.sh/internal/isms/store"
)

// Topic cards, the FAQ and the updates are ordinary documents published as
// trust center items of kind card, faq and update. Visitors get structured
// content parsed from the served version of the document (see trustServedContent),
// never from HEAD. The parsers below are pure: a markdown body and the link
// policy go in; content, warnings and an "unparseable" reason come out.
//
// Parsing is lenient per entry. A malformed entry is skipped with a warning, and
// a version is unparseable only when it yields no usable entry at all. Pieces
// longer than their cap are cut at a word boundary and rendered as escaped plain
// text, so truncation can never leave broken markup, and a cut is a warning,
// never a parse error. A body piece over its cap first loses its editor tables
// (see capped). A table too large to be shown at all is a warning too.

// Caps, counted in characters of the plain text of a piece.
const (
	trustCardMaxItems      = 12
	trustFAQMaxEntries     = 100
	trustUpdatesMaxNotices = 100

	trustCardItemMaxChars    = 300
	trustQuestionMaxChars    = 200
	trustAnswerMaxChars      = 3000
	trustNoticeTitleMaxChars = 200
	trustNoticeTextMaxChars  = 3000
)

// Reasons a version is unparseable for its kind.
const (
	trustUnparseableNoBullets = "no_bullets"
	trustUnparseableNoEntries = "no_entries"
	trustUnparseableNoNotices = "no_notices"
	trustUnparseableRender    = "render_failed"
)

// trustWarning is a machine-readable note for the manager about a skipped or cut
// piece. Index is the 1-based position of the piece in the document.
type trustWarning struct {
	Code  string `json:"code"`
	What  string `json:"what,omitempty"`
	Index int    `json:"index,omitempty"`
	Count int    `json:"count,omitempty"`
	Max   int    `json:"max,omitempty"`
}

type trustCardSource struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type trustCardItem struct {
	HTML   string           `json:"html"`
	Source *trustCardSource `json:"source"`
}

type trustFAQEntry struct {
	Question string `json:"question"`
	HTML     string `json:"html"`
}

type trustNotice struct {
	Date  string `json:"date"`
	Title string `json:"title"`
	HTML  string `json:"html"`
}

// trustContent is what a document parsed into; one of the slices is set,
// according to the kind.
type trustContent struct {
	Items   []trustCardItem
	Entries []trustFAQEntry
	Notices []trustNotice
}

// trustContentKind reports whether kind is a document-backed content kind.
func trustContentKind(kind string) bool {
	switch kind {
	case db.TrustKindCard, db.TrustKindFAQ, db.TrustKindUpdate:
		return true
	}
	return false
}

// trustContentKinds lists the document-backed content kinds.
var trustContentKinds = []string{db.TrustKindCard, db.TrustKindFAQ, db.TrustKindUpdate}

// parseTrustContent parses body for kind. A non-empty reason means the body is
// unparseable for the kind, and content is nil.
func parseTrustContent(kind, body string, p trustLinkPolicy) (content *trustContent, warnings []trustWarning, reason string) {
	switch kind {
	case db.TrustKindCard:
		return parseTrustCard(body, p)
	case db.TrustKindFAQ:
		return parseTrustFAQ(body, p)
	case db.TrustKindUpdate:
		return parseTrustUpdates(body, p)
	}
	return nil, nil, trustUnparseableNoEntries
}

// trustEmptiedByPolicy reports whether a body that does not parse for kind would
// if the link policy left every address in its text. Which addresses it removes
// depends on the hosts of the application and on what else is published.
func trustEmptiedByPolicy(kind, body string, p trustLinkPolicy) bool {
	p.keepAll = true
	_, _, reason := parseTrustContent(kind, body, p)
	return reason == ""
}

// trustTree is a parsed body with the means to render pieces of it.
type trustTree struct {
	md   goldmark.Markdown
	src  []byte
	root ast.Node
	p    trustLinkPolicy
}

func newTrustTree(body string, p trustLinkPolicy) *trustTree {
	md := newTrustMarkdown(p)
	src := []byte(body)
	return &trustTree{md: md, src: src, root: md.Parser().Parse(text.NewReader(src)), p: p}
}

// render renders each node and concatenates the results.
func (t *trustTree) render(nodes ...ast.Node) (string, error) {
	var buf bytes.Buffer
	for _, n := range nodes {
		if err := t.md.Renderer().Render(&buf, t.src, n); err != nil {
			return "", err
		}
	}
	return strings.TrimSpace(buf.String()), nil
}

func (t *trustTree) plain(nodes ...ast.Node) string {
	parts := make([]string, 0, len(nodes))
	for _, n := range nodes {
		if s := trustPlainText(n, t.src); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " ")
}

// trustPlainText is the text a reader sees in n, with whitespace collapsed:
// images, raw HTML, hidden tables and anything the link policy removed do not
// count.
func trustPlainText(n ast.Node, src []byte) string {
	var b strings.Builder
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			if c.Type() == ast.TypeBlock {
				b.WriteByte(' ')
			}
			return ast.WalkContinue, nil
		}
		switch c := c.(type) {
		case *ast.Text:
			b.Write(c.Segment.Value(src))
			if c.SoftLineBreak() || c.HardLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.String:
			b.Write(c.Value)
		case *ast.AutoLink:
			b.Write(c.Label(src))
		case *trustElement:
			if c.hidden {
				return ast.WalkSkipChildren, nil
			}
		case *ast.Image, *ast.RawHTML, *ast.HTMLBlock:
			return ast.WalkSkipChildren, nil
		case *ast.FencedCodeBlock, *ast.CodeBlock:
			lines := c.Lines()
			for i := 0; i < lines.Len(); i++ {
				seg := lines.At(i)
				b.Write(seg.Value(src))
				b.WriteByte(' ')
			}
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return strings.Join(strings.Fields(b.String()), " ")
}

// trustCut cuts s to at most max characters at the last word boundary before
// the cap (a hard cut when the first word alone is longer). cut reports whether
// anything was removed; the "..." marker is the caller's.
func trustCut(s string, max int) (out string, cut bool) {
	if utf8.RuneCountInString(s) <= max {
		return s, false
	}
	r := []rune(s)
	head := r[:max]
	if !unicode.IsSpace(r[max]) {
		for i := len(head) - 1; i > 0; i-- {
			if unicode.IsSpace(head[i]) {
				head = head[:i]
				break
			}
		}
	}
	return strings.TrimRightFunc(string(head), unicode.IsSpace), true
}

// trustCutHTML is the rendering of a piece that is over its cap: escaped plain
// text and an ellipsis, so none of its formatting or links survive.
func trustCutHTML(plain string, max int) string {
	cut, _ := trustCut(plain, max)
	return html.EscapeString(cut) + "..."
}

// capped renders the nodes of one piece within max characters of plain text,
// reporting whether something was left out. A piece over the cap is shown
// without its editor tables, so they do not flatten the text around them; what
// is left is cut like any text when it is still too long. A piece that is only
// tables (no text and no image besides them) has their text cut, so it does not
// vanish.
func (t *trustTree) capped(max int, nodes ...ast.Node) (h string, cut bool, err error) {
	if plain := t.plain(nodes...); utf8.RuneCountInString(plain) > max {
		cut = true
		tables := editorTables(nodes)
		for _, e := range tables {
			e.hidden = true
		}
		rest := t.plain(nodes...)
		if rest == "" && !trustHasImage(nodes) {
			for _, e := range tables {
				e.hidden = false
			}
			return trustCutHTML(plain, max), true, nil
		}
		if utf8.RuneCountInString(rest) > max {
			return trustCutHTML(rest, max), true, nil
		}
	}
	h, err = t.render(nodes...)
	return h, cut, err
}

// trustHasImage reports whether the nodes show an image outside a hidden table.
func trustHasImage(nodes []ast.Node) bool {
	found := false
	for _, n := range nodes {
		_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
			if e, ok := c.(*trustElement); ok && e.hidden {
				return ast.WalkSkipChildren, nil
			}
			if _, ok := c.(*ast.Image); ok && entering {
				found = true
			}
			return ast.WalkContinue, nil
		})
	}
	return found
}

// trustSourceOf is the first link in n to a published trust document.
func (t *trustTree) sourceOf(n ast.Node) *trustCardSource {
	var out *trustCardSource
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering || out != nil {
			return ast.WalkContinue, nil
		}
		if e, ok := c.(*trustElement); ok && e.hidden {
			return ast.WalkSkipChildren, nil
		}
		if l, ok := c.(*ast.Link); ok {
			if pub, ok := l.AttributeString(trustDocAttr); ok {
				if b, ok := pub.([]byte); ok {
					out = &trustCardSource{ID: string(b), Title: t.p.DocTitles[string(b)]}
				}
			}
		}
		return ast.WalkContinue, nil
	})
	return out
}

func trustChildren(n ast.Node) []ast.Node {
	var out []ast.Node
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		out = append(out, c)
	}
	return out
}

// ---- card ------------------------------------------------------------------

func parseTrustCard(body string, p trustLinkPolicy) (*trustContent, []trustWarning, string) {
	t := newTrustTree(body, p)
	var warns []trustWarning
	var items []trustCardItem
	index, total := 0, 0
	for _, top := range trustChildren(t.root) {
		list, ok := top.(*ast.List)
		if !ok || list.IsOrdered() {
			continue
		}
		for _, li := range trustChildren(list) {
			index++
			parts := trustChildren(li)
			plain := t.plain(parts...)
			tooLarge := hasLeftOutTable(parts)
			warnTooLarge := func() {
				if tooLarge {
					warns = append(warns, trustWarning{Code: "table_too_large", What: "item", Index: index})
				}
			}
			if plain == "" {
				warnTooLarge()
				warns = append(warns, trustWarning{Code: "card_empty_item", Index: index})
				continue
			}
			total++
			if len(items) >= trustCardMaxItems {
				continue
			}
			warnTooLarge()
			h, cut, err := t.capped(trustCardItemMaxChars, parts...)
			if err != nil {
				return nil, nil, trustUnparseableRender
			}
			if cut {
				warns = append(warns, trustWarning{Code: "truncated", What: "item", Index: index, Max: trustCardItemMaxChars})
			}
			// After capped: a link in a table that was left out is no source.
			item := trustCardItem{HTML: h, Source: t.sourceOf(li)}
			items = append(items, item)
		}
	}
	if total == 0 {
		return nil, warns, trustUnparseableNoBullets
	}
	if total > len(items) {
		warns = append(warns, trustWarning{Code: "too_many", What: "items", Count: total, Max: trustCardMaxItems})
	}
	return &trustContent{Items: items}, warns, ""
}

// ---- faq -------------------------------------------------------------------

// trustSections splits the top level of the tree at each level-2 heading. Text
// before the first one is not part of any section.
type trustSection struct {
	heading *ast.Heading
	body    []ast.Node
}

func (t *trustTree) sections() []trustSection {
	var out []trustSection
	for _, n := range trustChildren(t.root) {
		if h, ok := n.(*ast.Heading); ok && h.Level == 2 {
			out = append(out, trustSection{heading: h})
			continue
		}
		if len(out) > 0 {
			out[len(out)-1].body = append(out[len(out)-1].body, n)
		}
	}
	return out
}

func parseTrustFAQ(body string, p trustLinkPolicy) (*trustContent, []trustWarning, string) {
	t := newTrustTree(body, p)
	var warns []trustWarning
	var entries []trustFAQEntry
	total := 0
	for i, sec := range t.sections() {
		index := i + 1
		q := trustPlainText(sec.heading, t.src)
		if q == "" {
			warns = append(warns, trustWarning{Code: "faq_empty_question", Index: index})
			continue
		}
		answer := t.plain(sec.body...)
		tooLarge := hasLeftOutTable(sec.body)
		warnTooLarge := func() {
			if tooLarge {
				warns = append(warns, trustWarning{Code: "table_too_large", What: "answer", Index: index})
			}
		}
		if answer == "" {
			warnTooLarge()
			warns = append(warns, trustWarning{Code: "faq_empty_answer", Index: index})
			continue
		}
		total++
		if len(entries) >= trustFAQMaxEntries {
			continue
		}
		warnTooLarge()
		e := trustFAQEntry{Question: q}
		if cut, was := trustCut(q, trustQuestionMaxChars); was {
			e.Question = cut + "..."
			warns = append(warns, trustWarning{Code: "truncated", What: "question", Index: index, Max: trustQuestionMaxChars})
		}
		h, cut, err := t.capped(trustAnswerMaxChars, sec.body...)
		if err != nil {
			return nil, nil, trustUnparseableRender
		}
		if cut {
			warns = append(warns, trustWarning{Code: "truncated", What: "answer", Index: index, Max: trustAnswerMaxChars})
		}
		e.HTML = h
		entries = append(entries, e)
	}
	if total == 0 {
		return nil, warns, trustUnparseableNoEntries
	}
	if total > len(entries) {
		warns = append(warns, trustWarning{Code: "too_many", What: "entries", Count: total, Max: trustFAQMaxEntries})
	}
	return &trustContent{Entries: entries}, warns, ""
}

// ---- updates ---------------------------------------------------------------

var trustNoticeHeading = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})\s+(\S.*)$`)

func parseTrustUpdates(body string, p trustLinkPolicy) (*trustContent, []trustWarning, string) {
	t := newTrustTree(body, p)
	var warns []trustWarning
	type draft struct {
		date, title string
		index       int
		body        []ast.Node
	}
	var drafts []draft
	for i, sec := range t.sections() {
		index := i + 1
		m := trustNoticeHeading.FindStringSubmatch(trustPlainText(sec.heading, t.src))
		if m == nil {
			warns = append(warns, trustWarning{Code: "update_bad_heading", Index: index})
			continue
		}
		if _, err := time.Parse("2006-01-02", m[1]); err != nil {
			warns = append(warns, trustWarning{Code: "update_bad_date", Index: index})
			continue
		}
		drafts = append(drafts, draft{date: m[1], title: m[2], index: index, body: sec.body})
	}
	if len(drafts) == 0 {
		return nil, warns, trustUnparseableNoNotices
	}
	// Newest first; equal dates keep document order. Then the oldest go.
	sort.SliceStable(drafts, func(i, j int) bool { return drafts[i].date > drafts[j].date })
	total := len(drafts)
	if total > trustUpdatesMaxNotices {
		drafts = drafts[:trustUpdatesMaxNotices]
		warns = append(warns, trustWarning{Code: "too_many", What: "notices", Count: total, Max: trustUpdatesMaxNotices})
	}
	notices := make([]trustNotice, 0, len(drafts))
	for _, d := range drafts {
		n := trustNotice{Date: d.date, Title: d.title}
		if cut, was := trustCut(d.title, trustNoticeTitleMaxChars); was {
			n.Title = cut + "..."
			warns = append(warns, trustWarning{Code: "truncated", What: "title", Index: d.index, Max: trustNoticeTitleMaxChars})
		}
		h, cut, err := t.capped(trustNoticeTextMaxChars, d.body...)
		if err != nil {
			return nil, nil, trustUnparseableRender
		}
		if cut {
			warns = append(warns, trustWarning{Code: "truncated", What: "text", Index: d.index, Max: trustNoticeTextMaxChars})
		}
		if hasLeftOutTable(d.body) {
			warns = append(warns, trustWarning{Code: "table_too_large", What: "text", Index: d.index})
		}
		n.HTML = h
		notices = append(notices, n)
	}
	return &trustContent{Notices: notices}, warns, ""
}

// ---- resolver --------------------------------------------------------------

// trustParseFailure says that the newest approved version could not be read as
// the item's kind.
type trustParseFailure struct {
	Version string
	Reason  string
}

// trustContentResult is the outcome of resolving a content document. Content is
// nil when no approved version parses, or when Emptied is set. Failed is set when
// the newest approved version did not parse, whether or not an older one did.
type trustContentResult struct {
	// Newest is the newest approved version, parsed or not; nil when none.
	Newest *trustServedVersion
	Served *trustServedVersion
	// Emptied is the version that would be served, had the link policy not
	// removed all of it. Visitors then get nothing.
	Emptied  *trustServedVersion
	Content  *trustContent
	Warnings []trustWarning
	Failed   *trustParseFailure
}

// classification is that of the version visitors get, or would get once the link
// policy leaves something of it, as when a document it links to is published.
func (r *trustContentResult) classification() string {
	for _, v := range []*trustServedVersion{r.Served, r.Emptied} {
		if v != nil {
			return v.Classification
		}
	}
	return ""
}

// trustServedContent resolves what visitors get for a card, FAQ or updates
// document: the newest approved version that parses for kind. Each version is
// read at most once, and nothing is read past the version that parses.
//
// A version that is empty only because of the link policy ends the search too,
// and nothing is served. Publishing or unpublishing another document must not
// bring back an older version, which may be more sensitive than the one a
// manager agreed to show.
func (s *Server) trustServedContent(ctx context.Context, st *store.Store, orgID int, docID, kind string, p trustLinkPolicy) (*trustContentResult, error) {
	res := &trustContentResult{}
	newest := true
	err := s.trustWalkApproved(ctx, st, orgID, docID, func(v *trustServedVersion) (bool, error) {
		if res.Newest == nil {
			res.Newest = v
		}
		content, warns, reason := parseTrustContent(kind, v.Body, p)
		if reason != "" {
			if newest {
				res.Failed = &trustParseFailure{Version: v.Version, Reason: reason}
			}
			newest = false
			if trustEmptiedByPolicy(kind, v.Body, p) {
				res.Emptied = v
				return true, nil
			}
			return false, nil
		}
		res.Served, res.Content, res.Warnings = v, content, warns
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}
