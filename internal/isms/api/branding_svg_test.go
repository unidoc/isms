package api

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
)

// assertStrictSVG fails when b is not a document a browser would render as an
// SVG image: tags must match, the root must be {SVG namespace, svg}, every
// element must be in the SVG namespace, every attribute in no namespace,
// xlink, or xml:space/xml:lang, every prefix must be bound (and not to the
// empty string), and no start tag may hold two attributes with the same
// resolved name. encoding/xml's Token() accepts a repeated attribute and an
// unbound prefix, so the namespace rules are checked over RawToken().
func assertStrictSVG(t testing.TB, b []byte) {
	t.Helper()
	if err := strictSVGError(b); err != "" {
		t.Fatalf("output is not strict SVG: %s\n%s", err, b)
	}
}

func strictSVGError(b []byte) string {
	d := xml.NewDecoder(bytes.NewReader(b))
	for {
		_, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "decode: " + err.Error()
		}
	}

	d = xml.NewDecoder(bytes.NewReader(b))
	type scope map[string]string
	var stack []scope
	lookup := func(prefix string) (string, bool) {
		if prefix == "xml" {
			return testXMLNS, true
		}
		for i := len(stack) - 1; i >= 0; i-- {
			if ns, ok := stack[i][prefix]; ok {
				return ns, true
			}
		}
		return "", prefix == ""
	}
	rootSeen, rootClosed := false, false
	for {
		tok, err := d.RawToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "raw decode: " + err.Error()
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if rootClosed {
				return "second root element"
			}
			sc := scope{}
			for _, a := range t.Attr {
				switch {
				case a.Name.Space == "" && a.Name.Local == "xmlns":
					sc[""] = a.Value
				case a.Name.Space == "xmlns":
					if a.Value == "" {
						return "empty binding for prefix " + a.Name.Local
					}
					sc[a.Name.Local] = a.Value
				}
			}
			stack = append(stack, sc)
			ns, ok := lookup(t.Name.Space)
			if !ok {
				return "unbound element prefix " + t.Name.Space
			}
			if ns != testSVGNS {
				return "element outside the SVG namespace: " + t.Name.Local + " in " + ns
			}
			if !rootSeen && t.Name.Local != "svg" {
				return "root is " + t.Name.Local
			}
			rootSeen = true
			seen := map[[2]string]bool{}
			rawSeen := map[string]bool{}
			for _, a := range t.Attr {
				raw := a.Name.Space + ":" + a.Name.Local
				if rawSeen[raw] {
					return "repeated attribute " + raw + " on <" + t.Name.Local + ">"
				}
				rawSeen[raw] = true
				if a.Name.Space == "xmlns" || (a.Name.Space == "" && a.Name.Local == "xmlns") {
					continue
				}
				ans := ""
				if a.Name.Space != "" {
					if ans, ok = lookup(a.Name.Space); !ok {
						return "unbound attribute prefix " + a.Name.Space
					}
				}
				key := [2]string{ans, a.Name.Local}
				if seen[key] {
					return "repeated attribute " + a.Name.Local + " on <" + t.Name.Local + ">"
				}
				seen[key] = true
				switch ans {
				case "", testXLinkNS:
				case testXMLNS:
					if a.Name.Local != "space" && a.Name.Local != "lang" {
						return "attribute xml:" + a.Name.Local
					}
				default:
					return "attribute in namespace " + ans + ": " + a.Name.Local
				}
			}
		case xml.EndElement:
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				rootClosed = true
			}
		case xml.CharData:
			if len(stack) == 0 && len(bytes.TrimSpace(t)) > 0 {
				return "text outside the root"
			}
		}
	}
	if !rootSeen {
		return "no root element"
	}
	return ""
}

// svgValueProblem returns a description when the output of sanitizeSVG holds
// something the sanitiser promises to remove: an event handler or ping
// attribute, a script scheme, a non-fragment url() or an image-set() in an
// attribute value, an href that is neither a #fragment nor a raster data
// URL, a SMIL element aimed at an href or an event attribute, or an
// @import / non-fragment url() in a <style> text.
func svgValueProblem(b []byte) string {
	d := xml.NewDecoder(bytes.NewReader(b))
	inStyle := false
	for {
		tok, err := d.RawToken()
		if err != nil {
			return ""
		}
		switch t := tok.(type) {
		case xml.EndElement:
			inStyle = false
		case xml.CharData:
			if inStyle {
				v := cssNorm(string(t))
				if strings.Contains(v, "@import") || cssBadURL(v) || keywordProblem(string(t)) != "" {
					return "import or external url in style text"
				}
			}
		case xml.StartElement:
			local := strings.ToLower(t.Name.Local)
			inStyle = local == "style"
			for _, a := range t.Attr {
				if a.Name.Space == "xmlns" || (a.Name.Space == "" && a.Name.Local == "xmlns") {
					continue
				}
				al := strings.ToLower(a.Name.Local)
				if strings.HasPrefix(al, "on") {
					return "event attribute " + a.Name.Local
				}
				if al == "ping" {
					return "ping attribute"
				}
				if al == "href" && !hrefAllowed(a.Value) {
					return "href " + a.Value
				}
				if (local == "set" || strings.HasPrefix(local, "animate")) && al == "attributename" {
					v := strings.ToLower(strings.TrimSpace(a.Value))
					if strings.HasSuffix(v, "href") || strings.HasPrefix(v, "on") {
						return "animation of " + a.Value
					}
				}
				if p := valueProblem(a.Value); p != "" {
					return p + " in " + a.Name.Local
				}
				exempt := al == "id" || al == "class" || al == "href" || strings.HasPrefix(al, "data-") || strings.HasPrefix(al, "aria-")
				if !exempt {
					if p := keywordProblem(a.Value); p != "" {
						return p + " in " + a.Name.Local
					}
				}
			}
		}
	}
}

var testDataHref = regexp.MustCompile(`^data:image/(png|jpeg|jpg|gif|webp);base64,`)

