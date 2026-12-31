package api

import (
	"html"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"isms.sh/internal/isms/export"
)

func trustTestPolicy() trustLinkPolicy {
	return trustLinkPolicy{
		ApexHost: "isms.test",
		OrgHost:  "trust.acme.example",
		Slug:     "acme",
		Docs:     map[string]string{"pub-doc": "11111111-2222-3333-4444-555555555555"},
	}
}

func TestRenderTrustMarkdownLinks(t *testing.T) {
	const pubID = "11111111-2222-3333-4444-555555555555"
	cases := []struct {
		name    string
		md      string
		want    []string // substrings the HTML must contain
		notWant []string // substrings it must not contain
	}{
		{"absolute app path", "see [r](/risks/RISK-12) now", []string{"see r now"}, []string{"RISK-12", "<a"}},
		{"slug-prefixed app path", "[r](/acme/risks/RISK-12)", []string{">r<"}, []string{"RISK-12", "<a"}},
		{"relative path", "[r](risks/RISK-1)", []string{">r<"}, []string{"RISK-1", "<a"}},
		{"dot relative", "[x](./x) [y](../y)", []string{"x y"}, []string{"<a", "./x", "../y"}},
		{"apex url", "[r](https://isms.test/acme/risks/RISK-1)", []string{">r<"}, []string{"RISK-1", "<a"}},
		{"subdomain url", "[r](https://acme.isms.test/risks/1)", []string{">r<"}, []string{"/risks/1", "<a"}},
		{"org custom domain", "[d](https://trust.acme.example/documents/x)", []string{">d<"}, []string{"/documents/", "<a"}},
		{"linkified bare apex", "go to https://isms.test/acme/risks/RISK-1 please", []string{"go to", "please"}, []string{"<a", "href", "isms.test", "RISK-1"}},
		{"linkified www apex-like external", "see https://example.com/x here", []string{`<a href="https://example.com/x">`}, nil},
		{"reference style", "[a][r]\n\n[r]: /risks/RISK-1\n", []string{">a<"}, []string{"RISK-1", "<a"}},
		{"autolink external", "<https://example.com>", []string{`<a href="https://example.com">https://example.com</a>`}, nil},
		{"autolink internal", "<https://isms.test/risks/RISK-9>", nil, []string{"<a", "href", "RISK-9", "isms.test"}},
		{"external link", "[e](https://example.com/x)", []string{`<a href="https://example.com/x">e</a>`}, nil},
		{"external look-alike host", "[e](https://evilisms.test/x) [f](https://isms.test.evil.com/x)", []string{`href="https://evilisms.test/x"`, `href="https://isms.test.evil.com/x"`}, nil},
		{"scheme relative external", "[e](//example.com/x)", []string{`href="//example.com/x"`}, nil},
		{"scheme relative internal", "[e](//isms.test/risks/1)", []string{">e<"}, []string{"<a", "/risks/1"}},
		{"javascript", "[j](javascript:alert(1))", []string{">j<"}, []string{"javascript", "<a"}},
		{"data scheme", "[j](data:text/html;base64,AAAA)", nil, []string{"data:", "<a"}},
		{"mailto", "[m](mailto:sec@acme.test)", []string{`<a href="mailto:sec@acme.test">m</a>`}, nil},
		{"raw html anchor", `<a href="/risks/1">x</a>`, nil, []string{"/risks/1", "<a "}},
		{"script", "hi\n\n<script>alert(1)</script>\n\nbye", []string{"hi", "bye"}, []string{"<script", "alert(1)"}},
		{"internal image", "![alt text](/x.png)", []string{"alt text"}, []string{"<img", "/x.png"}},
		{"relative image", "![alt](x.png)", []string{"alt"}, []string{"<img", "x.png"}},
		{"external image", "![a](https://example.com/x.png)", []string{`<img src="https://example.com/x.png" alt="a">`}, nil},
		{"image inside internal link", "[![pic](/p.png)](/risks/1)", []string{"pic"}, []string{"<a", "<img", "/p.png", "/risks/1"}},
		{"fragment", "[s](#section)", []string{`<a href="#section">s</a>`}, nil},
		{"published document", "[p](/documents/pub-doc)", []string{`<a data-trust-document="` + pubID + `">p</a>`}, []string{"href", "/documents/", "pub-doc"}},
		{"published document with slug and case", "[p](/acme/documents/PUB-DOC)", []string{`<a data-trust-document="` + pubID + `">p</a>`}, []string{"href", "pub-doc", "PUB-DOC"}},
		{"published document by host", "[p](https://acme.isms.test/documents/pub-doc)", []string{`data-trust-document="` + pubID + `"`}, []string{"href", "isms.test"}},
		{"unpublished document", "[u](/documents/secret-doc)", []string{">u<"}, []string{"<a", "secret-doc", "/documents/"}},
		{"formatted text in link survives", "[**bold** text](/risks/1)", []string{"<strong>bold</strong> text"}, []string{"<a", "/risks/1"}},
		{"hard wrap", "a\nb", []string{"<br"}, nil},
		{"table", "| a | b |\n|---|---|\n| 1 | 2 |\n", []string{"<table>", "<td>1</td>"}, nil},
		{"strikethrough", "~~x~~", []string{"<del>x</del>"}, nil},
		{"task list", "- [x] done\n", []string{`type="checkbox"`}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := renderTrustMarkdown([]byte(tc.md), trustTestPolicy())
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("output missing %q\n%s", w, got)
				}
			}
			for _, w := range tc.notWant {
				if strings.Contains(got, w) {
					t.Errorf("output contains %q\n%s", w, got)
				}
			}
		})
	}
}

