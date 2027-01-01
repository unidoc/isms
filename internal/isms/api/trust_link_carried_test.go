package api

import (
	"strings"
	"testing"

	"isms.sh/internal/isms/db"
)

// carriedPlaces puts the address u where it is a link, an image, typed text and
// a link in an editor table cell.
func carriedPlaces(u string) map[string]string {
	return map[string]string{
		"link":  "[y](<" + u + ">)",
		"image": "![y](<" + u + ">)",
		"typed": "go " + u + " now",
		"cell":  editorCell(`<p><a href="` + strings.NewReplacer("&", "&amp;", `"`, "&quot;", "<", "&lt;", ">", "&gt;").Replace(u) + `">y</a></p>`),
	}
}

// A carried address ends with the value of the query it is in, so an @ behind
// it is no user information.
func TestTrustLinkPolicyCarriedAuthorityEnd(t *testing.T) {
	for _, u := range []string{
		"https://twitter.com/intent/tweet?url=https://ext.example&via=@acme",
		"https://twitter.com/intent/tweet?text=https://ext.example+by+@acme",
		"https://ext.example/?url=https://a.example;via=@acme",
		"https://ext.example/?url=https://a.example,@acme",
		"https://ext.example/?url=https://a.example|@acme",
		"https://ext.example/?url='https://a.example'@acme",
		"https://ext.example/#url=https://a.example&via=@acme",
		"https://safe.example/?url=https%3A%2F%2Fwww.example.com&data=05%7C01%7Cjane%40isms.test%7Cabc",
		"https://safe.example/?url=https%3A%2F%2Fwww.example.com%2Fa&data=05%7C01%7Cjane%40isms.test%7Cabc",
	} {
		for place, md := range carriedPlaces(u) {
			got := renderTrust(t, md)
			if place == "typed" {
				if text := shownText(got); text != "go "+u+" now" {
					t.Errorf("typed %q: text %q", u, text)
				}
			} else if len(linkTargets(got)) != 1 {
				t.Errorf("%s %q lost its target: %s", place, u, got)
			}
		}
	}
	for _, u := range []string{
		"https://ext.example/?u=https://isms.test&x=SECRET",
		"https://ext.example/?u=https://intranet&x=a.example/SECRET",
		"https://ext.example/?u=https://me@isms.test/SECRET",
		"https://ext.example/?u=https://me:pw@isms.test/SECRET",
		"https://ext.example/?a=https://a.example&u=https://isms.test/SECRET",
		"https://ext.example/?u=https://a.example&c@isms.test/SECRET",
		"https://ext.example/?u=https://a.example&c@isms.test:8443/SECRET",
		// In a path a browser reads these signs as user information.
		"https://ext.example/x/https://a.example&c@isms.test/SECRET",
		"https://ext.example/x/https://a.example;c@isms.test/SECRET",
	} {
		for place, md := range carriedPlaces(u) {
			if got := renderTrust(t, md); len(linkTargets(got)) != 0 || strings.Contains(got, "SECRET") {
				t.Errorf("%s %q: %s", place, u, got)
			}
		}
	}
}

