package api

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

const (
	tcPubID   = "11111111-2222-3333-4444-555555555555"
	tcPubDoc  = "pub-doc"
	tcPubName = "Information Security Policy"
)

func tcPolicy() trustLinkPolicy {
	return trustLinkPolicy{
		ApexHost: "isms.test", Slug: "acme",
		Docs:      map[string]string{tcPubDoc: tcPubID},
		DocTitles: map[string]string{tcPubID: tcPubName},
	}
}

func hasWarning(ws []trustWarning, want trustWarning) bool {
	for _, w := range ws {
		if w == want {
			return true
		}
	}
	return false
}

// a. cards
func TestParseTrustCard(t *testing.T) {
	body := "# Our promises\n\nIntro that is ignored.\n\n" +
		"- We encrypt data **at rest**\n" +
		"- We follow the [policy](/documents/pub-doc) closely\n" +
		"- We read [a secret](/documents/secret-doc) and [site](https://example.com/x)\n" +
		"- Parent point\n  - nested detail\n"
	c, warns, reason := parseTrustCard(body, tcPolicy())
	if reason != "" || c == nil || len(c.Items) != 4 {
		t.Fatalf("reason %q content %+v", reason, c)
	}
	if len(warns) != 0 {
		t.Errorf("warnings = %v", warns)
	}
	if !strings.Contains(c.Items[0].HTML, "<strong>at rest</strong>") || c.Items[0].Source != nil {
		t.Errorf("item 0 = %+v", c.Items[0])
	}
	if s := c.Items[1].Source; s == nil || s.ID != tcPubID || s.Title != tcPubName {
		t.Errorf("item 1 source = %+v", c.Items[1].Source)
	}
	if !strings.Contains(c.Items[1].HTML, `data-trust-document="`+tcPubID+`"`) {
		t.Errorf("item 1 html = %s", c.Items[1].HTML)
	}
	// A link to an unpublished document is plain text; an external link stays.
	if c.Items[2].Source != nil || strings.Contains(c.Items[2].HTML, "secret-doc") || !strings.Contains(c.Items[2].HTML, "a secret") ||
		!strings.Contains(c.Items[2].HTML, `href="https://example.com/x"`) {
		t.Errorf("item 2 = %+v", c.Items[2])
	}
	// Nested content is folded into its bullet.
	if !strings.Contains(c.Items[3].HTML, "Parent point") || !strings.Contains(c.Items[3].HTML, "nested detail") {
		t.Errorf("item 3 = %s", c.Items[3].HTML)
	}
}

func TestParseTrustCardUnparseable(t *testing.T) {
	for name, body := range map[string]string{
		"empty": "", "prose": "# T\n\nJust a paragraph.\n", "numbers only": "1. one\n2. two\n", "faq shape": "## Q\n\nA\n",
	} {
		if c, _, reason := parseTrustCard(body, tcPolicy()); reason != trustUnparseableNoBullets || c != nil {
			t.Errorf("%s: reason %q content %+v", name, reason, c)
		}
	}
}

