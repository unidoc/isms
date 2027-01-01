package api

import (
	"bufio"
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
	"github.com/yuin/goldmark/renderer/html"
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

// maxHost is more bytes than the longest name a browser can open has, however it
// is written. Mapping takes the square of the length.
const maxHost = 1000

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
	if len(host) > maxHost {
		return "", false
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
		// The end of a name that is too long tells whose it is.
		if cut := len(visible) - maxHost/2; cut > maxHost/2 {
			for !utf8.RuneStart(visible[cut]) {
				cut++
			}
			visible = visible[cut:]
		}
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

// fullwidthAlnum reports a fullwidth digit or Latin letter, which a browser
// reads as the plain one.
func fullwidthAlnum(r rune) bool {
	return r >= '０' && r <= '９' || r >= 'Ａ' && r <= 'Ｚ' || r >= 'ａ' && r <= 'ｚ'
}

// hostLength is how far the host name at the start of s goes. One of the
// dotVariants belongs to it only with more of the name behind it.
func hostLength(s string) int {
	for i, r := range s {
		if hostRune(r) {
			continue
		}
		if strings.ContainsRune(dotVariants, r) {
			rest := s[i+utf8.RuneLen(r):]
			next, _ := utf8.DecodeRuneInString(rest)
			if asciiAlnum(next) || fullwidthAlnum(next) && !beginsSentence(rest) {
				continue
			}
		}
		return i
	}
	return len(s)
}

// beginsSentence reports that the word at the start of s, which begins with
// fullwidth letters, goes on in a script written without spaces: text behind a
// full stop, for no name is written like that.
func beginsSentence(s string) bool {
	for _, r := range s {
		if unicode.In(r, unspaced...) {
			return true
		}
		if !hostRune(r) || r == '.' {
			break
		}
	}
	return false
}

// hostLength is the function of that name, except that an internal host ends at
// one of the dotVariants: a sentence begins there more often than another name.
// One name alone does not, for it may be the start of any host.
func (p trustLinkPolicy) hostLength(s string) int {
	n := hostLength(s)
	for i, r := range s[:min(n, 255)] { // the longest name there is
		if !strings.ContainsRune(dotVariants, r) {
			continue
		}
		switch p.hostKind(s[:i]) {
		case hostApp:
			return i
		case hostCompany:
			// The first parts of an IPv4 address are not all of it.
			name, _ := mapHost(s[:i])
			_, err := netip.ParseAddr(name)
			dot := strings.LastIndexByte(name, '.')
			if err == nil || dot >= 0 && !(name[dot+1] >= '0' && name[dot+1] <= '9') {
				return i
			}
		}
	}
	return n
}

// placeholderEnd is where a placeholder in brackets at s[i:] ends, 0 when none
// begins there.
func placeholderEnd(s string, i int) int {
	closing := map[byte]byte{'{': '}', '[': ']', '<': '>'}
	if i >= len(s) || closing[s[i]] == 0 {
		return 0
	}
	n := strings.IndexByte(s[i:min(len(s), i+64)], closing[s[i]])
	if n < 2 || strings.ContainsAny(s[i:i+n], "/\n") {
		return 0
	}
	return i + n + 1
}

// placeholderName reads on from the host name in the first n bytes of s, over
// placeholders and the signs they are written with. A browser takes those signs
// for part of a name too. It returns the name with an x for each of them, and
// where it ends, which is before a sign or placeholder when the name is an own host there.
func (p trustLinkPolicy) placeholderName(s string, n int) (string, int) {
	var b strings.Builder
	b.WriteString(s[:n])
	own := func() bool { return b.Len() > n && p.hostKind(b.String()) == hostApp }
	end := n
	for end < len(s) && end < n+255 { // the longest name there is
		if e := placeholderEnd(s, end); e > 0 {
			if own() {
				return b.String(), end
			}
			b.WriteByte('x')
			end = e
			continue
		}
		r, size := utf8.DecodeRuneInString(s[end:])
		switch {
		case hostRune(r):
			b.WriteRune(r)
		case strings.ContainsRune("=+~$&!*{}", r):
			if own() {
				return b.String(), end
			}
			b.WriteByte('x')
		default:
			return b.String(), end
		}
		end += size
	}
	return b.String(), end
}

// placeholderHost judges a host name with a placeholder behind its first n
// bytes. unreadable means that those are the start of a name nobody can read;
// otherwise the host goes to end, which is n when there is no placeholder or
// the name before it is whole.
func (p trustLinkPolicy) placeholderHost(s string, n int) (end int, unreadable bool) {
	if n == len(s) || strings.IndexByte("=+~$&!*{}[<", s[n]) < 0 {
		return n, false
	}
	before := s[:n]
	open := n == 0 || strings.HasSuffix(before, ".") || strings.HasSuffix(before, "-")
	if !open && strings.Contains(before, ".") {
		return n, false
	}
	kind := hostUnreadable
	if n > 0 {
		kind = p.hostKind(before)
	}
	if kind == hostApp {
		return n, false
	}
	name, end := p.placeholderName(s, n)
	dotted := strings.Contains(strings.Trim(name[n:], "."), ".")
	switch p.hostKind(name) {
	case hostApp:
		return end, false
	case hostCompany:
		if dotted {
			return end, false
		}
	}
	if n > 0 && kind != hostCompany {
		return n, false
	}
	// One more name must follow, or the sign must be one of a placeholder and
	// not of a note or tag written against the host.
	sign := s[n] == '$' && end > n+1 || s[n] == '{' && placeholderEnd(s, n) > 0
	if bracket := s[n] == '[' || s[n] == '<'; bracket && open && end < len(s) {
		sign = s[end] == '/' || s[end] == ':'
	}
	return n, dotted || sign
}

// placeholderPort is where a port that is no number ends, s[i:] being what
// follows the colon; 0 when it is no port. A word is one only with a path
// behind it, for text may be written against the colon.
func placeholderPort(s string, i int) int {
	k, sure := i, false
	for k < len(s) && k < i+255 {
		if e := placeholderEnd(s, k); e > 0 {
			sure = sure || s[k] != '['
			k = e
		} else if asciiAlnum(rune(s[k])) || strings.IndexByte("_-%$}", s[k]) >= 0 {
			sure = sure || s[k] == '$'
			k++
		} else {
			break
		}
	}
	if k > i && (sure || k < len(s) && strings.IndexByte(`/?#\`, s[k]) >= 0) {
		return k
	}
	return 0
}

// unspaced are the scripts written without spaces between words.
var unspaced = []*unicode.RangeTable{
	unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Bopomofo, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar,
}

// pathSyntax is what shows that a path goes on behind a word: a slash that is
// not one of a date or fraction, a query, or the extension of a file, at the end
// or behind a letter that is not ASCII. Dates, decimals and the like are text.
var pathSyntax = regexp.MustCompile(`[=\\]|[^0-9]/|/(?:[^0-9]|$)|\?[0-9A-Za-z%]|` +
	`[^\x00-\x7f]\.[A-Za-z][0-9A-Za-z]{1,4}(?:[^0-9A-Za-z]|$)|\.[A-Za-z][0-9A-Za-z]{1,4}[^0-9A-Za-z]*$`)

// particle is how Japanese text goes on behind a name. No file or folder is
// called so: a word such as はじめに begins with the same letter, but goes on in
// Hiragana.
var particle = regexp.MustCompile(`^(?:を|です|(?:[にはがでとのへもや]|から|まで|より|には|では|とは|にて|への|との|での)` +
	`(?:[^\p{Hiragana}]|$|[ごお]|あり|ある|あっ|なり|なる|なっ|ない|こちら))`)

// pathGoesOn reads the path of an address at s[k:]. It returns 0 when text
// written against the path begins there: a cell sign, a word of a script
// without spaces after a letter or digit, or a particle after a slash.
// Otherwise it returns up to where the path is known to go, so that no stretch
// is looked at twice.
func pathGoesOn(s string, k int) int {
	const far = 512 // as far as is looked; the path goes on when that is not enough
	r, size := utf8.DecodeRuneInString(s[k:])
	cell := r == '|'
	if !cell {
		before := rune(s[k-1])
		word := (asciiAlnum(before) || before == ')') && unicode.In(r, unspaced...) ||
			before == '/' && unicode.Is(unicode.Hiragana, r) && particle.MatchString(s[k:min(len(s), k+32)])
		if r < utf8.RuneSelf || !word {
			return k + size
		}
	}
	// Most often the next few bytes show it. A match at their end may be none
	// with what follows.
	if near := s[k:min(len(s), k+48)]; !cell {
		end := strings.IndexFunc(near, func(r rune) bool { return pathEnd(r) || r == '|' })
		if at := pathSyntax.FindStringIndex(near); end < 0 && at != nil && at[1] < len(near) {
			return k + at[0] + 1
		}
	}
	tail := s[k:min(len(s), k+far)]
	end := strings.IndexFunc(tail, func(r rune) bool { return pathEnd(r) || r == '|' && !cell })
	cut := end < 0 && len(tail) == far
	if end < 0 {
		end = len(tail)
	}
	// What shows that more of the address follows.
	more := strings.IndexByte(tail[:end], '=')
	if at := pathSyntax.FindStringIndex(tail[:end]); !cell && at != nil {
		more = at[0]
	}
	switch {
	case more >= 0:
		return k + more + 1
	case cut:
		return k + far
	}
	return 0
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
			} else if e := placeholderEnd(s, u); e > 0 {
				u = e - 1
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
		j = h
		if _, err := netip.ParseAddr(s[h+1 : h+c]); err == nil {
			j = h + c + 1
		}
	} else {
		j = h + p.hostLength(s[h:])
	}
	own, sign := false, false // the host itself is not shown; it holds a placeholder
	if n, unreadable := p.placeholderHost(s[h:], j-h); unreadable {
		return none, false
	} else if h+n > j {
		j, own, sign = h+n, true, true
	}
	if strings.Trim(s[h:j], ".-_%") == "" {
		return none, false
	}
	if www {
		if name, ok := mapHost(s[h:j]); ok && strings.Count(name, ".") < 2 {
			return none, false
		}
	}
	if j < len(s) && strings.IndexByte(`:/?#\`, s[j]) >= 0 {
		kind := p.hostKind(strings.Trim(s[h:j], "[]"))
		own = own || kind == hostApp || kind == hostCompany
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
		if own && (end == j || end < len(s) && placeholderEnd(s, end) > 0) {
			end = max(end, placeholderPort(s, j+1))
		}
	}
	if end < len(s) && strings.IndexByte(`/?#\`, s[end]) >= 0 {
		known := 0 // up to where the path of an own host is known to go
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
				if own && k >= known {
					if known = pathGoesOn(s, k); known == 0 {
						break
					}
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
	if end <= j && !sign {
		if k := p.nameEnd(s[h:end]); k > 0 {
			return typedAddress{h + k, true}, true
		}
	}
	url := s[i:end]
	if www {
		url = "http://" + url
	}
	if own {
		return typedAddress{end, true}, true
	}
	if !p.keepsTypedURL(url) {
		return typedAddress{h + p.carrierEnd(s[h:end], j-h), true}, true
	}
	j = min(j, end)
	// Text of a script without spaces written against an internal host. What
	// follows a full stop here is more of the name, see hostLength.
	if k := strings.IndexFunc(s[h:j], func(r rune) bool { return r >= utf8.RuneSelf }); k > 0 && strings.IndexAny(s[h+k:j], dotVariants) != 0 {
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
	first, _ := slices.BinarySearch(bounds, h+1)
	for _, b := range bounds[first:] {
		if b >= j || b > h+maxHost {
			break
		}
		kind := p.hostKind(s[h:b])
		if kind == hostApp || (kind == hostCompany && strings.Contains(s[h:b], ".")) {
			return typedAddress{b, true}, true
		}
	}
	return typedAddress{end, false}, true
}

// nameEnd is where a company host of one name ends in host when text of a script
// without spaces is written against it, as in https://intranetにあります; 0 when
// there is none. With the text it would still be one name.
func (p trustLinkPolicy) nameEnd(host string) int {
	k := strings.IndexFunc(host, func(r rune) bool { return r >= utf8.RuneSelf })
	if k <= 0 || strings.Contains(strings.TrimRight(host, "."), ".") {
		return 0
	}
	if r, _ := utf8.DecodeRuneInString(host[k:]); !unicode.In(r, unspaced...) || p.hostKind(host[:k]) != hostCompany {
		return 0
	}
	// Another full stop makes it a name of several parts, see hostLength.
	if strings.ContainsAny(host[k:], dotVariants) {
		return 0
	}
	return k
}

// carrierEnd is where an address that carries an internal one ends, s being the
// address from its host on and from the end of that host. Text against its path
// is left only when all of the internal address is before it.
func (p trustLinkPolicy) carrierEnd(s string, from int) int {
	known := from + 1
	for k := range s {
		if k < known {
			continue
		}
		if known = pathGoesOn(s, k); known > 0 {
			continue
		}
		tail := s[k:]
		if strings.Contains(tail, "//") || strings.Contains(strings.ToLower(tail), "www.") || p.carriesInternal(tail) {
			return len(s)
		}
		if !p.keepsTypedURL("//" + s[:k]) {
			return k
		}
		return len(s)
	}
	return len(s)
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
		decoded := unescapeValid(s)
		if decoded == s {
			break
		}
		s = decoded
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
	query := strings.IndexAny(s, "?#")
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
		authority, path := s[at+1:], false
		value := len(authority) // in a query these signs end it; in a path they are user info
		for end := 0; end < len(authority); end++ {
			if e := placeholderEnd(authority, end); e > 0 {
				end = e - 1
			} else if strings.IndexByte("/?# ", authority[end]) >= 0 {
				path = authority[end] == '/'
				authority = authority[:end]
			} else if end < value && query >= 0 && at > query && strings.IndexByte("&;,|+\"'", authority[end]) >= 0 {
				value = end
			}
		}
		value = min(value, len(authority))
		// The host is at the start, or after an @ of user info.
		for from := 0; ; {
			rest := authority[from:]
			if from <= value {
				rest = authority[from:value]
			}
			host := rest
			if v6, ok := strings.CutPrefix(host, "["); ok {
				host, _, _ = strings.Cut(v6, "]")
			} else {
				host = host[:p.hostLength(host)]
			}
			named := host
			if n := len(host); n < len(rest) && strings.IndexByte("{[<$", rest[n]) >= 0 {
				if end, unreadable := p.placeholderHost(rest, n); unreadable {
					named = ""
				} else if end > n {
					named, _ = p.placeholderName(rest, n)
				}
			}
			// What an @ follows at once is user information, not a host.
			user := false
			if before, _, ok := strings.Cut(rest[len(host):], "@"); ok {
				user = strings.IndexFunc(before, func(r rune) bool { return r >= utf8.RuneSelf || !userinfoByte(byte(r)) }) < 0
			}
			if named = strings.TrimRight(named, "_"); named != "" {
				kind := p.hostKind(named)
				if from > value {
					// Another value: an email address or a handle, unless a path
					// of this application follows.
					if kind == hostApp && path && (len(host) == len(rest) || rest[len(host)] == ':') {
						return true
					}
				} else if kind == hostApp || (kind == hostCompany && web && !user && !p.appHostsOnly) {
					return true
				}
			}
			next := strings.IndexByte(authority[from:], '@')
			if next < 0 {
				break
			}
			from += next + 1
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
// backslashes before the query are slashes to it, it drops tabs and line breaks, and an http or
// scheme-relative address without a host takes one from the path.
func oneReading(dest string) (*url.URL, bool) {
	if i := strings.IndexAny(dest, `\?#`); i >= 0 && dest[i] == '\\' || strings.ContainsFunc(dest, unicode.IsControl) {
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

// decodeText reads text, or the title of an image, as goldmark writes it: in one
// pass, where decodeMarkdown takes several and reads a number that begins with a
// zero as octal. The writer itself is used, and its escapes are undone.
func decodeText(b []byte) []byte {
	if !bytes.ContainsAny(b, "&\\\x00") {
		return b
	}
	var buf bytes.Buffer
	w := bufio.NewWriter(&buf)
	// A NUL ends an address; the writer would make a sign of it that does not.
	// What is written back is rendered, which replaces it then.
	for i, part := range bytes.Split(b, []byte{0}) {
		if i > 0 {
			_ = w.WriteByte(0)
		}
		html.DefaultWriter.Write(w, part)
	}
	_ = w.Flush()
	return []byte(writerEscapes.Replace(buf.String()))
}

// writerEscapes undoes the escapes the writer makes; it writes no others.
var writerEscapes = strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`)

// decodeMarkdown reads a link destination as goldmark's renderer does.
func decodeMarkdown(b []byte) []byte {
	return util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(b)))
}

// holdsAddress reports an address in s that is not shown to visitors.
func (p trustLinkPolicy) holdsAddress(s string) bool {
	return s != "" && (len(p.internalAddresses(s)) > 0 || p.carriesInternal(s))
}

// trustAngled is raw HTML that may be a placeholder, and trustTextTags are the
// tags that are none: text of its own follows them.
var (
	trustAngled   = regexp.MustCompile(`^<([A-Za-z][0-9A-Za-z_-]*)>$`)
	trustTextTags = map[string]bool{
		"a": true, "abbr": true, "b": true, "big": true, "br": true, "center": true, "cite": true, "code": true, "del": true, "div": true,
		"em": true, "font": true, "i": true, "img": true, "ins": true, "kbd": true, "li": true, "mark": true, "p": true, "pre": true, "q": true,
		"s": true, "samp": true, "small": true, "span": true, "strike": true, "strong": true, "sub": true, "sup": true, "td": true, "th": true,
		"tr": true, "tt": true, "u": true, "var": true, "wbr": true,
	}
)

// dropAddresses removes, in place, every address that is not shown from the
// text under root, as an internal autolink is removed. An address may be split
// over several styled runs, so adjacent ones are read together; the text of a
// link or image is read by itself. Code is left as written.
func (p trustLinkPolicy) dropAddresses(root ast.Node, src []byte) {
	p.dropFrom(root, src, dropAll)
}

// dropScope says which addresses dropFrom removes.
type dropScope int

const (
	dropAll    dropScope = iota
	dropJoined           // only one that goes over several texts, as when a link between them has become text
	dropLinked           // only one of this application that goes on in the text of a link
)

func (p trustLinkPolicy) dropFrom(root ast.Node, src []byte, scope dropScope) {
	var run []ast.Node // adjacent text
	read := func(n ast.Node) string {
		switch n := n.(type) {
		case *ast.Text:
			v := n.Segment.Value(src)
			if !n.IsRaw() {
				v = decodeText(v)
			}
			if n.SoftLineBreak() || n.HardLineBreak() {
				return string(v) + "\n"
			}
			return string(v)
		case *ast.String:
			return string(n.Value)
		case *ast.RawHTML:
			return string(n.Segments.Value(src))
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
		if scope != dropAll {
			own := p
			own.appHostsOnly = true
			drop = slices.DeleteFunc(drop, func(d [2]int) bool {
				next, _ := slices.BinarySearch(starts, d[0]+1)
				if next == len(starts) || starts[next] >= d[1] {
					return true
				}
				// Before the host of www. there is no //.
				return scope == dropLinked && !own.carriesInternal("//"+s[d[0]:d[1]])
			})
		}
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
		switch n := n.(type) {
		case *ast.Text, *ast.String:
			run = append(run, n)
			return
		case *ast.RawHTML:
			// A placeholder typed without a backslash, as in host:<port>.
			if name := trustAngled.FindSubmatch(n.Segments.Value(src)); name != nil && !trustTextTags[strings.ToLower(string(name[1]))] {
				run = append(run, n)
				return
			}
			flush()
			return
		case *ast.CodeSpan, *trustCode, *trustPre:
			flush()
			return
		case *ast.Emphasis, *extast.Strikethrough:
		case *ast.Link:
			if scope != dropLinked {
				flush()
				defer flush()
			}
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

// trustJudged is the last address judged, and trustListed the last list of
// them, so that each stretch of a text is read once however often an address
// seems to begin in it.
var trustJudged, trustListed = parser.NewContextKey(), parser.NewContextKey()

type judgedAddress struct {
	start, end int // offsets in the source
	internal   bool
}

// addressList is a run of addresses typed against each other, up to the first
// internal one: keep is where the last one before that ends, end where the
// internal one begins or, when there is none (keep is 0), where the run ends.
type addressList struct{ start, keep, end int }

// list reads the addresses in s from the one that ends at whole on, s being the
// source from at.
func (l trustLinkify) list(s string, at, whole int) addressList {
	keep, i := whole, whole
	for i < len(s) && strings.IndexByte(" \t\r\n<", s[i]) < 0 {
		a, ok := l.policy.addressAt(s, i, nil)
		if a.internal {
			return addressList{at, at + keep, at + i}
		}
		if ok {
			keep = a.end
		}
		i = max(i+1, a.end)
	}
	return addressList{at, 0, at + i}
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
	whole := false // the address judged here is not internal
	if !known && len(line) > skip {
		s := util.BytesToReadOnlyString(line[skip:])
		if addressPrefix(s, 0) > 0 {
			// A tag ends the address here; its text is read later.
			if i := strings.IndexByte(s[:min(len(s), trustMaxAddress)], '<'); i >= 0 {
				s = s[:i]
			}
		}
		if a, ok := l.policy.addressAt(s, 0, nil); ok {
			pc.Set(trustJudged, judgedAddress{at, at + a.end, a.internal})
			if a.internal {
				return nil
			}
			whole = true
			if list, _ := pc.Get(trustListed).(addressList); at < list.start || at >= list.end {
				pc.Set(trustListed, l.list(s, at, a.end))
			}
		}
	}
	// linkify takes a list of addresses for one: it ends before an internal one.
	if list, _ := pc.Get(trustListed).(addressList); list.keep > at && at >= list.start && list.keep-segment.Start < len(line) {
		n := list.keep - segment.Start
		block, line = cutReader{block, n}, line[:n]
	}
	node := l.InlineParser.Parse(parent, block, pc)
	if link, ok := node.(*ast.AutoLink); ok && whole {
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
	if prefix == 0 || bytes.IndexByte(addr[:max(0, bytes.IndexByte(addr[:min(len(addr), trustMaxAddress)], '['))], '.') < 0 {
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
