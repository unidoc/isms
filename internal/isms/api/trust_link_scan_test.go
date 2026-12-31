package api

import (
	"strings"
	"testing"
	"time"

	"isms.sh/internal/isms/db"
)

// typedPlaces puts x where text is shown: typed, in a cell, as the text of a
// link and as alt text.
func typedPlaces(x string) map[string]string {
	return map[string]string{
		"paragraph": "go " + x + " end",
		"cell":      editorCell("<p>go " + strings.NewReplacer("&", "&amp;", "<", "&lt;", `\<`, "&lt;", `\>`, "&gt;").Replace(x) + " end</p>"),
		"link text": "[go " + x + " end](https://other.example/)",
		"alt":       "![go " + x + " end](https://other.example/i.png)",
	}
}

func assertGone(t *testing.T, text string, secrets ...string) {
	t.Helper()
	for place, md := range typedPlaces(text) {
		got := renderTrust(t, md)
		for _, s := range secrets {
			if strings.Contains(got, s) {
				t.Errorf("%s %q: output holds %q\n%s", place, text, s, got)
			}
		}
	}
}

// A typed internal address is found wherever it stands.
func TestTrustLinkPolicyTypedAnywhere(t *testing.T) {
	const own = "https://isms.test/SECRET"
	for _, around := range []string{
		`("%s")`, "Links:%s", "[%s]", `\<%s\>`, "a\u00a0%s", "a\t%s", `"%s"`, "«%s»", "„%s“", "‘%s’", "`a` /%s", "=%s",
		"|%s", ",%s", ";%s", "a>%s", "-%s", "—%s", "–%s", "→%s", "•%s", "、%s", "。%s", "（%s）", "请访问%s", "x%s",
		"a\u200b%s", "a\u200c%s",
	} {
		assertGone(t, strings.Replace(around, "%s", own, 1), "SECRET", "isms.test")
	}
	for _, addr := range []string{
		"HTTPS://isms.test/SECRET", "Https://Isms.Test/SECRET", "WWW.isms.test/SECRET", "Www.ISMS.test/SECRET",
		"https://isms.test./SECRET", "https://isms.test../SECRET", "https://isms.test:443/SECRET", "https://u:p@isms.test/SECRET",
	} {
		assertGone(t, addr, "SECRET", "isms.test", "ISMS.test")
	}
	for _, sep := range []string{"、", ",", "|", ";"} {
		assertGone(t, "https://ext.example"+sep+own, "SECRET", "isms.test")
		assertGone(t, "https://ext.example/a"+sep+own, "SECRET", "isms.test")
		assertGone(t, "www.ext.example"+sep+"www.isms.test/SECRET", "SECRET", "isms.test")
	}
}

// Letters of any language and any ASCII go with the path.
func TestTrustLinkPolicyTypedPath(t *testing.T) {
	for _, addr := range []string{
		"see http://intranet/hr/SECRETÜbersicht.pdf", "http://intranet/SECRET文書", "https://10.0.0.5/SECRETgröße",
		"https://isms.test/documents/über-SECRET.pdf and more", "https://isms.test/a|SECRET", `https://isms.test/a\_SECRET`,
		"https://isms.test/a*SECRET*", "https://isms.test/a_SECRET_", "http://intranet/a(1)/SECRET",
	} {
		assertGone(t, addr, "SECRET", "bersicht", "文書", "größe", "isms.test", "intranet")
	}
}

// An address inside an autolink of another scheme is found too.
func TestTrustLinkPolicyInsideAutolink(t *testing.T) {
	for _, md := range []string{"<shttp://intranet>", "<foo:http://localhost>", `<http://isms.test">`} {
		if got := renderTrust(t, "a "+md+" b"); got != "<p>a  b</p>\n" {
			t.Errorf("%q: %q", md, got)
		}
	}
}

// Text written against an address without a space stays.
func TestTrustLinkPolicyTypedAgainstText(t *testing.T) {
	for _, tc := range [][2]string{
		{"http://192.168.1.10上の", "上の"},
		{"https://intranet。次", "。次"},
		{"https://isms.test次に", "次に"},
		{"https://isms.test、次に", "、次に"},
		{"「https://isms.test/a」次に", "「」次に"},
		{"**https://isms.test**next", "next"},
		{"https://isms.test/1**https://ext.example/**", "https://ext.example/"},
	} {
		if got := visibleText(renderTrust(t, tc[0])); got != tc[1] {
			t.Errorf("%q: text %q, want %q", tc[0], got, tc[1])
		}
	}
}