// b. FAQ
func TestParseTrustFAQ(t *testing.T) {
	body := "# FAQ\n\nText before the first question is ignored.\n\n" +
		"## Where is data stored?\n\nIn the **EU**.\n\n### A sub heading\n\nMore.\n\n" +
		"## Empty one?\n\n## Do you encrypt?\n\nYes, see [policy](/documents/pub-doc).\n"
	c, warns, reason := parseTrustFAQ(body, tcPolicy())
	if reason != "" || len(c.Entries) != 2 {
		t.Fatalf("reason %q content %+v", reason, c)
	}
	if c.Entries[0].Question != "Where is data stored?" || !strings.Contains(c.Entries[0].HTML, "<strong>EU</strong>") ||
		!strings.Contains(c.Entries[0].HTML, "A sub heading") {
		t.Errorf("entry 0 = %+v", c.Entries[0])
	}
	if c.Entries[1].Question != "Do you encrypt?" || !strings.Contains(c.Entries[1].HTML, `data-trust-document="`+tcPubID+`"`) {
		t.Errorf("entry 1 = %+v", c.Entries[1])
	}
	if len(warns) != 1 || !hasWarning(warns, trustWarning{Code: "faq_empty_answer", Index: 2}) {
		t.Errorf("warnings = %+v", warns)
	}
	for _, e := range c.Entries {
		if strings.Contains(e.HTML, "ignored") {
			t.Errorf("text before the first ## leaked: %s", e.HTML)
		}
	}
	for name, b := range map[string]string{"no headings": "# T\n\nText.\n", "only empty": "## Q?\n\n## R?\n"} {
		if c, _, reason := parseTrustFAQ(b, tcPolicy()); reason != trustUnparseableNoEntries || c != nil {
			t.Errorf("%s: reason %q", name, reason)
		}
	}
}

// An answer that is only an address has something to show.
func TestParseTrustFAQAddressOnlyAnswer(t *testing.T) {
	for _, answer := range []string{"security@acme.example", "ftp://files.example.com/x"} {
		c, warns, reason := parseTrustFAQ("## Contact?\n\n"+answer+"\n", tcPolicy())
		if reason != "" || len(c.Entries) != 1 || len(warns) != 0 || !strings.Contains(c.Entries[0].HTML, answer) {
			t.Errorf("%s: reason %q content %+v warnings %+v", answer, reason, c, warns)
		}
	}
}

// A <br> keeps the words apart in the plain text too.
func TestParseTrustFAQLineBreakTag(t *testing.T) {
	c, _, reason := parseTrustFAQ("## first<br>second\n\nthird<br/>fourth\n", tcPolicy())
	if reason != "" || len(c.Entries) != 1 {
		t.Fatalf("reason %q content %+v", reason, c)
	}
	if q := c.Entries[0].Question; q != "first second" {
		t.Errorf("question = %q", q)
	}
	tree := newTrustTree("third<br />fourth", tcPolicy())
	if got := tree.plain(trustChildren(tree.root)...); got != "third fourth" {
		t.Errorf("plain text = %q", got)
	}
}

// c. updates
func TestParseTrustUpdates(t *testing.T) {
	body := "# Updates\n\n" +
		"## 2026-01-05 First\n\nOne.\n\n" +
		"## 2026-03-01 Newest A\n\nTwo.\n\n" +
		"## not a date\n\nBad heading.\n\n" +
		"## 2026-02-30 Impossible date\n\nBad date.\n\n" +
		"## 2026-03-01 Newest B\n\nThree.\n\n" +
		"## 2026-03-01\n\nNo title.\n"
	c, warns, reason := parseTrustUpdates(body, tcPolicy())
	if reason != "" || len(c.Notices) != 3 {
		t.Fatalf("reason %q content %+v", reason, c)
	}
	got := []string{}
	for _, n := range c.Notices {
		got = append(got, n.Date+" "+n.Title)
	}
	want := []string{"2026-03-01 Newest A", "2026-03-01 Newest B", "2026-01-05 First"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("order = %v, want %v", got, want)
	}
	for _, w := range []trustWarning{{Code: "update_bad_heading", Index: 3}, {Code: "update_bad_date", Index: 4}, {Code: "update_bad_heading", Index: 6}} {
		if !hasWarning(warns, w) {
			t.Errorf("missing warning %+v in %+v", w, warns)
		}
	}
	if c, _, reason := parseTrustUpdates("## nope\n\ntext\n", tcPolicy()); reason != trustUnparseableNoNotices || c != nil {
		t.Errorf("reason %q", reason)
	}
}

var unclosedTag = regexp.MustCompile(`<[^>]*$`)

