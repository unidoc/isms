package export

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

// dump renders blocks as a compact string so cases stay one line each.
//
//	H2[..] P[..] UL[item..] OL3[..] CODE(lang)"text" TABLE{h:..|..;a:l,r;r:..} Q[..] HR
//	a cell with blocks (HTML table) is {blocks} and ends @CxR when it spans; c:N is Cols
//	inlines: "text" with flags {b i s c}, L(href)[..], BR (hard) br (soft), IMG(alt|src)
func dump(bs []Block) string {
	var parts []string
	for _, b := range bs {
		switch b := b.(type) {
		case Heading:
			parts = append(parts, fmt.Sprintf("H%d[%s]", b.Level, dumpIn(b.Inlines)))
		case Paragraph:
			parts = append(parts, "P["+dumpIn(b.Inlines)+"]")
		case List:
			tag := "UL"
			if b.Ordered {
				tag = fmt.Sprintf("OL%d", b.Start)
			}
			var items []string
			for _, it := range b.Items {
				pre := ""
				switch it.Task {
				case TaskChecked:
					pre = "[x]"
				case TaskUnchecked:
					pre = "[ ]"
				}
				items = append(items, "<"+pre+dump(it.Blocks)+">")
			}
			parts = append(parts, tag+"["+strings.Join(items, "")+"]")
		case CodeBlock:
			parts = append(parts, fmt.Sprintf("CODE(%s)%q", b.Lang, b.Text))
		case Diagram:
			parts = append(parts, fmt.Sprintf("DIAGRAM%q", b.Source))
		case Table:
			var al []string
			for _, a := range b.Align {
				al = append(al, map[Align]string{AlignNone: "-", AlignLeft: "l", AlignCenter: "c", AlignRight: "r"}[a])
			}
			rows := make([]string, len(b.Rows))
			for i, r := range b.Rows {
				rows[i] = dumpCells(r)
			}
			// Cols is shown for HTML tables only (they have no alignments), so the
			// pipe-table expectations stay as they were.
			cols := ""
			if len(b.Align) == 0 {
				cols = fmt.Sprintf(";c:%d", b.Cols)
			}
			parts = append(parts, fmt.Sprintf("TABLE{h:%s;a:%s;r:%s%s}", dumpCells(b.Header), strings.Join(al, ","), strings.Join(rows, "/"), cols))
		case Quote:
			parts = append(parts, "Q["+dump(b.Blocks)+"]")
		case Rule:
			parts = append(parts, "HR")
		default:
			parts = append(parts, fmt.Sprintf("?%T", b))
		}
	}
	return strings.Join(parts, " ")
}

func dumpCells(cs []Cell) string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = dumpIn(c.Inlines)
		if len(c.Blocks) > 0 {
			out[i] = "{" + dump(c.Blocks) + "}"
		}
		if c.ColSpan > 1 || c.RowSpan > 1 {
			out[i] += fmt.Sprintf("@%dx%d", max(c.ColSpan, 1), max(c.RowSpan, 1))
		}
	}
	return strings.Join(out, "|")
}

func dumpIn(is []Inline) string {
	var out []string
	for _, in := range is {
		switch in := in.(type) {
		case Text:
			s := fmt.Sprintf("%q", in.Text)
			var f string
			if in.Bold {
				f += "b"
			}
			if in.Italic {
				f += "i"
			}
			if in.Strike {
				f += "s"
			}
			if in.Code {
				f += "c"
			}
			if f != "" {
				s += "{" + f + "}"
			}
			out = append(out, s)
		case Link:
			out = append(out, fmt.Sprintf("L(%s)[%s]", in.Href, dumpIn(in.Inlines)))
		case LineBreak:
			if in.Hard {
				out = append(out, "BR")
			} else {
				out = append(out, "br")
			}
		case Image:
			out = append(out, fmt.Sprintf("IMG(%s|%s)", in.Alt, in.Src))
		default:
			out = append(out, fmt.Sprintf("?%T", in))
		}
	}
	return strings.Join(out, " ")
}

