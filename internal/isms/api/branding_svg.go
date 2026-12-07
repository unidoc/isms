package api

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
)

const (
	svgNamespace   = "http://www.w3.org/2000/svg"
	xlinkNamespace = "http://www.w3.org/1999/xlink"
	xmlNamespace   = "http://www.w3.org/XML/1998/namespace"
	xmlnsNamespace = "http://www.w3.org/2000/xmlns/"

	// maxSVGOutput is the upload limit plus a little slack; entity
	// expansion and re-encoding must not grow a file past it.
	maxSVGOutput      = 2<<20 + 1<<10
	maxSVGEntities    = 64
	maxSVGEntityValue = 1 << 10
)

// The reasons below go to the server log; they are fixed strings so no
// decoder text, and nothing from the uploaded file, ends up in a response.
var (
	errSVGNotWellFormed = errors.New("not well-formed")
	errSVGNotSVG        = errors.New("root element is not svg")
	errSVGEntity        = errors.New("uses a DTD entity")
	errSVGEmpty         = errors.New("empty")
	errSVGEncoding      = errors.New("unsupported encoding")
	errSVGTooLarge      = errors.New("too large")
)

// svgDroppedElements are removed with their whole subtree (compared by
// lower-case local name). style is not one of them: its text is sanitised
// by sanitizeSVGCSS instead.
var svgDroppedElements = map[string]bool{
	"script": true, "foreignobject": true, "iframe": true, "object": true,
	"embed": true, "applet": true, "handler": true, "listener": true,
}

// svgDroppedAttrs are not SVG presentation attributes and only carry URLs.
var svgDroppedAttrs = map[string]bool{
	"src": true, "action": true, "formaction": true, "data": true,
	"ping": true, // a click would POST to another origin
}

// svgIdentifierAttr reports the attributes that name things rather than
// style them. They only get the narrow check, so id="image(1)" survives;
// every other attribute value is read as CSS by a browser (presentation
// attributes, animation values) and gets the full one.
func svgIdentifierAttr(local string) bool {
	return local == "id" || local == "class" || strings.HasPrefix(local, "data-") || strings.HasPrefix(local, "aria-")
}

// maxSVGDepth is far deeper than any logo nests.
const maxSVGDepth = 512

type svgFrame struct {
	name    string
	scope   map[string]string // prefix -> namespace in force; shared with the parent unless this element declares
	dropped bool
	style   bool
}