// A link target must never reach the output as an attribute value or text
// except for the kept external ones, whatever the markup around it.
func TestRenderTrustMarkdownNoInternalTargets(t *testing.T) {
	md := strings.Join([]string{
		"[a](/risks/RISK-12)", "[b](/acme/assets/A-1)", "<https://isms.test/suppliers/3>",
		"![i](https://acme.isms.test/branding/logo.svg)", "[c][ref]", "https://trust.acme.example/tasks/9",
		"", "[ref]: /incidents/INC-4",
	}, "\n")
	got, err := renderTrustMarkdown([]byte(md), trustTestPolicy())
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"RISK-12", "A-1", "suppliers", "branding", "INC-4", "tasks/9", "href", "<img"} {
		if strings.Contains(got, bad) {
			t.Errorf("output contains internal target %q:\n%s", bad, got)
		}
	}
}

// editorTable is a table as the document editor saves it: one HTML block with a
// colgroup, spans on every cell and a paragraph in each. rows are <tr> elements.
func editorTable(rows ...string) string {
	return `<table style="min-width: 50px"><colgroup><col style="min-width: 25px"><col></colgroup><tbody>` +
		strings.Join(rows, "") + `</tbody></table>`
}

func editorRow(cells ...string) string { return "<tr>" + strings.Join(cells, "") + "</tr>" }

func editorTh(html string) string { return `<th colspan="1" rowspan="1">` + html + `</th>` }

func editorTd(html string) string { return `<td colspan="1" rowspan="1">` + html + `</td>` }

// editorCell is a one-row table with one cell holding html.
func editorCell(html string) string { return editorTable(editorRow(editorTd(html))) }

func renderTrust(t *testing.T, md string) string {
	t.Helper()
	got, err := renderTrustMarkdown([]byte(md), trustTestPolicy())
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func wantContains(t *testing.T, got string, want, notWant []string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("output missing %q\n%s", w, got)
		}
	}
	for _, w := range notWant {
		if strings.Contains(got, w) {
			t.Errorf("output contains %q\n%s", w, got)
		}
	}
}

func TestRenderTrustMarkdownEditorTable(t *testing.T) {
	table := editorTable(
		editorRow(editorTh("<p>Head</p>"), editorTh("<p>Other</p>"), editorTh("<p>Third</p>")),
		editorRow(
			`<td colspan="2" rowspan="1" colwidth="120" style="background-color: #ff0000"><p><strong>bold</strong> <em>italic</em> <s>struck</s> <code>a&lt;b</code></p></td>`,
			`<td colspan="1" rowspan="2"><p>first line<br>second line</p><p>second paragraph</p></td>`),
		editorRow(
			editorTd(`<ul><li><p>one</p></li><li><p>two</p><ol start="3"><li><p>deep</p></li></ol></li></ul>`),
			editorTd(`<p><span style="color: rgb(1, 2, 3)">coloured</span></p>`)),
	)
	got := renderTrust(t, "Before.\n\n"+table+"\n\nAfter.\n")
	wantContains(t, got, []string{
		"<p>Before.</p>", "<p>After.</p>", "<table>", "<thead>", "<tbody>",
		"<th>\n<p>Head</p>", "<p>Other</p>",
		`<td colspan="2">`, `<td rowspan="2">`,
		"<strong>bold</strong> <em>italic</em> <del>struck</del> <code>a&lt;b</code>",
		"first line<br>\nsecond line</p>", "<p>second paragraph</p>",
		"<ul>\n<li>\n<p>one</p>", `<ol start="3">`, "<p>deep</p>", "<p>coloured</p>",
	}, []string{"raw HTML omitted", "style", "colgroup", "colwidth", "min-width", "color", "<span"})
	// Covered slots are not drawn: 3 header cells, then 2 and 2.
	if n := strings.Count(got, "<td"); n != 4 {
		t.Errorf("%d body cells, want 4\n%s", n, got)
	}
}

