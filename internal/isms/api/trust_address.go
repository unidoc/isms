package api

import (
	"bytes"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	"golang.org/x/net/idna"
)

// How the trust center reads an address, wherever it is written: which host a
// browser would open, and where an address stands in text.

type hostKind int

const (
	hostPublic     hostKind = iota
	hostApp                 // this application
	hostCompany             // reachable only inside a company or on one machine
	hostUnreadable          // no name a browser would open
)

// trustIDNA maps a host name as browsers do.
var trustIDNA = idna.New(idna.MapForLookup(), idna.Transitional(false), idna.StrictDomainName(false), idna.CheckHyphens(false))

// mapHost is the form hosts are compared in.
func mapHost(host string) (string, bool) {
	host = unescapeValid(host)
	if strings.Contains(host, ":") {
		addr, err := netip.ParseAddr(host)
		if err != nil {
			return "", false
		}
		return addr.Unmap().String(), true
	}
	host, err := trustIDNA.ToASCII(host)
	host = strings.TrimRight(strings.ToLower(host), ".")
	forbidden := func(r rune) bool { return r <= ' ' || r == 0x7f || strings.ContainsRune(`#%/:<>?@[\]^|`, r) }
	if err != nil || host == "" || strings.ContainsFunc(host, forbidden) {
		return "", false
	}
	return host, true
}

// withHosts maps the configured hosts, once for all addresses of a text.
func (p trustLinkPolicy) withHosts() trustLinkPolicy {
	configured := func(h string) string {
		if name, _, err := net.SplitHostPort(h); err == nil {
			h = name
		}
		h, _ = mapHost(h)
		return h
	}
	p.apex, p.org, p.mapped = configured(p.ApexHost), configured(p.OrgHost), true
	return p
}

func (p trustLinkPolicy) hostKind(host string) hostKind {
	if !p.mapped {
		p = p.withHosts()
	}
	own := func(h string) bool {
		return p.apex != "" && (h == p.apex || strings.HasSuffix(h, "."+p.apex)) || p.org != "" && h == p.org
	}
	name, ok := mapHost(host)
	if !ok {
		// A browser opens nothing, but the own name is there to read.
		visible := strings.Map(func(r rune) rune {
			if unicode.Is(unicode.Cf, r) {
				return -1
			}
			return r
		}, unescapeValid(host))
		if name, ok = mapHost(visible); ok && own(name) {
			return hostApp
		}
		return hostUnreadable
	}
	if own(name) {
		return hostApp
	}
	if companyHost(name) {
		return hostCompany
	}
	return hostPublic
}

// companyHost reports a mapped host that means nothing outside: a private or
// local address, a name without a dot or under a local suffix. A browser reads
// a name whose last label is a number as an IPv4 address, so one that is not
// written as four decimal parts counts too.
func companyHost(host string) bool {
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsUnspecified()
	}
	last := host[strings.LastIndex(host, ".")+1:]
	digits := "0123456789"
	number, hex := strings.CutPrefix(last, "0x")
	if hex {
		digits += "abcdef"
	}
	if last == host || (last != "" && strings.Trim(number, digits) == "") {
		return true
	}
	return slices.Contains([]string{"localhost", "local", "internal", "lan"}, last) ||
		host == "home.arpa" || strings.HasSuffix(host, ".home.arpa")
}