func hrefAllowed(v string) bool {
	return strings.HasPrefix(v, "#") || testDataHref.MatchString(strings.ToLower(v))
}

// valueProblem normalises a value the way a browser reads it (escapes,
// whitespace, case) and reports a script scheme or a non-fragment url().
func valueProblem(val string) string {
	v := strings.Map(func(r rune) rune {
		if r <= ' ' || unicode.IsSpace(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, cssUnescape(val))
	if strings.Contains(v, "javascript:") || strings.Contains(v, "vbscript:") {
		return "script URL"
	}
	for rest := v; ; {
		i := strings.Index(rest, "url(")
		if i < 0 {
			return ""
		}
		rest = strings.TrimLeft(rest[i+4:], `"'`)
		if !strings.HasPrefix(rest, "#") {
			return "non-fragment url()"
		}
	}
}

var (
	testFragmentURLs = []*regexp.Regexp{
		regexp.MustCompile(`url\(#[^)"']*\)`),
		regexp.MustCompile(`url\("#[^"]*"\)`),
		regexp.MustCompile(`url\('#[^']*'\)`),
	}
	// Kept apart from the sanitiser's list on purpose.
	testBlocked = []string{"@import", "expression(", "javascript:", "vbscript:", "-moz-binding", "behavior:", "behaviour:", "image-set(", "image(", "src("}
)

// keywordProblem reports a blocked keyword left in a value after the escapes,
// whitespace and case are normalised. Only exact url(#id), url("#id") and
// url('#id') references are removed first, so a string such as "url(#" cannot
// hide what follows it.
func keywordProblem(val string) string {
	v := strings.Map(func(r rune) rune {
		if r <= ' ' || unicode.IsSpace(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, cssUnescape(val))
	for _, re := range testFragmentURLs {
		v = re.ReplaceAllString(v, "")
	}
	for _, k := range testBlocked {
		if strings.Contains(v, k) {
			return "blocked keyword " + k
		}
	}
	return ""
}

const (
	testSVGNS   = "http://www.w3.org/2000/svg"
	testXMLNS   = "http://www.w3.org/XML/1998/namespace"
	testXLinkNS = "http://www.w3.org/1999/xlink"
)

type svgCase struct {
	name        string
	in          string
	wantErr     error
	contains    []string
	notContains []string
	count       map[string]int
}

const svgHead = `<svg xmlns="http://www.w3.org/2000/svg"`

func entitySVG(n int) string {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE svg [`)
	for i := 0; i < n; i++ {
		b.WriteString(`<!ENTITY e` + strconv.Itoa(i) + ` "x">`)
	}
	b.WriteString(`]>` + svgHead + `/>`)
	return b.String()
}

var svgCases = []svgCase{
	{
		name:        "issue minimal keeps style and one xmlns",
		in:          svgHead + ` viewBox="0 0 10 10"><style>.a{fill:red}.b{display:none}</style><rect class="a" width="10" height="10"/></svg>`,
		contains:    []string{"<style>", ".a{fill:red}", ".b{display:none}", `class="a"`},
		notContains: []string{"_xmlns"},
		count:       map[string]int{"xmlns": 1},
	},
	{
		name: "illustrator export with an entity subset keeps the declarations",
		in: `<?xml version="1.0" encoding="UTF-8"?>
<!-- Generator: Adobe Illustrator 27 -->
<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd" [
	<!ENTITY ns_ai "http://ns.adobe.com/AdobeIllustrator/10.0/">
]>
<svg version="1.1" id="Layer_1" xmlns:i="&ns_ai;" xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" x="0px" y="0px" viewBox="0 0 10 10" style="enable-background:new 0 0 10 10;" xml:space="preserve"><g id="g"><rect width="5" height="5"/></g><use xlink:href="#g"/></svg>`,
		contains:    []string{`<?xml version`, `xmlns:xlink="http://www.w3.org/1999/xlink"`, `xmlns:i="http://ns.adobe.com/AdobeIllustrator/10.0/"`, `xlink:href="#g"`, `xml:space="preserve"`, `enable-background:new 0 0 10 10;`},
		notContains: []string{"DOCTYPE", "ENTITY", "Generator", "_xmlns", "&ns_ai"},
		count:       map[string]int{" xmlns=": 1, "xmlns:xlink": 1},
	},
	{
		name: "illustrator export with editing capabilities",
		in: `<?xml version="1.0" encoding="utf-8"?>
<!-- Generator: Adobe Illustrator 24.0.0, SVG Export Plug-In . SVG Version: 6.00 Build 0)  -->
<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd" [
	<!ENTITY ns_extend "http://ns.adobe.com/Extensibility/1.0/">
	<!ENTITY ns_ai "http://ns.adobe.com/AdobeIllustrator/10.0/">
	<!ENTITY ns_graphs "http://ns.adobe.com/Graphs/1.0/">
]>
<svg version="1.1" id="Layer_1" xmlns:x="&ns_extend;" xmlns:i="&ns_ai;" xmlns:graph="&ns_graphs;"
	 xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" x="0px" y="0px" viewBox="0 0 10 10"
	 style="enable-background:new 0 0 10 10;" xml:space="preserve">
<style type="text/css">
	.st0{fill:#E30613;}
</style>
<switch>
	<foreignObject requiredExtensions="&ns_ai;" x="0" y="0" width="1" height="1">
		<i:pgfRef  xlink:href="#adobe_illustrator_pgf">
		</i:pgfRef>
	</foreignObject>
	<g i:extraneous="self">
		<rect class="st0" width="10" height="10"/>
	</g>
</switch>
<i:pgf  id="adobe_illustrator_pgf">
	<![CDATA[
	eJzLSM3JyVcozy/KSQEAGgsEXQ==
	]]>
</i:pgf>
</svg>`,
		contains:    []string{".st0{fill:#E30613;}", `<rect class="st0"`, `xmlns:i="http://ns.adobe.com/AdobeIllustrator/10.0/"`},
		notContains: []string{"foreignObject", "pgf", "extraneous", "eJzL", "i:", "requiredExtensions"},
	},
	{
		name: "inkscape metadata and attributes are dropped",
		in: `<?xml version="1.0" encoding="UTF-8" standalone="no"?>
<svg width="10mm" viewBox="0 0 10 10" id="svg1" inkscape:version="1.3" sodipodi:docname="logo.svg"
   xmlns:inkscape="http://www.inkscape.org/namespaces/inkscape" xmlns:sodipodi="http://sodipodi.sourceforge.net/DTD/sodipodi-0.dtd"
   xmlns="http://www.w3.org/2000/svg" xmlns:svg="http://www.w3.org/2000/svg" xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:dc="http://purl.org/dc/elements/1.1/">
  <sodipodi:namedview id="nv" inkscape:document-units="mm" />
  <metadata><rdf:RDF><dc:format>image/svg+xml</dc:format></rdf:RDF></metadata>
  <g inkscape:label="Layer 1" id="layer1"><svg:rect style="fill:url(#lg)" id="rect1" width="10" height="10"/></g>
</svg>`,
		contains:    []string{`id="layer1"`, `<svg:rect style="fill:url(#lg)"`, `xmlns:svg="http://www.w3.org/2000/svg"`},
		notContains: []string{"namedview", "rdf:RDF", "dc:format", `inkscape:label`, `inkscape:version`, `sodipodi:docname`},
	},
	{
		name:     "embedded png image is kept",
		in:       svgHead + ` xmlns:xlink="http://www.w3.org/1999/xlink"><image xlink:href="data:image/png;base64,iVBORw0KGgo=" width="1" height="1"/></svg>`,
		contains: []string{`xlink:href="data:image/png;base64,iVBORw0KGgo="`},
	},
	{
		name:     "jpg and jpeg data images are kept",
		in:       svgHead + `><image href="data:image/jpg;base64,/9j/4AAQ" width="1" height="1"/><image href="data:image/JPEG;base64,/9j/4AAQ" width="1" height="1"/></svg>`,
		contains: []string{`href="data:image/jpg;base64,/9j/4AAQ"`, `href="data:image/JPEG;base64,/9j/4AAQ"`},
	},
	{
		name:        "svg and html data URLs are dropped",
		in:          svgHead + `><image href="data:image/svg+xml;base64,PHN2Zz4="/><image href="data:text/html;base64,PGI+"/></svg>`,
		notContains: []string{"data:", "href"},
	},
	{
		name:        "external href is dropped, fragment kept",
		in:          svgHead + `><a href="https://example.com/x"><use href="#a"/></a></svg>`,
		contains:    []string{`href="#a"`},
		notContains: []string{"example.com"},
	},
	{
		name:     "root without xmlns gets one",
		in:       `<svg viewBox="0 0 1 1"><rect width="1" height="1"/></svg>`,
		contains: []string{`xmlns="http://www.w3.org/2000/svg"`},
		count:    map[string]int{"xmlns": 1},
	},
	{
		name:        "byte order mark is removed",
		in:          "\xef\xbb\xbf" + svgHead + `/>`,
		contains:    []string{"<svg"},
		notContains: []string{"\xef\xbb\xbf", "\ufeff"},
	},
	{
		name:     "text and cdata are escaped",
		in:       svgHead + `><text>a &lt; b &amp; <![CDATA[c > d]]> "q"</text></svg>`,
		contains: []string{`a &lt; b &amp; c > d "q"`},
	},
	{
		name:     "greater-than that would end a cdata section is escaped",
		in:       svgHead + `><text>]]&gt;<![CDATA[]]]]><![CDATA[>]]></text></svg>`,
		contains: []string{`]]&gt;]]&gt;`},
	},
	{
		name:     "attribute values escape quote, amp and lt and keep control whitespace as references",
		in:       svgHead + ` data-x="a&#10;b&#9;c&#13;d &quot;c&quot; &amp; &lt; &gt;"/>`,
		contains: []string{`data-x="a&#10;b&#9;c&#13;d &quot;c&quot; &amp; &lt; >"`},
	},
	{
		name:     "latin1 declaration with a non-ASCII byte",
		in:       "<?xml version=\"1.0\" encoding=\"iso-8859-1\"?>\n" + svgHead + "><title>caf\xe9</title></svg>",
		contains: []string{`<?xml version="1.0" encoding="UTF-8"?>`, "<title>café</title>"},
	},
	{
		name:     "windows-1252 declaration",
		in:       "<?xml version=\"1.0\" encoding=\"Windows-1252\"?>\n" + svgHead + "><title>\x80 5</title></svg>",
		contains: []string{"<title>€ 5</title>"},
	},
	{
		name: "newlines are not inflated",
		in:   svgHead + "><text>" + strings.Repeat("\n", 2<<20) + "</text></svg>",
		// checked by size below
	},
	{
		name:        "xml:base is dropped, xml:space and xml:lang kept",
		in:          svgHead + ` xml:base="http://127.0.0.1:8772/base/" xml:space="preserve" xml:lang="en"><image href="#x" width="5" height="5"/></svg>`,
		contains:    []string{`xml:space="preserve"`, `xml:lang="en"`},
		notContains: []string{"xml:base", "127.0.0.1"},
	},
	{
		name:     "xlink without a declaration gets one on the element",
		in:       svgHead + `><defs><path id="a" d="M0 0h10v10z"/></defs><use xlink:href="#a"/><use xlink:href="#a"/></svg>`,
		contains: []string{`<use xlink:href="#a" xmlns:xlink="http://www.w3.org/1999/xlink"/>`},
		count:    map[string]int{"xmlns:xlink": 2},
	},
	{
		name:     "xlink declared on an ancestor is not declared again",
		in:       svgHead + `><g xmlns:xlink="http://www.w3.org/1999/xlink"><use xlink:href="#a"/></g></svg>`,
		contains: []string{`xlink:href="#a"`},
		count:    map[string]int{"xmlns:xlink": 1},
	},
	{
		name:        "id and data-name with parentheses are kept",
		in:          svgHead + `><g id="image(1)" data-name="Image (2)"><rect width="1" height="1"/></g><use href="#image(1)"/><rect fill="url(#image(1))"/></svg>`,
		contains:    []string{`id="image(1)"`, `data-name="Image (2)"`, `href="#image(1)"`, `fill="url(#image(1))"`},
		notContains: nil,
	},
	{
		name:        "xhtml meta refresh is dropped",
		in:          svgHead + ` viewBox="0 0 10 10"><rect width="10" height="10"/><meta xmlns="http://www.w3.org/1999/xhtml" http-equiv="refresh" content="0;url=http://127.0.0.1:9191/x"/></svg>`,
		contains:    []string{"<rect"},
		notContains: []string{"meta", "refresh", "127.0.0.1"},
	},
	{
		name:        "prefixed xhtml elements are dropped",
		in:          svgHead + ` xmlns:h="http://www.w3.org/1999/xhtml"><rect width="10" height="10"/><h:img srcset="http://127.0.0.1:8772/a.png 1x"/><h:video poster="http://127.0.0.1:8772/p.png"/><h:link rel="preload" as="image" imagesrcset="http://127.0.0.1:8772/i.png 1x"/></svg>`,
		contains:    []string{"<rect"},
		notContains: []string{"h:img", "h:video", "h:link", "srcset", "poster", "127.0.0.1"},
	},
	{
		name:        "svg elements nested in a foreign element are dropped with it",
		in:          svgHead + ` xmlns:h="http://www.w3.org/1999/xhtml"><h:div><rect id="inner"/></h:div><rect id="keep"/></svg>`,
		contains:    []string{`id="keep"`},
		notContains: []string{"inner", "h:div"},
	},
	{
		name:     "carriage return reference in text stays a reference, newline stays raw",
		in:       svgHead + "><text>a&#13;b\nc</text></svg>",
		contains: []string{"a&#13;b\nc"},
	},
	{
		name:        "ping is dropped",
		in:          svgHead + `><a href="#x" ping="http://127.0.0.1:8772/ping"><rect id="keep"/></a></svg>`,
		contains:    []string{`id="keep"`},
		notContains: []string{"ping", "127.0.0.1"},
	},
	{
		name: "image-set in presentation attributes is dropped",
		in: svgHead + `><rect fill="red" mask='image-set("http://127.0.0.1:8772/m.png" 1x)'/>` +
			`<rect cursor='image-set("http://127.0.0.1:8772/c.png" 1x), auto'/>` +
			`<rect cursor='-webkit-image-set("http://127.0.0.1:8772/w.png" 1x), auto'/></svg>`,
		contains:    []string{`fill="red"`},
		notContains: []string{"image-set", "127.0.0.1", "mask=", "cursor="},
	},
	{
		name:        "image-set after a url(# string in a style element",
		in:          svgHead + `><style>.a{fill:red;list-style:"url(#" image-set("http://127.0.0.1:8772/x.png" 1x)}</style></svg>`,
		contains:    []string{"fill:red"},
		notContains: []string{"image-set", "127.0.0.1", "list-style"},
	},
	{
		name:        "image-set after a url(# string in content",
		in:          svgHead + `><style>.a{fill:red;content:"url(#" image-set("http://127.0.0.1:8772/x.png" 1x)}</style></svg>`,
		contains:    []string{"fill:red"},
		notContains: []string{"image-set", "127.0.0.1"},
	},
	{
		name:        "image-set after a url(# string in a style attribute",
		in:          svgHead + `><rect style='fill:red;list-style:"url(#" image-set("http://127.0.0.1:8772/x.png" 1x)'/></svg>`,
		contains:    []string{"fill:red"},
		notContains: []string{"image-set", "127.0.0.1"},
	},
	{
		name:        "image-set after a url(# string in a presentation attribute",
		in:          svgHead + `><rect cursor='"url(#" image-set("http://127.0.0.1:8772/x.png" 1x)'/></svg>`,
		notContains: []string{"image-set", "127.0.0.1", "cursor="},
	},
	{
		name:     "fragment references with ids that look like keywords survive",
		in:       svgHead + `><g id="image(1)"/><rect fill="url(#image(1))"/><rect fill="url('#image(1)')"/><rect fill='url("#image(1)")'/></svg>`,
		contains: []string{`fill="url(#image(1))"`, `fill="url('#image(1)')"`, `fill="url(&quot;#image(1)&quot;)"`},
	},
	{
		name:     "identifier attributes keep the narrow check",
		in:       svgHead + `><g id="image-set(1)" class="image(2)" data-name="image-set(3)" aria-label="Image (4)"/></svg>`,
		contains: []string{`id="image-set(1)"`, `class="image(2)"`, `data-name="image-set(3)"`, `aria-label="Image (4)"`},
	},
	{
		name:        "identifier attributes still lose an external url",
		in:          svgHead + `><g id="url(https://x/y)" data-a="url(//x)" class="ok"/></svg>`,
		contains:    []string{`class="ok"`},
		notContains: []string{"https", "//x"},
	},
	{
		name:     "empty elements are self-closing",
		in:       svgHead + `><g><script>x</script></g><rect></rect><style></style><text> </text></svg>`,
		contains: []string{"<g/>", "<rect/>", "<style/>", "<text> </text>"},
	},
	{name: "xml declaration in the middle", in: svgHead + `><?xml version="1.0" encoding="windows-1252"?><text>x</text></svg>`, wantErr: errSVGNotWellFormed},
	{name: "xml declaration after whitespace", in: "  \n<?xml version=\"1.0\"?>" + svgHead + `/>`, wantErr: errSVGNotWellFormed},
	{name: "xml declaration after a comment", in: `<!-- c --><?xml version="1.0"?>` + svgHead + `/>`, wantErr: errSVGNotWellFormed},
	{name: "processing instruction named XML in another case", in: `<?XML version="1.0"?>` + svgHead + `/>`, wantErr: errSVGNotWellFormed},
	{name: "second xml declaration", in: `<?xml version="1.0"?><?xml version="1.0"?>` + svgHead + `/>`, wantErr: errSVGNotWellFormed},
	{name: "truncated", in: svgHead + `><g><rect/>`, wantErr: errSVGNotWellFormed},
	{name: "truncated inside a tag", in: svgHead + `><rect wid`, wantErr: errSVGNotWellFormed},
	{name: "mismatched tags", in: svgHead + `><g></svg></g>`, wantErr: errSVGNotWellFormed},
	{name: "non-svg root", in: `<html xmlns="http://www.w3.org/1999/xhtml"><body/></html>`, wantErr: errSVGNotSVG},
	{name: "svg root in another default namespace", in: `<svg xmlns="http://www.w3.org/1999/xhtml"/>`, wantErr: errSVGNotSVG},
	{
		name:    "svg root in another namespace through a prefix",
		in:      `<x:svg xmlns:x="http://www.w3.org/1999/xhtml"><x:p>html</x:p><x:form><x:input name="q"/></x:form></x:svg>`,
		wantErr: errSVGNotSVG,
	},
	{name: "root with an unbound prefix", in: `<foo:svg><rect width="1" height="1"/></foo:svg>`, wantErr: errSVGNotWellFormed},
	{name: "unbound element prefix", in: svgHead + `><foo:rect width="1" height="1"/></svg>`, wantErr: errSVGNotWellFormed},
	{name: "unbound attribute prefix", in: svgHead + `><rect foo:bar="1"/></svg>`, wantErr: errSVGNotWellFormed},
	{name: "empty prefix binding", in: svgHead + ` xmlns:a=""><a:g/></svg>`, wantErr: errSVGNotWellFormed},
	{name: "xmlns prefix cannot be declared", in: svgHead + ` xmlns:xmlns="http://x"/>`, wantErr: errSVGNotWellFormed},
	{name: "default namespace cannot be the xml namespace", in: svgHead + `><g xmlns="http://www.w3.org/XML/1998/namespace"/></svg>`, wantErr: errSVGNotWellFormed},
	{
		name:    "two attributes with the same resolved name",
		in:      svgHead + ` xmlns:xlink="http://www.w3.org/1999/xlink" xmlns:x="http://www.w3.org/1999/xlink"><use xlink:href="#a" x:href="#b"/></svg>`,
		wantErr: errSVGNotWellFormed,
	},
	{name: "name with two colons", in: svgHead + `><a:b:c/></svg>`, wantErr: errSVGNotWellFormed},
	{name: "empty", in: ``, wantErr: errSVGEmpty},
	{name: "whitespace only", in: " \n ", wantErr: errSVGEmpty},
	{name: "text outside root", in: `junk` + svgHead + `/>`, wantErr: errSVGNotWellFormed},
	{name: "two roots", in: svgHead + `/><svg/>`, wantErr: errSVGNotWellFormed},
	{name: "repeated attribute in input", in: svgHead + ` a="1" a="2"/>`, wantErr: errSVGNotWellFormed},
	{name: "unsupported encoding", in: `<?xml version="1.0" encoding="utf-16"?>` + svgHead + `/>`, wantErr: errSVGEncoding},
	{name: "invalid character reference", in: svgHead + `><text>&#xD800;</text></svg>`, wantErr: errSVGNotWellFormed},
	{name: "undefined entity", in: svgHead + `><text>&nbsp;</text></svg>`, wantErr: errSVGEntity},
	{name: "second doctype", in: `<!DOCTYPE svg><!DOCTYPE svg>` + svgHead + `/>`, wantErr: errSVGNotWellFormed},
	{name: "doctype after the root", in: svgHead + `><!DOCTYPE svg></svg>`, wantErr: errSVGNotWellFormed},
	{
		name:     "literal entities resolve",
		in:       `<!DOCTYPE svg [<!ENTITY a "x y"><!ENTITY b 'say "hi"'>]>` + svgHead + ` data-a="&a;"><text>&b;</text></svg>`,
		contains: []string{`data-a="x y"`, `say "hi"`},
	},
	{
		name:     "doctype without a subset",
		in:       `<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd">` + svgHead + `/>`,
		contains: []string{"<svg"}, notContains: []string{"DOCTYPE", "svg11.dtd"},
	},
	{name: "external entity", in: `<!DOCTYPE svg [<!ENTITY e SYSTEM "file:///etc/passwd">]>` + svgHead + `><text>&e;</text></svg>`, wantErr: errSVGEntity},
	{name: "public entity", in: `<!DOCTYPE svg [<!ENTITY e PUBLIC "x" "http://x/y">]>` + svgHead + `/>`, wantErr: errSVGEntity},
	{name: "parameter entity", in: `<!DOCTYPE svg [<!ENTITY % p "x">]>` + svgHead + `/>`, wantErr: errSVGEntity},
	{name: "entity value with a reference", in: `<!DOCTYPE svg [<!ENTITY e "&amp;x">]>` + svgHead + `/>`, wantErr: errSVGEntity},
	{name: "entity value with markup", in: `<!DOCTYPE svg [<!ENTITY e "<b>">]>` + svgHead + `/>`, wantErr: errSVGEntity},
	{name: "entity value with percent", in: `<!DOCTYPE svg [<!ENTITY e "50%">]>` + svgHead + `/>`, wantErr: errSVGEntity},
	{name: "entity value too long", in: `<!DOCTYPE svg [<!ENTITY e "` + strings.Repeat("x", 1025) + `">]>` + svgHead + `/>`, wantErr: errSVGEntity},
	{name: "too many entities", in: entitySVG(65), wantErr: errSVGEntity},
	{name: "element declaration in the subset", in: `<!DOCTYPE svg [<!ELEMENT svg ANY>]>` + svgHead + `/>`, wantErr: errSVGEntity},
	{
		name:    "entity expansion past the size limit",
		in:      `<!DOCTYPE svg [<!ENTITY e "` + strings.Repeat("x", 1000) + `">]>` + svgHead + `><text>` + strings.Repeat("&e;", 3000) + `</text></svg>`,
		wantErr: errSVGTooLarge,
	},
	{name: "output past the size limit", in: svgHead + "><text>" + strings.Repeat("x", 2<<20+2<<10) + "</text></svg>", wantErr: errSVGTooLarge},
	{
		name:        "script subtree",
		in:          svgHead + `><script>alert(1)<g><rect/></g></script><rect id="keep"/></svg>`,
		contains:    []string{`id="keep"`},
		notContains: []string{"script", "alert"},
	},
	{
		name:        "foreignObject subtree",
		in:          svgHead + `><foreignObject><div xmlns="http://www.w3.org/1999/xhtml">hi</div></foreignObject><rect id="keep"/></svg>`,
		contains:    []string{`id="keep"`},
		notContains: []string{"foreignObject", "div", "hi<"},
	},
	{
		name:        "onload and onclick",
		in:          svgHead + ` onload="alert(1)"><rect onClick="x()" width="1"/></svg>`,
		contains:    []string{`width="1"`},
		notContains: []string{"onload", "onClick", "alert"},
	},
	{
		name:        "javascript href with a tab inside",
		in:          svgHead + `><a href="java&#x09;script:alert(1)"><rect/></a></svg>`,
		notContains: []string{"java", "alert", "href"},
	},
	{
		name:        "javascript href mixed case and leading space",
		in:          svgHead + ` xmlns:xlink="http://www.w3.org/1999/xlink"><a xlink:href=" JaVaScRiPt:alert(1)"><rect/></a></svg>`,
		notContains: []string{"JaVa", "alert", "href"},
	},
	{
		name:        "javascript in a presentation attribute",
		in:          svgHead + `><rect fill="java&#10;script:alert(1)"/></svg>`,
		notContains: []string{"alert", "fill"},
	},
	{
		name:        "animate href is removed",
		in:          svgHead + `><a href="#x"><animate attributeName="href" values="javascript:alert(1)"/><rect/></a></svg>`,
		notContains: []string{"animate", "alert"},
	},
	{
		name:        "set onclick is removed",
		in:          svgHead + `><rect><set attributeName="onclick" to="alert(1)"/></rect></svg>`,
		notContains: []string{"<set", "alert"},
	},
	{
		name:        "animation values with an external url are dropped",
		in:          svgHead + `><rect><set attributeName="fill" to="url(http://127.0.0.1:8772/s.svg#p)"/><animate attributeName="fill" values="red;url(http://127.0.0.1:8772/a.svg#p)"/><set attributeName="fill" to="ur&#92;6c(http://127.0.0.1:8772/c.svg#p)"/></rect></svg>`,
		notContains: []string{"127.0.0.1", "url("},
	},
	{
		name:     "harmless animate is kept",
		in:       svgHead + `><rect><animate attributeName="x" from="0" to="5" dur="1s"/></rect></svg>`,
		contains: []string{`<animate attributeName="x" from="0" to="5" dur="1s"/>`},
	},
	{
		name:        "src action formaction data attributes",
		in:          svgHead + `><rect src="x" action="y" formaction="z" data="w" id="keep"/></svg>`,
		contains:    []string{`id="keep"`},
		notContains: []string{"src=", "action=", "formaction=", "data="},
	},
	{
		name:        "css import",
		in:          svgHead + `><style>@import url(https://x/a.css);.a{fill:red}</style></svg>`,
		contains:    []string{".a{fill:red}"},
		notContains: []string{"@import", "https"},
	},
	{
		name:        "css external url",
		in:          svgHead + `><style>.a{fill:red;background:url(https://x/y.png)}</style></svg>`,
		contains:    []string{"fill:red"},
		notContains: []string{"https", "url("},
	},
	{
		name:        "css url with spaces and quotes",
		in:          svgHead + `><style>.a{fill:red;background:url( "//x" )}</style></svg>`,
		contains:    []string{"fill:red"},
		notContains: []string{"//x", "url("},
	},
	{
		name:        "css escaped url keyword",
		in:          svgHead + `><style>.a{fill:red;background:ur\6c(x)}</style></svg>`,
		contains:    []string{"fill:red"},
		notContains: []string{`ur\6c`, "(x)", "background"},
	},
	{
		name:        "css comment splits expression",
		in:          svgHead + `><style>.a{fill:red;width:expr/**/ession(alert(1))}</style></svg>`,
		contains:    []string{"fill:red"},
		notContains: []string{"expr", "alert"},
	},
	{
		name:        "style attribute with external url",
		in:          svgHead + `><rect style="fill:red;background:url(//x/y)"/></svg>`,
		contains:    []string{"fill:red"},
		notContains: []string{"//x"},
	},
	{
		name:     "style attribute with fragment url",
		in:       svgHead + `><rect style="clip-path:url(#clip);fill:red"/></svg>`,
		contains: []string{`style="clip-path:url(#clip);fill:red"`},
	},
	{
		name:        "presentation attribute with external url",
		in:          svgHead + `><rect fill="url(https://x/y)" stroke="url(#g)"/></svg>`,
		contains:    []string{`stroke="url(#g)"`},
		notContains: []string{"https"},
	},
	{
		name:     "cdata style",
		in:       svgHead + `><style><![CDATA[.a>b{fill:red}]]></style></svg>`,
		contains: []string{".a>b{fill:red}"},
	},
	{
		name:        "comments, processing instructions and doctype are dropped",
		in:          `<?xml-stylesheet href="https://x/a.css"?><!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd"><!-- c1 -->` + svgHead + `><!-- hi --><rect/></svg>`,
		notContains: []string{"xml-stylesheet", "hi", "c1", "<!--", "DOCTYPE", "svg11.dtd"},
	},
}

func TestSanitizeSVG(t *testing.T) {
	for _, tc := range svgCases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := sanitizeSVG([]byte(tc.in))
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v (output %.200q)", err, tc.wantErr, out)
				}
				if out != nil {
					t.Fatalf("an error must come with no output, got:\n%.200s", out)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			assertStrictSVG(t, out)
			if p := svgValueProblem(out); p != "" {
				t.Fatalf("%s in output:\n%s", p, out)
			}
			s := string(out)
			for _, want := range tc.contains {
				if !strings.Contains(s, want) {
					t.Errorf("output lacks %q:\n%.2000s", want, s)
				}
			}
			for _, bad := range tc.notContains {
				if strings.Contains(s, bad) {
					t.Errorf("output holds %q:\n%.2000s", bad, s)
				}
			}
			for sub, n := range tc.count {
				if got := strings.Count(s, sub); got != n {
					t.Errorf("%q appears %d times, want %d:\n%.2000s", sub, got, n, s)
				}
			}
		})
	}
}