func TestRenderTrustMarkdownEditorTablePlaces(t *testing.T) {
	table := editorCell("<p>inside</p>")
	for name, md := range map[string]string{
		"list item":  "- item\n\n  " + table + "\n",
		"blockquote": "> " + table + "\n",
		"caption":    "<table><caption>Cap</caption><tbody><tr><td><p>inside</p></td></tr></tbody></table>\n",
		"two tables": table + "\n\n" + table + "\n",
		"pre":        editorCell("<pre><code>x &lt; y&#10;\n&#10;\ninside</code></pre>"),
	} {
		t.Run(name, func(t *testing.T) {
			wantContains(t, renderTrust(t, md), []string{"<table>", "inside"}, []string{"raw HTML omitted", "<caption"})
		})
	}
}

func TestRenderTrustMarkdownEditorTableLinks(t *testing.T) {
	const pubID = "11111111-2222-3333-4444-555555555555"
	a := func(href, label string) string {
		return `<p><a target="_blank" rel="noopener noreferrer nofollow" href="` + href + `">` + label + `</a></p>`
	}
	cases := []struct {
		name, cell    string
		want, notWant []string
	}{
		{"external", a("https://example.com/x?a=1&amp;b=2", "e"), []string{`<a href="https://example.com/x?a=1&amp;b=2">e</a>`}, []string{"rel=", "target="}},
		{"mailto", a("mailto:sec@acme.test", "m"), []string{`<a href="mailto:sec@acme.test">m</a>`}, nil},
		{"internal path", a("/risks/RISK-12", "r"), []string{"<p>r</p>"}, []string{"RISK-12", "<a"}},
		{"slug path", a("/acme/risks/RISK-12", "r"), []string{"<p>r</p>"}, []string{"RISK-12", "<a"}},
		{"apex", a("https://isms.test/risks/RISK-1", "r"), []string{"<p>r</p>"}, []string{"RISK-1", "<a"}},
		{"org host", a("https://trust.acme.example/tasks/9", "r"), []string{"<p>r</p>"}, []string{"tasks/9", "<a"}},
		{"published document", a("/documents/pub-doc", "p"), []string{`<a data-trust-document="` + pubID + `">p</a>`}, []string{"href", "pub-doc"}},
		{"unpublished document", a("/documents/secret-doc", "u"), []string{"<p>u</p>"}, []string{"secret-doc", "<a"}},
		{"link around paragraphs and a list", `<a href="https://example.com/"><p>p1</p><ul><li><p>li</p></li></ul></a>`,
			[]string{`<a href="https://example.com/">p1</a>`, `<a href="https://example.com/">li</a>`}, nil},
		{"styled label", a("https://example.com/", "one <strong>two</strong>"), []string{`<a href="https://example.com/">one <strong>two</strong></a>`}, nil},
		{"internal URL as label of an internal link", a("https://isms.test/risks/RISK-1", "https://isms.test/risks/RISK-1"), nil, []string{"RISK-1", "isms.test", "<a"}},
		{"bare internal URL", "<p>go to https://isms.test/acme/risks/RISK-1 now</p>", []string{"go to", "now"}, []string{"RISK-1", "isms.test", "<a"}},
		{"bare www internal", "<p>go to www.isms.test/risks/RISK-1.</p>", []string{"go to ."}, []string{"RISK-1", "isms.test"}},
		{"bare internal URL split by styles", "<p>x https://isms.test/<strong>risks</strong>/<em>RISK-1</em> y</p>", []string{"x ", " y"}, []string{"risks", "RISK-1", "isms.test"}},
		{"bare external URL", "<p>see https://example.com/risks/RISK-1 here</p>", []string{"see https://example.com/risks/RISK-1 here"}, []string{"<a"}},
		{"host-less http", a("https:/risks/RISK-1", "r"), []string{"<p>r</p>"}, []string{"RISK-1", "<a"}},
		{"empty authority", a("///isms.test/risks/RISK-1", "r"), []string{"<p>r</p>"}, []string{"RISK-1", "<a"}},
		{"backslashes", a(`https:\\isms.test\risks\RISK-1`, "r"), []string{"<p>r</p>"}, []string{"RISK-1", "<a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderTrust(t, editorCell(tc.cell))
			wantContains(t, got, append([]string{"<table>"}, tc.want...), tc.notWant)
		})
	}
}