// j. caps
func TestTrustContentCaps(t *testing.T) {
	words := func(n int) string {
		var b strings.Builder
		for i := 0; b.Len() < n; i++ {
			fmt.Fprintf(&b, "word%d ", i)
		}
		return strings.TrimSpace(b.String())
	}

	t.Run("long bullet is cut at a word boundary as plain text", func(t *testing.T) {
		long := words(400)
		c, warns, _ := parseTrustCard("- **"+long+"** end\n", tcPolicy())
		h := c.Items[0].HTML
		if !strings.HasSuffix(h, "...") || strings.Contains(h, "<") {
			t.Fatalf("html = %q", h)
		}
		plain := strings.TrimSuffix(h, "...")
		if utf8.RuneCountInString(plain) > trustCardItemMaxChars || !strings.HasPrefix(long, plain) ||
			(len(plain) < len(long) && long[len(plain)] != ' ') {
			t.Errorf("not a word-boundary cut: %q", plain)
		}
		if !hasWarning(warns, trustWarning{Code: "truncated", What: "item", Index: 1, Max: trustCardItemMaxChars}) {
			t.Errorf("warnings = %+v", warns)
		}
	})

	t.Run("a link straddling the cap leaves no broken markup", func(t *testing.T) {
		lead := words(285)
		for len(lead) < 285 {
			lead += "x"
		}
		lead = lead[:285]
		body := "- " + lead + " [click this long link text here and more](https://example.com/a?b=1&c=2) trailing words after the link\n"
		c, warns, _ := parseTrustCard(body, tcPolicy())
		h := c.Items[0].HTML
		if strings.Contains(h, "<a") || strings.Contains(h, "href") || unclosedTag.MatchString(h) || !strings.HasSuffix(h, "...") {
			t.Fatalf("html = %q", h)
		}
		if len(warns) != 1 {
			t.Errorf("warnings = %+v", warns)
		}
	})

	t.Run("markup characters are escaped", func(t *testing.T) {
		c, _, _ := parseTrustCard("- `<script>alert(1)</script>` "+words(400)+"\n", tcPolicy())
		if strings.Contains(c.Items[0].HTML, "<script") {
			t.Errorf("html = %q", c.Items[0].HTML)
		}
	})

	t.Run("a word longer than the cap is cut hard", func(t *testing.T) {
		c, _, _ := parseTrustCard("- "+strings.Repeat("a", 500)+"\n", tcPolicy())
		if h := c.Items[0].HTML; h != strings.Repeat("a", 300)+"..." {
			t.Errorf("html len %d", len(h))
		}
	})

	t.Run("13 bullets keep the first 12", func(t *testing.T) {
		var b strings.Builder
		for i := 1; i <= 13; i++ {
			fmt.Fprintf(&b, "- point %d\n", i)
		}
		c, warns, reason := parseTrustCard(b.String(), tcPolicy())
		if reason != "" || len(c.Items) != 12 || !strings.Contains(c.Items[11].HTML, "point 12") {
			t.Fatalf("items %d reason %q", len(c.Items), reason)
		}
		if !hasWarning(warns, trustWarning{Code: "too_many", What: "items", Count: 13, Max: 12}) {
			t.Errorf("warnings = %+v", warns)
		}
	})

	t.Run("101 notices keep the newest 100", func(t *testing.T) {
		var b strings.Builder
		// Document order is oldest first, so the dropped one is the first.
		for i := 0; i <= 100; i++ {
			fmt.Fprintf(&b, "## 2025-%02d-%02d Notice %d\n\ntext\n\n", 1+i/28, 1+i%28, i)
		}
		c, warns, reason := parseTrustUpdates(b.String(), tcPolicy())
		if reason != "" || len(c.Notices) != 100 {
			t.Fatalf("notices %d reason %q", len(c.Notices), reason)
		}
		if c.Notices[0].Title != "Notice 100" || c.Notices[99].Title != "Notice 1" {
			t.Errorf("first %q last %q", c.Notices[0].Title, c.Notices[99].Title)
		}
		if !hasWarning(warns, trustWarning{Code: "too_many", What: "notices", Count: 101, Max: 100}) {
			t.Errorf("warnings = %+v", warns)
		}
	})

	t.Run("101 questions keep the first 100", func(t *testing.T) {
		var b strings.Builder
		for i := 1; i <= 101; i++ {
			fmt.Fprintf(&b, "## Question %d?\n\nAnswer.\n\n", i)
		}
		c, warns, _ := parseTrustFAQ(b.String(), tcPolicy())
		if len(c.Entries) != 100 || c.Entries[99].Question != "Question 100?" ||
			!hasWarning(warns, trustWarning{Code: "too_many", What: "entries", Count: 101, Max: 100}) {
			t.Errorf("entries %d warnings %+v", len(c.Entries), warns)
		}
	})

	t.Run("long question, answer and notice are cut and never unparseable", func(t *testing.T) {
		c, warns, reason := parseTrustFAQ("## "+words(300)+"\n\n"+words(4000)+"\n", tcPolicy())
		if reason != "" || len(c.Entries) != 1 {
			t.Fatalf("reason %q", reason)
		}
		e := c.Entries[0]
		if !strings.HasSuffix(e.Question, "...") || utf8.RuneCountInString(e.Question) > trustQuestionMaxChars+3 ||
			!strings.HasSuffix(e.HTML, "...") || strings.Contains(e.HTML, "<") {
			t.Errorf("entry = %q / %q", e.Question, e.HTML)
		}
		for _, what := range []string{"question", "answer"} {
			if !hasWarning(warns, trustWarning{Code: "truncated", What: what, Index: 1, Max: map[string]int{"question": 200, "answer": 3000}[what]}) {
				t.Errorf("missing %s warning in %+v", what, warns)
			}
		}
		u, uw, reason := parseTrustUpdates("## 2026-01-01 "+words(300)+"\n\n"+words(4000)+"\n", tcPolicy())
		if reason != "" || !strings.HasSuffix(u.Notices[0].Title, "...") || !strings.HasSuffix(u.Notices[0].HTML, "...") || len(uw) != 2 {
			t.Errorf("notice = %+v warnings %+v", u, uw)
		}
	})
}