// The host of a carried address may hold a placeholder as a typed one may.
func TestTrustLinkPolicyCarriedPlaceholder(t *testing.T) {
	for _, u := range []string{
		"https://login.example/authorize?redirect_uri=https://app-{env}.example.com/cb",
		"https://ext.example/?u=https://s3.{region}.amazonaws.com/b",
		"https://ext.example/?u=https://{env}.example.com/b",
		"https://ext.example/?u=https://app-$ENV.example.com/b",
		"https://ext.example/?u=https://app-${ENV}.example.com/b",
		"https://ext.example/?u=https://app-[env].example.com/b",
		"https://ext.example/?u=https%3A%2F%2Fapp-%7Benv%7D.example.com%2Fb",
		"https://ext.example/?u=https://app-%7Benv%7D.example.com/b",
		"https://ext.example/?u=https%3A%2F%2Fapp-%7B%7B%20env%20%7D%7D.example.com%2Fb",
		"https://ext.example/?u=https://api.{domain}/v1&x=1",
	} {
		for place, md := range carriedPlaces(u) {
			got := renderTrust(t, md)
			if place == "typed" {
				if text := shownText(got); text != "go "+u+" now" {
					t.Errorf("typed %q: text %q", u, text)
				}
			} else if len(linkTargets(got)) != 1 {
				t.Errorf("%s %q lost its target: %s", place, u, got)
			}
		}
	}
	for _, u := range []string{
		"https://ext.example/?u=https://app-{env}.isms.test/SECRET",
		"https://ext.example/?u=https://{tenant}.isms.test/SECRET",
		"https://ext.example/?u=https://{tenant}.isms.test&x=a.example/SECRET",
		"https://ext.example/?u=https%3A%2F%2Fapp-%7Benv%7D.isms.test%2FSECRET",
		"https://ext.example/?u=https://{user}@isms.test/SECRET",
		"https://ext.example/?u=https://{user}:{password}@isms.test/SECRET",
		"https://ext.example/?u=https://db-{env}.corp.internal/SECRET",
		"https://ext.example/?u=https://isms.test:{port}/SECRET",
		"https://ext.example/?u=http://localhost:{port}/SECRET",
		"https://ext.example/?u=http://intranet/SECRET",
	} {
		for place, md := range carriedPlaces(u) {
			if got := renderTrust(t, md); len(linkTargets(got)) != 0 || strings.Contains(got, "SECRET") {
				t.Errorf("%s %q: %s", place, u, got)
			}
		}
	}
}

// A backslash is a slash to a browser only before the query.
func TestTrustLinkPolicyBackslash(t *testing.T) {
	for dest, want := range map[string]string{
		`https://ext.example/?path=C:\docs`:   "https://ext.example/?path=C:%5Cdocs",
		`https://ext.example/a#C:\docs`:       "https://ext.example/a#C:%5Cdocs",
		`https://ext.example?path=C:\docs\x`:  "https://ext.example?path=C:%5Cdocs%5Cx",
		`https://ext.example/?u=\\files\docs`: `https://ext.example/?u=%5C%5Cfiles%5Cdocs`,
	} {
		for place, md := range map[string]string{"link": "[y](" + strings.ReplaceAll(dest, `\\`, `\\\\`) + ")", "image": "![y](" + strings.ReplaceAll(dest, `\\`, `\\\\`) + ")", "cell": editorCell(`<p><a href="` + dest + `">y</a></p>`)} {
			if got := linkTargets(renderTrust(t, md)); len(got) != 1 || got[0] != want {
				t.Errorf("%s %q: targets %q, want %q", place, dest, got, want)
			}
		}
	}
	for _, dest := range []string{
		`https://ext.example\@isms.test/SECRET`, `https://isms.test\SECRET`, `https:\\isms.test\SECRET`, `https://ext.example/a\b`, `\\isms.test\SECRET`,
		`https://ext.example/?u=https:\\isms.test\SECRET`, `https://ext.example/?u=https:%5C%5Cisms.test%5CSECRET`, `https://ext.example/#https:\\isms.test\SECRET`,
	} {
		for place, md := range map[string]string{"link": "[y](" + strings.ReplaceAll(dest, `\\`, `\\\\`) + ")", "image": "![y](" + strings.ReplaceAll(dest, `\\`, `\\\\`) + ")", "cell": editorCell(`<p><a href="` + dest + `">y</a></p>`)} {
			if got := renderTrust(t, md); len(linkTargets(got)) != 0 {
				t.Errorf("%s %q: %s", place, dest, got)
			}
		}
	}
}

