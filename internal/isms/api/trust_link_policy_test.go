package api

import (
	"bytes"
	"html"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	ghtml "github.com/yuin/goldmark/renderer/html"
	xhtml "golang.org/x/net/html"
	"golang.org/x/net/idna"
	"golang.org/x/text/unicode/norm"

	"isms.sh/internal/isms/db"
)

// linkTargets are the href and src values of h.
func linkTargets(h string) []string {
	var out []string
	z := xhtml.NewTokenizer(strings.NewReader(h))
	for {
		switch z.Next() {
		case xhtml.ErrorToken:
			return out
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
			for _, a := range z.Token().Attr {
				if a.Key == "href" || a.Key == "src" {
					out = append(out, a.Val)
				}
			}
		}
	}
}

var trustPlaces = []string{"paragraph", "list", "heading", "quote", "table", "editor table"}

func inPlace(place, md, cell string) string {
	switch place {
	case "list":
		return "- " + md
	case "heading":
		return "## " + md
	case "quote":
		return "> " + md
	case "table":
		return "| " + md + " |\n|---|\n"
	case "editor table":
		return editorCell("<p>" + cell + "</p>")
	}
	return md
}

// linkCase is one piece of text: md in markdown, cell the same as the editor
// saves it in a table ("" when it has no such form). text is what a reader
// sees of it, targets the addresses that stay. SECRET marks what must not show.
type linkCase struct {
	name, md, cell, text string
	targets              []string
}

// mdLink writes one link both ways. The editor decodes entities once, as
// markdown does, so dest is not escaped further.
func mdLink(name, label, dest, text string, targets ...string) linkCase {
	return linkCase{name, "[" + label + "](" + dest + ")", `<a href="` + strings.ReplaceAll(dest, `"`, "&quot;") + `">` + label + `</a>`, text, targets}
}

func runLinkCases(t *testing.T, cases []linkCase) {
	t.Helper()
	for _, tc := range cases {
		for _, place := range trustPlaces {
			if place == "editor table" && tc.cell == "" {
				continue
			}
			t.Run(tc.name+"/"+place, func(t *testing.T) {
				got := renderTrust(t, inPlace(place, tc.md, tc.cell))
				if v := visibleText(got); v != tc.text {
					t.Errorf("text %q, want %q\n%s", v, tc.text, got)
				}
				if targets := linkTargets(got); !slices.Equal(targets, tc.targets) {
					t.Errorf("targets %q, want %q\n%s", targets, tc.targets, got)
				}
				if strings.Contains(got, "SECRET") {
					t.Errorf("output holds SECRET\n%s", got)
				}
			})
		}
	}
}

// A: the text of a link, the text of an image and a typed address.
func TestTrustLinkPolicyText(t *testing.T) {
	const own = "https://isms.test/risks/SECRET"
	const ext = "https://other.example/"
	cases := []linkCase{
		mdLink("own address as its own text", own, own, ""),
		mdLink("text of a removed link", "see "+own+" now", "/risks/SECRET", "see now"),
		mdLink("own address as the text of an external link", own, ext, ""),
		mdLink("own address inside the text of an external link", "see "+own+" now", ext, "see now", ext),
		mdLink("styled text", "a <strong>"+own+"</strong> b", ext, "a b", ext),
		mdLink("company address as text", "http://localhost:8080/SECRET", "http://localhost:8080/SECRET", ""),
		mdLink("redirect as text", "https://ext.example/?u=https://isms.test/SECRET", ext, ""),
		{"markdown escape in text", `[a https://isms\.test/SECRET](` + ext + `)`, "", "a", []string{ext}},
		{"entity in text", `[a https://isms&#46;test/SECRET](` + ext + `)`, "", "a", []string{ext}},
		{"address split by styles", "[https://isms.test/**risks**/*SECRET*](" + ext + ")", "", "", nil},
		{"alt text", "![a https://isms.test/SECRET](https://ext.example/i.png)", "", "", []string{"https://ext.example/i.png"}},
		{"alt text of a removed image", "![a https://isms.test/SECRET](/i.png)", "", "a", nil},
		{"linked image named by its address", "[![https://isms.test/SECRET](/i.png)](" + ext + ")", "", "", nil},
		{"typed company addresses", "go http://localhost/SECRET http://10.0.0.5/SECRET https://intranet/SECRET https://[::1]/SECRET now", "go http://localhost/SECRET http://10.0.0.5/SECRET https://intranet/SECRET https://[::1]/SECRET now", "go now", nil},
		{"typed address written another way", "go https://isms。test/SECRET https://ｉsms.test/SECRET now", "go https://isms。test/SECRET https://ｉsms.test/SECRET now", "go now", nil},
		{"typed subdomain written another way", "go https://acme.isms。test/SECRET now", "go https://acme.isms。test/SECRET now", "go now", nil},
		{"full stop after an external address", "go https://ext.example。次 now", "", "go https://ext.example。次 now", []string{"https://ext.example"}},
		{"typed redirect", "go <https://ext.example/?u=https%3A%2F%2Fisms.test%2FSECRET> now", "", "go now", nil},
		{"plain path and code stay", "see /risks/R-1 and `https://isms.test/x`", "see /risks/R-1 and <code>https://isms.test/x</code>", "see /risks/R-1 and https://isms.test/x", nil},
		{"code in a kept link stays", "[`https://isms.test/x`](" + ext + ")", `<a href="` + ext + `"><code>https://isms.test/x</code></a>`, "https://isms.test/x", []string{ext}},
	}
	runLinkCases(t, cases)
}

