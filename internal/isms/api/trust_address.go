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
	"github.com/yuin/goldmark/extension"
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

func (p trustLinkPolicy) hostKind(host string) hostKind {
	host, ok := mapHost(host)
	if !ok {
		return hostUnreadable
	}
	configured := func(h string) string {
		if name, _, err := net.SplitHostPort(h); err == nil {
			h = name
		}
		h, _ = mapHost(h)
		return h
	}
	if a := configured(p.ApexHost); a != "" && (host == a || strings.HasSuffix(host, "."+a)) {
		return hostApp
	}
	if o := configured(p.OrgHost); o != "" && host == o {
		return hostApp
	}
	if companyHost(host) {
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

// hostEnd reports a rune that cannot go on a host name.
func hostEnd(r rune) bool {
	return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) && !unicode.Is(unicode.Cf, r) &&
		!strings.ContainsRune(".-_%。．｡", r)
}

// carriesInternal reports an internal address anywhere in s, as a redirect
// carries its target: written out or percent-encoded once or twice. A company
// host counts only where the // starts an address, not inside a path.
func (p trustLinkPolicy) carriesInternal(s string) bool {
	for range 3 {
		for at := 0; ; at++ {
			i := strings.Index(s[at:], "//")
			if i < 0 {
				break
			}
			at += i
			starts := at > 0 && (s[at-1] == ':' || s[at-1] == '=')
			for at+1 < len(s) && s[at+1] == '/' {
				at++
			}
			authority := s[at+1:]
			if end := strings.IndexAny(authority, "/?#\\ "); end >= 0 {
				authority = authority[:end]
			}
			// The host is at the start, or after an @ of user info.
			for {
				host := authority
				if v6, ok := strings.CutPrefix(host, "["); ok {
					host, _, _ = strings.Cut(v6, "]")
				} else if end := strings.IndexFunc(host, hostEnd); end >= 0 {
					host = host[:end]
				}
				if host != "" {
					if kind := p.hostKind(host); kind == hostApp || (kind == hostCompany && starts) {
						return true
					}
				}
				var more bool
				if _, authority, more = strings.Cut(authority, "@"); !more {
					break
				}
			}
		}
		s = unescapeValid(s)
	}
	return false
}

// keepsTypedURL reports whether a URL typed as text stays readable: its host,
// whatever the scheme, is not internal and it carries no internal address. A
// host that cannot be read, such as a placeholder, is left as written.
func (p trustLinkPolicy) keepsTypedURL(u string) bool {
	userinfo, host, rest := splitAddress(u)
	if host != "" {
		if kind := p.hostKind(host); kind == hostApp || kind == hostCompany {
			return false
		}
	}
	return !p.carriesInternal(userinfo) && !p.carriesInternal(rest)
}

// oneReading refuses the addresses a browser reads differently from classify:
// backslashes are slashes to it, it drops tabs and line breaks, and an http or
// scheme-relative address without a host takes one from the path.
func oneReading(dest string) bool {
	if strings.Contains(dest, `\`) || strings.ContainsFunc(dest, unicode.IsControl) {
		return false
	}
	u, err := url.Parse(dest)
	if err != nil {
		return false
	}
	// Without brackets a browser ends the host at the first colon.
	if strings.Contains(u.Hostname(), ":") && !strings.HasPrefix(u.Host, "[") {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return u.Hostname() != ""
	case "":
		return !strings.HasPrefix(dest, "//") || u.Hostname() != ""
	}
	return true
}

// decodeMarkdown reads a link destination or text as goldmark's renderer does.
func decodeMarkdown(b []byte) []byte {
	return util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(b)))
}

// trustLinkifier reads text with goldmark's linkify and nothing else, so the
// addresses found in typed text are the ones found in a paragraph.
// trustHostFinder also finds hosts that linkify does not take for one (a single
// name, an IP address, other than ASCII letters and dots).
var (
	trustHostRegexp = regexp.MustCompile(
		`^(?:http|https|ftp)://(?:\[[0-9a-fA-F:.]+\]|[-a-zA-Z0-9@:%._+~#=\p{L}\p{M}\p{N}\p{Cf}。．｡]+)(?::\d+)?` +
			`(?:[/#?][-a-zA-Z0-9@:%_+.~#$!?&/=\(\);,'">\^{}\[\]` + "`" + `]*)?`)
	trustLinkifier  = textLinkifier()
	trustHostFinder = textLinkifier(extension.WithLinkifyURLRegexp(trustHostRegexp))
)

func textLinkifier(opts ...extension.LinkifyOption) parser.Parser {
	return parser.NewParser(
		parser.WithBlockParsers(util.Prioritized(parser.NewParagraphParser(), 100)),
		parser.WithInlineParsers(util.Prioritized(extension.NewLinkifyParser(opts...), 999)),
	)
}

// internalAddresses are the byte ranges of the URLs in s that are not shown to
// visitors, in order and apart. Email addresses are left alone.
func (p trustLinkPolicy) internalAddresses(s string) [][2]int {
	src := []byte(s)
	var found [][2]int
	// The host finder's address counts only where it ends at a space or a
	// punctuation mark: stopped by anything else, its host is a part of one.
	whole := func(end int) bool {
		r, _ := utf8.DecodeRune(src[end:])
		return end == len(src) || unicode.IsSpace(r) || unicode.IsPunct(r) || (r != utf8.RuneError && r <= '~')
	}
	for _, finder := range []parser.Parser{trustLinkifier, trustHostFinder} {
		at := 0 // nodes come in text order; everything before at is read
		_ = ast.Walk(finder.Parse(text.NewReader(src)), func(n ast.Node, entering bool) (ast.WalkStatus, error) {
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
				if n.AutoLinkType == ast.AutoLinkURL && (finder != trustHostFinder || whole(at)) && !p.keepsTypedURL(string(n.URL(src))) {
					found = append(found, [2]int{start, at})
				}
			}
			return ast.WalkContinue, nil
		})
	}
	slices.SortFunc(found, func(a, b [2]int) int { return a[0] - b[0] })
	var out [][2]int
	for _, r := range found {
		if n := len(out); n > 0 && r[0] <= out[n-1][1] {
			out[n-1][1] = max(out[n-1][1], r[1])
		} else {
			out = append(out, r)
		}
	}
	return out
}