// splitAddress takes an address with // apart, without judging it.
func splitAddress(u string) (userinfo, host, rest string) {
	_, after, ok := strings.Cut(u, "//")
	if !ok {
		return "", "", ""
	}
	authority := after
	if i := strings.IndexAny(after, `/?#\`); i >= 0 {
		authority, rest = after[:i], after[i:]
	}
	if i := strings.LastIndex(authority, "@"); i >= 0 {
		userinfo, authority = authority[:i], authority[i+1:]
	}
	if v6, ok := strings.CutPrefix(authority, "["); ok {
		host, _, _ = strings.Cut(v6, "]")
	} else {
		host, _, _ = strings.Cut(authority, ":")
	}
	return userinfo, host, rest
}

// dotVariants are the other full stops a browser reads as the dot of a host.
const dotVariants = "。．｡"

// hostRune reports a rune that can go on a host name. Symbols such as emoji
// can; punctuation, arrows and signs of mathematics cannot.
func hostRune(r rune) bool {
	if r < utf8.RuneSelf {
		return asciiAlnum(r) || strings.ContainsRune(".-_%", r)
	}
	return !unicode.IsPunct(r) && !unicode.IsSpace(r) && !unicode.IsControl(r) && !unicode.Is(unicode.Sm, r) &&
		(r < '←' || r > '⇿')
}

func asciiAlnum(r rune) bool {
	return r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
}

// hostLength is how far the host name at the start of s goes. One of the
// dotVariants belongs to it only with more of the name behind it.
func hostLength(s string) int {
	for i, r := range s {
		if hostRune(r) {
			continue
		}
		if strings.ContainsRune(dotVariants, r) {
			next, _ := utf8.DecodeRuneInString(s[i+utf8.RuneLen(r):])
			if asciiAlnum(next) || (next >= '0' && next <= 'z') {
				continue
			}
		}
		return i
	}
	return len(s)
}

// partOfName reports that the first n bytes of s, which read as a company host
// of one name, are the start of a public one: a browser takes these signs for
// part of a name, and placeholders are written with them.
func (p trustLinkPolicy) partOfName(s string, n int) bool {
	const signs = "=+~$&!*{}"
	if n == len(s) || strings.IndexByte(signs, s[n]) < 0 || strings.Contains(s[:n], ".") || p.hostKind(s[:n]) != hostCompany {
		return false
	}
	end := n
	for end < len(s) && end < 255 { // the longest name there is
		r, size := utf8.DecodeRuneInString(s[end:])
		if !hostRune(r) && !strings.ContainsRune(signs, r) {
			break
		}
		end += size
	}
	return strings.Contains(s[n:end], ".")
}

// userinfoByte reports a byte of the user information before a typed host.
func userinfoByte(c byte) bool {
	return asciiAlnum(rune(c)) || strings.IndexByte("-._~%!$'*+:", c) >= 0
}

// addressPrefix is the length of the beginning of an address at s[i:], and 0
// when none begins there. www. counts only where a word starts.
func addressPrefix(s string, i int) int {
	var prefixes []string
	switch s[i] | 0x20 {
	case 'h':
		prefixes = []string{"http://", "https://"}
	case 'f':
		prefixes = []string{"ftp://"}
	case 'w':
		if i > 0 && (asciiAlnum(rune(s[i-1])) || s[i-1] == '@') {
			return 0
		}
		prefixes = []string{"www."}
	}
	for _, prefix := range prefixes {
		if len(s)-i >= len(prefix) && strings.EqualFold(s[i:i+len(prefix)], prefix) {
			return len(prefix)
		}
	}
	return 0
}

// pathEnd reports a rune that ends the path of a typed address.
func pathEnd(r rune) bool {
	if unicode.IsSpace(r) || unicode.IsControl(r) || r == '<' || r == '>' || r == '"' {
		return true
	}
	// Dashes, bullets and arrows between words, closing and quoting marks, and
	// the punctuation of CJK text.
	if strings.ContainsRune("–—―…•،؛", r) || r >= '←' && r <= '⇿' {
		return true
	}
	return r >= utf8.RuneSelf && (unicode.In(r, unicode.Pe, unicode.Pf, unicode.Pi) || r == '„' || r == '‚' ||
		unicode.IsPunct(r) && (r >= 0x3000 && r <= 0x303f || r >= 0xff00 && r <= 0xff65))
}

// typedAddress is an address as it stands in text.
type typedAddress struct {
	end      int
	internal bool
}

// addressAt reads the address that begins at s[i:]. bounds are the offsets, in
// order, at which another style begins: an address may go on over one, but a
// new one may begin there, and so may text written against a host.
func (p trustLinkPolicy) addressAt(s string, i int, bounds []int) (typedAddress, bool) {
	none := typedAddress{}
	n := addressPrefix(s, i)
	if n == 0 {
		return none, false
	}
	www := n == len("www.")
	h := i + n // where the host begins
	if www {
		h = i
	} else {
		for u := h; u < len(s); u++ {
			if s[u] == '@' {
				h = u + 1
			} else if !userinfoByte(s[u]) {
				break
			}
		}
	}
	var j int // where it ends
	if h < len(s) && s[h] == '[' {
		c := strings.IndexByte(s[h:min(len(s), h+64)], ']') // as long as an address gets
		if c < 0 {
			return none, false
		}
		if _, err := netip.ParseAddr(s[h+1 : h+c]); err != nil {
			return none, false // a placeholder in brackets
		}
		j = h + c + 1
	} else {
		j = h + hostLength(s[h:])
	}
	if strings.Trim(s[h:j], ".-_%") == "" || p.partOfName(s[h:], j-h) {
		return none, false
	}
	if www {
		if name, ok := mapHost(s[h:j]); ok && strings.Count(name, ".") < 2 {
			return none, false
		}
	}
	end := j
	if end < len(s) && s[end] == ':' {
		k := end + 1
		for k < len(s) && s[k] >= '0' && s[k] <= '9' {
			k++
		}
		if k > end+1 || (k < len(s) && s[k] == '/') {
			end = k
		}
	}
	if end < len(s) && strings.IndexByte(`/?#\`, s[end]) >= 0 {
		for from, k := end, end; k < len(s); {
			r, size := utf8.DecodeRuneInString(s[k:])
			if pathEnd(r) {
				break
			}
			// A list of addresses; one in a query or a path is a redirect.
			if k > from {
				_, bound := slices.BinarySearch(bounds, k)
				if (bound || strings.IndexByte(",;|", s[k-1]) >= 0) && addressPrefix(s, k) > 0 {
					break
				}
			}
			k += size
			end = k
		}
	}
	// Punctuation after an address is not part of it.
	unopened := map[rune]int{}
	for _, pair := range []string{"()", "[]", "{}"} {
		unopened[rune(pair[1])] = strings.Count(s[i:end], pair[1:]) - strings.Count(s[i:end], pair[:1])
	}
	for end > h {
		r, size := utf8.DecodeLastRuneInString(s[:end])
		if unopened[r] > 0 {
			unopened[r]--
		} else if !strings.ContainsRune("?!.,:;*_~'|", r) && (r < utf8.RuneSelf || !unicode.IsPunct(r)) {
			break
		}
		end -= size
	}
	url := s[i:end]
	if www {
		url = "http://" + url
	}
	if !p.keepsTypedURL(url) {
		return typedAddress{end, true}, true
	}
	j = min(j, end)
	// Text of a script without spaces written against an internal host.
	if k := strings.IndexFunc(s[h:j], func(r rune) bool { return r >= utf8.RuneSelf }); k > 0 {
		prefix, rest := s[h:h+k], s[h+k:j]
		if !strings.HasSuffix(prefix, ".") && !strings.ContainsFunc(rest, func(r rune) bool { return r == '.' || asciiAlnum(r) }) {
			if kind := p.hostKind(prefix); kind == hostApp || kind == hostCompany {
				if end == j {
					end = h + k
				}
				return typedAddress{end, true}, true
			}
		}
	}
	// Or other styled text written against it.
	for _, b := range bounds {
		if b > h && b < j {
			kind := p.hostKind(s[h:b])
			if kind == hostApp || (kind == hostCompany && strings.Contains(s[h:b], ".")) {
				return typedAddress{b, true}, true
			}
		}
	}
	return typedAddress{end, false}, true
}