// B: a link typed right after an address is a link, checked by itself.
func TestTrustLinkPolicyGluedLink(t *testing.T) {
	const ok = "https://ext.example/ok"
	cases := []linkCase{
		{"after a comma", ok + ",[x](/documents/SECRET)", "", ok + ",x", []string{ok}},
		{"after brackets", "(" + ok + ")[x](/risks/SECRET)", "", "(" + ok + ")x", []string{ok}},
		{"image", ok + "![x](/risks/SECRET)", "", ok + "x", []string{ok}},
		{"reference", ok + "[x][r]\n\n[r]: /risks/SECRET\n", "", ok + "x", []string{ok}},
		{"collapsed reference", ok + "[x][]\n\n[x]: /risks/SECRET\n", "", ok + "x", []string{ok}},
		{"spaces in the text", ok + ",[a b](/risks/SECRET)", "", ok + ",a b", []string{ok}},
		{"published document", ok + ",[p](/documents/pub-doc)", "", ok + ",p", []string{ok}},
		{"long address", ok + "?" + strings.Repeat("a", 3000) + ",[x](/risks/SECRET)", "", ok + "?" + strings.Repeat("a", 3000) + ",x", []string{ok + "?" + strings.Repeat("a", 3000)}},
		{"text on the next line", ok + ",[a\nb](/risks/SECRET)", "", ok + ",a b", []string{ok}},
		{"www", "www.ext.example/ok,[x](/risks/SECRET)", "", "www.ext.example/ok,x", []string{"http://www.ext.example/ok"}},
	}
	// A heading and a table row have one line, so a link text over two lines
	// stays in the other places.
	for _, tc := range cases {
		for _, place := range []string{"paragraph", "list", "heading", "quote", "table"} {
			if body, _, _ := strings.Cut(tc.md, "\n\n"); strings.Contains(body, "\n") && (place == "heading" || place == "table") {
				continue
			}
			t.Run(tc.name+"/"+place, func(t *testing.T) {
				md := tc.md
				if body, def, found := strings.Cut(md, "\n\n"); found {
					md = inPlace(place, body, "") + "\n\n" + def
				} else {
					md = inPlace(place, md, "")
				}
				got := renderTrust(t, md)
				if v := visibleText(got); v != tc.text {
					t.Errorf("text %q, want %q\n%s", v, tc.text, got)
				}
				if targets := linkTargets(got); !slices.Equal(targets, tc.targets) {
					t.Errorf("targets %q, want %q\n%s", targets, tc.targets, got)
				}
				if strings.Contains(got, "SECRET") {
					t.Errorf("output holds SECRET\n%s", got)
				}
			})
		}
	}
}