// sanitizeSVG returns a well-formed, safe copy of an SVG document. It reads
// the raw tokens (strict syntax, no automatic entity or tag repair), follows
// namespace declarations itself and writes the tags by hand, so declarations
// are copied as written and never re-declared. Only elements in the SVG
// namespace survive, with attributes in no namespace, xlink, xml:space and
// xml:lang. Scripts, event handlers and external references are removed, and
// CSS is kept after sanitizeSVGCSS. Anything that is not a complete,
// namespace-well-formed SVG document is an error and no output is returned.
func sanitizeSVG(in []byte) ([]byte, error) {
	in = bytes.TrimPrefix(in, []byte("\xef\xbb\xbf"))
	if svgBadCharRef(in) {
		return nil, errSVGNotWellFormed
	}

	dec := xml.NewDecoder(bytes.NewReader(in))
	dec.Strict = true
	dec.AutoClose = nil
	dec.Entity = nil
	dec.CharsetReader = svgCharsetReader

	var out bytes.Buffer
	var stack []svgFrame
	var css strings.Builder
	rootSeen, rootClosed, doctypeSeen := false, false, false
	first := true
	// open is true while the last kept start tag has no closing > yet, so an
	// element with nothing written inside it is written as <x/>.
	open := false
	flush := func() {
		if open {
			out.WriteByte('>')
			open = false
		}
	}

	for {
		tok, err := dec.RawToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, svgDecodeErr(err)
		}

		wasFirst := first
		first = false
		switch t := tok.(type) {
		case xml.StartElement:
			if rootClosed || len(stack) >= maxSVGDepth {
				return nil, errSVGNotWellFormed
			}
			frame, tag, err := svgStart(t, stack, !rootSeen)
			if err != nil {
				return nil, err
			}
			rootSeen = true
			if tag != "" {
				flush()
				out.WriteString(tag)
				open = true
			}
			stack = append(stack, frame)

		case xml.EndElement:
			if len(stack) == 0 || stack[len(stack)-1].name != svgRawName(t.Name) {
				return nil, errSVGNotWellFormed
			}
			frame := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if !frame.dropped {
				text := ""
				if frame.style {
					text = sanitizeSVGCSS(css.String())
					css.Reset()
				}
				if open && text == "" {
					out.WriteString("/>")
					open = false
				} else {
					flush()
					svgWriteText(&out, text)
					out.WriteString("</")
					out.WriteString(frame.name)
					out.WriteByte('>')
				}
			}
			if len(stack) == 0 {
				rootClosed = true
			}

		case xml.CharData:
			if len(stack) == 0 {
				if len(bytes.TrimSpace(t)) > 0 {
					return nil, errSVGNotWellFormed
				}
				continue
			}
			top := stack[len(stack)-1]
			switch {
			case top.dropped:
			case top.style:
				css.Write(t)
			default:
				flush()
				svgWriteText(&out, string(t))
			}

		case xml.ProcInst:
			// The XML declaration is only valid as the very first token; it
			// is rewritten because the output is always UTF-8. A later one
			// would switch the decoder's charset mid-stream.
			if strings.EqualFold(t.Target, "xml") {
				if t.Target != "xml" || !wasFirst {
					return nil, errSVGNotWellFormed
				}
				out.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
			}

		case xml.Directive:
			// Only one DOCTYPE, before the root. It is never written out;
			// its literal entities are what the rest of the file may use.
			if rootSeen || doctypeSeen {
				return nil, errSVGNotWellFormed
			}
			doctypeSeen = true
			ents, err := svgParseDoctype(t, in)
			if err != nil {
				return nil, err
			}
			dec.Entity = ents
		}
		// Comments are dropped.

		if out.Len() > maxSVGOutput {
			return nil, errSVGTooLarge
		}
	}

	if !rootSeen {
		return nil, errSVGEmpty
	}
	if len(stack) > 0 {
		return nil, errSVGNotWellFormed
	}
	return out.Bytes(), nil
}

var svgCharRefRe = regexp.MustCompile(`&#(?:[xX]([0-9a-fA-F]+)|([0-9]+));`)

// svgBadCharRef reports a numeric character reference to a surrogate, which
// the decoder would silently turn into U+FFFD.
func svgBadCharRef(in []byte) bool {
	if !bytes.Contains(in, []byte("&#")) {
		return false
	}
	for _, m := range svgCharRefRe.FindAllSubmatch(in, -1) {
		digits, base := string(m[2]), 10
		if len(m[1]) > 0 {
			digits, base = string(m[1]), 16
		}
		n, err := strconv.ParseUint(digits, base, 32)
		if err == nil && n >= 0xd800 && n <= 0xdfff {
			return true
		}
	}
	return false
}

// svgDecodeErr maps a decoder error to one of the fixed reasons.
func svgDecodeErr(err error) error {
	if errors.Is(err, errSVGEncoding) {
		return errSVGEncoding
	}
	var se *xml.SyntaxError
	if errors.As(err, &se) {
		const p = "invalid character entity &"
		if rest, ok := strings.CutPrefix(se.Msg, p); ok && !strings.HasPrefix(rest, "#") && strings.HasSuffix(rest, ";") {
			return errSVGEntity
		}
	}
	return errSVGNotWellFormed
}

// svgCharsetReader accepts the two legacy encodings design tools write.
func svgCharsetReader(label string, r io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "utf-8", "utf8":
		return r, nil
	case "iso-8859-1", "iso8859-1", "iso_8859-1", "latin1", "l1":
		return charmap.ISO8859_1.NewDecoder().Reader(r), nil
	case "windows-1252", "cp1252":
		return charmap.Windows1252.NewDecoder().Reader(r), nil
	}
	return nil, errSVGEncoding
}

func isXMLSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\r' || c == '\n' }