// holdsAddress reports an address in s that is not shown to visitors.
func (p trustLinkPolicy) holdsAddress(s string) bool {
	return s != "" && (len(p.internalAddresses(s)) > 0 || p.carriesInternal(s))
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
		drop := p.internalAddressesInRuns(s, starts)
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
// and that an internal address linkify sees only the start of is left as text,
// to be removed whole.
type trustLinkify struct {
	parser.InlineParser
	policy trustLinkPolicy
}

func (l trustLinkify) Parse(parent ast.Node, block text.Reader, pc parser.Context) ast.Node {
	line, _ := block.PeekLine()
	if len(line) > 0 && strings.IndexByte(" *_~(", line[0]) >= 0 {
		line = line[1:]
	}
	if n := linkAhead(block, pc); n > 0 {
		block = cutReader{block, n}
	} else if m := trustHostRegexp.Find(line); bytes.ContainsFunc(m, func(r rune) bool { return r > '~' }) &&
		!l.policy.keepsTypedURL(string(m)) {
		return nil
	}
	return l.InlineParser.Parse(parent, block, pc)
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

const trustMaxAddress = 8192

// linkAhead is where a [text](…) or [text][label] link, or such an image,
// begins inside the address at the start of the line; 0 when none does.
func linkAhead(block text.Reader, pc parser.Context) int {
	line, _ := block.PeekLine()
	if len(line) < 2 {
		return 0
	}
	addr := line
	if strings.IndexByte(" *_~(", line[0]) >= 0 {
		addr = line[1:]
	}
	if !startsAddress(string(addr[:min(len(addr), 6)])) {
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
	// linked reports whether what follows the ] at c makes [open:c] a link.
	linked := func(open, c int) bool {
		after := rest[c+1:]
		if len(after) == 0 {
			return false
		}
		if after[0] == '(' {
			return true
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