// internalAddresses are the byte ranges of the URLs in s that are not shown to
// visitors, in order and apart. Email addresses are left alone.
func (p trustLinkPolicy) internalAddresses(s string, bounds ...int) [][2]int {
	var out [][2]int
	for i := 0; i < len(s); {
		a, ok := p.addressAt(s, i, bounds)
		if !ok {
			i++
			continue
		}
		if a.internal {
			out = append(out, [2]int{i, a.end})
		}
		i = a.end
	}
	return out
}

// proxiedScheme is how one link checking service writes https:// in a query.
const proxiedScheme = "-3A__"

// shortScheme is a scheme with one slash, which a browser completes. It counts
// for an own host only: a path may hold one.
var shortScheme = regexp.MustCompile(`(?i)(https?|ftp):/([^/])`)

// carriesInternal reports an internal address anywhere in s, as a redirect
// carries its target: written out or percent-encoded once or twice.
func (p trustLinkPolicy) carriesInternal(s string) bool {
	for range 3 {
		if p.namesInternal(s) {
			return true
		}
		s = unescapeValid(s)
	}
	return false
}

// namesInternal looks for an own host after any //, and as a value of a query
// without a scheme. A company host counts only after http:, https: or ftp:,
// for other schemes and doubled slashes name other things.
func (p trustLinkPolicy) namesInternal(s string) bool {
	s = strings.ReplaceAll(s, `\`, "/")
	if before, after, ok := strings.Cut(s, proxiedScheme); ok {
		s = before + "://" + strings.ReplaceAll(after, "_", "/")
	}
	s = shortScheme.ReplaceAllString(s, "${1}+://$2")
	for at := 0; ; at++ {
		i := strings.Index(s[at:], "//")
		if i < 0 {
			break
		}
		at += i
		scheme := strings.ToLower(s[max(0, at-len("https:")):at])
		web := strings.HasSuffix(scheme, "http:") || strings.HasSuffix(scheme, "https:") || strings.HasSuffix(scheme, "ftp:")
		for at+1 < len(s) && s[at+1] == '/' {
			at++
		}
		authority := s[at+1:]
		if end := strings.IndexAny(authority, "/?# "); end >= 0 {
			authority = authority[:end]
		}
		// The host is at the start, or after an @ of user info.
		for {
			host := authority
			if v6, ok := strings.CutPrefix(host, "["); ok {
				host, _, _ = strings.Cut(v6, "]")
			} else {
				host = host[:hostLength(host)]
			}
			// What an @ follows at once is user information, not a host.
			user := false
			if before, _, ok := strings.Cut(authority[len(host):], "@"); ok {
				user = strings.IndexFunc(before, func(r rune) bool { return r >= utf8.RuneSelf || !userinfoByte(byte(r)) }) < 0
			}
			if host = strings.TrimRight(host, "_"); host != "" {
				kind := p.hostKind(host)
				if kind == hostApp || (kind == hostCompany && web && !user && !p.appHostsOnly) {
					return true
				}
			}
			var more bool
			if _, authority, more = strings.Cut(authority, "@"); !more {
				break
			}
		}
	}
	if _, query, ok := strings.Cut(s, "?"); ok {
		values := strings.Split(query, "=")
		for _, v := range values[1:] {
			n := hostLength(v)
			// The name alone, as in utm_source, is no address of a page.
			if n+1 < len(v) && v[n] == '/' && strings.IndexByte("?#&", v[n+1]) < 0 && p.hostKind(v[:n]) == hostApp {
				return true
			}
		}
	}
	return false
}

// keepsTypedURL reports whether a URL typed as text stays readable: its host
// is not internal and it carries no internal address. The scheme does not
// matter. A host that cannot be read, such as a placeholder, is left as
// written.
func (p trustLinkPolicy) keepsTypedURL(u string) bool {
	userinfo, host, rest := splitAddress(u)
	if host != "" {
		if kind := p.hostKind(host); kind == hostApp || kind == hostCompany {
			return false
		}
	}
	return !p.carriesInternal(userinfo) && !p.carriesInternal(rest)
}

// oneReading parses dest, refusing the addresses a browser reads differently:
// backslashes are slashes to it, it drops tabs and line breaks, and an http or
// scheme-relative address without a host takes one from the path.
func oneReading(dest string) (*url.URL, bool) {
	if strings.Contains(dest, `\`) || strings.ContainsFunc(dest, unicode.IsControl) {
		return nil, false
	}
	u, err := url.Parse(dest)
	if err != nil {
		return nil, false
	}
	// Without brackets a browser ends the host at the first colon.
	if strings.Contains(u.Hostname(), ":") && !strings.HasPrefix(u.Host, "[") {
		return nil, false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return u, u.Hostname() != ""
	case "":
		return u, !strings.HasPrefix(dest, "//") || u.Hostname() != ""
	}
	return u, true
}

// decodeMarkdown reads a link destination or text as goldmark's renderer does.
func decodeMarkdown(b []byte) []byte {
	return util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(b)))
}

// holdsAddress reports an address in s that is not shown to visitors.
func (p trustLinkPolicy) holdsAddress(s string) bool {
	return s != "" && (len(p.internalAddresses(s)) > 0 || p.carriesInternal(s))
}

// dropAddresses removes, in place, every address that is not shown from the
// text under root, as an internal autolink is removed. An address may be split
// over several styled runs, so adjacent ones are read together; the text of a
// link or image is read by itself. Code is left as written.
func (p trustLinkPolicy) dropAddresses(root ast.Node, src []byte) {
	var run []ast.Node // adjacent text
	read := func(n ast.Node) string {
		switch n := n.(type) {
		case *ast.Text:
			v := n.Segment.Value(src)
			if !n.IsRaw() {
				v = decodeMarkdown(v)
			}
			if n.SoftLineBreak() || n.HardLineBreak() {
				return string(v) + "\n"
			}
			return string(v)
		case *ast.String:
			return string(n.Value)
		}
		return ""
	}
	flush := func() {
		var b strings.Builder
		var starts, ends []int
		for i, n := range run {
			// Text that goes on in the source is one run.
			if i > 0 {
				prev, ok := run[i-1].(*ast.Text)
				if t, isText := n.(*ast.Text); !ok || !isText || prev.Segment.Stop != t.Segment.Start {
					starts = append(starts, b.Len())
				}
			}
			b.WriteString(read(n))
			ends = append(ends, b.Len())
		}
		s := b.String()
		drop := p.internalAddresses(s, starts...)
		start, next := 0, 0 // next is the first range not yet behind us
		for i, n := range run {
			end := ends[i]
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
			if kept.Len() != end-start {
				replaceText(n, kept.String())
			}
			start = end
		}
		run = run[:0]
	}
	var walk func(ast.Node)
	walk = func(n ast.Node) {
		switch n.(type) {
		case *ast.Text, *ast.String:
			run = append(run, n)
			return
		case *ast.CodeSpan, *trustCode, *trustPre:
			flush()
			return
		case *ast.Emphasis, *extast.Strikethrough:
		default:
			flush()
			defer flush()
		}
		for c := n.FirstChild(); c != nil; {
			next := c.NextSibling() // c may be replaced
			walk(c)
			c = next
		}
	}
	walk(root)
}

// replaceText puts the literal s in place of the text node n, keeping its
// line break.
func replaceText(n ast.Node, s string) {
	parent := n.Parent()
	if t, ok := n.(*ast.Text); ok && (t.SoftLineBreak() || t.HardLineBreak()) {
		s = strings.TrimSuffix(s, "\n")
		br := ast.NewTextSegment(text.NewSegment(0, 0))
		br.SetSoftLineBreak(t.SoftLineBreak())
		br.SetHardLineBreak(t.HardLineBreak())
		parent.InsertAfter(parent, n, br)
	}
	parent.ReplaceChild(parent, n, rawString(s))
}

// hasContent reports text or an image a reader would see under n.
func hasContent(n ast.Node, src []byte) bool {
	found := false
	_ = ast.Walk(n, func(c ast.Node, _ bool) (ast.WalkStatus, error) {
		switch c := c.(type) {
		case *ast.Image, *ast.AutoLink:
			found = true
		case *ast.Text:
			found = found || len(bytes.TrimSpace(c.Segment.Value(src))) > 0
		case *ast.String:
			found = found || len(bytes.TrimSpace(c.Value)) > 0
		}
		return ast.WalkContinue, nil
	})
	return found
}

// trustLinkify is goldmark's linkify, except that an address ends where a link
// is typed against it (linkify would take the link for part of the address),
// and that an internal address is left as text, to be removed whole: linkify
// may see only the start of it.
type trustLinkify struct {
	parser.InlineParser
	policy trustLinkPolicy
}

// trustWholeAttr marks an autolink that is, or is the start of, an address
// which was judged whole and is not internal.
const trustWholeAttr = "trust-whole"

// trustJudged is the last address judged, so that each stretch of a text is
// read once however often an address seems to begin in it.
var trustJudged = parser.NewContextKey()

type judgedAddress struct {
	start, end int // offsets in the source
	internal   bool
}

func (l trustLinkify) Parse(parent ast.Node, block text.Reader, pc parser.Context) ast.Node {
	line, segment := block.PeekLine()
	skip := 0
	if len(line) > 0 && strings.IndexByte(" *_~(", line[0]) >= 0 {
		skip = 1
	}
	at := segment.Start + skip
	last, _ := pc.Get(trustJudged).(judgedAddress)
	known := at >= last.start && at < last.end
	if known && last.internal {
		return nil
	}
	if n := linkAhead(block, pc); n > 0 {
		block, line = cutReader{block, n}, line[:n]
	}
	whole := 0 // where the address judged here ends, when it is not internal
	if !known && len(line) > skip {
		if a, ok := l.policy.addressAt(util.BytesToReadOnlyString(line[skip:]), 0, nil); ok {
			pc.Set(trustJudged, judgedAddress{at, at + a.end, a.internal})
			if a.internal {
				return nil
			}
			whole = a.end
		}
	}
	node := l.InlineParser.Parse(parent, block, pc)
	if link, ok := node.(*ast.AutoLink); ok && whole > 0 {
		// It may hold more addresses than the one judged.
		s, n := util.BytesToReadOnlyString(line[skip:]), len(link.Label(block.Source()))
		for i := whole; i < n; {
			a, _ := l.policy.addressAt(s, i, nil)
			if a.internal {
				return node
			}
			i = max(i+1, a.end)
		}
		link.SetAttributeString(trustWholeAttr, true)
	}
	return node
}

// cutReader shows only the start of the current line.
type cutReader struct {
	text.Reader
	n int
}

func (r cutReader) PeekLine() ([]byte, text.Segment) {
	line, segment := r.Reader.PeekLine()
	return line[:r.n], segment
}

// opensLink reports whether s, which begins with "(", goes on as the
// destination and title of an inline link.
func opensLink(s []byte) bool {
	i := 1
	space := func() bool {
		from := i
		for i < len(s) && strings.IndexByte(" \t\r\n", s[i]) >= 0 {
			i++
		}
		return i > from
	}
	space()
	if i < len(s) && s[i] == '<' {
		n := bytes.IndexByte(s[i:], '>')
		if n < 0 {
			return false
		}
		i += n + 1
	} else {
		for depth := 0; i < len(s) && s[i] > ' '; i++ {
			if s[i] == '\\' {
				i++
			} else if s[i] == '(' {
				depth++
			} else if s[i] == ')' {
				if depth == 0 {
					return true
				}
				depth--
			}
		}
	}
	spaced := space()
	if i < len(s) && spaced && strings.IndexByte(`"'(`, s[i]) >= 0 {
		end := s[i]
		if end == '(' {
			end = ')'
		}
		for i++; i < len(s) && s[i] != end; i++ {
			if s[i] == '\\' {
				i++
			}
		}
		i++
		space()
	}
	return i < len(s) && s[i] == ')'
}