// k. tables saved by the document editor
func TestTrustContentEditorTables(t *testing.T) {
	table := editorTable(
		editorRow(editorTh("<p>Region</p>"), editorTh("<p>Store</p>")),
		editorRow(editorTd("<p>north<br>south</p>"), editorTd(`<p><a href="/documents/pub-doc">policy</a></p>`)),
	)

	t.Run("faq answer with a table", func(t *testing.T) {
		c, warns, reason := parseTrustFAQ("## Where?\n\nSee below.\n\n"+table+"\n\nDone.\n", tcPolicy())
		if reason != "" || len(c.Entries) != 1 || len(warns) != 0 {
			t.Fatalf("reason %q content %+v warnings %+v", reason, c, warns)
		}
		wantContains(t, c.Entries[0].HTML, []string{"See below.", "<table>", "<p>Region</p>", "Done."}, []string{"raw HTML"})
	})

	t.Run("faq answer that is only a table", func(t *testing.T) {
		c, warns, reason := parseTrustFAQ("## Where?\n\n"+table+"\n", tcPolicy())
		if reason != "" || len(c.Entries) != 1 || len(warns) != 0 {
			t.Fatalf("reason %q content %+v warnings %+v", reason, c, warns)
		}
		wantContains(t, c.Entries[0].HTML, []string{"<table>", "<p>Region</p>"}, nil)
	})

	t.Run("update", func(t *testing.T) {
		c, warns, reason := parseTrustUpdates("## 2026-01-05 First\n\n"+table+"\n", tcPolicy())
		if reason != "" || len(c.Notices) != 1 || len(warns) != 0 {
			t.Fatalf("reason %q content %+v warnings %+v", reason, c, warns)
		}
		wantContains(t, c.Notices[0].HTML, []string{"<table>", "<p>Region</p>"}, nil)
	})

	t.Run("card bullet with a table", func(t *testing.T) {
		c, warns, reason := parseTrustCard("- Our regions\n\n  "+table+"\n", tcPolicy())
		if reason != "" || len(c.Items) != 1 || len(warns) != 0 {
			t.Fatalf("reason %q content %+v warnings %+v", reason, c, warns)
		}
		wantContains(t, c.Items[0].HTML, []string{"Our regions", "<table>", "<p>Region</p>"}, nil)
		if s := c.Items[0].Source; s == nil || s.ID != tcPubID {
			t.Errorf("source = %+v", s)
		}
	})

	t.Run("table text counts toward the cap, cell by cell", func(t *testing.T) {
		long := editorTable(editorRow(
			editorTd("<p>"+strings.Repeat("a", 100)+"<br>"+strings.Repeat("b", 100)+"</p>"),
			editorTd("<p><code>"+strings.Repeat("c", 100)+"</code></p>"),
		))
		c, warns, _ := parseTrustCard("- "+long+"\n", tcPolicy())
		if c == nil || len(c.Items) != 1 {
			t.Fatalf("content %+v", c)
		}
		if !hasWarning(warns, trustWarning{Code: "truncated", What: "item", Index: 1, Max: trustCardItemMaxChars}) {
			t.Fatalf("warnings = %+v item %+v", warns, c.Items[0])
		}
		// The cut is at a word boundary: a line break and a cell boundary are spaces.
		if want := strings.Repeat("a", 100) + " " + strings.Repeat("b", 100) + "..."; c.Items[0].HTML != want {
			t.Errorf("html = %q", c.Items[0].HTML)
		}
	})
}