// C to F: destinations that are no link for a visitor.
func TestTrustLinkPolicyDestinations(t *testing.T) {
	groups := map[string][]string{
		"carries an own address": {
			"https://ext.example/?url=https%3A%2F%2Fisms.test%2FSECRET",
			"https://ext.example/?url=https%253A%252F%252Fisms.test%252FSECRET",
			"https://ext.example/?url=https%3A%2F%2Fuser%40acme.isms.test%2FSECRET",
			"https://ext.example/web/https://isms.test/SECRET",
			"https://ext.example/?u=//trust.acme.example/SECRET",
			"https://ext.example/?u=HTTPS://ISMS.TEST:443/SECRET",
			"https://ext.example/?u=http://localhost/SECRET",
			"https://https%3A%2F%2Fisms.test@ext.example/SECRET",
			"//ext.example/?u=https://isms.test/SECRET",
		},
		"host written another way": {
			"https://isms。test/SECRET", "https://isms．test/SECRET", "https://isms｡test/SECRET",
			"https://ｉｓｍｓ.test/SECRET", "https://isms\u00ad.test/SECRET", "https://is\u200bms.test/SECRET",
			"https://iſms.test/SECRET", "https://isms&#46;test/SECRET", "https://isms.test../SECRET",
			"https://trust.acme。example/SECRET",
			"https://xn--a.example/SECRET", // no name a browser opens
		},
		"read differently by a browser": {
			"https:/risks/SECRET", "https:SECRET", "https:///isms.test/SECRET", "///isms.test/SECRET",
			`https:\\isms.test\SECRET`, "https://ext.example\\SECRET", "https://isms&#10;.test/SECRET",
			"https://ext.example/&#9;SECRET", "http://:80/SECRET", "//9:::/SECRET",
		},
		"company only": {
			"https://intranet/SECRET", "http://localhost/SECRET", "http://a.localhost/SECRET", "https://10.0.0.5/SECRET",
			"https://192.168.1.1/SECRET", "https://127.0.0.1/SECRET", "https://169.254.1.1/SECRET", "http://0.0.0.0/SECRET",
			"https://[::1]/SECRET", "https://[fd00::1]/SECRET", "https://[fe80::1]/SECRET", "https://[::ffff:10.0.0.1]/SECRET",
			"http://167772165/SECRET", "http://0x7f.1/SECRET", "http://10.1/SECRET", "http://012.0.0.1/SECRET",
			"https://wiki.internal/SECRET", "https://box.local/SECRET", "https://nas.lan/SECRET",
			"https://router.home.arpa/SECRET", "ftp://files/SECRET",
		},
	}
	for group, dests := range groups {
		var cases []linkCase
		for _, dest := range dests {
			tc := mdLink(dest, "y", dest, "y")
			cases = append(cases, tc)
		}
		t.Run(group, func(t *testing.T) { runLinkCases(t, cases) })
		t.Run(group+"/image", func(t *testing.T) {
			for _, dest := range dests {
				got := renderTrust(t, "![x]("+dest+")")
				if v := visibleText(got); v != "x" || len(linkTargets(got)) != 0 {
					t.Errorf("%q: %s", dest, got)
				}
			}
		})
	}
}

// G: a title that holds an own address is left out.
func TestTrustLinkPolicyTitle(t *testing.T) {
	const ext = "https://other.example/"
	var cases []linkCase
	for _, title := range []string{
		"https://isms.test/SECRET", "see (https://isms.test/SECRET)", "www.isms.test/SECRET", "http://localhost/SECRET",
		`https://isms\.test/SECRET`, "https://isms&#46;test/SECRET", "https://isms。test/SECRET",
	} {
		cases = append(cases,
			linkCase{"link " + title, "[y](" + ext + ` "` + title + `")`, "", "y", []string{ext}},
			linkCase{"image " + title, "![y](" + ext + ` "` + title + `")`, "", "", []string{ext}})
	}
	runLinkCases(t, cases)
}