func TestSanitizeSVGKeepsNewlinesSmall(t *testing.T) {
	in := svgHead + "><text>" + strings.Repeat("\n", 2<<20) + "</text></svg>"
	out, err := sanitizeSVG([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > len(in)+100 {
		t.Fatalf("output is %d bytes for %d bytes of input", len(out), len(in))
	}
}

// negativeSVGOutputs are files the first version of the sanitiser stored with
// a 200. The strict checker must reject each of them.
var negativeSVGOutputs = []struct{ name, out string }{
	{"duplicate xmlns", `<svg xmlns="http://www.w3.org/2000/svg" xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><rect xmlns="http://www.w3.org/2000/svg" width="1"></rect></svg>`},
	{"xhtml meta refresh", `<svg xmlns="http://www.w3.org/2000/svg"><rect width="10"/><meta xmlns="http://www.w3.org/1999/xhtml" http-equiv="refresh" content="0;url=http://127.0.0.1:9191/x"/></svg>`},
	{"prefixed xhtml img", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:h="http://www.w3.org/1999/xhtml"><h:img srcset="http://127.0.0.1:8772/a.png 1x"/></svg>`},
	{"xhtml root with an svg default namespace", `<x:svg xmlns:x="http://www.w3.org/1999/xhtml" xmlns="http://www.w3.org/2000/svg"><x:p>html</x:p></x:svg>`},
	{"unbound xlink", `<svg xmlns="http://www.w3.org/2000/svg"><use xlink:href="#a"/></svg>`},
	{"unbound element prefix", `<svg xmlns="http://www.w3.org/2000/svg"><foo:rect/></svg>`},
	{"unbound root prefix", `<foo:svg><rect/></foo:svg>`},
	{"empty prefix binding", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:a=""><a:g/></svg>`},
	{"same resolved attribute twice", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" xmlns:x="http://www.w3.org/1999/xlink"><use xlink:href="#a" x:href="#b"/></svg>`},
	{"xml:base kept", `<svg xmlns="http://www.w3.org/2000/svg" xml:base="http://127.0.0.1:8772/base/"><rect/></svg>`},
	{"inkscape attribute kept", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:inkscape="http://www.inkscape.org/namespaces/inkscape" inkscape:version="1.3"><rect/></svg>`},
	{"inkscape element kept", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:sodipodi="http://sodipodi.sourceforge.net/DTD/sodipodi-0.dtd"><sodipodi:namedview id="nv"/></svg>`},
	{"no svg namespace on the root", `<svg><rect/></svg>`},
	{"mismatched tags", `<svg xmlns="http://www.w3.org/2000/svg"><g></svg>`},
	{"empty document", ``},
}

func TestAssertStrictSVGRejectsEarlierOutputs(t *testing.T) {
	for _, tc := range negativeSVGOutputs {
		t.Run(tc.name, func(t *testing.T) {
			if strictSVGError([]byte(tc.out)) == "" {
				t.Fatalf("the strict check accepted:\n%s", tc.out)
			}
		})
	}
}

func nestedSVG(depth int) string {
	return svgHead + ">" + strings.Repeat("<g>", depth-1) + strings.Repeat("</g>", depth-1) + "</svg>"
}

func TestSanitizeSVGDepth(t *testing.T) {
	out, err := sanitizeSVG([]byte(nestedSVG(maxSVGDepth)))
	if err != nil {
		t.Fatalf("depth %d: %v", maxSVGDepth, err)
	}
	assertStrictSVG(t, out)
	if out, err := sanitizeSVG([]byte(nestedSVG(maxSVGDepth + 1))); !errors.Is(err, errSVGNotWellFormed) || out != nil {
		t.Fatalf("depth %d: err = %v, want %v", maxSVGDepth+1, err, errSVGNotWellFormed)
	}
	// A dropped subtree counts toward the depth too.
	deep := svgHead + "><script>" + strings.Repeat("<g>", maxSVGDepth) + strings.Repeat("</g>", maxSVGDepth) + "</script></svg>"
	if _, err := sanitizeSVG([]byte(deep)); !errors.Is(err, errSVGNotWellFormed) {
		t.Fatalf("deep dropped subtree: err = %v", err)
	}
}

func TestSanitizeSVGIsFastOnLargeInputs(t *testing.T) {
	flat := svgHead + ">" + strings.Repeat(`<g xmlns:a="http://a" a:b="1"/>`, 2<<20/30-10) + "</svg>"
	namespaced := svgHead + ` xmlns:xlink="http://www.w3.org/1999/xlink">` + strings.Repeat(`<use xlink:href="#a"/>`, 2<<20/22-10) + "</svg>"
	for name, in := range map[string]string{
		"flat":       flat,
		"namespaced": namespaced,
		"deepest":    nestedSVG(maxSVGDepth),
		"deepest with declarations": svgHead + ">" + strings.Repeat(`<g xmlns:a="http://a">`, maxSVGDepth-1) +
			strings.Repeat("</g>", maxSVGDepth-1) + "</svg>",
	} {
		start := time.Now()
		out, err := sanitizeSVG([]byte(in))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		assertStrictSVG(t, out)
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("%s took %v", name, d)
		}
	}
}

func TestSanitizeSVGAcceptsLargePathFiles(t *testing.T) {
	var b strings.Builder
	b.WriteString(svgHead + ">")
	for i := 0; b.Len() < 1900*1000; i++ {
		b.WriteString(`<path d="M1 1L2 2L3 3z" fill="#e30613"/>`)
	}
	in := b.String() + "</svg>"
	out, err := sanitizeSVG([]byte(in))
	if err != nil {
		t.Fatalf("%d bytes: %v", len(in), err)
	}
	if len(out) > len(in)+1024 {
		t.Fatalf("output %d bytes for %d bytes of input", len(out), len(in))
	}
	if n := strings.Count(string(out), "<path"); n < 40000 {
		t.Fatalf("%d paths kept", n)
	}
}

func TestSVGDoctypeExpansionBound(t *testing.T) {
	dir := []byte(`DOCTYPE svg [<!ENTITY e "` + strings.Repeat("x", 1000) + `">]`)
	big := []byte(strings.Repeat("&e;", 3000))
	if _, err := svgParseDoctype(dir, big); !errors.Is(err, errSVGTooLarge) {
		t.Fatalf("err = %v, want %v", err, errSVGTooLarge)
	}
	ents, err := svgParseDoctype(dir, []byte(strings.Repeat("&e;", 100)))
	if err != nil || len(ents["e"]) != 1000 {
		t.Fatalf("small expansion: %v, %d", err, len(ents["e"]))
	}
}

func TestSanitizeSVGCSS(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"empty", "", ""},
		{"plain rule", ".a{fill:red}", ".a{fill:red}"},
		{"import dropped", "@import url(x.css);.a{fill:red}", ".a{fill:red}"},
		{"import without semicolon", "@import 'x.css'", ""},
		{"escaped import", `@\69mport "x.css";.a{fill:red}`, ".a{fill:red}"},
		{"external url declaration", ".a{fill:red;background:url(https://x)}", ".a{fill:red;}"},
		{"quoted spaced url", `.a{background:url( "//x" );fill:red}`, ".a{fill:red}"},
		{"fragment url kept", ".a{fill:url(#g)}", ".a{fill:url(#g)}"},
		{"quoted fragment url kept", `.a{fill:url("#g")}`, `.a{fill:url("#g")}`},
		{"escaped url", `.a{background:ur\6c(x);fill:red}`, ".a{fill:red}"},
		{"escaped url with space", `.a{background:\75 rl(x);fill:red}`, ".a{fill:red}"},
		{"comment split expression", ".a{width:expr/**/ession(1);fill:red}", ".a{fill:red}"},
		{"comment split url", ".a{background:url/**/(x);fill:red}", ".a{fill:red}"},
		{"javascript", ".a{background:javascript:x;fill:red}", ".a{fill:red}"},
		{"vbscript", ".a{background:vbscript:x;fill:red}", ".a{fill:red}"},
		{"moz binding", ".a{-moz-binding:foo;fill:red}", ".a{fill:red}"},
		{"behavior", ".a{behavior:foo;fill:red}", ".a{fill:red}"},
		{"image-set", `.a{background:image-set("x.png" 1x);fill:red}`, ".a{fill:red}"},
		{"image-set after a url(# string", `.a{list-style:"url(#" image-set("http://x/y.png" 1x);fill:red}`, ".a{fill:red}"},
		{"image-set after a url(# string in content", `.a{content:"url(#" image-set("http://x/y.png" 1x);fill:red}`, ".a{fill:red}"},
		{"quoted fragment urls with id-like names", `.a{fill:url('#image(1)');stroke:url("#image(2)")}`, `.a{fill:url('#image(1)');stroke:url("#image(2)")}`},
		{"comments removed", "/* c */.a{fill:red}", ".a{fill:red}"},
		{"unterminated comment", ".a{fill:red}/* x", ".a{fill:red}"},
		{"nested at-rule", "@media screen{.a{background:url(x);fill:red}}", "@media screen{.a{fill:red}}"},
		{"semicolon in string", `.a{content:"a;b";fill:red}`, `.a{content:"a;b";fill:red}`},
		{"stray close brace", "}.a{fill:red}", ".a{fill:red}"},
		{"unterminated block", ".a{fill:red", ".a{fill:red"},
		{"declaration list", "fill:red;stroke:url(#a)", "fill:red;stroke:url(#a)"},
		{"unsafe selector", ".a[x=expression(1)]{fill:red}.b{fill:blue}", ".b{fill:blue}"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeSVGCSS(tc.in); got != tc.want {
				t.Errorf("sanitizeSVGCSS(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSanitizeSVGCSSDeepNesting(t *testing.T) {
	in := strings.Repeat("a{", 100000) + "fill:red" + strings.Repeat("}", 100000)
	if out := sanitizeSVGCSS(in); len(out) > len(in) {
		t.Fatalf("output longer than input: %d > %d", len(out), len(in))
	}
}

func FuzzSanitizeSVG(f *testing.F) {
	for _, tc := range svgCases {
		if len(tc.in) < 1<<16 {
			f.Add([]byte(tc.in))
		}
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		out, err := sanitizeSVG(in)
		if err != nil {
			if out != nil {
				t.Fatalf("output with an error: %q", out)
			}
			return
		}
		assertStrictSVG(t, out)
		if p := svgValueProblem(out); p != "" {
			t.Fatalf("%s in output:\n%s", p, out)
		}
		if strings.Contains(strings.ToLower(string(out)), "<script") {
			t.Fatalf("script element in output:\n%s", out)
		}
		if len(out) > maxSVGOutput {
			t.Fatalf("output of %d bytes", len(out))
		}
	})
}

func FuzzSanitizeSVGCSS(f *testing.F) {
	for _, s := range []string{
		".a{fill:red}", "@import url(x);.a{fill:red}", `.a{background:ur\6c(x)}`,
		"/* c */a{b:c", "@media x{a{b:url(#c)}}", `a{content:"x;`, "}}{{;;",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		out := sanitizeSVGCSS(in)
		if len(out) > len(in) {
			t.Fatalf("output longer than input: %q -> %q", in, out)
		}
		v := cssNorm(out)
		if strings.Contains(v, "@import") || cssBadURL(v) {
			t.Fatalf("import or external url survived: %q -> %q", in, out)
		}
	})
}