func TestRenderTrustMarkdownEditorTableHostile(t *testing.T) {
	cases := []struct {
		name, cell    string
		want, notWant []string
	}{
		{"script and style", "<p>a<script>alert(1)</script><style>p{}</style>b</p>", []string{"<p>ab</p>"}, []string{"<script", "alert", "<style", "p{}"}},
		{"attributes", `<p onclick="alert(1)" style="x:y" class="c" id="i">t</p>`, []string{"<p>t</p>"}, []string{"onclick", "style", "class", "id="}},
		{"image", `<p><img src="https://example.com/x.png" alt="pic" onerror="alert(1)"></p>`, []string{"<p>pic</p>"}, []string{"<img", "src", "onerror"}},
		{"javascript", `<p><a href="javascript:alert(1)">j</a></p>`, []string{"<p>j</p>"}, []string{"javascript", "<a"}},
		{"encoded javascript", `<p><a href="&#106;avascript:alert(1)">j</a> <a href="java&#10;script:alert(1)">k</a> <a href="java&amp;#10;script:alert(1)">l</a></p>`,
			[]string{"<p>j k l</p>"}, []string{"script", "<a"}},
		{"data", `<p><a href="data:text/html;base64,AAAA">d</a></p>`, []string{"<p>d</p>"}, []string{"data:", "<a"}},
		{"encoded internal path", `<p><a href="&#47;risks&#47;RISK-1">r</a></p>`, []string{"<p>r</p>"}, []string{"RISK-1", "<a"}},
		// The address that was classified is the address the browser gets: one
		// decoding of the attribute, never a second one.
		{"once encoded dot stays encoded", `<p><a href="https://a.example&amp;#46;test/risks/RISK-1">r</a></p>`,
			[]string{`href="https://a.example&amp;#46;test/risks/RISK-1"`}, []string{"a.example.test", `example&#46;`}},
		{"twice encoded dot stays encoded", `<p><a href="https://a.example&amp;amp;#46;test/risks/RISK-1">r</a></p>`,
			[]string{`href="https://a.example&amp;amp;#46;test/risks/RISK-1"`}, []string{"a.example.test", `example&#46;`}},
		{"quote in href", `<p><a href='https://example.com/"onmouseover="x'>q</a></p>`, []string{`href="https://example.com/%22onmouseover=%22x"`}, []string{`"onmouseover="`}},
		{"text escaped once", `<p>&lt;script&gt; &amp;lt; \* "q" 'a' &amp;amp;</p>`,
			[]string{`<p>&lt;script&gt; &amp;lt; \* &quot;q&quot; 'a' &amp;amp;</p>`}, []string{"<script"}},
		{"code escaped once", `<p><code>&lt;i&gt; &amp;lt; \*</code></p><pre><code>&lt;b&gt; &amp;amp; \_</code></pre>`,
			[]string{`<code>&lt;i&gt; &amp;lt; \*</code>`, `&lt;b&gt; &amp;amp; \_`}, []string{"<i>", "<b>"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderTrust(t, editorCell(tc.cell))
			wantContains(t, got, append([]string{"<table>"}, tc.want...), tc.notWant)
		})
	}
}

// Raw HTML that is not exactly one well-formed table is omitted, as before.
func TestRenderTrustMarkdownEditorTableFallback(t *testing.T) {
	for name, md := range map[string]string{
		"truncated":    "<table><tbody><tr><td><p>HIDDEN</p></td></tr></tbody>",
		"cut by blank": "<table><tbody><tr><td><p>HIDDEN</p>\n\n</td></tr></tbody></table>",
		"text after":   editorCell("<p>HIDDEN</p>") + " HIDDEN",
		"div":          "<div>HIDDEN</div>",
		"div around":   "<div>" + editorCell("<p>HIDDEN</p>") + "</div>",
		"inline":       "a <span onclick=\"x\">b</span> <table><tr><td>c</td></tr></table>",
		"no rows":      "<table></table>",
	} {
		t.Run(name, func(t *testing.T) {
			got := renderTrust(t, md)
			wantContains(t, got, []string{"raw HTML omitted"}, []string{"<table", "HIDDEN", "onclick"})
		})
	}
}