func TestParse(t *testing.T) {
	cases := []struct{ name, md, want string }{
		{"empty", "", ""},
		{"blank only", "\n\n  \n", ""},
		{"heading and paragraph", "# Title\n\nHello world.", `H1["Title"] P["Hello world."]`},
		{"heading levels", "## a\n\n###### f", `H2["a"] H6["f"]`},
		{"inline styles", "a **b** *i* ~~s~~ `c`", `P["a " "b"{b} " " "i"{i} " " "s"{s} " " "c"{c}]`},
		{"nested emphasis", "***bi***", `P["bi"{bi}]`},
		{"bold in italic", "*a **b** c*", `P["a "{i} "b"{bi} " c"{i}]`},
		{"escapes and entities", `a \* b &amp; c &copy;`, `P["a * b & c ©"]`},
		{"hard and soft break", "a\nb  \nc", `P["a" br "b" BR "c"]`},
		{"rule", "a\n\n---\n\nb", `P["a"] HR P["b"]`},
		{"link", "[x](https://example.com/a?b=1)", `P[L(https://example.com/a?b=1)["x"]]`},
		{"link with formatting", "[**x** y](http://e.com)", `P[L(http://e.com)["x"{b} " y"]]`},
		{"relative link kept as is", "[r](/risks/RISK-12) [d](../a/b.md#c) [f](#frag)",
			`P[L(/risks/RISK-12)["r"] " " L(../a/b.md#c)["d"] " " L(#frag)["f"]]`},
		{"autolink and linkify", "<https://a.example> and www.b.example/x", `P[L(https://a.example)["https://a.example"] " and " L(http://www.b.example/x)["www.b.example/x"]]`},
		{"email addresses", "<sec@a.example>, ops@a.example and <mailto:x@a.example>",
			`P[L(mailto:sec@a.example)["sec@a.example"] ", " L(mailto:ops@a.example)["ops@a.example"] " and " L(mailto:x@a.example)["mailto:x@a.example"]]`},
		{"image never fetched", "![alt text](https://evil.example/x.png)", `P[IMG(alt text|https://evil.example/x.png)]`},
		{"image local path", "![l](/etc/passwd) ![f](file:///etc/hosts)", `P[IMG(l|/etc/passwd) " " IMG(f|file:///etc/hosts)]`},
		{"bullet list", "- a\n- b", `UL[<P["a"]><P["b"]>]`},
		{"ordered list start", "3. a\n4. b", `OL3[<P["a"]><P["b"]>]`},
		{"task list", "- [x] done\n- [ ] todo\n- plain", `UL[<[x]P["done"]><[ ]P["todo"]><P["plain"]>]`},
		{"nested list", "- a\n  - b\n    1. c", `UL[<P["a"] UL[<P["b"] OL1[<P["c"]>]>]>]`},
		{"loose list item paragraphs", "- a\n\n  b\n", `UL[<P["a"] P["b"]>]`},
		{"quote", "> a\n> b", `Q[P["a" br "b"]]`},
		{"nested quote", "> a\n>> b", `Q[P["a"] Q[P["b"]]]`},
		{"quote in list", "- a\n  > q", `UL[<P["a"] Q[P["q"]]>]`},
		{"list in quote", "> - a\n> - b", `Q[UL[<P["a"]><P["b"]>]]`},
		{"code fence lang", "```go\nfmt.Println(1)\n```", `CODE(go)"fmt.Println(1)"`},
		{"mermaid is a diagram", "```mermaid\ngraph TD\n  A-->B\n```", `DIAGRAM"graph TD\n  A-->B"`},
		{"mermaid info token case", "```Mermaid\na\n```\n\n```MERMAID\nb\n```", `DIAGRAM"a" DIAGRAM"b"`},
		{"mermaid with extra info", "```mermaid extra\na\n```", `DIAGRAM"a"`},
		{"mermaid in list", "- a\n  ```mermaid\n  graph TD\n  ```", `UL[<P["a"] DIAGRAM"graph TD">]`},
		{"mermaid in quote", "> ```mermaid\n> graph TD\n> ```", `Q[DIAGRAM"graph TD"]`},
		{"mermaid prefix is code", "```mermaidx\na\n```", `CODE(mermaidx)"a"`},
		{"indented block is code", "    mermaid\n    a", `CODE()"mermaid\na"`},
		{"unknown lang", "```zzz-unknown\nx\n```", `CODE(zzz-unknown)"x"`},
		{"no lang", "```\nx\n\ny\n```", `CODE()"x\n\ny"`},
		{"indented code", "    a\n    b", `CODE()"a\nb"`},
		{"code is not parsed", "```\n**x** <b>\n```", `CODE()"**x** <b>"`},
		{"crlf", "# T\r\n\r\na\r\nb\r\n\r\n```go\r\nx\r\n```\r\n", `H1["T"] P["a" br "b"] CODE(go)"x"`},
		{"html block is text", "<div>hi <b>x</b></div>\n\nafter", `P["<div>hi <b>x</b></div>"] P["after"]`},
		{"html comment block", "<!-- note -->\n\nx", `P["<!-- note -->"] P["x"]`},
		{"inline html is text", "a <b>bold</b> c", `P["a <b>bold</b> c"]`},
		{"inline html script", "x <script>alert(1)</script>", `P["x <script>alert(1)</script>"]`},
		{"html next to markdown", "a <i>b</i> **c**", `P["a <i>b</i> " "c"{b}]`},
		{"table", "| A | B |\n|:--|--:|\n| 1 | **2** |\n| 3 | `4` |",
			`TABLE{h:"A"|"B";a:l,r;r:"1"|"2"{b}/"3"|"4"{c}}`},
		{"table alignments", "| a | b | c | d |\n|---|:-:|:--|--:|\n| 1 | 2 | 3 | 4 |", `TABLE{h:"a"|"b"|"c"|"d";a:-,c,l,r;r:"1"|"2"|"3"|"4"}`},
		{"table ragged padded", "| a | b | c |\n|---|---|---|\n| 1 |\n| 1 | 2 | 3 |", `TABLE{h:"a"|"b"|"c";a:-,-,-;r:"1"||/"1"|"2"|"3"}`},
		{"table link cell", "| a |\n|---|\n| [x](/y) |", `TABLE{h:"a";a:-;r:L(/y)["x"]}`},
		{"table no rows", "| a | b |\n|---|---|", `TABLE{h:"a"|"b";a:-,-;r:}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bs, err := Parse([]byte(c.md))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			got := dump(bs)
			if got != c.want {
				t.Errorf("md:   %q\ngot:  %s\nwant: %s", c.md, got, c.want)
			}
		})
	}
}

func TestParseEmptyBodyHasNoBlocks(t *testing.T) {
	for _, b := range [][]byte{nil, {}, []byte("")} {
		bs, err := Parse(b)
		if err != nil || len(bs) != 0 {
			t.Errorf("Parse(%q) = %v, %v", b, bs, err)
		}
	}
}

// Raw HTML is plain text: no tag is ever interpreted as formatting.
func TestParseHTMLNeverInterpreted(t *testing.T) {
	for _, md := range []string{
		"<b>x</b>", "a <b>x</b>", "<div><b>x</b></div>", "<i>x</i>", "<img src=x onerror=1>",
		"<a href=\"http://e\">x</a>",
	} {
		bs, err := Parse([]byte(md))
		if err != nil {
			t.Fatal(err)
		}
		var walk func([]Inline)
		walk = func(is []Inline) {
			for _, in := range is {
				switch in := in.(type) {
				case Text:
					if in.Bold || in.Italic || in.Code || in.Strike {
						t.Errorf("%q: HTML produced styled text %+v", md, in)
					}
				case Link:
					t.Errorf("%q: HTML produced a link %+v", md, in)
				case Image:
					t.Errorf("%q: HTML produced an image %+v", md, in)
				}
			}
		}
		for _, b := range bs {
			p, ok := b.(Paragraph)
			if !ok {
				t.Fatalf("%q: block %T", md, b)
			}
			walk(p.Inlines)
		}
		var sb strings.Builder
		for _, b := range bs {
			for _, in := range b.(Paragraph).Inlines {
				sb.WriteString(in.(Text).Text)
			}
		}
		if sb.String() != md {
			t.Errorf("%q: text = %q, want the source", md, sb.String())
		}
	}
}

func TestParseNesting(t *testing.T) {
	const depth = 50
	t.Run("quotes", func(t *testing.T) {
		md := strings.Repeat("> ", depth) + "deep"
		bs, err := Parse([]byte(md))
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		var cur []Block = bs
		for len(cur) == 1 {
			q, ok := cur[0].(Quote)
			if !ok {
				break
			}
			n++
			cur = q.Blocks
		}
		if n != depth {
			t.Errorf("quote depth = %d, want %d", n, depth)
		}
	})
	t.Run("lists", func(t *testing.T) {
		var sb strings.Builder
		for i := 0; i < depth; i++ {
			sb.WriteString(strings.Repeat("  ", i) + "- item\n")
		}
		bs, err := Parse([]byte(sb.String()))
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		cur := bs
		for len(cur) > 0 {
			l, ok := cur[len(cur)-1].(List)
			if !ok {
				break
			}
			n++
			cur = l.Items[0].Blocks
		}
		if n != depth {
			t.Errorf("list depth = %d, want %d", n, depth)
		}
	})
}

func TestParseLargeTable(t *testing.T) {
	const rows = 10000
	var sb strings.Builder
	sb.WriteString("| a | b | c |\n|---|---|---|\n")
	for i := 0; i < rows; i++ {
		fmt.Fprintf(&sb, "| %d | **x** | y |\n", i)
	}
	start := time.Now()
	bs, err := Parse([]byte(sb.String()))
	if err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el > time.Second {
		t.Errorf("10k-row table took %s", el)
	}
	if len(bs) != 1 {
		t.Fatalf("blocks = %d", len(bs))
	}
	if tb := bs[0].(Table); len(tb.Rows) != rows || len(tb.Rows[rows-1]) != 3 {
		t.Errorf("rows = %d", len(tb.Rows))
	}
}

func TestParseNeverFetches(t *testing.T) {
	// Parse has no I/O path; this documents the contract: an image keeps only
	// alt and src, so whatever src points at is never touched.
	bs, err := Parse([]byte("![a](http://127.0.0.1:1/x.png)"))
	if err != nil {
		t.Fatal(err)
	}
	img := bs[0].(Paragraph).Inlines[0].(Image)
	if img.Alt != "a" || img.Src != "http://127.0.0.1:1/x.png" {
		t.Errorf("image = %+v", img)
	}
}

const tiptapTable = `<table style="min-width: 75px"><colgroup><col style="min-width: 25px"><col style="min-width: 25px"><col style="min-width: 25px"></colgroup><tbody><tr><th colspan="1" rowspan="1"><p>H1</p></th><th colspan="1" rowspan="1"><p>H2</p></th><th colspan="1" rowspan="1"><p>H3</p></th></tr><tr><td colspan="1" rowspan="1"><p>a</p></td><td colspan="1" rowspan="1"><p></p></td><td colspan="1" rowspan="1"><p>c</p></td></tr></tbody></table>`

const olderTable = `<table><colgroup><col style="width: 200px"><col style="width: 200px"><col style="width: 200px"></colgroup><tbody><tr><th colwidth="200"><p><span style="color: rgb(0,0,0)">Internal Issue</span></p></th><th colwidth="200"><p><span style="color: rgb(0,0,0)">Overview</span></p></th><th colwidth="200"><p><span style="color: rgb(0,0,0)">Risk Ref. on Risk Register</span></p></th></tr><tr><td colwidth="200"><p>Issue 1</p></td><td colwidth="200"><p>Overview text</p></td><td colwidth="200"><p>R-1</p></td></tr></tbody></table>`

// tbl wraps rows in a one-line tbody table.
func tbl(rows string) string { return "<table><tbody>" + rows + "</tbody></table>" }

// An HTML table (what the editor stores) becomes a Table; the HTML is read
// through a fixed allowlist, so no tag adds styling, links or images.
func TestParseHTMLTable(t *testing.T) {
	cases := []struct{ name, md, want string }{
		{"tiptap default", "intro\n\n" + tiptapTable + "\n\nafter",
			`P["intro"] TABLE{h:{P["H1"]}|{P["H2"]}|{P["H3"]};a:;r:{P["a"]}||{P["c"]};c:3} P["after"]`},
		{"older shape with colwidth and span style", olderTable,
			`TABLE{h:{P["Internal Issue"]}|{P["Overview"]}|{P["Risk Ref. on Risk Register"]};a:;r:{P["Issue 1"]}|{P["Overview text"]}|{P["R-1"]};c:3}`},
		{"first row td: no header, widest row sets columns",
			tbl("<tr><td>a</td><td>b</td></tr><tr><td>c</td><td>d</td><td>e</td></tr>"),
			`TABLE{h:;a:;r:{P["a"]}|{P["b"]}|/{P["c"]}|{P["d"]}|{P["e"]};c:3}`},
		{"first row mixed th and td: no header, th bold",
			tbl("<tr><th>h</th><td>d</td></tr><tr><td>x</td><td>y</td></tr>"),
			`TABLE{h:;a:;r:{P["h"{b}]}|{P["d"]}/{P["x"]}|{P["y"]};c:2}`},
		{"th below the first row is a bold cell",
			tbl("<tr><th>H</th></tr><tr><th>r</th></tr>"),
			`TABLE{h:{P["H"]};a:;r:{P["r"{b}]};c:1}`},
		{"colspan sums, short rows padded",
			tbl(`<tr><td colspan="2">a</td><td>b</td></tr><tr><td>c</td></tr>`),
			`TABLE{h:;a:;r:{P["a"]}@2x1||{P["b"]}/{P["c"]}||;c:3}`},
		{"rowspan occupies the slots below",
			tbl(`<tr><td rowspan="2">a</td><td>b</td></tr><tr><td>c</td></tr><tr><td>d</td><td>e</td></tr>`),
			`TABLE{h:;a:;r:{P["a"]}@1x2|{P["b"]}/|{P["c"]}/{P["d"]}|{P["e"]};c:2}`},
		{"rowspan and colspan, later cells skip occupied slots",
			tbl(`<tr><td rowspan="2" colspan="2">a</td><td>b</td></tr><tr><td>c</td></tr>`),
			`TABLE{h:;a:;r:{P["a"]}@2x2||{P["b"]}/||{P["c"]};c:3}`},
		{"invalid and huge spans",
			tbl(`<tr><td colspan="x" rowspan="-3">a</td><td colspan="9999">b</td></tr>`),
			`TABLE{h:;a:;r:{P["a"]}|{P["b"]}@50x1|` + strings.Repeat("|", 48) + `;c:51}`},
		{"rowspan past the last row is clamped",
			tbl(`<tr><td rowspan="5">a</td><td>b</td></tr>`),
			`TABLE{h:;a:;r:{P["a"]}|{P["b"]};c:2}`},
		{"two paragraphs, break, styles",
			tbl(`<tr><td><p>one</p><p>two</p></td><td><p>a<br>b</p></td><td><p><strong>b</strong> <b>B</b> <em>i</em> <i>I</i> <s>s</s> <del>d</del> <strike>k</strike> <code>c</code></p></td></tr>`),
			`TABLE{h:;a:;r:{P["one"] P["two"]}|{P["a" BR "b"]}|{P["b"{b} " " "B"{b} " " "i"{i} " " "I"{i} " " "s"{s} " " "d"{s} " " "k"{s} " " "c"{c}]};c:3}`},
		{"nested styles",
			tbl(`<tr><td><p><strong><em>x</em></strong></p></td></tr>`),
			`TABLE{h:;a:;r:{P["x"{bi}]};c:1}`},
		{"lists", tbl(`<tr><td><ul><li><p>x</p></li><li><p>y</p><ul><li><p>z</p></li></ul></li></ul><ol start="3"><li>n</li></ol></td></tr>`),
			`TABLE{h:;a:;r:{UL[<P["x"]><P["y"] UL[<P["z"]>]>] OL3[<P["n"]>]};c:1}`},
		{"loose text in a cell is one paragraph", tbl(`<tr><td>a <b>b</b> c</td></tr>`),
			`TABLE{h:;a:;r:{P["a " "b"{b} " c"]};c:1}`},
		{"link is text only, image is its alt",
			tbl(`<tr><td><p><a href="https://x">t</a> <img alt="A" src="http://evil.example/x.png"></p></td></tr>`),
			`TABLE{h:;a:;r:{P["t A"]};c:1}`},
		{"headings, quote, pre, hr",
			tbl(`<tr><td><h2>H</h2><blockquote><p>q</p></blockquote><pre><code>a  b
c</code></pre><hr><p>z</p></td></tr>`),
			`TABLE{h:;a:;r:{P["H"{b}] Q[P["q"]] CODE()"a  b\nc" HR P["z"]};c:1}`},
		{"entities decoded, never tags",
			tbl(`<tr><td><p>a &amp; b &lt;b&gt;x&lt;/b&gt; &copy;</p></td></tr>`),
			`TABLE{h:;a:;r:{P["a & b <b>x</b> ©"]};c:1}`},
		{"unknown tags dropped, text kept",
			tbl(`<tr><td><p><span style="color:red">a</span><mark>b</mark><u>c</u><font color="red">d</font></p></td></tr>`),
			`TABLE{h:;a:;r:{P["abcd"]};c:1}`},
		{"script and style content dropped",
			tbl(`<tr><td><p>a<script>alert(1)</script><style>p{x:y}</style>b</p></td></tr>`),
			`TABLE{h:;a:;r:{P["ab"]};c:1}`},
		{"attributes never matter",
			tbl(`<tr><td class="x" data-a="1" style="font-weight:bold"><p onclick="x()" style="color:red">a</p></td></tr>`),
			`TABLE{h:;a:;r:{P["a"]};c:1}`},
		{"nested table flattened to its cell texts",
			tbl(`<tr><td><p>out</p><table><tbody><tr><td>i1</td><td><b>i2</b></td></tr><tr><td>i3</td></tr></tbody></table></td></tr>`),
			`TABLE{h:;a:;r:{P["out"] P["i1"] P["i2"{b}] P["i3"]};c:1}`},
		{"caption before the table",
			`<table><caption>Cap</caption><tbody><tr><td>a</td></tr></tbody></table>`,
			`P["Cap"] TABLE{h:;a:;r:{P["a"]};c:1}`},
		{"thead tbody tfoot in order",
			`<table><thead><tr><th>H</th></tr></thead><tbody><tr><td>b</td></tr></tbody><tfoot><tr><td>f</td></tr></tfoot></table>`,
			`TABLE{h:{P["H"]};a:;r:{P["b"]}/{P["f"]};c:1}`},
		{"upper case tags", `<TABLE><TBODY><TR><TD>a</TD></TR></TBODY></TABLE>`,
			`TABLE{h:;a:;r:{P["a"]};c:1}`},
		{"pretty printed equals one line",
			"<table>\n  <colgroup>\n    <col>\n  </colgroup>\n  <tbody>\n    <tr>\n      <th>\n        H1\n      </th>\n      <th>H2</th>\n    </tr>\n    <tr>\n      <td>\n        <p>a\n   b</p>\n      </td>\n      <td> x <b>y</b>  z </td>\n    </tr>\n  </tbody>\n</table>",
			`TABLE{h:{P["H1"]}|{P["H2"]};a:;r:{P["a b"]}|{P["x " "y"{b} " z"]};c:2}`},
		{"colspan stops at a slot a rowspan above holds",
			tbl(`<tr><td>a</td><td rowspan="2">b</td></tr><tr><td colspan="2">c</td></tr><tr><td>d</td><td>e</td></tr>`),
			`TABLE{h:;a:;r:{P["a"]}|{P["b"]}@1x2/{P["c"]}|/{P["d"]}|{P["e"]};c:2}`},
		{"colspan from the left stops before a rowspan from above",
			tbl(`<tr><td>a</td><td>b</td><td rowspan="2">r</td></tr><tr><td colspan="3">c</td></tr>`),
			`TABLE{h:;a:;r:{P["a"]}|{P["b"]}|{P["r"]}@1x2/{P["c"]}@2x1||;c:3}`},
		{"colspan with nothing above is kept",
			tbl(`<tr><td colspan="3">w</td></tr><tr><td>a</td><td>b</td><td>c</td></tr>`),
			`TABLE{h:;a:;r:{P["w"]}@3x1||/{P["a"]}|{P["b"]}|{P["c"]};c:3}`},
		{"list content outside li is kept, in order",
			tbl(`<tr><td><ul><p>lostP</p>lostText<li>y</li></ul></td><td><ul>onlytext</ul></td></tr>`),
			`TABLE{h:;a:;r:{P["lostP"] P["lostText"] UL[<P["y"]>]}|{P["onlytext"]};c:2}`},
		{"text after list items", tbl(`<tr><td><ul><li>a</li>tail<li>b</li></ul></td></tr>`),
			`TABLE{h:;a:;r:{UL[<P["a"]>] P["tail"] UL[<P["b"]>]};c:1}`},
		{"definition list does not glue", tbl(`<tr><td><dl><dt>t</dt><dd>d</dd></dl></td></tr>`),
			`TABLE{h:;a:;r:{P["t"] P["d"]};c:1}`},
		{"details does not glue", tbl(`<tr><td><details><summary>s</summary>d</details></td></tr>`),
			`TABLE{h:;a:;r:{P["s"] P["d"]};c:1}`},
		{"br inside pre keeps the break", tbl(`<tr><td><pre>a<br>b</pre></td></tr>`),
			`TABLE{h:;a:;r:{CODE()"a\nb"};c:1}`},
		{"text past the depth limit keeps alt and separators",
			tbl(`<tr><td>` + strings.Repeat("<div>", 150) + `<p>one</p><p>two</p><img alt="ALT"><br>three` + strings.Repeat("</div>", 150) + `</td></tr>`),
			`TABLE{h:;a:;r:{P["one two ALT three"]};c:1}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bs, err := Parse([]byte(c.md))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if got := dump(bs); got != c.want {
				t.Errorf("md:   %q\ngot:  %s\nwant: %s", c.md, got, c.want)
			}
		})
	}
}