// l. a table that takes a piece over its cap is left out; the text around it
// stays as it would be without the table.
func TestTrustContentEditorTablesOverCap(t *testing.T) {
	// table is rows of two cells, each cell about size characters.
	table := func(rows, size int) string {
		cell := "<p>" + strings.Repeat("word ", size/5) + "</p>"
		out := []string{}
		for range rows {
			out = append(out, editorRow(editorTd(cell), editorTd(cell)))
		}
		return editorTable(out...)
	}
	const text = "Our **regions**, see [policy](/documents/pub-doc)"
	linked := editorCell(`<p><a href="/documents/pub-doc">policy</a> ` + strings.Repeat("word ", 700) + "</p>")

	// Each kind wraps a piece and reads back its HTML.
	kinds := []struct {
		name, what string
		max        int
		parse      func(piece string) (string, []trustWarning, *trustCardSource)
	}{
		{"card", "item", trustCardItemMaxChars, func(piece string) (string, []trustWarning, *trustCardSource) {
			c, w, reason := parseTrustCard("- "+strings.ReplaceAll(piece, "\n", "\n  ")+"\n", tcPolicy())
			if reason != "" || len(c.Items) != 1 {
				t.Fatalf("reason %q content %+v", reason, c)
			}
			return c.Items[0].HTML, w, c.Items[0].Source
		}},
		{"faq", "answer", trustAnswerMaxChars, func(piece string) (string, []trustWarning, *trustCardSource) {
			c, w, reason := parseTrustFAQ("## Q?\n\n"+piece+"\n", tcPolicy())
			if reason != "" || len(c.Entries) != 1 {
				t.Fatalf("reason %q content %+v", reason, c)
			}
			return c.Entries[0].HTML, w, nil
		}},
		{"update", "text", trustNoticeTextMaxChars, func(piece string) (string, []trustWarning, *trustCardSource) {
			c, w, reason := parseTrustUpdates("## 2026-01-05 T\n\n"+piece+"\n", tcPolicy())
			if reason != "" || len(c.Notices) != 1 {
				t.Fatalf("reason %q content %+v", reason, c)
			}
			return c.Notices[0].HTML, w, nil
		}},
	}
	for _, k := range kinds {
		t.Run(k.name, func(t *testing.T) {
			truncated := []trustWarning{{Code: "truncated", What: k.what, Index: 1, Max: k.max}}
			big := table(12, k.max/20)
			check := func(piece string, want, notWant []string) (string, *trustCardSource) {
				h, warns, source := k.parse(piece)
				wantContains(t, h, want, notWant)
				if fmt.Sprint(warns) != fmt.Sprint(truncated) {
					t.Errorf("warnings = %+v", warns)
				}
				return h, source
			}
			kept := []string{"<strong>regions</strong>", `data-trust-document="` + tcPubID + `"`}
			_, source := check(text+"\n\n"+big+"\n\n"+big, kept, []string{"<table", "word", "raw HTML"})
			if k.name == "card" && (source == nil || source.ID != tcPubID) {
				t.Errorf("source = %+v", source)
			}
			check("> "+text+"\n>\n> "+big, append([]string{"<blockquote>"}, kept...), []string{"<table", "word"})

			long := text + " " + strings.Repeat("long ", k.max/4)
			without, _, _ := k.parse(long)
			with, _ := check(long+"\n\n"+big, nil, []string{"<", "word"})
			if with != without {
				t.Errorf("with table %q\nwithout %q", with, without)
			}

			// An image is content too: it stays when the table goes.
			const image = "![diagram](https://example.com/d.png)"
			check(image+"\n\n"+table(12, k.max/10), []string{`<img src="https://example.com/d.png" alt="diagram">`}, []string{"<table", "word"})

			// Nothing but the table: its text is cut.
			h, _ := check(table(12, k.max/10), []string{"word word"}, []string{"<"})
			if !strings.HasSuffix(h, "...") {
				t.Errorf("html = %q", h)
			}
		})
	}

	t.Run("card source", func(t *testing.T) {
		c, _, _ := parseTrustCard("- Our words\n\n  "+linked+"\n", tcPolicy())
		if c.Items[0].Source != nil {
			t.Errorf("source from a left-out table: %+v", c.Items[0].Source)
		}
		c, _, _ = parseTrustCard("- "+linked+"\n", tcPolicy())
		if s := c.Items[0].Source; s == nil || s.ID != tcPubID {
			t.Errorf("table-only source = %+v", s)
		}
	})

	t.Run("a pipe table is still cut as text", func(t *testing.T) {
		pipe := "| a | b |\n|---|---|\n" + strings.Repeat("| word word | word word |\n", 20)
		c, _, _ := parseTrustCard("- Text\n\n  "+strings.ReplaceAll(pipe, "\n", "\n  ")+"\n", tcPolicy())
		if h := c.Items[0].HTML; strings.Contains(h, "<") || !strings.Contains(h, "word") {
			t.Errorf("html = %q", h)
		}
	})
}