const trustMaxAddress = 8192

// trustLinksRead holds for each ] looked at whether it ends the text of a link.
var trustLinksRead = parser.NewContextKey()

// linkEnd is a ] by the end of the line it was seen from and its offset.
type linkEnd struct{ line, at int }

// linkAhead is where a [text](…) or [text][label] link, or such an image,
// begins inside the address at the start of the line; 0 when none does.
func linkAhead(block text.Reader, pc parser.Context) int {
	line, segment := block.PeekLine()
	if len(line) < 2 {
		return 0
	}
	addr := line
	if strings.IndexByte(" *_~(", line[0]) >= 0 {
		addr = line[1:]
	}
	// linkify takes only an address with a dot in its host.
	prefix := addressPrefix(util.BytesToReadOnlyString(addr), 0)
	if prefix == 0 || bytes.IndexByte(addr[:max(0, bytes.IndexByte(addr, '['))], '.') < 0 {
		return 0
	}
	// The address cannot go past a space. The length looked at is bounded: a
	// text of many address beginnings would be read over and over.
	end := min(len(line), trustMaxAddress)
	if i := bytes.IndexAny(line[1:end], " \t\r\n<"); i >= 0 {
		end = i + 1
	}
	if bytes.IndexByte(line[:end], '[') < 0 {
		return 0
	}
	// The text of the link may go on over the next lines. A label has at most
	// 999 characters.
	rest := line[:len(line):len(line)] // appending copies
	if len(rest) < end+2000 {
		number, position := block.Position()
		for {
			block.AdvanceLine()
			l, _ := block.PeekLine()
			if l == nil || len(rest) >= end+2000 {
				break
			}
			rest = append(rest, l...)
		}
		block.SetPosition(number, position)
	}
	// Most texts have neither, which is found faster than the brackets are
	// paired.
	if window := rest[:min(len(rest), end+1000)]; !bytes.Contains(window, []byte("](")) && !bytes.Contains(window, []byte("][")) {
		return 0
	}
	// linked reports whether what follows the ] at c makes [open:c] a link.
	read := func(open, c int) bool {
		after := rest[c+1 : min(len(rest), c+1+trustMaxAddress)] // bounded as an address is
		if len(after) == 0 {
			return false
		}
		if after[0] == '(' {
			return opensLink(after)
		}
		// [text][label] is a link only with a definition; a[0][1]=x has none.
		n := bytes.IndexByte(after, ']')
		if after[0] != '[' || n < 0 || n > 1000 {
			return false
		}
		label := after[1:n]
		if len(label) == 0 {
			label = rest[open+1 : c]
		}
		_, ok := pc.Reference(util.ToLinkReference(label))
		return ok
	}
	// Each ] is read once, however many addresses seem to begin before it.
	seen, _ := pc.Get(trustLinksRead).(map[linkEnd]bool)
	if seen == nil {
		seen = map[linkEnd]bool{}
		pc.Set(trustLinksRead, seen)
	}
	linked := func(open, c int) bool {
		key := linkEnd{segment.Stop, segment.Start + c}
		is, ok := seen[key]
		if !ok {
			is = read(open, c)
			seen[key] = is
		}
		return is
	}
	// One pass pairs the brackets; the first link wins.
	var open []int
	first := end
	for i := 1; i < len(rest) && i < end+1000; i++ {
		switch rest[i] {
		case '\\':
			i++
		case '[':
			open = append(open, i)
		case ']':
			if n := len(open); n > 0 {
				if o := open[n-1]; o < first && linked(o, i) {
					first = o
				}
				open = open[:n-1]
			}
		}
	}
	if first == end {
		return 0
	}
	if rest[first-1] == '!' {
		return first - 1
	}
	return first
}