// Links that are not about this application come out as before.
func TestTrustLinkPolicyUnchanged(t *testing.T) {
	for _, tc := range [][2]string{
		{"[e](https://bücher.example/x)", "<p><a href=\"https://b%C3%BCcher.example/x\">e</a></p>\n"},
		{"[e](https://under_score.example/x)", "<p><a href=\"https://under_score.example/x\">e</a></p>\n"},
		{"[e](https://example.com:8443/x)", "<p><a href=\"https://example.com:8443/x\">e</a></p>\n"},
		{"[e](https://user:pw@example.com/x)", "<p><a href=\"https://user:pw@example.com/x\">e</a></p>\n"},
		{"[e](https://example.com/?a[]=1&b=2)", "<p><a href=\"https://example.com/?a%5B%5D=1&amp;b=2\">e</a></p>\n"},
		{"https://example.com/?a[]=1&b=2 end", "<p><a href=\"https://example.com/?a%5B%5D=1&amp;b=2\">https://example.com/?a[]=1&amp;b=2</a> end</p>\n"},
		{"https://example.com/?a[0][1]=x end", "<p><a href=\"https://example.com/?a%5B0%5D%5B1%5D=x\">https://example.com/?a[0][1]=x</a> end</p>\n"},
		{"[e](https://example.com/?a=1&amp;b=2)", "<p><a href=\"https://example.com/?a=1&amp;b=2\">e</a></p>\n"},
		{"[e](https://example.com/a%20b%2Fc)", "<p><a href=\"https://example.com/a%20b%2Fc\">e</a></p>\n"},
		{"[e](https://en.wikipedia.org/wiki/Go_(game))", "<p><a href=\"https://en.wikipedia.org/wiki/Go_(game)\">e</a></p>\n"},
		{"https://en.wikipedia.org/wiki/Go_(game).", "<p><a href=\"https://en.wikipedia.org/wiki/Go_(game)\">https://en.wikipedia.org/wiki/Go_(game)</a>.</p>\n"},
		{"![a](https://example.com/x.png \"T &amp; u\")", "<p><img src=\"https://example.com/x.png\" alt=\"a\" title=\"T &amp; u\"></p>\n"},
		{"[e](https://example.com/x \"T\")", "<p><a href=\"https://example.com/x\" title=\"T\">e</a></p>\n"},
		{"[m](mailto:sec@acme.test)", "<p><a href=\"mailto:sec@acme.test\">m</a></p>\n"},
		{"[s](#section)", "<p><a href=\"#section\">s</a></p>\n"},
		{"[p](/documents/pub-doc)", "<p><a data-trust-document=\"11111111-2222-3333-4444-555555555555\">p</a></p>\n"},
		{"[p](/acme/documents/PUB-DOC)", "<p><a data-trust-document=\"11111111-2222-3333-4444-555555555555\">p</a></p>\n"},
		{"[p](https://ACME.isms.test./documents/pub-doc)", "<p><a data-trust-document=\"11111111-2222-3333-4444-555555555555\">p</a></p>\n"},
		{"[e](https://8.8.8.8/x)", "<p><a href=\"https://8.8.8.8/x\">e</a></p>\n"},
		{"[g](https://github.com/unidoc/isms.sh)", "<p><a href=\"https://github.com/unidoc/isms.sh\">g</a></p>\n"},
		{"[g](https://example.com/a//b)", "<p><a href=\"https://example.com/a//b\">g</a></p>\n"},
		{"[g](<https://example.com/a b>)", "<p><a href=\"https://example.com/a%20b\">g</a></p>\n"},
		{"https://r3---sn-x.example/a a-.example", "<p><a href=\"https://r3---sn-x.example/a\">https://r3---sn-x.example/a</a> a-.example</p>\n"},
		{"[g](https://r3---sn-x.example/) [h](https://a-.example/)", "<p><a href=\"https://r3---sn-x.example/\">g</a> <a href=\"https://a-.example/\">h</a></p>\n"},
		{"see https://example.com/x, and www.example.org.", "<p>see <a href=\"https://example.com/x\">https://example.com/x</a>, and <a href=\"http://www.example.org\">www.example.org</a>.</p>\n"},
		{"<https://example.com/a?b=c&d=e>", "<p><a href=\"https://example.com/a?b=c&amp;d=e\">https://example.com/a?b=c&amp;d=e</a></p>\n"},
		{"<slack://channel?id=1>", "<p>slack://channel?id=1</p>\n"},
		{"![*a* `c` &amp; \\* x\ny](https://example.com/x.png \"q&quot;\\*\")", "<p><img src=\"https://example.com/x.png\" alt=\"a c &amp; * x<br>\ny\" title=\"q&quot;*\"></p>\n"},
		{"[](https://example.com/)", "<p><a href=\"https://example.com/\"></a></p>\n"},
		{"[![i](https://example.com/i.png)](https://example.com/)", "<p><a href=\"https://example.com/\"><img src=\"https://example.com/i.png\" alt=\"i\"></a></p>\n"},
		{"[**b** _i_ ~~s~~](https://example.com/x)", "<p><a href=\"https://example.com/x\"><strong>b</strong> <em>i</em> <del>s</del></a></p>\n"},
		{"[e][r]\n\n[r]: https://example.com/r 'R'\n", "<p><a href=\"https://example.com/r\" title=\"R\">e</a></p>\n"},
		{"| [e](https://example.com/x) |\n|---|\n| https://example.com/y |", "<table>\n<thead>\n<tr>\n<th><a href=\"https://example.com/x\">e</a></th>\n</tr>\n</thead>\n<tbody>\n<tr>\n<td><a href=\"https://example.com/y\">https://example.com/y</a></td>\n</tr>\n</tbody>\n</table>\n"},
		{"<table style=\"min-width: 50px\"><colgroup><col style=\"min-width: 25px\"><col></colgroup><tbody><tr><td colspan=\"1\" rowspan=\"1\"><p><a href=\"https://example.com/x?a=1&amp;b=2\">e</a> https://example.com/y</p></td></tr></tbody></table>", "<table>\n<tbody>\n<tr>\n<td>\n<p><a href=\"https://example.com/x?a=1&amp;b=2\">e</a> https://example.com/y</p>\n</td>\n</tr>\n</tbody>\n</table>\n"},
	} {
		if got := renderTrust(t, tc[0]); got != tc[1] {
			t.Errorf("%q:\n got %q\nwant %q", tc[0], got, tc[1])
		}
	}
}