// The tables of one text share a cell budget: a small source cannot ask for a
// huge page. A table over what is left is omitted, later ones that fit are
// shown, and after a few omitted ones no more tables are read.
func TestRenderTrustMarkdownEditorTableBudget(t *testing.T) {
	table := func(rows int) string {
		return "<table><tr>" + strings.Repeat("<td></td>", 200) + "</tr>" + strings.Repeat("<tr></tr>", rows-1) + "</table>\n\n"
	}
	small := editorCell("<p>small</p>")
	over := table(300) // 60000 slots
	for _, tc := range []struct {
		name  string
		md    string
		large int
		small bool
	}{
		{"second does not fit what is left", strings.Repeat(table(200), 3), 1, true},
		{"one over the budget", over, 0, true},
		{"four over the budget", strings.Repeat(over, 4), 0, true},
		{"five over the budget", strings.Repeat(over, 5), 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := renderTrust(t, tc.md+small)
			if shown := strings.Contains(got, "<p>small</p>"); shown != tc.small {
				t.Errorf("small table shown = %v, want %v", shown, tc.small)
			}
			want := tc.large
			if tc.small {
				want++
			}
			if n := strings.Count(got, "<table>"); n != want {
				t.Errorf("%d tables, want %d", n, want)
			}
		})
	}
}

func TestRenderTrustMarkdownEditorTableTallRowSpan(t *testing.T) {
	md := `<table><tbody><tr><td rowspan="60"><p>tall</p></td><td><p>a0</p></td><td><p>b0</p></td></tr>` +
		strings.Repeat("<tr><td><p>a</p></td><td><p>b</p></td></tr>", 59) + "</tbody></table>\n"
	got := renderTrust(t, md)
	wantContains(t, got, []string{`<td rowspan="60">`, "<tr>\n<td>\n<p>a</p>\n</td>\n<td>\n<p>b</p>\n</td>\n</tr>\n</tbody>"}, nil)
	if n := strings.Count(got, "<td"); n != 1+60*2 {
		t.Errorf("%d cells, want %d", n, 1+60*2)
	}
}

func TestRenderTrustMarkdownEditorTableNoInternalTargets(t *testing.T) {
	md := editorTable(editorRow(
		editorTd(`<p><a href="/risks/RISK-12">a</a> <a href="/acme/assets/A-1">b</a></p>`),
		editorTd(`<p>https://isms.test/suppliers/3</p><ul><li><p>https://trust.acme.example/tasks/9</p></li></ul>`),
		editorTd(`<p><img src="https://acme.isms.test/branding/logo.svg"><a href="//isms.test/incidents/INC-4">c</a></p>`),
	))
	got := renderTrust(t, md)
	wantContains(t, got, []string{"<table>"}, []string{"RISK-12", "A-1", "suppliers", "branding", "INC-4", "tasks/9", "href", "<img"})
}

var trustTestTag = regexp.MustCompile(`<[^>]*>`)

// visibleText is what a reader sees of rendered HTML.
func visibleText(h string) string {
	return strings.Join(strings.Fields(html.UnescapeString(trustTestTag.ReplaceAllString(h, ""))), " ")
}