// Another full stop before a fullwidth letter or digit is the dot of a host.
func TestTrustLinkPolicyFullwidthHost(t *testing.T) {
	for _, dot := range []string{"。", "．", "｡"} {
		for _, host := range []string{"isms" + dot + "ｔｅｓｔ", "isms" + dot + "ＴＥＳＴ", "ｉｓｍｓ" + dot + "ｔｅｓｔ", "trust.acme" + dot + "ｅｘａｍｐｌｅ", "10" + dot + "０" + dot + "０" + dot + "５"} {
			assertGone(t, "https://"+host+"/risks/SECRET", "SECRET", "ｔｅｓｔ", "ＴＥＳＴ", "ｅｘａｍｐｌｅ", "５")
		}
	}
	assertShown(t, [][]string{
		{"go https://ext。ｅｘａｍｐｌｅ/a now", "go https://ext。ｅｘａｍｐｌｅ/a now"},
		// A sentence behind the full stop is not part of the host.
		{"https://isms.test。次に", "。次に"},
		{"https://intranet。次", "。次"},
		{"https://isms.test。ＩＳＯ担当に確認", "。ＩＳＯ担当に確認"},
		{"https://intranet。ＩＳＯ担当に確認", "。ＩＳＯ担当に確認"},
		{"https://isms.test。ＯＫ", "。ＯＫ"},
		{"http://192.168.1.10。ＯＫ", "。ＯＫ"},
		{"https://db.corp.internal。ＯＫ", "。ＯＫ"},
		{"https://db.corp.internal/SECRET。ＯＫ", "。ＯＫ"},
		// One name alone may be the start of any host.
		{"https://intranet。ＯＫ", "https://intranet。ＯＫ"},
		{"https://isms.test。ISO担当に確認", "。ISO担当に確認"},
	})
}

// Dates and decimals behind a word are text against a path, not more of it.
func TestTrustLinkPolicyNumbersAgainstPath(t *testing.T) {
	const own = "https://isms.test/risks/1"
	for _, text := range []string{
		"を2027-01-15までに確認してください。", "を1.5倍に", "を2027/01/15までに確認", "を2027/1/5", "を50%削減", "を#12で確認", "をv1.5.1で確認", "を確認しましたか?", "をA_1と", "を1&2で", "ใน2027-01-15",
	} {
		assertShown(t, [][]string{{own + text, strings.TrimSpace(text)}, {"https://ext.example/?u=" + own + text, text}})
	}
	for _, addr := range []string{
		"http://intranet/a文書.pdf", "http://intranet/a文書.pdf).", "http://intranet/a文書.pdfを参照", "http://intranet/a文書/SECRET", "http://intranet/a文書/2027/01/SECRET", "http://intranet/a文書2027/01/SECRET",
		"http://intranet/a文書?id=SECRET", "http://intranet/a文書?SECRET",
	} {
		if got := renderTrust(t, "go "+addr+" now"); strings.Contains(got, "文書") || strings.Contains(got, "SECRET") {
			t.Errorf("%q: %s", addr, got)
		}
	}
}

// The version visitors get does not depend on what the link rules remove: one
// that held something before them is told from one that never did.
func TestTrustLinkPolicyEmptiedContent(t *testing.T) {
	const own = "https://isms.test/risks/R-1"
	for _, tc := range []struct {
		kind, body string
		emptied    bool
	}{
		{db.TrustKindCard, "- [" + own + "](" + own + ")\n", true},
		{db.TrustKindCard, "- " + own + "\n", true},
		{db.TrustKindCard, "- <" + own + ">\n", true},
		{db.TrustKindCard, "- http://localhost/x\n", true},
		{db.TrustKindCard, "- ![" + own + "](/x.png)\n", true},
		{db.TrustKindFAQ, "## Q\n\n" + own + "\n", true},
		{db.TrustKindFAQ, "## " + own + "\n\nA\n", true},
		{db.TrustKindUpdate, "## 2027-01-01 " + own + "\n\nA\n", true},
		{db.TrustKindCard, "Just prose.\n", false},
		{db.TrustKindCard, "Prose " + own + "\n", false},
		{db.TrustKindCard, "- \n", false},
		{db.TrustKindFAQ, "## Q\n", false},
		{db.TrustKindUpdate, "## " + own + "\n\nA\n", false},
	} {
		if _, _, reason := parseTrustContent(tc.kind, tc.body, trustTestPolicy()); reason == "" {
			t.Errorf("%s %q parses", tc.kind, tc.body)
		}
		if got := trustEmptiedByPolicy(tc.kind, tc.body, trustTestPolicy()); got != tc.emptied {
			t.Errorf("%s %q: emptied = %v", tc.kind, tc.body, got)
		}
	}
}