// A table too large to be shown is reported for the entry that holds it.
func TestTrustContentTableTooLarge(t *testing.T) {
	rows := func(cols, n int) string {
		return "<table><tr>" + strings.Repeat("<td></td>", cols) + "</tr>" + strings.Repeat("<tr></tr>", n-1) + "</table>"
	}
	over := rows(200, 300) // more cells than one text may have
	tooLarge := func(what string, index int) trustWarning {
		return trustWarning{Code: "table_too_large", What: what, Index: index}
	}
	count := func(ws []trustWarning) (n int) {
		for _, w := range ws {
			if w.Code == "table_too_large" {
				n++
			}
		}
		return n
	}

	t.Run("card", func(t *testing.T) {
		c, warns, _ := parseTrustCard("- Text\n\n  "+over+"\n\n  "+over+"\n- "+over+"\n", tcPolicy())
		if c == nil || len(c.Items) != 1 || count(warns) != 2 || !hasWarning(warns, tooLarge("item", 1)) ||
			!hasWarning(warns, tooLarge("item", 2)) || !hasWarning(warns, trustWarning{Code: "card_empty_item", Index: 2}) {
			t.Errorf("content %+v warnings %+v", c, warns)
		}
	})

	t.Run("faq", func(t *testing.T) {
		c, warns, _ := parseTrustFAQ("## One?\n\nText.\n\n> "+over+"\n\n## Two?\n\n"+over+"\n", tcPolicy())
		if c == nil || len(c.Entries) != 1 || count(warns) != 2 || !hasWarning(warns, tooLarge("answer", 1)) ||
			!hasWarning(warns, tooLarge("answer", 2)) || !hasWarning(warns, trustWarning{Code: "faq_empty_answer", Index: 2}) {
			t.Errorf("content %+v warnings %+v", c, warns)
		}
	})

	t.Run("update", func(t *testing.T) {
		c, warns, _ := parseTrustUpdates("## 2026-01-05 T\n\nText.\n\n"+over+"\n", tcPolicy())
		if c == nil || fmt.Sprint(warns) != fmt.Sprint([]trustWarning{tooLarge("text", 1)}) {
			t.Errorf("content %+v warnings %+v", c, warns)
		}
	})

	// Entries past the cap are not served: nothing to report, unless the
	// entry is empty and reported anyway.
	t.Run("past the cap", func(t *testing.T) {
		items := strings.Repeat("- Text\n\n  "+over+"\n", trustCardMaxItems+1)
		_, warns, _ := parseTrustCard(items+"- "+over+"\n", tcPolicy())
		if n := count(warns); n != trustCardMaxItems+1 || hasWarning(warns, tooLarge("item", trustCardMaxItems+1)) ||
			!hasWarning(warns, tooLarge("item", trustCardMaxItems+2)) {
			t.Errorf("card: %d warnings %+v", n, warns)
		}
		entries := strings.Repeat("## Q?\n\nText.\n\n"+over+"\n\n", trustFAQMaxEntries+1)
		_, warns, _ = parseTrustFAQ(entries+"## Q?\n\n"+over+"\n", tcPolicy())
		if n := count(warns); n != trustFAQMaxEntries+1 || hasWarning(warns, tooLarge("answer", trustFAQMaxEntries+1)) ||
			!hasWarning(warns, tooLarge("answer", trustFAQMaxEntries+2)) {
			t.Errorf("faq: %d warnings", n)
		}
	})

	t.Run("too many columns", func(t *testing.T) {
		_, warns, _ := parseTrustFAQ("## Q?\n\nText.\n\n"+rows(201, 1)+"\n", tcPolicy())
		if !hasWarning(warns, tooLarge("answer", 1)) {
			t.Errorf("warnings %+v", warns)
		}
	})

	// After a few too large ones no more tables are read: a later table is
	// left out too, other HTML is not a table.
	t.Run("not read", func(t *testing.T) {
		body := "## One?\n\nText.\n\n" + strings.Repeat(over+"\n\n", trustTableMaxSkipped) +
			"## Two?\n\nText.\n\n" + editorCell("<p>small</p>") + "\n\n## Three?\n\nText.\n\n<div>x</div>\n"
		_, warns, _ := parseTrustFAQ(body, tcPolicy())
		if fmt.Sprint(warns) != fmt.Sprint([]trustWarning{tooLarge("answer", 1), tooLarge("answer", 2)}) {
			t.Errorf("warnings %+v", warns)
		}
	})

	t.Run("html that is no table", func(t *testing.T) {
		_, warns, _ := parseTrustFAQ("## Q?\n\nText.\n\n<div>x</div>\n\n<table></table>\n", tcPolicy())
		if len(warns) != 0 {
			t.Errorf("warnings %+v", warns)
		}
	})
}