// The destination of a kept image is prepared for goldmark's own renderer,
// which has to write what that renderer writes for the source as it is.
func TestTrustLinkPolicyImagesAsGoldmark(t *testing.T) {
	stock := goldmark.New(goldmark.WithRendererOptions(ghtml.WithHardWraps()))
	for _, md := range []string{
		"![a](https://example.com/x.png?a=1&b=2)", "![a](https://example.com/x.png?a=1&amp;b=2)",
		"![a](https://example.com/&amp;amp;.png)", "![a](https://example.com/&amp;#46;.png)",
		"![a](https://example.com/&#46;%2E\\_ü.png)", "![*a* `c` &amp; \\* x\ny](https://example.com/x.png \"q&quot;\\*\")",
	} {
		var want bytes.Buffer
		if err := stock.Convert([]byte(md), &want); err != nil {
			t.Fatal(err)
		}
		if got := renderTrust(t, md); got != want.String() {
			t.Errorf("%q:\n got %q\nwant %q", md, got, want.String())
		}
	}
}

// An address that was none of this application's before is none now.
func TestTrustLinkPolicyStaysAsWritten(t *testing.T) {
	for _, tc := range [][2]string{
		{"[g](https://example.com//page)", `<p><a href="https://example.com//page">g</a></p>`},
		{"[g](https://example.com//a//b?c=d//e)", `<p><a href="https://example.com//a//b?c=d//e">g</a></p>`},
		{"[g](#100%)", `<p><a href="#100%25">g</a></p>`},
		{"set http://%TENANT%.example.com/x now", "<p>set http://%TENANT%.example.com/x now</p>"},
		{"see http://a\u2603.example.com/x now", "<p>see http://a\u2603.example.com/x now</p>"},
	} {
		got := strings.TrimSpace(renderTrust(t, tc[0]))
		if visibleText(got) != visibleText(tc[1]) || (strings.HasPrefix(tc[0], "[") && got != tc[1]) {
			t.Errorf("%q: got %q, want %q", tc[0], got, tc[1])
		}
	}
}

// Only a whole host name of its own is this application's.
func TestTrustLinkPolicyHostBoundary(t *testing.T) {
	p := trustLinkPolicy{ApexHost: "isms.sh"}
	const repo = "https://github.com/unidoc/isms.sh"
	const other = "https://ext.example/?u=https://isms.sh.evil.example/"
	for _, u := range []string{repo, other} {
		for _, md := range []string{"[g](" + u + ")", u, "<" + u + ">", editorCell(`<p><a href="` + u + `">g</a></p>`)} {
			got, err := renderTrustMarkdown([]byte(md), p)
			if err != nil {
				t.Fatal(err)
			}
			if targets := linkTargets(got); !slices.Equal(targets, []string{u}) {
				t.Errorf("%q: targets %q\n%s", md, targets, got)
			}
		}
		got, err := renderTrustMarkdown([]byte(editorCell("<p>"+u+"</p>")), p)
		if err != nil {
			t.Fatal(err)
		}
		if v := visibleText(got); v != u {
			t.Errorf("cell text %q, want %q", v, u)
		}
	}
	got, err := renderTrustMarkdown([]byte("[g](https://ext.example/?u=https://isms.sh/x) [h](https://a.isms.sh/x)"), p)
	if err != nil {
		t.Fatal(err)
	}
	if targets := linkTargets(got); len(targets) != 0 {
		t.Errorf("targets %q\n%s", targets, got)
	}
}