// svgParseDoctype reads the entities of a DOCTYPE directive. The external id
// is ignored (never fetched); the internal subset may only hold general
// entities with literal values that contain no markup or references, so
// expanding them cannot nest. Anything else is refused.
func svgParseDoctype(dir, in []byte) (map[string]string, error) {
	s, ok := strings.CutPrefix(string(dir), "DOCTYPE")
	if !ok {
		return nil, errSVGNotWellFormed
	}
	i := 0
	var q byte
	for ; i < len(s); i++ {
		c := s[i]
		if q != 0 {
			if c == q {
				q = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			q = c
		} else if c == '[' {
			break
		}
	}
	if i >= len(s) {
		return nil, nil
	}
	rest := strings.TrimRight(s[i+1:], " \t\r\n")
	if !strings.HasSuffix(rest, "]") {
		return nil, errSVGEntity
	}
	rest = rest[:len(rest)-1]

	ents := map[string]string{}
	trim := func(s string) string { return strings.TrimLeft(s, " \t\r\n") }
	for {
		rest = trim(rest)
		if rest == "" {
			break
		}
		rest, ok = strings.CutPrefix(rest, "<!ENTITY")
		if !ok || rest == "" || !isXMLSpace(rest[0]) {
			return nil, errSVGEntity
		}
		rest = trim(rest)
		n := 0
		for n < len(rest) {
			c := rest[n]
			if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || n > 0 && (c >= '0' && c <= '9' || c == '.' || c == '-') {
				n++
				continue
			}
			break
		}
		if n == 0 || n == len(rest) || !isXMLSpace(rest[n]) {
			return nil, errSVGEntity // also refuses parameter entities (%)
		}
		name := rest[:n]
		rest = trim(rest[n:])
		if rest == "" || rest[0] != '"' && rest[0] != '\'' {
			return nil, errSVGEntity // SYSTEM, PUBLIC, NDATA
		}
		end := strings.IndexByte(rest[1:], rest[0])
		if end < 0 {
			return nil, errSVGEntity
		}
		val := rest[1 : 1+end]
		rest = trim(rest[2+end:])
		if rest == "" || rest[0] != '>' {
			return nil, errSVGEntity
		}
		rest = rest[1:]
		if len(val) > maxSVGEntityValue || strings.ContainsAny(val, "&<%") {
			return nil, errSVGEntity
		}
		if _, dup := ents[name]; !dup {
			if len(ents) >= maxSVGEntities {
				return nil, errSVGEntity
			}
			ents[name] = val
		}
	}

	// A value is expanded at every reference; bound the total.
	total := 0
	for name, val := range ents {
		total += bytes.Count(in, []byte("&"+name+";")) * len(val)
		if total > maxSVGOutput {
			return nil, errSVGTooLarge
		}
	}
	return ents, nil
}

func svgRawName(n xml.Name) string {
	if n.Space == "" {
		return n.Local
	}
	return n.Space + ":" + n.Local
}

// svgLookup resolves a prefix ("" is the default namespace) in a scope.
func svgLookup(scope map[string]string, prefix string) (string, bool) {
	if prefix == "xml" {
		return xmlNamespace, true
	}
	if ns, ok := scope[prefix]; ok {
		return ns, true
	}
	return "", prefix == ""
}

// svgStart checks a start tag for namespace well-formedness, decides whether
// its subtree is dropped and renders the tag without its closing ">" (empty
// when dropped).
func svgStart(t xml.StartElement, stack []svgFrame, root bool) (svgFrame, string, error) {
	frame := svgFrame{name: svgRawName(t.Name)}
	decls := map[string]string{}
	if strings.Contains(t.Name.Local, ":") {
		return frame, "", errSVGNotWellFormed
	}

	// Declarations first: they scope the element's own name and attributes.
	rawSeen := make(map[string]bool, len(t.Attr))
	for _, a := range t.Attr {
		raw := svgRawName(a.Name)
		if rawSeen[raw] || strings.Contains(a.Name.Local, ":") {
			return frame, "", errSVGNotWellFormed
		}
		rawSeen[raw] = true
		switch {
		case a.Name.Space == "" && a.Name.Local == "xmlns":
			if a.Value == xmlNamespace || a.Value == xmlnsNamespace {
				return frame, "", errSVGNotWellFormed
			}
			decls[""] = a.Value
		case a.Name.Space == "xmlns":
			p := a.Name.Local
			if p == "xmlns" || a.Value == "" || a.Value == xmlnsNamespace || (p == "xml") != (a.Value == xmlNamespace) {
				return frame, "", errSVGNotWellFormed
			}
			decls[p] = a.Value
		}
	}
	addDefault := false
	if root && t.Name.Space == "" {
		if _, ok := decls[""]; !ok {
			decls[""] = svgNamespace
			addDefault = true
		}
	}

	parent := svgFrame{}
	if len(stack) > 0 {
		parent = stack[len(stack)-1]
	}
	frame.scope = parent.scope
	if len(decls) > 0 {
		frame.scope = make(map[string]string, len(parent.scope)+len(decls))
		for k, v := range parent.scope {
			frame.scope[k] = v
		}
		for k, v := range decls {
			frame.scope[k] = v
		}
	}

	ns, ok := svgLookup(frame.scope, t.Name.Space)
	if !ok {
		return frame, "", errSVGNotWellFormed
	}
	if root && (ns != svgNamespace || t.Name.Local != "svg") {
		return frame, "", errSVGNotSVG
	}
	frame.dropped = parent.dropped || parent.style || ns != svgNamespace || svgDropElement(t)
	frame.style = !frame.dropped && strings.EqualFold(t.Name.Local, "style")

	var b bytes.Buffer
	seen := make(map[[2]string]bool, len(t.Attr))
	needXlink := false
	for _, a := range t.Attr {
		isDecl := a.Name.Space == "xmlns" || (a.Name.Space == "" && a.Name.Local == "xmlns")
		ans := ""
		switch {
		case isDecl:
		case a.Name.Space == "":
		default:
			var ok bool
			ans, ok = svgLookup(frame.scope, a.Name.Space)
			if !ok {
				if a.Name.Space != "xlink" {
					return frame, "", errSVGNotWellFormed
				}
				ans = xlinkNamespace
			}
			key := [2]string{ans, a.Name.Local}
			if seen[key] {
				return frame, "", errSVGNotWellFormed
			}
			seen[key] = true
		}
		if a.Name.Space == "" && !isDecl {
			key := [2]string{"", a.Name.Local}
			if seen[key] {
				return frame, "", errSVGNotWellFormed
			}
			seen[key] = true
		}
		if frame.dropped {
			continue
		}

		val := a.Value
		if !isDecl {
			local := strings.ToLower(a.Name.Local)
			allowed := ans == "" || ans == xlinkNamespace ||
				(ans == xmlNamespace && (a.Name.Local == "space" || a.Name.Local == "lang"))
			if !allowed || strings.HasPrefix(local, "on") || svgDroppedAttrs[local] {
				continue
			}
			switch {
			case local == "href":
				v, ok := svgHref(val)
				if !ok || attrUnsafe(v) {
					continue
				}
				val = v
			case local == "style" && ans == "":
				val = sanitizeSVGCSS(val)
				if strings.TrimSpace(val) == "" {
					continue
				}
			case svgIdentifierAttr(local):
				if attrUnsafe(val) {
					continue
				}
			default:
				if cssUnsafe(val) {
					continue
				}
			}
			if ans == xlinkNamespace && a.Name.Space == "xlink" {
				if _, bound := svgLookup(frame.scope, "xlink"); !bound {
					needXlink = true
				}
			}
		}
		b.WriteByte(' ')
		b.WriteString(svgRawName(a.Name))
		b.WriteString(`="`)
		svgWriteAttr(&b, val)
		b.WriteByte('"')
	}
	if frame.dropped {
		return frame, "", nil
	}
	if addDefault {
		b.WriteString(` xmlns="` + svgNamespace + `"`)
	}
	if needXlink {
		// SVG copied out of HTML uses xlink: without declaring it.
		sc := make(map[string]string, len(frame.scope)+1)
		for k, v := range frame.scope {
			sc[k] = v
		}
		sc["xlink"] = xlinkNamespace
		frame.scope = sc
		b.WriteString(` xmlns:xlink="` + xlinkNamespace + `"`)
	}
	return frame, "<" + frame.name + b.String(), nil
}

// svgWriteText escapes & and <, and > only where it would end a CDATA
// section; everything else is written as is.
func svgWriteText(w *bytes.Buffer, s string) {
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '&':
			w.WriteString("&amp;")
		case '<':
			w.WriteString("&lt;")
		case '\r':
			w.WriteString("&#13;") // a raw one would read back as \n
		case '>':
			if b := w.Bytes(); len(b) >= 2 && b[len(b)-1] == ']' && b[len(b)-2] == ']' {
				w.WriteString("&gt;")
			} else {
				w.WriteByte('>')
			}
		default:
			w.WriteByte(c)
		}
	}
}