// Content that names nothing internal is output as before the link policy of
// internal addresses.
func TestTrustLinkPolicyExternalAsBefore(t *testing.T) {
	for _, tc := range [][2]string{
		{"see https://web.archive.org/web/2020/https://bücher.example/x now", "<p>see <a href=\"https://web.archive.org/web/2020/https://b\">https://web.archive.org/web/2020/https://b</a>ücher.example/x now</p>\n"},
		{"https://translate.example/?u=https://müller.example/", "<p><a href=\"https://translate.example/?u=https://m\">https://translate.example/?u=https://m</a>üller.example/</p>\n"},
		{"| https://web.archive.org/web/2020/https://bücher.example/x |\n|---|\n", "<table>\n<thead>\n<tr>\n<th><a href=\"https://web.archive.org/web/2020/https://b\">https://web.archive.org/web/2020/https://b</a>ücher.example/x</th>\n</tr>\n</thead>\n</table>\n"},
		{editorCell("<p>https://translate.example/?u=https://müller.example/</p>"), "<table>\n<tbody>\n<tr>\n<td>\n<p>https://translate.example/?u=https://müller.example/</p>\n</td>\n</tr>\n</tbody>\n</table>\n"},
		{"https://e.example/a[note](see below)", "<p><a href=\"https://e.example/a%5Bnote%5D(see\">https://e.example/a[note](see</a> below)</p>\n"},
		{"set http://app-{env}.example.com/x", "<p>set http://app-{env}.example.com/x</p>\n"},
		{"set http://api$ENV.example.com/x", "<p>set http://api$ENV.example.com/x</p>\n"},
		{"x https://e.example/a[a](b c) y", "<p>x <a href=\"https://e.example/a%5Ba%5D(b\">https://e.example/a[a](b</a> c) y</p>\n"},
	} {
		if got := renderTrust(t, tc[0]); got != tc[1] {
			t.Errorf("%q:\n got %q\nwant %q", tc[0], got, tc[1])
		}
	}
}

// Another scheme or a path that begins with // is no address of a company host.
func TestTrustLinkPolicyNotCarried(t *testing.T) {
	for _, u := range []string{
		"https://login.example/authorize?client_id=x&scope=api://1234-abcd/.default",
		"https://console.example/browser?path=s3://my-bucket/key",
		"https://login.example/?redirect_uri=myapp://callback",
		"https://img.example/render?src=gs://bucket/logo.png",
		"https://www.google.com/search?q=//TODO",
		"https://ext.example/?q=intranet",
		"https://ext.example/?utm_source=isms.test&utm_medium=web",
		"https://ext.example/?ref=isms.test",
		"https://ext.example/?ref=isms.test/",
		"https://ext.example/?q=notisms.test/x",
		"https://ext.example/?q=isms.test.evil.example",
	} {
		for _, md := range []string{"[a](" + u + ")", "![a](" + u + ")", u} {
			got := renderTrust(t, md)
			if targets := linkTargets(got); len(targets) != 1 {
				t.Errorf("%q: targets %q\n%s", md, targets, got)
			}
		}
	}
}

// Redirects carry their target in several spellings.
func TestTrustLinkPolicyRedirectSpellings(t *testing.T) {
	for _, u := range []string{
		"https://ext.example/?q=grc.isms.test/documents/SECRET",
		"https://ext.example/?q=isms.test/SECRET",
		"https://ext.example/?a=1&q=grc.isms.test%2FSECRET&b=2",
		"https://ext.example/?u=https:/isms.test/SECRET",
		"https://ext.example/?u=http:%5C%5Cisms.test%5CSECRET",
		"https://urldefense.example/v3/__https://sub.isms.test__;!!abc$",
		"https://urldefense.example/v2/url?u=https-3A__isms.test_documents_SECRET&d=x",
		"https://ext.example/?u=%3D//trust.acme.example/SECRET",
	} {
		for _, md := range []string{"[y](" + u + ")", "go <" + u + "> y", editorCell(`<p><a href="` + strings.ReplaceAll(u, "&", "&amp;") + `">y</a></p>`)} {
			got := renderTrust(t, md)
			if targets := linkTargets(got); len(targets) != 0 || strings.Contains(got, "SECRET") {
				t.Errorf("%q: %s", md, got)
			}
		}
	}
}

