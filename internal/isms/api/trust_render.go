package api

import (
	"bytes"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Anonymous trust center visitors get a document body as HTML rendered here,
// not as markdown for the browser to render. The body is the organization's
// own text, but its links point into the application (/risks/RISK-12,
// /<slug>/documents/x, same-host URLs), which would leak internal identifiers
// and lead nowhere for a visitor. The rewrite therefore happens on the parsed
// tree, never on the source or on the HTML:
//
//   - raw HTML in the body is omitted (no html.WithUnsafe), and goldmark drops
//     dangerous URL schemes. There are two exceptions: a <br> with no
//     attributes in text becomes a line break, and a table as the document
//     editor saves it is parsed and rebuilt as nodes (trust_table.go), where
//     the rules below apply to it;
//   - an internal link or image is reduced to its text (a bare internal URL has
//     no text but the URL, so it is dropped), except a link to a
//     document that is published in the same trust center, which becomes
//     <a data-trust-document="<public id>">text</a> with no href so the page
//     can route it in any hosting mode. If it showed nothing but an address,
//     it shows the document's title;
//   - external http(s) links and images and mailto links are kept; every other
//     scheme is reduced to its text, as is an address a browser would read
//     differently;
//   - internal means this application, and hosts that only work inside a
//     company or on one machine. An external address that carries an internal
//     one counts as internal;
//   - an internal address is also removed from text, from the text of a link
//     that stays, also where it begins before the link, and from alt text, and
//     a title holding one is left out. Code is left as written;
//   - a written address (autolink) is its own text: an email address stays a
//     mailto link, and any other external one that is no link stays readable.
//     An internal address stays hidden.

// trustLinkPolicy says which destinations are internal and which documents a
// link may point at.
type trustLinkPolicy struct {
	// Hosts that mean "this application": the deployment's apex host (and any
	// subdomain of it) and the organization's custom domain.
	ApexHost string
	OrgHost  string
	// Slug is the organization's slug, the optional first path segment of an
	// application URL.
	Slug string
	// Docs maps a lowercase document_id to the public id of its published,
	// servable trust center item.
	Docs map[string]string
	// DocTitles maps the public id of a published document to its title; the
	// card parser names the source of a bullet with it. Optional.
	DocTitles map[string]string

	// The hosts as mapped by withHosts.
	apex, org string
	mapped    bool
	// appHostsOnly leaves company hosts out of what an address carries.
	appHostsOnly bool
	// keepAll leaves every address in the text; see trustEmptiedByPolicy.
	keepAll bool
}

const trustDocAttr = "data-trust-document"

// renderTrustMarkdown renders markdown to HTML with the link policy applied.
func renderTrustMarkdown(src []byte, p trustLinkPolicy) (string, error) {
	md := newTrustMarkdown(p)
	var buf bytes.Buffer
	if err := md.Convert(src, &buf); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// newTrustMarkdown is the one goldmark pipeline for text served to visitors:
// the content parsers parse with it and render pieces of the tree with it, so
// a bullet or an answer gets exactly the rules of a document body.
func newTrustMarkdown(p trustLinkPolicy) goldmark.Markdown {
	p = p.withHosts()
	return goldmark.New(
		goldmark.WithExtensions(extension.Table, extension.Strikethrough, extension.TaskList),
		goldmark.WithParserOptions(
			parser.WithInlineParsers(util.Prioritized(trustLinkify{extension.NewLinkifyParser(), p}, 999)),
			parser.WithASTTransformers(
				// Tables first (lower runs earlier), so their links are rewritten too.
				util.Prioritized(&trustTableTransformer{}, 50),
				util.Prioritized(&trustLinkTransformer{policy: p}, 100),
			),
		),
		goldmark.WithRendererOptions(
			html.WithHardWraps(),
			renderer.WithNodeRenderers(
				util.Prioritized(trustLinkRenderer{}, 100),
				util.Prioritized(trustTableRenderer{}, 100),
			),
		),
	)
}

// trustBreakTag is the one inline tag that is read: <br> without attributes.
var trustBreakTag = regexp.MustCompile(`(?i)^<br\s*/?>$`)

type trustLinkTransformer struct{ policy trustLinkPolicy }

func (t *trustLinkTransformer) Transform(doc *ast.Document, reader text.Reader, pc parser.Context) {
	src := reader.Source()
	var nodes []ast.Node
	var breaks []*ast.RawHTML
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			switch n := n.(type) {
			case *ast.Link, *ast.Image, *ast.AutoLink:
				nodes = append(nodes, n)
			case *ast.RawHTML:
				if trustBreakTag.Match(n.Segments.Value(src)) {
					breaks = append(breaks, n)
				}
			}
		}
		return ast.WalkContinue, nil
	})
	// Before the images: an internal one is unwrapped below.
	for _, n := range breaks {
		replaceBreak(n)
	}
	if t.policy.keepAll {
		for _, n := range nodes {
			if i, ok := n.(*ast.Image); ok {
				if kind, _ := t.policy.classify(string(trimAddress(decodeMarkdown(i.Destination)))); kind != destKeep {
					unwrapNode(i)
				}
			}
		}
		return
	}
	// Links that show something now: one that loses all of it goes.
	var shown []*ast.Link
	for _, n := range nodes {
		if l, ok := n.(*ast.Link); ok && hasContent(l, src) {
			shown = append(shown, l)
		}
	}
	for i, n := range nodes {
		if l, ok := n.(*ast.AutoLink); ok && t.policy.goesOnEscaped(l, src) {
			l.Parent().ReplaceChild(l.Parent(), l, rawString(string(l.Label(src))))
			nodes[i] = &ast.AutoLink{} // nothing is left to judge
		}
	}
	t.policy.dropAddresses(doc, src)
	for _, n := range nodes {
		if n.Parent() == nil {
			continue
		}
		switch n := n.(type) {
		case *ast.Link:
			dest := n.Destination
			if _, literal := n.AttributeString(trustLiteralAttr); !literal {
				dest = decodeMarkdown(dest)
			}
			dest = trimAddress(dest)
			// The title of a link is written as it is, that of an image decoded.
			if t.policy.holdsAddress(string(n.Title)) || t.policy.holdsAddress(string(decodeText(n.Title))) {
				n.Title = nil
			}
			switch kind, docID := t.policy.classify(string(dest)); kind {
			case destKeep:
				n.Destination = dest
				n.SetAttributeString(trustLiteralAttr, true)
			case destDocument:
				if pub, ok := t.policy.Docs[docID]; ok {
					n.Destination = nil
					n.SetAttributeString(trustDocAttr, []byte(pub))
				} else {
					unwrapNode(n)
				}
			default:
				unwrapNode(n)
			}
		case *ast.Image:
			dest := trimAddress(decodeMarkdown(n.Destination))
			if kind, _ := t.policy.classify(string(dest)); kind != destKeep || isMailto(string(dest)) {
				unwrapNode(n)
				continue
			}
			// goldmark's image renderer decodes the destination: this makes it
			// write the value checked here.
			n.Destination = bytes.ReplaceAll(bytes.ReplaceAll(dest, []byte("&"), []byte("&amp;")), []byte(`\`), []byte("%5C"))
			if t.policy.holdsAddress(string(decodeText(n.Title))) {
				n.Title = nil
			}
		case *ast.AutoLink:
			// The URL of an email autolink has no mailto:, so classify would
			// read it as a path; goldmark's renderer adds the scheme.
			if n.AutoLinkType == ast.AutoLinkEmail {
				continue
			}
			u := string(n.URL(src))
			// linkify may end an address early and make its last host look
			// like a company one, which does not count when the whole address
			// was judged.
			_, whole := n.AttributeString(trustWholeAttr)
			policy := t.policy
			policy.appHostsOnly = whole
			// The label is read as typed text too: a sign a browser takes into
			// the host does not hide the address from a reader.
			if kind, _ := policy.classify(u); kind == destKeep && (whole || len(policy.internalAddresses(u)) == 0) {
				continue
			}
			// The label of an autolink is the URL itself: it is shown as text,
			// or, for an internal address, not at all.
			if whole || t.policy.showsAsText(u) {
				n.Parent().ReplaceChild(n.Parent(), n, rawString(string(n.Label(src))))
			} else {
				n.Parent().RemoveChild(n.Parent(), n)
			}
		}
	}
	// A link that became text may join the text around it to an address, and a
	// reader sees one that goes on in the text of a link that stays.
	if len(nodes) > 0 {
		for _, n := range nodes {
			if l, ok := n.(*ast.AutoLink); ok && l.Parent() != nil && t.policy.goesOnInLink(l, src) {
				l.Parent().ReplaceChild(l.Parent(), l, rawString(string(l.Label(src))))
			}
		}
		t.policy.dropFrom(doc, src, dropJoined)
		t.policy.dropFrom(doc, src, dropLinked)
	}
	for _, l := range slices.Backward(shown) {
		if l.Parent() != nil && !hasContent(l, src) && !t.policy.showTitle(l) {
			unwrapNode(l)
		}
	}
}

// goesOnEscaped reports that an autolink is only the start of an internal
// address, the rest of which is written with escapes that linkify does not read.
func (p trustLinkPolicy) goesOnEscaped(l *ast.AutoLink, src []byte) bool {
	next, ok := l.NextSibling().(*ast.Text)
	if !ok || l.AutoLinkType == ast.AutoLinkEmail {
		return false
	}
	v := next.Segment.Value(src)
	if len(v) == 0 || (v[0] != '&' && v[0] != '\\') {
		return false
	}
	label := string(l.Label(src))
	a, ok := p.addressAt(label+string(decodeText(v)), 0, nil)
	return ok && a.internal && a.end > len(label)
}

// goesOnInLink reports that an autolink is only the start of an address of this
// application, which goes on in the text of a link, or of a former one.
func (p trustLinkPolicy) goesOnInLink(l *ast.AutoLink, src []byte) bool {
	next := l.NextSibling()
	for next != nil && next.Type() == ast.TypeInline && next.HasChildren() {
		next = next.FirstChild()
	}
	var more string
	switch n := next.(type) {
	case *ast.Text:
		more = string(decodeText(n.Segment.Value(src)))
	case *ast.String:
		more = string(n.Value)
	}
	if more == "" || l.AutoLinkType == ast.AutoLinkEmail {
		return false
	}
	label := string(l.Label(src))
	a, ok := p.addressAt(label+more, 0, nil)
	p.appHostsOnly = true
	return ok && a.internal && a.end > len(label) && p.carriesInternal("//"+(label + more)[:a.end])
}

// showTitle gives a link to a published document, which showed nothing but an
// address, the document's title as its text.
func (p trustLinkPolicy) showTitle(l *ast.Link) bool {
	pub, ok := l.AttributeString(trustDocAttr)
	if !ok {
		return false
	}
	id, _ := pub.([]byte)
	title := p.DocTitles[string(id)]
	if title == "" || p.holdsAddress(title) {
		return false
	}
	l.RemoveChildren(l)
	l.AppendChild(l, rawString(title))
	return true
}

// showsAsText reports whether an autolink that is no link stays readable: its
// address must be external, and one that cannot be read for sure stays hidden.
//
//   - after // there must be a host in plain ASCII. A host of one name is not
//     enough for an address with a path, nor for the schemes read in typed text;
//   - without // the address must be plain ASCII with no path (tel:, urn:), and
//     not http(s);
//   - it must not name this application anywhere, and a web or ftp address
//     must be one that stays when typed as text;
//   - it must not hold "](": a link typed against an address is read as part
//     of it, with the link's target.
func (p trustLinkPolicy) showsAsText(u string) bool {
	if strings.Contains(u, "](") {
		return false
	}
	scheme, rest, _ := strings.Cut(u, ":")
	scheme = strings.ToLower(scheme)
	web := scheme == "http" || scheme == "https"
	if hostAndPath, ok := strings.CutPrefix(rest, "//"); ok {
		authority := hostAndPath
		if i := strings.IndexAny(authority, `/?#\`); i >= 0 {
			authority = authority[:i]
		}
		host, _, _ := strings.Cut(authority[strings.LastIndex(authority, "@")+1:], ":")
		host = unescapeValid(host)
		if host == "" || !plainASCII(host) || strings.ContainsAny(host, `/\`) {
			return false
		}
		if !strings.Contains(strings.Trim(host, "."), ".") && (web || scheme == "ftp" || hasSlash(hostAndPath)) {
			return false
		}
	} else if web || hasSlash(rest) || !plainASCII(unescapeValid(rest)) {
		return false
	}
	if (web || scheme == "ftp") && !p.keepsTypedURL(u) || len(p.internalAddresses(u)) > 0 {
		return false
	}
	read := strings.ToLower(u + " " + unescapeValid(u))
	for _, h := range []string{p.ApexHost, p.OrgHost} {
		if h != "" && strings.Contains(read, strings.ToLower(h)) {
			return false
		}
	}
	return true
}

func plainASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r > '~' })
}

// hasSlash reports a slash or backslash in s, written out or percent-encoded.
func hasSlash(s string) bool {
	return strings.ContainsAny(s+unescapeValid(s), `/\`)
}

// unescapeValid decodes every valid percent escape in s and leaves the rest,
// where url.PathUnescape gives up on the whole string.
func unescapeValid(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(v))
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// replaceBreak puts a line break in place of a <br> tag. The text of an image
// is one line, so there it is a space.
func replaceBreak(n ast.Node) {
	for p := n.Parent(); p != nil; p = p.Parent() {
		if _, ok := p.(*ast.Image); ok {
			n.Parent().ReplaceChild(n.Parent(), n, rawString(" "))
			return
		}
	}
	br := ast.NewTextSegment(text.NewSegment(0, 0))
	br.SetHardLineBreak(true)
	n.Parent().ReplaceChild(n.Parent(), n, br)
}

// unwrapNode replaces n with its children, so a link keeps its text and an
// image keeps its alt text.
func unwrapNode(n ast.Node) {
	p := n.Parent()
	for c := n.FirstChild(); c != nil; {
		next := c.NextSibling()
		n.RemoveChild(n, c)
		p.InsertBefore(p, n, c)
		c = next
	}
	p.RemoveChild(p, n)
}

type destKind int

const (
	destKeep     destKind = iota // fragment, mailto, or external http(s)
	destText                     // reduce to text
	destDocument                 // internal link that may point at a published document
)

// trimAddress cuts what a browser cuts from both ends of an address.
func trimAddress(b []byte) []byte {
	return bytes.TrimFunc(b, func(r rune) bool { return r <= ' ' })
}

func isMailto(dest string) bool {
	return strings.HasPrefix(strings.ToLower(dest), "mailto:")
}

// classify decides what happens to a link destination, given decoded as it will
// be written. For destDocument the second result is the lowercase document id
// the destination names.
func (p trustLinkPolicy) classify(dest string) (destKind, string) {
	// A fragment stays on the page however it is read.
	if strings.HasPrefix(dest, "#") {
		return destKeep, ""
	}
	u, ok := oneReading(dest)
	if dest == "" || !ok {
		return destText, ""
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "mailto":
		return destKeep, ""
	case "http", "https":
	case "":
		// Scheme-relative //host/path names a host; anything else is a path
		// into the application.
		if !strings.HasPrefix(dest, "//") {
			return p.internalPath(u.Path)
		}
	default:
		return destText, ""
	}
	switch p.hostKind(u.Hostname()) {
	case hostApp:
		return p.internalPath(u.Path)
	case hostPublic:
		if userinfo, _, rest := splitAddress(dest); !p.carriesInternal(userinfo) && !p.carriesInternal(rest) {
			return destKeep, ""
		}
	}
	return destText, ""
}

// internalPath classifies a path that is known to be inside the application.
func (p trustLinkPolicy) internalPath(path string) (destKind, string) {
	rest := strings.TrimPrefix(path, "/")
	if strings.HasPrefix(path, "/") && p.Slug != "" {
		if first, tail, ok := strings.Cut(rest, "/"); ok && strings.EqualFold(first, p.Slug) {
			rest = tail
		}
	}
	if !strings.HasPrefix(path, "/") {
		return destText, ""
	}
	if id, ok := strings.CutPrefix(rest, "documents/"); ok {
		id = strings.TrimSuffix(id, "/")
		if id != "" && !strings.Contains(id, "/") {
			return destDocument, strings.ToLower(id)
		}
	}
	return destText, ""
}

// trustLinkRenderer renders ast.Link like goldmark's own renderer, plus the
// hrefless data-trust-document form, which the stock renderer cannot emit
// because it always writes an href.
type trustLinkRenderer struct{}

func (trustLinkRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindLink, renderTrustLink)
}

func renderTrustLink(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	n := node.(*ast.Link)
	if !entering {
		_, _ = w.WriteString("</a>")
		return ast.WalkContinue, nil
	}
	if pub, ok := n.AttributeString(trustDocAttr); ok {
		_, _ = w.WriteString(`<a ` + trustDocAttr + `="`)
		if b, isBytes := pub.([]byte); isBytes {
			_, _ = w.Write(util.EscapeHTML(b))
		}
		_, _ = w.WriteString(`">`)
		return ast.WalkContinue, nil
	}
	_, _ = w.WriteString(`<a href="`)
	_, literal := n.AttributeString(trustLiteralAttr)
	dest := util.URLEscape(n.Destination, !literal)
	if !html.IsDangerousURL(dest) {
		_, _ = w.Write(util.EscapeHTML(dest))
	}
	_ = w.WriteByte('"')
	if n.Title != nil {
		_, _ = w.WriteString(` title="`)
		_, _ = w.Write(util.EscapeHTML(n.Title))
		_ = w.WriteByte('"')
	}
	_ = w.WriteByte('>')
	return ast.WalkContinue, nil
}