func svgWriteAttr(w *bytes.Buffer, s string) {
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '&':
			w.WriteString("&amp;")
		case '<':
			w.WriteString("&lt;")
		case '"':
			w.WriteString("&quot;")
		case '\t':
			w.WriteString("&#9;")
		case '\n':
			w.WriteString("&#10;")
		case '\r':
			w.WriteString("&#13;")
		default:
			w.WriteByte(c)
		}
	}
}

// svgDropElement reports whether the element is removed with its subtree
// because of what it is, not where it sits.
func svgDropElement(t xml.StartElement) bool {
	local := strings.ToLower(t.Name.Local)
	if svgDroppedElements[local] {
		return true
	}
	if local == "set" || strings.HasPrefix(local, "animate") {
		for _, a := range t.Attr {
			if strings.ToLower(a.Name.Local) != "attributename" {
				continue
			}
			v := strings.ToLower(strings.TrimSpace(a.Value))
			if strings.HasSuffix(v, "href") || strings.HasPrefix(v, "on") {
				return true
			}
		}
	}
	return false
}

// svgHref returns the value to write for an href attribute, or false when it
// is dropped. Whitespace and control characters are removed before the check
// and from the result, so what is checked is what is stored ("java&#9;script:"
// is read as javascript: by some parsers). Only fragments and base64 raster
// data URLs pass.
func svgHref(v string) (string, bool) {
	v = strings.Map(func(r rune) rune {
		if r <= ' ' || r == 0x7f || unicode.IsSpace(r) {
			return -1
		}
		return r
	}, v)
	lower := strings.ToLower(v)
	if strings.HasPrefix(lower, "#") {
		return v, true
	}
	for _, mime := range []string{"png", "jpeg", "jpg", "gif", "webp"} {
		if strings.HasPrefix(lower, "data:image/"+mime+";base64,") {
			return v, true
		}
	}
	return "", false
}