// Only a complete, well-formed single table is converted; anything else is the
// source text, as before.
func TestParseHTMLNotATableStaysText(t *testing.T) {
	cases := []struct{ name, md string }{
		{"div", `<div>x</div>`},
		{"table then paragraph", `<table><tbody><tr><td>a</td></tr></tbody></table><p>after</p>`},
		{"two tables in one block", tbl("<tr><td>a</td></tr>") + "\n" + tbl("<tr><td>b</td></tr>")},
		{"unclosed", `<table><tr><td>a`},
		{"unclosed but ends with close tag", `<table><tr><td>a</table>`},
		{"stray text", `<table>stray<tr><td>a</td></tr></table>`},
		{"mis-nested", `<table><tbody><tr><td>a</tr></td></tbody></table>`},
		{"tr outside", `<table><tr><td>a</td></tr></tbody></table>`},
		{"prefix is not table", `<tablex><tr><td>a</td></tr></tablex></table>`},
		{"no rows", `<table></table>`},
		{"caption only", `<table><caption>c</caption></table>`},
		{"comment after", tbl("<tr><td>a</td></tr>") + `<!-- x -->`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bs, err := Parse([]byte(c.md))
			if err != nil {
				t.Fatal(err)
			}
			if len(bs) != 1 {
				t.Fatalf("blocks = %s", dump(bs))
			}
			p, ok := bs[0].(Paragraph)
			if !ok {
				t.Fatalf("got %s, want the source as a paragraph", dump(bs))
			}
			if got := plainText(p.Inlines); got != c.md {
				t.Errorf("text = %q, want the source %q", got, c.md)
			}
		})
	}
	t.Run("split by a blank line", func(t *testing.T) {
		md := "<table><tbody><tr><td><pre><code>a\n\nb</code></pre></td></tr></tbody></table>"
		bs, err := Parse([]byte(md))
		if err != nil {
			t.Fatal(err)
		}
		if len(bs) != 2 {
			t.Fatalf("blocks = %s", dump(bs))
		}
		for _, b := range bs {
			if _, ok := b.(Paragraph); !ok {
				t.Errorf("half a table became %T, want text", b)
			}
		}
		var sb strings.Builder
		for _, b := range bs {
			sb.WriteString(plainText(b.(Paragraph).Inlines))
		}
		if !strings.Contains(sb.String(), "<table>") || !strings.Contains(sb.String(), "</table>") {
			t.Errorf("text = %q", sb.String())
		}
	})
	t.Run("text before the table", func(t *testing.T) {
		bs, _ := Parse([]byte("x <table><tbody><tr><td>a</td></tr></tbody></table>"))
		for _, b := range bs {
			if _, ok := b.(Table); ok {
				t.Errorf("got a table: %s", dump(bs))
			}
		}
	})
}