// Without hosts nothing is an own address and
// company-only ones still are.
func TestTrustLinkPolicyZeroValue(t *testing.T) {
	got, err := renderTrustMarkdown([]byte("[a](https://isms.test/x) [b](http://localhost/SECRET) [c](/documents/SECRET) https://e.example/a//x"), trustLinkPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	if targets := linkTargets(got); !slices.Equal(targets, []string{"https://isms.test/x", "https://e.example/a//x"}) || strings.Contains(got, "SECRET") {
		t.Errorf("targets %q\n%s", targets, got)
	}
}

// An entry that was only an own address is empty, and a source is still found.
func TestTrustLinkPolicyContentEntries(t *testing.T) {
	const own = "https://isms.test/risks/SECRET"
	for _, only := range []string{own, "<" + own + ">", "[" + own + "](" + own + ")", "[" + own + "](https://other.example/)", "http://localhost/SECRET"} {
		t.Run(only, func(t *testing.T) {
			for kind, body := range map[string]string{
				db.TrustKindCard:   "- " + only + "\n",
				db.TrustKindFAQ:    "## Q\n\n" + only + "\n",
				db.TrustKindUpdate: "## 2027-01-01 T\n\n" + only + "\n",
			} {
				content, warns, reason := parseTrustContent(kind, body, trustTestPolicy())
				switch kind {
				case db.TrustKindUpdate:
					if reason != "" || len(content.Notices) != 1 || content.Notices[0].HTML != "<p></p>" {
						t.Errorf("%s: %+v %v %q", kind, content, warns, reason)
					}
				default:
					if content != nil || reason == "" || len(warns) != 1 {
						t.Errorf("%s: %+v %v %q", kind, content, warns, reason)
					}
				}
			}
		})
	}
	content, _, reason := parseTrustContent(db.TrustKindCard, "- Kept "+own+" [Policy](/documents/pub-doc)\n", trustTestPolicy())
	if reason != "" || content.Items[0].Source == nil || strings.Contains(content.Items[0].HTML, "SECRET") {
		t.Fatalf("%+v %q", content, reason)
	}
}

var oracleIDNA = idna.New(idna.MapForLookup(), idna.Transitional(false), idna.StrictDomainName(false), idna.CheckHyphens(false))

// oracleBad reads a kept address the way a browser does, without the code under
// test, and says why it must not be there ("" when it may).
func oracleBad(target string) string {
	s := strings.TrimFunc(target, func(r rune) bool { return r <= ' ' })
	s = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(s)
	lower := strings.ToLower(s)
	if strings.HasPrefix(s, "#") || strings.HasPrefix(lower, "mailto:") {
		return ""
	}
	s = strings.ReplaceAll(s, `\`, "/")
	rest, ok := "", false
	for _, prefix := range []string{"http://", "https://", "//"} {
		if strings.HasPrefix(strings.ToLower(s), prefix) {
			rest, ok = s[len(prefix):], true
			break
		}
	}
	if !ok {
		return "relative or other scheme"
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	// The renderer percent-encodes the brackets of an IPv6 address; it is
	// judged as the address it names.
	rest = strings.NewReplacer("%5B", "[", "%5D", "]").Replace(rest)
	host := rest[strings.LastIndex(rest, "@")+1:]
	if v6, ok := strings.CutPrefix(host, "["); ok {
		host, _, _ = strings.Cut(v6, "]")
	} else {
		host, _, _ = strings.Cut(host, ":")
	}
	if decoded, err := url.PathUnescape(host); err == nil {
		host = decoded
	}
	return oracleHost(host)
}

// oracleHost judges a host name.
func oracleHost(host string) string {
	if !strings.Contains(host, ":") {
		mapped, err := oracleIDNA.ToASCII(host)
		if err != nil {
			return "unreadable host"
		}
		host = strings.TrimRight(strings.ToLower(mapped), ".")
	}
	if host == "" {
		return "no host"
	}
	if host == "isms.test" || strings.HasSuffix(host, ".isms.test") || host == "trust.acme.example" {
		return "own host"
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		if addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsUnspecified() {
			return "private address"
		}
		return ""
	}
	labels := strings.Split(host, ".")
	last := labels[len(labels)-1]
	if len(labels) == 1 || slices.Contains([]string{"localhost", "local", "internal", "lan"}, last) || strings.HasSuffix(host, ".home.arpa") {
		return "company host"
	}
	hex, isHex := strings.CutPrefix(last, "0x")
	if last != "" && (strings.Trim(last, "0123456789") == "" || isHex && strings.Trim(hex, "0123456789abcdef") == "") {
		return "numeric host"
	}
	return ""
}

// oracleShown is the text and alt text a reader gets of h, without code.
func oracleShown(h string) string {
	var b strings.Builder
	code := 0
	z := xhtml.NewTokenizer(strings.NewReader(h))
	for {
		kind := z.Next()
		if kind == xhtml.ErrorToken {
			return b.String()
		}
		tok := z.Token()
		switch {
		case kind == xhtml.CommentToken: // not seen: the text around it is one
		case kind == xhtml.TextToken && code == 0:
			b.WriteString(tok.Data)
		case tok.Data == "code" && kind == xhtml.StartTagToken:
			code++
			b.WriteByte(' ')
		case tok.Data == "code" && kind == xhtml.EndTagToken:
			code--
		case tok.Data != "a" && tok.Data != "strong" && tok.Data != "em" && tok.Data != "del":
			b.WriteByte(' ')
			for _, a := range tok.Attr {
				if a.Key == "alt" {
					b.WriteString(a.Val + " ")
				}
			}
		}
	}
}

var oracleAddress = regexp.MustCompile(`(?i)(?:https?://|\bwww\.)`)

// oracleTyped is the address of an internal host that is written out in text,
// "" when there is none.
func oracleTyped(text string) string {
	// Another full stop with more of a name behind it is a dot.
	text = otherDot.ReplaceAllString(text, ".$1")
	for _, at := range oracleAddress.FindAllStringIndex(text, -1) {
		rest := text[at[1]:]
		www := strings.EqualFold(text[at[0]:at[0]+1], "w")
		if www {
			if at[0] > 0 && strings.ContainsRune(".-@", rune(text[at[0]-1])) {
				continue
			}
			rest = text[at[0]:]
		}
		end := strings.IndexFunc(rest, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) && !unicode.Is(unicode.Cf, r) && !strings.ContainsRune(".-_%@:", r)
		})
		host, next := rest, ' '
		if end >= 0 {
			host = rest[:end]
			next, _ = utf8.DecodeRuneInString(rest[end:])
		}
		// Bytes that are no text behind a full stop leave no address at all.
		if after, ok := strings.CutPrefix(rest[len(host):], "。"); ok {
			if r, _ := utf8.DecodeRuneInString(after); r == utf8.RuneError {
				continue
			}
		}
		// A symbol may go on the name.
		if next >= utf8.RuneSelf && !unicode.IsSpace(next) && !unicode.IsPunct(next) {
			continue
		}
		host = host[strings.LastIndex(host, "@")+1:]
		host, _, _ = strings.Cut(host, ":")
		// As after an address, punctuation at the end is not part of it.
		host = strings.TrimRight(host, "._")
		if www && strings.Count(host, ".") < 2 {
			continue
		}
		// A name that decodes to these is no host.
		if host = unescapeForTest(host); strings.ContainsAny(host, `%:/?#@`) {
			continue
		}
		switch oracleHost(host) {
		case "own host", "private address":
			return text[at[0]:at[1]] + host
		case "company host":
			// A browser takes these signs for part of the name, which is
			// then not this short one.
			if !strings.ContainsRune("=+~$&!*{}'(),;`[<", next) {
				return text[at[0]:at[1]] + host
			}
		}
	}
	return ""
}

var otherDot = regexp.MustCompile(`[。．｡]([0-9A-Za-z！-ｚ])`)

// namesOwnHost is generous: may raw name a host of the test policy, or of the
// unused one, however it is written?
func namesOwnHost(raw string) bool {
	for range 3 {
		raw = html.UnescapeString(unescapeForTest(raw))
	}
	raw = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Mn, r) || strings.ContainsRune("*~\\_", r) {
			return -1
		}
		return r
	}, norm.NFKC.String(raw))
	return ownName.MatchString(raw)
}