const maxCSSDepth = 16

// cssBlocked are keywords that never belong in a logo stylesheet. They are
// matched after CSS escapes, whitespace and case are normalised.
var cssBlocked = []string{
	"@import", "expression(", "javascript:", "vbscript:", "-moz-binding",
	"behavior:", "behaviour:", "image-set(", "image(", "src(",
}

// sanitizeSVGCSS removes what could load or run something from a stylesheet
// or a style attribute: @import rules and any declaration or rule that holds
// url() other than url(#id), expression(), a script URL, -moz-binding or
// behavior. Comments are removed first so they cannot split a keyword. It
// never returns more text than it was given.
func sanitizeSVGCSS(css string) string {
	return sanitizeCSSList(stripCSSComments(css), 0)
}

func stripCSSComments(s string) string {
	if !strings.Contains(s, "/*") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '/' && i+1 < len(s) && s[i+1] == '*' {
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				break
			}
			i += end + 4
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// sanitizeCSSList handles a sequence of declarations and rules.
func sanitizeCSSList(s string, depth int) string {
	var out strings.Builder
	for len(s) > 0 {
		i := scanCSS(s)
		unit := s[:i]
		if i == len(s) {
			if !cssUnsafe(unit) {
				out.WriteString(unit)
			}
			break
		}
		switch s[i] {
		case ';':
			if !cssUnsafe(unit) {
				out.WriteString(s[:i+1])
			}
			s = s[i+1:]
		case '}':
			s = s[i+1:] // stray close
		default: // '{'
			rest := s[i+1:]
			j := scanCSSBlockEnd(rest)
			if depth < maxCSSDepth && !cssUnsafe(unit) {
				out.WriteString(unit)
				out.WriteByte('{')
				out.WriteString(sanitizeCSSList(rest[:j], depth+1))
				if j < len(rest) {
					out.WriteByte('}')
				}
			}
			if j < len(rest) {
				j++
			}
			s = rest[j:]
		}
	}
	return out.String()
}

// scanCSS returns the index of the next ';', '{' or '}' outside strings,
// parentheses and escapes, or len(s).
func scanCSS(s string) int {
	paren := 0
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\':
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '(':
			paren++
		case c == ')':
			if paren > 0 {
				paren--
			}
		case paren == 0 && (c == ';' || c == '{' || c == '}'):
			return i
		}
	}
	return len(s)
}