// The editor writes a newline that would start a blank line inside a stored
// table as "&#10;", so the table stays one HTML block; the code keeps its empty
// lines.
func TestParseHTMLTableBlankLineAsCharacterReference(t *testing.T) {
	md := "<table><tbody><tr><td><pre><code>a&#10;\nb&#10;  \nc</code></pre></td><td><p>x</p></td></tr></tbody></table>"
	bs, err := Parse([]byte(md))
	if err != nil {
		t.Fatal(err)
	}
	if len(bs) != 1 {
		t.Fatalf("blocks = %s", dump(bs))
	}
	tb, ok := bs[0].(Table)
	if !ok || len(tb.Rows) != 1 || len(tb.Rows[0]) != 2 {
		t.Fatalf("got %s, want one table of two cells", dump(bs))
	}
	cb := tb.Rows[0][0].Blocks
	if len(cb) != 1 {
		t.Fatalf("cell blocks = %s", dump(cb))
	}
	code, ok := cb[0].(CodeBlock)
	if !ok || code.Text != "a\n\nb\n  \nc" {
		t.Errorf("cell = %s, want the code with its empty lines", dump(cb))
	}
}

// No HTML inside a table can add a link, an image or styling beyond the fixed
// allowlist.
func TestParseHTMLTableNoLinksImagesOrStyling(t *testing.T) {
	bs, err := Parse([]byte(tbl(`<tr><td><p><a href="javascript:x">l</a><img src="http://e/x.png" alt="i"><span style="font-weight:bold">s</span><u>u</u></p></td></tr>`)))
	if err != nil {
		t.Fatal(err)
	}
	var walk func([]Block)
	walk = func(bs []Block) {
		for _, b := range bs {
			switch b := b.(type) {
			case Paragraph:
				for _, in := range b.Inlines {
					switch in := in.(type) {
					case Link, Image:
						t.Errorf("table HTML produced %T", in)
					case Text:
						if in.Bold || in.Italic || in.Strike || in.Code {
							t.Errorf("styled text %+v", in)
						}
					}
				}
			case Table:
				for _, r := range b.Rows {
					for _, c := range r {
						walk(c.Blocks)
					}
				}
			}
		}
	}
	walk(bs)
}