// Typed text in a cell loses exactly what the same text loses in a paragraph:
// the addresses linkify finds there and the policy does not keep.
func TestRenderTrustMarkdownEditorTableTypedAddresses(t *testing.T) {
	same := func(s string) [2]string { return [2]string{s, s} }
	cases := [][2]string{
		// Not an address: unchanged.
		same("login at https://{tenant}.example.com/login now"),
		same("https://{bucket}.s3.amazonaws.com/{key}"),
		same("https://[your-domain]/callback x"),
		same("https://api.example.com:{port}/v1"),
		same("Set www. prefix"),
		same("ftp://{host}/x"),
		same("plain text, no address."),
		same("see https://example.com/risks/RISK-1 here"),
		{"x ftp://isms.test/r y", "x y"},
		// Only the address goes.
		{"https://isms.test/risks/1、次に担当者が確認します。", "、次に担当者が確認します。"},
		{"https://isms.test/risks/1—after dash", "—after dash"},
		// A bar belongs to the path: all of it goes.
		{"https://isms.test/risks/1|Approved|2026-01-01", ""},
		{"https://isms.test|Approved|2026-01-01", "|Approved|2026-01-01"},
		{"https://isms.test—our app", "—our app"},
		{"https://isms.test、次に", "、次に"},
		{"https://isms.test(prod)", "(prod)"},
		{"https://isms.test;x", ";x"},
		{"https://isms.test…", "…"},
		{"www.isms.test,foo", ",foo"},
		{"a https://isms.test/1 b www.isms.test/2 c https://acme.isms.test/3 d", "a b c d"},
		{"(see https://isms.test/risks/1).", "(see )."},
	}
	for _, tc := range cases {
		t.Run(tc[0], func(t *testing.T) {
			cell := visibleText(renderTrust(t, editorCell("<p>"+tc[0]+"</p>")))
			if cell != tc[1] {
				t.Errorf("cell text %q, want %q", cell, tc[1])
			}
			if para := visibleText(renderTrust(t, tc[0])); cell != para {
				t.Errorf("cell text %q, paragraph text %q", cell, para)
			}
		})
	}
}

func TestRenderTrustMarkdownEditorTableTypedAddressesInCellsOnly(t *testing.T) {
	for name, tc := range map[string][2]string{
		// Email addresses stay.
		"email":                {"<p>mail a@b.example now</p>", "mail a@b.example now"},
		"email apex":           {"<p>mail sec@isms.test now</p>", "mail sec@isms.test now"},
		"after a link":         {`<p><a href="https://isms.test/risks/1">https://isms.test/risks/1</a>、次に確認</p>`, "、次に確認"},
		"glued after a link":   {`<p><a href="https://isms.test/risks/1">https://isms.test/risks/1</a>next</p>`, "next"},
		"unparseable external": {"<p>x https://example.com/%zz y</p>", "x https://example.com/%zz y"},
		"unparseable internal": {"<p>x https://isms.test/%zz y</p>", "x y"},
		// Only an internal host goes, whatever the scheme.
		"external ftp":          {"<p>x ftp://files.example.com/r y</p>", "x ftp://files.example.com/r y"},
		"external ftp label":    {`<p>Get <a href="ftp://files.example.com/r">ftp://files.example.com/r</a> daily</p>`, "Get ftp://files.example.com/r daily"},
		"internal ftp label":    {`<p>Get <a href="ftp://isms.test/r">ftp://isms.test/r</a> daily</p>`, "Get daily"},
		"escaped internal host": {"<p>x https://a%2Eisms.test/risks y</p>", "x y"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := visibleText(renderTrust(t, editorCell(tc[0]))); got != tc[1] {
				t.Errorf("cell text %q, want %q", got, tc[1])
			}
		})
	}
}

func TestRenderTrustMarkdownEditorTableHeaderRowspan(t *testing.T) {
	md := "<table><tbody><tr><th rowspan=\"2\"><p>Name</p></th><th colspan=\"2\"><p>Rights</p></th></tr>" +
		"<tr><th><p>Read</p></th><th><p>Write</p></th></tr></tbody></table>\n"
	got := renderTrust(t, md)
	wantContains(t, got, []string{"<tbody>\n<tr>\n<th rowspan=\"2\">\n<p>Name</p>", "<th colspan=\"2\">", "<strong>Read</strong>"}, []string{"<thead>"})
	if n := strings.Count(got, "<td"); n != 2 {
		t.Errorf("%d body cells, want 2\n%s", n, got)
	}
}