// A host a browser refuses that reads as an own one without its format
// characters.
func TestTrustLinkPolicyFormatCharacters(t *testing.T) {
	for _, host := range []string{"isms\u200c.test", "is\u200dms.test", "trust.acme\u200c.example"} {
		assertGone(t, "https://"+host+"/SECRET", "SECRET")
		got := renderTrust(t, `[y](https://other.example/ "https://`+host+`/SECRET")`)
		if strings.Contains(got, "SECRET") {
			t.Errorf("title: %s", got)
		}
	}
}

func TestTrustLinkPolicyTitleUserinfo(t *testing.T) {
	got := renderTrust(t, `[y](https://other.example/ "https://me@example.com/a")`)
	wantContains(t, got, []string{`title="https://me@example.com/a"`}, nil)
}

// A link to a published document that showed only its own address shows the
// document's title.
func TestTrustLinkPolicyPublishedDocumentTitle(t *testing.T) {
	const pub = "11111111-2222-3333-4444-555555555555"
	const own = "https://isms.test/documents/pub-doc"
	p := trustTestPolicy()
	p.DocTitles = map[string]string{pub: "Access <Policy>"}
	render := func(md string) string {
		got, err := renderTrustMarkdown([]byte(md), p)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	link := `<a data-trust-document="` + pub + `">Access &lt;Policy&gt;</a>`
	for _, md := range []string{
		"[" + own + "](" + own + ")", "- [" + own + "](/documents/pub-doc)", "[<" + own + ">](" + own + ")",
		"[https://isms.test/risks/SECRET](/documents/pub-doc)", "| [" + own + "](" + own + ") |\n|---|\n",
		editorCell(`<p><a href="` + own + `">` + own + `</a></p>`),
	} {
		wantContains(t, render(md), []string{link}, []string{"SECRET", "isms.test"})
	}
	wantContains(t, render("[see "+own+"](/documents/pub-doc)"), []string{`">see </a>`}, []string{"Access"})
	content, _, reason := parseTrustContent(db.TrustKindCard, "- ["+own+"]("+own+")\n", p)
	if reason != "" || content.Items[0].Source == nil || content.Items[0].Source.ID != pub || !strings.Contains(content.Items[0].HTML, link) {
		t.Errorf("%+v %q", content, reason)
	}
	// Without a title, and with one that holds an address, the link goes.
	for _, titles := range []map[string]string{nil, {pub: "see " + own}} {
		p.DocTitles = titles
		if got := render("a [" + own + "](" + own + ")"); got != "<p>a </p>\n" {
			t.Errorf("got %q", got)
		}
	}
}

// Rendering grows with the text, not with its square.
func TestTrustLinkPolicyTime(t *testing.T) {
	if testing.Short() {
		t.Skip("timing")
	}
	for _, piece := range []string{
		"_http://foo", "~http://a", "http://a_b~", "(www.[", "https://isms.test/x ", "plain prose, nothing else here. ",
		"_http://a.example/", "www.a_", "http://a,", "(http://a.example/[", "(http://a.b[x](y ", "http://a.example/_", "http://intranet/(", "http://[", "_http://[", "http://a:", "http://a@", "//@", "[x](https://e.example/a?b=c",
	} {
		took := func(size int) time.Duration {
			md := strings.Repeat(piece, size/len(piece))
			start := time.Now()
			renderTrust(t, md)
			return time.Since(start)
		}
		small, large := took(50_000), took(200_000)
		t.Logf("%q 50 KB %v, 200 KB %v", piece, small, large)
		// A quadratic text takes 16 times as long as a quarter of it. The
		// ratio holds on a slow machine; the floor leaves short times out.
		if large > 20*time.Second || (large > 300*time.Millisecond && large > 10*small) {
			t.Errorf("%q: 50 KB %v, 200 KB %v", piece, small, large)
		}
	}
}
