package api

import (
	"bytes"
	"html"
	"strings"
	"testing"

	"github.com/yuin/goldmark"
	"isms.sh/internal/isms/db"
)

// shownText is the text a reader gets of h, with its white space as it is.
func shownText(h string) string {
	return html.UnescapeString(strings.TrimSpace(trustTestTag.ReplaceAllString(h, "")))
}

// assertShown renders each text in a paragraph and in an editor table cell.
// A third value is the text in the cell when it differs.
func assertShown(t *testing.T, cases [][]string) {
	t.Helper()
	for _, tc := range cases {
		if got := shownText(renderTrust(t, tc[0])); got != tc[1] {
			t.Errorf("%q: text %q, want %q", tc[0], got, tc[1])
		}
		want := tc[len(tc)-1]
		cell := strings.NewReplacer(`\<`, "&lt;", `\>`, "&gt;", "<", "&lt;", ">", "&gt;").Replace(tc[0])
		if got := shownText(renderTrust(t, editorCell("<p>"+cell+"</p>"))); got != want {
			t.Errorf("cell %q: text %q, want %q", tc[0], got, want)
		}
	}
}

// A host with a placeholder in it is no company host: the address stays whole.
// It is internal when the rest of the name is.
func TestTrustLinkPolicyPlaceholderHost(t *testing.T) {
	for _, addr := range []string{
		"https://s3.{region}.amazonaws.com/bucket", "https://app-[env].example.com/login", "https://app.[env].example.com/login",
		"https://app.{env}.example.com/x", "https://app-{{ .Values.env }}.example.com/x", "https://app-${ENV}.example.com/x",
		"https://api.{domain}/v1", "https://app-{domain}/v1", "https://api.$DOMAIN/v1", "https://app.[domain]/v1",
		"https://[env].example.com/x", "https://{env}.example.com/x", "http://{host}:8080/x", "https://{user}:{password}@ext.example/x", "https://s3.eu-west.{x}.amazonaws.com/b",
	} {
		assertShown(t, [][]string{{"go " + addr + " now", "go " + addr + " now"}})
	}
	assertShown(t, [][]string{
		{`go https://app-\<env\>.example.com/login now`, "go https://app-<env>.example.com/login now"},
		{`go https://app.\<env\>.example.com/login now`, "go https://app.<env>.example.com/login now"},
		{`go https://app-\<your env\>.example.com/login now`, "go https://app-<your env>.example.com/login now"},
	})
	// Typed without a backslash it is raw HTML, which is left out as ever.
	if got, want := renderTrust(t, "https://app-<env>.example.com/login"), "<p>https://app-<!-- raw HTML omitted -->.example.com/login</p>\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	for _, addr := range []string{
		"https://app-{env}.isms.test/SECRET", "https://{tenant}.isms.test/SECRET", "https://app.[env].isms.test/SECRET",
		`https://app-\<env\>.isms.test/SECRET`, "https://[env].isms.test/SECRET", "https://db-{env}.corp.internal/SECRET",
		"https://isms.test{x}.example.com", "https://app-{env}.isms.test+", "https://app-{env}.isms.test+x", "https://app-{env}.isms.test{x}./y",
		"https://{user}:{password}@isms.test/SECRET", `https://\<user\>@isms.test/SECRET`, "https://{user}@localhost/SECRET",
	} {
		assertGone(t, addr, "SECRET", "isms.test", "internal")
	}
	// A note or a tag against a company host is no placeholder in its name.
	assertShown(t, [][]string{
		{"see http://intranet[1] ok", "see [1] ok"},
		{"see http://intranet.[1] ok", "see .[1] ok"},
		{"see http://intranet[1.2] ok", "see [1.2] ok"},
	})
	if got := shownText(renderTrust(t, "http://intranet<b>.x.y</b>")); got != ".x.y" {
		t.Errorf("tag against a host: %q", got)
	}
	if got := renderTrust(t, "See https://ext.example.<br>www.isms.test/SECRET"); !strings.Contains(got, `href="https://ext.example"`) || strings.Contains(got, "isms.test") {
		t.Errorf("line break: %s", got)
	}
}