func TestParsePipeTableSetsCols(t *testing.T) {
	bs, _ := Parse([]byte("| a | b | c |\n|---|---|---|\n| 1 |"))
	if tb := bs[0].(Table); tb.Cols != 3 {
		t.Errorf("Cols = %d, want 3", tb.Cols)
	}
}

func TestCellInlinesFlattensBlocks(t *testing.T) {
	bs, _ := Parse([]byte(tbl(`<tr><td><p>a</p><ul><li>x</li><li>y</li></ul><ol start="2"><li>n</li></ol><pre><code>c1
c2</code></pre></td></tr>`)))
	c := bs[0].(Table).Rows[0][0]
	got := dumpIn(cellInlines(c))
	want := `"a" BR "• " "x" BR "• " "y" BR "2. " "n" BR "c1"{c} BR "c2"{c}`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	pc := Cell{Inlines: []Inline{Text{Text: "p"}}}
	if dumpIn(cellInlines(pc)) != `"p"` {
		t.Error("a pipe cell must read as its Inlines")
	}
}

// A hostile grid (every cell colspan and rowspan 50) is refused, and refused
// before anything is allocated for it: the check runs inside the placement loop.
func TestParseHTMLTableHugeGridRefusedEarly(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("<table><tbody>")
	for r := 0; r < 50; r++ {
		sb.WriteString("<tr>")
		for c := 0; c < 40; c++ {
			sb.WriteString(`<td colspan="50" rowspan="50">x</td>`)
		}
		sb.WriteString("</tr>")
	}
	sb.WriteString("</tbody></table>")
	src := sb.String()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	bs, err := Parse([]byte(src))
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	if len(bs) != 1 {
		t.Fatalf("blocks = %d", len(bs))
	}
	if _, ok := bs[0].(Paragraph); !ok {
		t.Errorf("got %T, want the source as text", bs[0])
	}
	// Reading and tokenising the 70 KB source costs a few MB; growing the
	// 50 x 2000 grid it asks for cost about 13 MB more before this was bounded.
	if d := after.TotalAlloc - before.TotalAlloc; d > 8<<20 {
		t.Errorf("Parse allocated %d MB for a refused table", d>>20)
	}
}