var ownName = regexp.MustCompile(`(?i)isms|acme|unused|xn--`)

func unescapeForTest(s string) string {
	return percent.ReplaceAllStringFunc(s, func(m string) string {
		v, _ := strconv.ParseUint(m[1:], 16, 8)
		return string([]byte{byte(v)})
	})
}

var percent = regexp.MustCompile(`%[0-9a-fA-F]{2}`)

func FuzzTrustLinks(f *testing.F) {
	for _, dest := range []string{
		"https://isms.test/risks/R-1", "https://isms。test/x", "https://ｉｓｍｓ.test/x", "https://isms\u00ad.test", "https://is\u200bms.test",
		"https://iſms.test", "https://isms&#46;test", "https://isms&amp;#46;test", "https://isms.test..", "https:/risks/R-1", "https:risks/R-1",
		"https:///isms.test/x", "///isms.test/x", `https:\\isms.test\x`, "https://intranet/x", "http://localhost", "https://10.0.0.5/",
		"http://167772165/", "https://[::1]/", "https://ext.example/?url=https%3A%2F%2Fisms.test", "https://ext.example/?a[]=1&b=2",
		"https://github.com/unidoc/isms.sh", "https://bücher.example", "/documents/pub-doc", "#s", "mailto:a@b.example", "https://%69sms.test",
	} {
		for place := range uint8(9) {
			f.Add(dest, "x", place, "")
		}
	}
	f.Add("https://other.example", "https://isms.test/x", uint8(0), "")
	f.Add("/documents/secret-doc", "x", uint8(3), "https://ext.example/ok,")
	f.Add("/risks/R-1", "a b", uint8(0), "(https://ext.example/ok)")
	for _, typed := range []string{
		`("https://isms.test/x")`, "Links:HTTPS://isms.test./x", "a、https://isms.test", "http://intranet/文書", "http://192.168.1.10上の",
		"https://s3.{region}.amazonaws.com/b", "https://app-<env>.isms.test/x", "http://app<env>.example.com", `https://isms.test:\<port\>/risks/R-1`, "https://isms.test/risks/1を参照|Approved",
		"https://a.example/x,http://localhost:3000/cb,https://b.example", "https://trust.acme&#046;example/x", "It&#039;s at https://isms.test/x",
		"https://web.archive.org/web/2020/https://bücher.example/x", "https://ext.example/?q=grc.isms.test/x", "_http://foo_http://a.b/_",
		"https://login.example/?scope=api://1234/.default", "https://e.example/a[note](see below)", "WWW.ISMS.test",
		"https://isms。ｔｅｓｔ/x", "https://isms.test。ＩＳＯ担当", "https://ext.example/?u=https://a.example&c@isms.test/x", "https://ext.example/?u=https://app-{env}.isms.test/x",
		"https://isms.test/risks/1を2027-01-15まで", `https://ext.example/?p=C:\docs`,
	} {
		f.Add(typed, "x", uint8(3), "")
		f.Add("https://other.example", typed, uint8(0), "")
	}
	f.Fuzz(func(t *testing.T, dest, label string, place uint8, before string) {
		link := "[" + label + "](" + dest + ")"
		var md string
		switch place % 9 {
		case 0:
			md = before + link
		case 1:
			md = before + "!" + link
		case 2:
			md = before + "<" + dest + ">"
		case 3:
			md = before + dest
		case 4:
			md = before + "[" + label + "][r]\n\n[r]: " + dest + "\n"
		case 5:
			md = editorCell("<p>" + before + `<a href="` + html.EscapeString(dest) + `">` + label + "</a></p>")
		case 6:
			md = before + "[" + label + "](<" + dest + ">)"
		case 7:
			md = before + "[![" + label + "](" + dest + ")](" + dest + ` "` + label + `")`
		case 8:
			md = "| " + before + link + " |\n|---|\n| " + dest + " |\n"
		}
		got, err := renderTrustMarkdown([]byte(md), trustTestPolicy())
		if err != nil {
			t.Fatal(err)
		}
		for _, target := range linkTargets(got) {
			if why := oracleBad(target); why != "" {
				t.Errorf("%s: %q from %q\n%s", why, target, md, got)
			}
		}
		if found := oracleTyped(oracleShown(got)); found != "" {
			t.Errorf("shows %q from %q\n%s", found, md, got)
		}
		// Content that names no own host does not depend on which hosts are own.
		if !namesOwnHost(dest + " " + label + " " + before) {
			p := trustTestPolicy()
			p.ApexHost, p.OrgHost = "unused-apex.zz", "unused-org.zz"
			other, err := renderTrustMarkdown([]byte(md), p)
			if err != nil {
				t.Fatal(err)
			}
			if other != got {
				t.Errorf("depends on the hosts: %q\n%s\n%s", md, got, other)
			}
		}
	})
}