// Text written against the path of an internal address stays.
func TestTrustLinkPolicyTextAgainstPath(t *testing.T) {
	assertShown(t, [][]string{
		{"詳細は https://isms.test/risks/1を参照してください。", "詳細は を参照してください。"},
		{"詳細は https://isms.test/risks/1をISO担当に確認。", "詳細は をISO担当に確認。"},
		{"请看 https://isms.test/risks/1的内容", "请看 的内容"},
		{"ดู https://isms.test/risks/1ได้", "ดู ได้"},
		{"https://isms.test/risks/1|Approved|2026-01-01", "|Approved|2026-01-01"},
		{"https://isms.test/risks/1を参照|Approved|N/A", "を参照|Approved|N/A"},
		{"https://ext.example/?u=https://isms.test/SECRET次に", "次に"},
		{"https://ext.example/?u=https://isms.test/SECRET|Approved", "|Approved"},
	})
	// A path goes on over such a script, and a query over the sign.
	for _, addr := range []string{
		"http://intranet/文書/SECRET", "http://intranet/a文書/SECRET", "http://intranet/a文書.pdf", "https://isms.test/documents/方針文書",
		"https://isms.test/?f=a|b&id=SECRET", "https://isms.test/?f=a|b|c&id=SECRET", "http://intranet/SECRETgröße", "https://isms.test/über-SECRET.pdf",
		"https://ext.example/?a=1次|b=https%3A%2F%2Fisms.test%2FSECRET",
	} {
		assertShown(t, [][]string{{"go " + addr + " now", "go  now"}})
	}
	// An external address is not cut.
	assertShown(t, [][]string{{"https://ext.example/a|b|c", "https://ext.example/a|b|c"}, {"https://ext.example/1を参照", "https://ext.example/1を参照"}})
}

// Text written against the slash at the end of an internal address stays when it
// begins with a particle; a folder or file of that script goes.
func TestTrustLinkPolicyTextAgainstSlash(t *testing.T) {
	for _, text := range []string{
		"を参照してください。", "をご覧ください", "をISO担当に確認", "を2027-01-15までに", "にアクセス", "にあります。", "は社内のみ", "から確認", "のご案内", "です。", "で",
	} {
		for _, own := range []string{"https://isms.test/", "http://intranet/", "http://localhost:3000/", "https://isms.test/risks/", "https://ext.example/?u=https://isms.test/"} {
			assertShown(t, [][]string{{"詳細は " + own + text, "詳細は " + text}})
		}
		assertShown(t, [][]string{{"https://ext.example/" + text, "https://ext.example/" + text}})
	}
	for _, path := range []string{"文書/SECRET", "文書", "はじめに", "のれん", "にほんご", "を文書/SECRET", "を文書.pdf", "をa?id=SECRET", "からだ", "サーバ"} {
		assertShown(t, [][]string{{"go http://intranet/" + path + " now", "go  now"}})
	}
}

// Text written against a company host of one name stays.
func TestTrustLinkPolicyTextAgainstName(t *testing.T) {
	assertShown(t, [][]string{
		{"社内Wikiは https://intranetにあります。", "社内Wikiは にあります。"},
		{"http://localhostを開いてください", "を開いてください"},
		{"http://localhostをISO担当に確認", "をISO担当に確認"},
		{"http://localhost:3000を開いて", "を開いて"},
		{"http://intranetは:", "は:"},
		{"请打开http://intranet查看", "请打开查看"},
		{"http://intranetได้", "ได้"},
		// Letters of other scripts, a path or another part belong to the name.
		{"go http://größe now", "go  now"},
		{"go http://ab文書/SECRET now", "go  now"},
		{"go http://文書 now", "go  now"},
		{"go http://ab文書.local now", "go  now"},
		{"https://intranet。ＯＫ", "https://intranet。ＯＫ"},
		{"https://ext.exampleを参照", "https://ext.exampleを参照"},
	})
}

// A host too long to open is not mapped, but the own name at its end is found.
func TestTrustLinkPolicyLongHost(t *testing.T) {
	for _, long := range []string{strings.Repeat("a", 1100), strings.Repeat("a.", 600) + "b", strings.Repeat("文", 400), strings.Repeat("%61", 400)} {
		own := "https://" + long + ".isms.test/SECRET"
		for _, md := range []string{own, "[" + own + "](https://ext.example)", "[x](" + own + ")", "https://ext.example/?u=" + own} {
			if got := renderTrust(t, md); strings.Contains(got, "SECRET") {
				t.Errorf("%.20q: %s", long, got[max(0, len(got)-200):])
			}
		}
		if got := renderTrust(t, "https://"+long+".ext.example/KEPT"); !strings.Contains(got, "KEPT") {
			t.Errorf("%.20q: external address is gone", long)
		}
	}
}