// In markdown the mark that closes or opens a style lets linkify start right
// after it, so an address at the start of a styled or plain run is found too.
func TestRenderTrustMarkdownEditorTableAddressAfterStyle(t *testing.T) {
	type tc struct{ cell, para, want string }
	var cases []tc
	for _, style := range [][2]string{{"strong", "**"}, {"em", "*"}, {"s", "~~"}} {
		tag, mark := style[0], style[1]
		for _, addr := range []string{"https://isms.test/risks/R-1", "www.isms.test/x", "https://a%2Eisms.test/x"} {
			// after the style, and as the styled text itself
			cases = append(cases,
				tc{"<" + tag + ">Link:</" + tag + ">" + addr + " end", mark + "Link:" + mark + addr + " end", "Link: end"},
				tc{"Link:<" + tag + ">" + addr + "</" + tag + "> end", "Link:" + mark + addr + mark + " end", "Link: end"})
		}
		cases = append(cases, tc{"<" + tag + ">Link:</" + tag + ">https://ok.example/p end",
			mark + "Link:" + mark + "https://ok.example/p end", "Link:https://ok.example/p end"})
	}
	cases = append(cases,
		tc{"x:https://isms.test/1", "x:https://isms.test/1", "x:"},
		tc{`"https://isms.test/1"`, `"https://isms.test/1"`, `""`})
	for _, c := range cases {
		t.Run(c.cell, func(t *testing.T) {
			cell := visibleText(renderTrust(t, editorCell("<p>"+c.cell+"</p>")))
			if cell != c.want {
				t.Errorf("cell text %q, want %q", cell, c.want)
			}
			// Marks markdown cannot read as a style stay as text there.
			if para := visibleText(renderTrust(t, c.para)); strings.NewReplacer("*", "", "~", "").Replace(para) != cell {
				t.Errorf("cell text %q, paragraph text %q", cell, para)
			}
		})
	}
}

// An address that is written out stays readable: an email address as a mailto
// link, any other external one that is no link as plain text. An address of
// this application appears nowhere.
func TestRenderTrustMarkdownWrittenAddresses(t *testing.T) {
	const mail = `<a href="mailto:security@acme.example">security@acme.example</a>`
	for _, tc := range []struct{ md, want string }{
		{"Contact security@acme.example for details.", "<p>Contact " + mail + " for details.</p>"},
		{"<security@acme.example>", "<p>" + mail + "</p>"},
		{"| a |\n|---|\n| security@acme.example |", "<td>" + mail + "</td>"},
		{"see ftp://files.example.com/x now", "<p>see ftp://files.example.com/x now</p>"},
		{"<ftp://files.example.com/x>", "<p>ftp://files.example.com/x</p>"},
		{"see https://example.com/100% now", "<p>see https://example.com/100% now</p>"},
		{"<https://example.com/100%>", "<p>https://example.com/100%</p>"},
		{"<tel:+4912345>", "<p>tel:+4912345</p>"},
		{"<slack://channel?id=1>", "<p>slack://channel?id=1</p>"},
		{`<foo://x.example/?a=1&b="2">`, "<p>foo://x.example/?a=1&amp;b=&quot;2&quot;</p>"},
		{"<javascript:alert(1)>", "<p>javascript:alert(1)</p>"},
		{"<sip:a@b.example>", "<p>sip:a@b.example</p>"},
		{"<urn:isbn:0451450523>", "<p>urn:isbn:0451450523</p>"},
	} {
		t.Run(tc.md, func(t *testing.T) {
			wantContains(t, renderTrust(t, tc.md), []string{tc.want}, nil)
		})
	}

	for name, md := range map[string]string{
		"ftp apex":                          "ftp://isms.test/x",
		"ftp subdomain":                     "ftp://acme.isms.test/x",
		"other scheme, own domain":          "<slack://trust.acme.example/x>",
		"unreadable, apex":                  "https://isms.test/100%",
		"backslashes":                       `<https://isms.test\risks\RISK-12>`,
		"unreadable, escaped dot":           "<https://isms%2Etest/100%>",
		"address inside an address":         "<foo:https://isms.test/risks/1>",
		"escaped address inside an address": "<foo:https://isms%2Etest/100%>",
		"does not parse":                    "<https:/x/100%>",
		"does not parse, port only":         "<https://:80/x/100%>",
		"does not parse, user only":         "<https://u@/x/100%>",
		"address without a host":            "<ftp:/risks/RISK-12>",
		"address with an empty host":        "<ftp:///risks/RISK-12>",
		"path without slashes first":        "<x-y:risks/RISK-12>",
		"path under another scheme":         "<foo:/documents/secret-doc>",
		"escaped path":                      "<x-y:risks%2FRISK-12>",
		"user but no host":                  "<ftp://u@/risks/RISK-12>",
		"port but no host":                  "<ftp://:21/risks/RISK-12>",
		"host that is not plain ASCII":      "<ftp://isms\u3002test/x>",
		"host of punctuation only":          "<ftp://./risks/RISK-12>",
		"host that is an escaped slash":     "<ftp://%2F/risks/RISK-12>",
		"host of one name with a path":      "<slack://risks/RISK-12>",
		"leading dot before one name":       "<x-y://.risks/RISK-12>",
		"ftp host of one name":              "<ftp://isms/x>",
		"escaped path after a bracket":      "<x-y://[::1]risks%2FRISK-12>",
		"user and nothing else":             "<slack://u@>",
		"dotted host, not plain ASCII":      "<ftp://isms\u3002test.example/x>",
		"escaped slash in a dotted host":    "<x-y://a.b%2Frisks%2FRISK-12>",
		"ftp host of one name, no path":     "<ftp://risks>",
		"web host of one name, no path":     "<https://x%>",
		"does not parse, no path":           "<https:x#%>",
		"no slashes, not plain ASCII":       "<sip:a@isms\u3002test>",
	} {
		t.Run(name, func(t *testing.T) {
			if got := strings.TrimSpace(renderTrust(t, "a "+md+" b")); got != "<p>a  b</p>" {
				t.Errorf("output = %q", got)
			}
		})
	}
}