// Many same-style text nodes in one cell parse in linear time: 200k <span>a</span>
// took seconds when each node copied the whole run. The bound is absolute and
// generous (linear is about a tenth of it, quadratic several times over).
func TestParseHTMLTableManyTextNodesIsLinear(t *testing.T) {
	src := "<table><tbody><tr><td>" + strings.Repeat("<span>a</span>", 200_000) + "</td></tr></tbody></table>"
	start := time.Now()
	bs, err := Parse([]byte(src))
	el := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	tb, ok := bs[0].(Table)
	if !ok {
		t.Fatalf("got %T", bs[0])
	}
	if got := plainText(cellInlines(tb.Rows[0][0])); len(got) != 200_000 {
		t.Errorf("text length = %d, want 200000", len(got))
	}
	if el > 2*time.Second {
		t.Errorf("Parse took %s", el)
	}
}

// A row span reaches as far as the table has rows: clamping it lower would move
// the cells of the rows below it into its column.
func TestParseHTMLTableTallRowSpan(t *testing.T) {
	src := `<table><tr><td rowspan="60">tall</td><td>a0</td><td>b0</td></tr>` +
		strings.Repeat("<tr><td>a</td><td>b</td></tr>", 59) + "</table>"
	blocks, _, ok := HTMLTable(src, false, maxGridCells)
	if !ok || len(blocks) != 1 {
		t.Fatalf("ok %v blocks %d", ok, len(blocks))
	}
	tb := blocks[0].(Table)
	if tb.Cols != 3 || len(tb.Rows) != 60 || tb.Rows[0][0].RowSpan != 60 {
		t.Fatalf("cols %d rows %d span %d", tb.Cols, len(tb.Rows), tb.Rows[0][0].RowSpan)
	}
	for r := 1; r < 60; r++ {
		if len(tb.Rows[r][0].Blocks) != 0 || len(tb.Rows[r][1].Blocks) != 1 || len(tb.Rows[r][2].Blocks) != 1 {
			t.Fatalf("row %d: %+v", r, tb.Rows[r])
		}
	}
}