// Text is decoded once and as it is rendered, so what stays of it reads the
// same and an own host is found however it is written.
func TestTrustLinkPolicyDecodedOnce(t *testing.T) {
	stock := goldmark.New()
	for _, s := range []string{
		"It&#039;s", `\&lt;tag>`, "&amp;lt;b", "&#38;lt;", "&#0046;", "&#x2e;", "&#X2E;", "&#12345678;", "&#x1234567;", "&#0;", "&#xD800;", "&nbsp;x", "&nope;", `a\b \\ \_`, "&copy;&#x1F600;", "a\x00b", "&", "&#", "&#;", "&#x;", `"q"`,
	} {
		var want bytes.Buffer
		if err := stock.Convert([]byte("x"+s+" at  today"), &want); err != nil {
			t.Fatal(err)
		}
		if got := renderTrust(t, "x"+s+" at https://isms.test/x today"); got != want.String() {
			// Two spaces may be one in the source: compare without them.
			if strings.ReplaceAll(got, " ", "") != strings.ReplaceAll(want.String(), " ", "") {
				t.Errorf("%q:\n got %q\nwant %q", s, got, want.String())
			}
		}
	}
	for _, dot := range []string{"&#046;", "&#0046;", "&#46;", "&#x2e;", `\.`, "&period;"} {
		for _, addr := range []string{"https://trust.acme" + dot + "example/SECRET", "https://isms" + dot + "test/SECRET", "https://acme.isms" + dot + "test/SECRET"} {
			for _, md := range []string{
				"go " + addr + " now", "[go " + addr + "](https://other.example/)", "![go " + addr + "](https://other.example/i.png)",
				`![y](https://other.example/i.png "` + addr + `")`, `[y](https://other.example/ "` + addr + `")`,
			} {
				if got := renderTrust(t, md); strings.Contains(got, "SECRET") {
					t.Errorf("%q: %s", md, got)
				}
			}
		}
	}
}

// An address that begins outside a link and goes on in its text is read whole.
func TestTrustLinkPolicyAddressOverLink(t *testing.T) {
	const ext = `<a href="https://other.example/">`
	for _, tc := range [][2]string{
		{"go https://[isms.test/SECRET](/x) now", "<p>go  now</p>\n"},
		{"go https://![isms.test/SECRET](/x) now", "<p>go  now</p>\n"},
		{"go http://[intranet/SECRET](/x) now", "<p>go  now</p>\n"},
		{"go https://[**isms.test**/SECRET](/x) now", "<p>go <strong></strong> now</p>\n"},
		{"go https://[isms](/x).test/SECRET now", "<p>go  now</p>\n"},
		{"go https://[isms.test/SECRET](https://other.example/) now", "<p>go  now</p>\n"},
		{"go https://[isms.test/SECRET and more](https://other.example/) now", "<p>go " + ext + " and more</a> now</p>\n"},
		{"go www.[isms.test/SECRET](https://other.example/) now", "<p>go  now</p>\n"},
		{"go https://ext.example/?u=https://[isms.test/SECRET](/x) now", "<p>go  now</p>\n"},
		{editorCell(`<p>go https://<a href="/x">isms.test/SECRET</a> now</p>`), "<table>\n<tbody>\n<tr>\n<td>\n<p>go  now</p>\n</td>\n</tr>\n</tbody>\n</table>\n"},
		// Nothing of this application, so it stays as written.
		{"go https://[example](https://other.example/) now", "<p>go https://" + ext + "example</a> now</p>\n"},
		{"go https://[ext.example/x](/x) now", "<p>go https://ext.example/x now</p>\n"},
		{"go https://ext.example/a,[note](/x) now", "<p>go <a href=\"https://ext.example/a\">https://ext.example/a</a>,note now</p>\n"},
		// What stays readable by itself does not depend on a link elsewhere.
		{"https://web.archive.org/web/2020/https://b\u00fccher.example/x [y](/x)", "<p><a href=\"https://web.archive.org/web/2020/https://b\">https://web.archive.org/web/2020/https://b</a>\u00fccher.example/x y</p>\n"},
	} {
		if got := renderTrust(t, tc[0]); got != tc[1] {
			t.Errorf("%q:\n got %q\nwant %q", tc[0], got, tc[1])
		}
	}
}