// A link typed against an address is read as a link of its own: an internal
// one keeps only its text.
func TestRenderTrustMarkdownAddressWithLinkAgainstIt(t *testing.T) {
	for _, tc := range [][2]string{
		{"ftp://files.example.com/x[risk](/risks/RISK-12)", "<p>ftp://files.example.com/xrisk</p>"},
		{"see https://example.com/100%,[risk](/documents/secret-doc)", "<p>see https://example.com/100%,risk</p>"},
		{"ftp://files.example.com/x![d](/documents/secret-doc)", "<p>ftp://files.example.com/xd</p>"},
	} {
		t.Run(tc[0], func(t *testing.T) {
			if got := strings.TrimSpace(renderTrust(t, tc[0])); got != tc[1] {
				t.Errorf("output = %q", got)
			}
		})
	}
}

// A written address reads the same in a paragraph and in an editor table.
func TestRenderTrustMarkdownWrittenAddressesInCells(t *testing.T) {
	for _, s := range []string{
		"x security@acme.example y",
		"x ftp://files.example.com/r y",
		"x https://example.com/100% y",
		"x ftp://isms.test/r y",
		"x ftp://acme.isms.test/r y",
		"x https://isms.test/100% y",
	} {
		t.Run(s, func(t *testing.T) {
			para := visibleText(renderTrust(t, s))
			if cell := visibleText(renderTrust(t, editorCell("<p>"+s+"</p>"))); cell != para {
				t.Errorf("cell text %q, paragraph text %q", cell, para)
			}
		})
	}
}

// A plain <br> in text is a line break; other raw HTML stays out.
func TestRenderTrustMarkdownLineBreakTag(t *testing.T) {
	for _, br := range []string{"<br>", "<br/>", "<br />", "<BR>"} {
		t.Run(br, func(t *testing.T) {
			wantContains(t, renderTrust(t, "first"+br+"second"), []string{"<p>first<br>\nsecond</p>"}, nil)
			wantContains(t, renderTrust(t, "| a |\n|---|\n| first"+br+"second |"), []string{"<td>first<br>\nsecond</td>"}, nil)
		})
	}
	// In the text of an image it is a space.
	t.Run("image", func(t *testing.T) {
		wantContains(t, renderTrust(t, "![a<br>b](https://e.example/i.png)"), []string{`alt="a b"`}, []string{"<br"})
		wantContains(t, renderTrust(t, "![a<br>b](/x.png)"), []string{"<p>a b</p>"}, []string{"<br"})
	})
	for _, md := range []string{`first<br class="x">second`, "first<brx>second", "first</br>second", "first<wbr>second"} {
		t.Run(md, func(t *testing.T) {
			wantContains(t, renderTrust(t, md), []string{"<p>first<!-- raw HTML omitted -->second</p>"}, []string{"<br"})
		})
	}
}

// A table over the budget is refused before its grid is built: it costs a
// fraction of what reading the same table in full does.
func TestRenderTrustMarkdownEditorTableOverBudgetNotBuilt(t *testing.T) {
	src := []byte("<table><tr>" + strings.Repeat("<td></td>", 200) + "</tr>" + strings.Repeat("<tr></tr>", 999) + "</table>\n")
	allocated := func(f func() error) uint64 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if err := f(); err != nil {
			t.Fatal(err)
		}
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	full := allocated(func() error { _, err := export.Parse(src); return err })
	refused := allocated(func() error { _, err := renderTrustMarkdown(src, trustTestPolicy()); return err })
	t.Logf("read in full %d bytes, refused %d bytes", full, refused)
	if refused*3 > full {
		t.Errorf("refused table allocated %d bytes, read in full %d", refused, full)
	}
}