// scanCSSBlockEnd returns the index of the '}' that closes a block whose
// body starts at s, or len(s) when it is not closed.
func scanCSSBlockEnd(s string) int {
	depth := 0
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\':
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '{':
			depth++
		case c == '}':
			if depth == 0 {
				return i
			}
			depth--
		}
	}
	return len(s)
}

// cssNorm lower-cases s and removes whitespace and CSS escapes, the form in
// which keywords and urls are compared.
func cssNorm(s string) string {
	return strings.Map(func(r rune) rune {
		if r <= ' ' || r == 0x7f || unicode.IsSpace(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, cssUnescape(s))
}

// cssBadURL reports a url( in a normalised value that is not a #fragment.
func cssBadURL(v string) bool {
	for rest := v; ; {
		i := strings.Index(rest, "url(")
		if i < 0 {
			return false
		}
		rest = strings.TrimLeft(rest[i+4:], `"'`)
		if !strings.HasPrefix(rest, "#") {
			return true
		}
	}
}

// cssUnsafe reports whether a declaration, rule header or CSS-valued
// attribute holds a blocked keyword or a url() that is not a #fragment.
func cssUnsafe(s string) bool {
	v := cssNorm(s)
	blocked := cssWithoutFragmentURLs(v)
	for _, k := range cssBlocked {
		if strings.Contains(blocked, k) {
			return true
		}
	}
	return cssBadURL(v)
}

// cssWithoutFragmentURLs cuts real url(#id) references out of a normalised
// value, so an id like image(1) inside a reference does not trip the keyword
// list. Only an exact reference is cut: an unquoted one has no quote between
// "url(#" and the first ")", a quoted one is url("#...") or url('#...') with
// the closing quote right before ")". CSS strings are copied as they are, so
// a "url(#" inside a string never swallows what follows it. Anything that does
// not match stays visible to the keyword check.
func cssWithoutFragmentURLs(v string) string {
	if !strings.Contains(v, "url(") {
		return v
	}
	var b strings.Builder
	for i := 0; i < len(v); {
		c := v[i]
		if c == '"' || c == '\'' {
			end := len(v)
			if j := strings.IndexByte(v[i+1:], c); j >= 0 {
				end = i + 1 + j + 1
			}
			b.WriteString(v[i:end])
			i = end
			continue
		}
		if strings.HasPrefix(v[i:], "url(") {
			if n := cssFragmentURLLen(v[i+4:]); n > 0 {
				i += 4 + n
				continue
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

// cssFragmentURLLen returns the length of "#id)", "\"#id\")" or "'#id')" at
// the start of rest (what follows "url("), or 0 when it is none of them.
func cssFragmentURLLen(rest string) int {
	switch {
	case strings.HasPrefix(rest, "#"):
		if j := strings.IndexAny(rest, `)"'`); j >= 0 && rest[j] == ')' {
			return j + 1
		}
	case strings.HasPrefix(rest, `"#`), strings.HasPrefix(rest, `'#`):
		if j := strings.IndexByte(rest[1:], rest[0]); j >= 0 && strings.HasPrefix(rest[1+j+1:], ")") {
			return 1 + j + 2
		}
	}
	return 0
}

// attrUnsafe is the check for every other attribute: only a url() that is
// not a #fragment and a script scheme count, so ids like "image(1)" stay.
func attrUnsafe(s string) bool {
	v := cssNorm(s)
	return cssBadURL(v) || strings.Contains(v, "javascript:") || strings.Contains(v, "vbscript:")
}

// cssUnescape resolves CSS escapes (\6c, \6c followed by one space, \x).
func cssUnescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			i++
			continue
		}
		i++
		if i >= len(s) {
			break
		}
		j := i
		for j < len(s) && j-i < 6 && isHexDigit(s[j]) {
			j++
		}
		if j > i {
			n, _ := strconv.ParseUint(s[i:j], 16, 32)
			r := rune(n)
			if r == 0 || r > unicode.MaxRune || (r >= 0xd800 && r <= 0xdfff) {
				r = utf8.RuneError
			}
			b.WriteRune(r)
			i = j
			if i+1 < len(s) && s[i] == '\r' && s[i+1] == '\n' {
				i += 2
			} else if i < len(s) && strings.IndexByte(" \t\r\n\f", s[i]) >= 0 {
				i++
			}
			continue
		}
		if s[i] == '\n' {
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		b.WriteRune(r)
		i += size
	}
	return b.String()
}

func isHexDigit(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}