// A NUL ends an address and does not hide the one behind it.
func TestTrustLinkPolicyNUL(t *testing.T) {
	for _, tc := range [][2]string{
		{"http://a.example\x00https://isms.test/SECRET", "http://a.example\uFFFD"},
		{"https://isms.test/SECRET\x00next", "\uFFFDnext"},
	} {
		if got := shownText(renderTrust(t, tc[0])); got != tc[1] {
			t.Errorf("%q: %q, want %q", tc[0], got, tc[1])
		}
	}
}

// Of addresses typed against each other only the internal one goes.
func TestTrustLinkPolicyInternalInList(t *testing.T) {
	for _, tc := range [][2]string{
		{"https://a.example/x,http://localhost:3000/cb", "<p><a href=\"https://a.example/x\">https://a.example/x</a>,</p>\n"},
		{"https://a.example/x,http://localhost:3000/cb,https://b.example/y", "<p><a href=\"https://a.example/x\">https://a.example/x</a>,,https://b.example/y</p>\n"},
		{"https://a.example/x,https://b.example/y,https://isms.test/SECRET", "<p><a href=\"https://a.example/x,https://b.example/y\">https://a.example/x,https://b.example/y</a>,</p>\n"},
		{"https://a.example/x;https://isms.test/SECRET", "<p><a href=\"https://a.example/x\">https://a.example/x</a>;</p>\n"},
		{"https://a.example/x|https://isms.test/SECRET", "<p><a href=\"https://a.example/x\">https://a.example/x</a>|</p>\n"},
		{"www.a.example/x,www.isms.test/SECRET", "<p><a href=\"http://www.a.example/x\">www.a.example/x</a>,</p>\n"},
		{"(https://a.example/x,https://isms.test/SECRET)", "<p>(<a href=\"https://a.example/x\">https://a.example/x</a>,)</p>\n"},
		{"https://a.example/x,http://localhost/cb,[y](https://b.example/)", "<p><a href=\"https://a.example/x\">https://a.example/x</a>,,<a href=\"https://b.example/\">y</a></p>\n"},
	} {
		if got := renderTrust(t, tc[0]); got != tc[1] {
			t.Errorf("%q:\n got %q\nwant %q", tc[0], got, tc[1])
		}
	}
}

// A port that is no number is still the port of an internal host.
func TestTrustLinkPolicyPlaceholderPort(t *testing.T) {
	for _, addr := range []string{
		"https://isms.test:{port}/risks/RISK-12", "http://localhost:$PORT/admin/login", "http://localhost:${PORT}/admin", "http://localhost:PORT/admin",
		`https://isms.test:\<port\>/risks/RISK-12`, `https://isms.test:\<your port\>/risks/RISK-12`, "https://isms.test:[port]/risks/RISK-12",
		"https://isms.test:{{ .port }}/risks/RISK-12", "https://isms.test:80{x}/risks/RISK-12", "http://localhost:{port}", "http://10.0.0.5:{port}?a=b",
		"https://u:p@isms.test:{port}/risks/RISK-12", "https://isms.test:/risks/RISK-12", "https://isms.test:443/risks/RISK-12",
	} {
		assertShown(t, [][]string{{"go " + addr + " now", "go  now"}})
	}
	if got := shownText(renderTrust(t, "go https://isms.test:<port>/risks/RISK-12 now")); got != "go  now" {
		t.Errorf("raw HTML: %q", got)
	}
	assertShown(t, [][]string{
		{"https://isms.test: see this", ": see this"},
		{"https://isms.test:次に", ":次に"},
		{"https://isms.test:Approved", ":Approved"},
		{"https://isms.test:{port}/risks/1を参照", "を参照"},
		{"https://a.example:{port}/x", "https://a.example:{port}/x"},
		{"https://a.example:{port}/?u=https://isms.test/SECRET", "https://a.example:{port}/?u="},
	})
}

// What a manager is told is served is parsed with the hosts visitors get it
// with: without them a bullet of an own address alone counts.
func TestTrustLinkPolicyParseDependsOnHosts(t *testing.T) {
	const body = "- [https://isms.test/risks/R-1](https://isms.test/risks/R-1)\n"
	if _, _, reason := parseTrustContent(db.TrustKindCard, body, trustTestPolicy()); reason != trustUnparseableNoBullets {
		t.Errorf("with hosts: %q", reason)
	}
	if _, _, reason := parseTrustContent(db.TrustKindCard, body, trustLinkPolicy{}); reason != "" {
		t.Errorf("without: %q", reason)
	}
}