// HTMLTable counts rows times columns, the header included, and tells a table
// over the limit from HTML that is no table.
func TestHTMLTableMaxCells(t *testing.T) {
	grid := "<table><tr><th>a</th><th>b</th></tr><tr><td>c</td></tr><tr></tr></table>" // 3 x 2
	empty := "<table><tr></tr><tr></tr></table>"                                       // 2 x 1
	wide := "<table><tr>" + strings.Repeat("<td></td>", maxCols+1) + "</tr></table>"
	for _, c := range []struct {
		name, src    string
		max          int
		tooLarge, ok bool
	}{
		{"fits", grid, 6, false, true},
		{"one over", grid, 5, true, false},
		{"nothing left", grid, 0, true, false},
		{"empty rows", empty, 1, true, false},
		{"empty rows fit", empty, 2, false, true},
		{"too many columns", wide, maxGridCells, true, false},
		{"over the export limit", "<table>" + strings.Repeat("<tr></tr>", maxGridCells+1) + "</table>", 2 * maxGridCells, true, false},
		{"not a table", "<div>x</div>", 0, false, false},
		{"no rows", "<table></table>", 0, false, false},
	} {
		if _, tooLarge, ok := HTMLTable(c.src, false, c.max); tooLarge != c.tooLarge || ok != c.ok {
			t.Errorf("%s: tooLarge %v ok %v", c.name, tooLarge, ok)
		}
	}
}
