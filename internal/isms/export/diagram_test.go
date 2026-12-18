package export

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/png"
	"reflect"
	"testing"
)

// diagramPNG is a w x h white picture with a black box, as a PNG.
func diagramPNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.RGBA{255, 255, 255, 255}
			if x > w/4 && x < w/2 && y > h/4 && y < h/2 {
				c = color.RGBA{0, 0, 0, 255}
			}
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func TestParseDiagramSource(t *testing.T) {
	bs, err := Parse([]byte("```mermaid\ngraph TD\n  A-->B\n```"))
	if err != nil {
		t.Fatal(err)
	}
	want := []Block{Diagram{Source: "graph TD\n  A-->B"}}
	if !reflect.DeepEqual(bs, want) {
		t.Errorf("got %#v, want %#v", bs, want)
	}
}

func TestParseDiagramLanguages(t *testing.T) {
	for _, tc := range []struct {
		md      string
		diagram bool
	}{
		{"```mermaid\na\n```", true},
		{"```Mermaid\na\n```", true},
		{"```MERMAID\na\n```", true},
		{"```mermaid extra\na\n```", true},
		{"```mermaid\twrap\na\n```", true}, // the web splits the info string at any white space
		{"``` mermaid\na\n```", true},
		{"```mermaidx\na\n```", false},
		{"```go\na\n```", false},
		{"```\na\n```", false},
		{"    a\n    b", false},
	} {
		bs, err := Parse([]byte(tc.md))
		if err != nil || len(bs) != 1 {
			t.Fatalf("%q: %v %v", tc.md, bs, err)
		}
		_, isD := bs[0].(Diagram)
		_, isC := bs[0].(CodeBlock)
		if isD != tc.diagram || isC == tc.diagram {
			t.Errorf("%q: got %T, diagram want %v", tc.md, bs[0], tc.diagram)
		}
	}
}

func TestParseDiagramNested(t *testing.T) {
	bs, err := Parse([]byte("- a\n  ```mermaid\n  graph TD\n  ```\n\n> ```mermaid\n> graph LR\n> ```"))
	if err != nil {
		t.Fatal(err)
	}
	got := Diagrams(bs)
	if len(got) != 2 || got[0].Source != "graph TD" || got[1].Source != "graph LR" {
		t.Errorf("Diagrams = %#v", got)
	}
	if _, ok := bs[0].(List).Items[0].Blocks[1].(Diagram); !ok {
		t.Errorf("list item block is %T", bs[0].(List).Items[0].Blocks[1])
	}
	if _, ok := bs[1].(Quote).Blocks[0].(Diagram); !ok {
		t.Errorf("quote block is %T", bs[1].(Quote).Blocks[0])
	}
}

// Code in an editor table cell has no language, so it is never a diagram.
func TestParseHTMLTableMermaidStaysCode(t *testing.T) {
	bs, err := Parse([]byte(`<table><tbody><tr><td><pre><code class="language-mermaid">graph TD</code></pre></td></tr></tbody></table>`))
	if err != nil || len(bs) != 1 {
		t.Fatalf("%v %v", bs, err)
	}
	tb, ok := bs[0].(Table)
	if !ok {
		t.Fatalf("got %T", bs[0])
	}
	cell := tb.Rows[0][0]
	if len(cell.Blocks) != 1 {
		t.Fatalf("cell blocks = %#v", cell.Blocks)
	}
	if _, ok := cell.Blocks[0].(CodeBlock); !ok {
		t.Errorf("cell block is %T, want CodeBlock", cell.Blocks[0])
	}
	if len(Diagrams(bs)) != 0 {
		t.Error("a cell code block must not be a diagram")
	}
}

func TestDiagramHash(t *testing.T) {
	sum := sha256.Sum256([]byte("mermaid\ngraph TD"))
	want := hex.EncodeToString(sum[:])
	if got := DiagramHash("graph TD"); got != want || got != DiagramHash("graph TD") {
		t.Errorf("DiagramHash = %s, want %s", got, want)
	}
	if DiagramHash("a") == DiagramHash("b") {
		t.Error("different sources must differ")
	}
}

func diagramTree() []Block {
	return []Block{
		Diagram{Source: "a"},
		List{Items: []ListItem{{Blocks: []Block{Diagram{Source: "b"}, Diagram{Source: "a"}}}}},
		Quote{Blocks: []Block{Quote{Blocks: []Block{Diagram{Source: "c"}}}}},
		Table{Rows: [][]Cell{{{Blocks: []Block{Diagram{Source: "d"}}}}}},
		CodeBlock{Text: "a"},
	}
}

func TestDiagramsOrderAndDedup(t *testing.T) {
	var want []DiagramRef
	for _, s := range []string{"a", "b", "c", "d"} {
		want = append(want, DiagramRef{Hash: DiagramHash(s), Source: s})
	}
	if got := Diagrams(diagramTree()); !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v, want %#v", got, want)
	}
	if got := Diagrams(nil); len(got) != 0 {
		t.Errorf("nil blocks: %#v", got)
	}
}

func TestAttachDiagrams(t *testing.T) {
	bs := diagramTree()
	pa, pc, pd := []byte("A"), []byte("C"), []byte("D")
	AttachDiagrams(bs, map[string][]byte{DiagramHash("a"): pa, DiagramHash("c"): pc, DiagramHash("d"): pd, "unknown": []byte("X")})
	if got := bs[0].(Diagram).PNG; !bytes.Equal(got, pa) {
		t.Errorf("top level: %q", got)
	}
	items := bs[1].(List).Items[0].Blocks
	if got := items[0].(Diagram).PNG; got != nil {
		t.Errorf("b has no picture, got %q", got)
	}
	if got := items[1].(Diagram).PNG; !bytes.Equal(got, pa) {
		t.Errorf("list, same hash twice: %q", got)
	}
	if got := bs[2].(Quote).Blocks[0].(Quote).Blocks[0].(Diagram).PNG; !bytes.Equal(got, pc) {
		t.Errorf("nested quote: %q", got)
	}
	if got := bs[3].(Table).Rows[0][0].Blocks[0].(Diagram).PNG; !bytes.Equal(got, pd) {
		t.Errorf("cell: %q", got)
	}
}

func TestDiagramSize(t *testing.T) {
	for _, tc := range []struct {
		name       string
		pxW, pxH   int
		maxW, maxH float64
		w, h       float64
	}{
		{"small kept at natural size", 400, 200, 500, 700, 150, 75},
		{"wide clamped to width", 2000, 1000, 400, 700, 400, 200},
		{"tall clamped to height", 400, 4000, 500, 600, 60, 600},
		{"both clamp, aspect kept", 3200, 3200, 400, 300, 300, 300},
		{"never scaled up", 8, 8, 500, 700, 3, 3},
		{"zero width", 0, 100, 500, 700, 0, 0},
		{"zero height", 100, 0, 500, 700, 0, 0},
		{"negative", -5, -5, 500, 700, 0, 0},
	} {
		w, h := diagramSize(tc.pxW, tc.pxH, tc.maxW, tc.maxH)
		if diff(w, tc.w) || diff(h, tc.h) {
			t.Errorf("%s: got %v x %v, want %v x %v", tc.name, w, h, tc.w, tc.h)
		}
	}
}

func diff(a, b float64) bool { return a-b > 1e-9 || b-a > 1e-9 }

func TestFitDiagramPicture(t *testing.T) {
	maxW, maxH := DiagramBoxPx()
	if maxW < 1280 || maxW > 1300 || maxH < 1900 || maxH > 1930 {
		t.Fatalf("box = %d x %d px, want about 1286 x 1916", maxW, maxH)
	}
	// Fits: returned as it is.
	small := image.NewNRGBA(image.Rect(0, 0, 1000, 600))
	if got := FitDiagramPicture(small); got != image.Image(small) {
		t.Error("a picture that fits must be returned unchanged")
	}
	// Too big: inside the box, aspect kept, never larger than the box.
	big := image.NewNRGBA(image.Rect(0, 0, 4000, 4000))
	got := FitDiagramPicture(big).Bounds()
	if got.Dx() > maxW || got.Dy() > maxH || got.Dx() != got.Dy() {
		t.Errorf("4000x4000 -> %v", got)
	}
	tall := FitDiagramPicture(image.NewNRGBA(image.Rect(0, 0, 400, 4000))).Bounds()
	if tall.Dy() != maxH || tall.Dx() < 190 || tall.Dx() > 193 {
		t.Errorf("400x4000 -> %v, want height %d and width about 192", tall, maxH)
	}
	wide := FitDiagramPicture(image.NewNRGBA(image.Rect(0, 0, 8000, 1000))).Bounds()
	if wide.Dx() != maxW {
		t.Errorf("8000x1000 -> %v, want width %d", wide, maxW)
	}
}

// The printed size does not change by shrinking, apart from whole-pixel
// rounding: both are clamped to the same page body (the PDF's top-level box).
func TestFitDiagramPictureKeepsThePrintedSize(t *testing.T) {
	for _, sz := range [][2]int{{4000, 4000}, {400, 4000}, {4000, 300}, {3000, 2500}, {2000, 2000}} {
		orig := image.NewNRGBA(image.Rect(0, 0, sz[0], sz[1]))
		b := FitDiagramPicture(orig).Bounds()
		const bodyW, bodyH = (dxPageWidthMM - 2*pageMarginMM) * mmToPt, dxPageHeightMM*mmToPt - 2*pageMarginMM*mmToPt - diagramMarginTop - diagramMarginBottom
		w1, h1 := diagramSize(sz[0], sz[1], bodyW, bodyH)
		w2, h2 := diagramSize(b.Dx(), b.Dy(), bodyW, bodyH)
		if abs(w1-w2) > 0.5 || abs(h1-h2) > 0.5 { // whole pixels: a fraction of a point
			t.Errorf("%v: printed %.2f x %.2f, shrunk %.2f x %.2f", sz, w1, h1, w2, h2)
		}
	}
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func TestFitDiagramPictureKeepsTransparency(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 4000, 4000))
	for y := 2000; y < 4000; y++ {
		for x := 2000; x < 4000; x++ {
			img.SetNRGBA(x, y, color.NRGBA{A: 255})
		}
	}
	got := FitDiagramPicture(img)
	if _, _, _, a := got.At(2, 2).RGBA(); a != 0 {
		t.Errorf("a transparent corner has alpha %d", a)
	}
	b := got.Bounds()
	if _, _, _, a := got.At(b.Dx()-3, b.Dy()-3).RGBA(); a != 0xffff {
		t.Errorf("an opaque corner has alpha %d", a)
	}
}

// The PDF body is drawn as it is built: a diagram's decoded picture is on the
// page before the next is decoded, at the top level, in a list item and in a
// nested quote. Building the whole body first held every picture at once (about
// 16 MB each for a full page) until the last was drawn.
func TestPDFHoldsOneDiagramPictureAtATime(t *testing.T) {
	pic := diagramPNG(400, 300)
	var top, item, quote []Block
	for i := 0; i < 4; i++ {
		top = append(top, Diagram{Source: "top " + string(rune('a'+i)), PNG: pic})
		item = append(item, Diagram{Source: "item " + string(rune('a'+i)), PNG: pic})
		quote = append(quote, Diagram{Source: "quote " + string(rune('a'+i)), PNG: pic})
	}
	d := &ExportDoc{Blocks: append(top,
		List{Items: []ListItem{{Blocks: append([]Block{Paragraph{Inlines: []Inline{Text{Text: "item"}}}}, item...)}}},
		Quote{Blocks: []Block{Quote{Blocks: quote}}},
	)}
	r := buildWith(t, "", d)
	if r.maxPictures != 1 {
		t.Errorf("pictures held at once = %d, want 1", r.maxPictures)
	}
	if len(r.c.Errors) > 0 {
		t.Errorf("%d layout errors, first: %v", len(r.c.Errors), r.c.Errors[0])
	}
}

// diagramPlacement is the k-th placement of a diagram: at the top level, in a
// list item, in a quote and in a quote inside a quote, round and round.
func diagramPlacement(k int, source string, pic []byte) Block {
	d := Diagram{Source: source, PNG: pic}
	switch k % 4 {
	case 1:
		return List{Items: []ListItem{{Blocks: []Block{Paragraph{Inlines: []Inline{Text{Text: "item"}}}, d}}}}
	case 2:
		return Quote{Blocks: []Block{d}}
	case 3:
		return Quote{Blocks: []Block{Quote{Blocks: []Block{d}}}}
	}
	return d
}

// A diagram that occurs more than once has its picture made once: every repeat,
// at any depth, draws the one already made.
func TestPDFMakesARepeatedDiagramPictureOnce(t *testing.T) {
	pic := diagramPNG(400, 300)
	var bs []Block
	for k := 0; k < 12; k++ {
		bs = append(bs, diagramPlacement(k, "same", pic))
	}
	r := buildWith(t, "", &ExportDoc{Blocks: bs})
	if r.made != 1 {
		t.Errorf("pictures made for one diagram repeated 12 times = %d, want 1", r.made)
	}
	if len(r.c.Errors) > 0 {
		t.Errorf("%d layout errors, first: %v", len(r.c.Errors), r.c.Errors[0])
	}
}

// Drawing a repeat from the picture of an earlier placement gives the layout
// that a picture of its own does, whatever size, margins and alignment that
// placement gave it: a picture wider than a quote, placed at the top level, in a
// list item and in quotes, with page breaks. The position after each prefix of
// the document is compared, since the creator has no way to read the pages
// without a licence.
func TestPDFRepeatedDiagramLayoutMatchesOwnPictures(t *testing.T) {
	pic := diagramPNG(1250, 300)
	const n = 8
	type pos struct {
		page   int
		x, y   float64
		errors int
	}
	at := func(k int, distinct bool) pos {
		var bs []Block
		for i := 0; i < k; i++ {
			src := "same"
			if distinct {
				src = "own " + string(rune('a'+i))
			}
			bs = append(bs, diagramPlacement(i, src, pic), Paragraph{Inlines: []Inline{Text{Text: "after"}}})
		}
		r := buildWith(t, "", &ExportDoc{Blocks: bs})
		ctx := r.c.Context()
		return pos{ctx.Page, ctx.X, ctx.Y, len(r.c.Errors)}
	}
	pages := map[int]bool{}
	for k := 2; k <= n; k += 2 {
		same, own := at(k, false), at(k, true)
		pages[same.page] = true
		if same.page != own.page || abs(same.x-own.x) > 0.001 || abs(same.y-own.y) > 0.001 || same.errors != own.errors {
			t.Errorf("%d placements: repeated one picture ends at %+v, own pictures at %+v", k, same, own)
		}
	}
	if len(pages) < 2 {
		t.Errorf("the document never changed page (%v): the trap needs a page break", pages)
	}
}

// The pictures held for later repeats never exceed the cache budget, a picture
// that does not fit is made again at its next use, and none is held after its
// last use or when each diagram is used once.
func TestPDFDiagramPictureCacheIsBounded(t *testing.T) {
	pic := diagramPNG(400, 300)
	px := 400 * 300
	old := pdfDiagramCacheBudgetPx
	pdfDiagramCacheBudgetPx = 2*px + px/2
	t.Cleanup(func() { pdfDiagramCacheBudgetPx = old })

	var bs []Block
	for _, src := range []string{"a", "b", "c", "a", "b", "c"} {
		bs = append(bs, Diagram{Source: src, PNG: pic})
	}
	r := buildWith(t, "", &ExportDoc{Blocks: bs})
	if r.made != 4 { // a and b held for their repeat, c does not fit: made twice
		t.Errorf("pictures made = %d, want 4", r.made)
	}
	if r.maxCachedPx > pdfDiagramCacheBudgetPx || r.maxCachedPx != 2*px {
		t.Errorf("most pixels held = %d, budget %d, want %d", r.maxCachedPx, pdfDiagramCacheBudgetPx, 2*px)
	}
	if r.cachedPx != 0 || len(r.cache) != 0 {
		t.Errorf("after the last use %d pixels in %d pictures are still held", r.cachedPx, len(r.cache))
	}

	bs = nil
	for _, src := range []string{"a", "b", "c", "d"} {
		bs = append(bs, Diagram{Source: src, PNG: pic})
	}
	r = buildWith(t, "", &ExportDoc{Blocks: bs})
	if r.maxCachedPx != 0 || r.made != 4 {
		t.Errorf("diagrams used once: held at most %d pixels, made %d, want 0 and 4", r.maxCachedPx, r.made)
	}
}

// A render makes pictures up to a budget of pixels; an occurrence past it prints
// the placeholder, and the report counts the distinct diagrams that had a picture
// but printed one. A repeat of a picture already made makes nothing, so the
// budget never refuses it.
func TestPDFDiagramPictureBudget(t *testing.T) {
	pic := diagramPNG(400, 300)
	px := 400 * 300
	old := pdfDiagramMadeBudgetPx
	pdfDiagramMadeBudgetPx = 2*px + px/2
	t.Cleanup(func() { pdfDiagramMadeBudgetPx = old })

	var bs []Block
	for _, src := range []string{"a", "a", "b", "c", "a", "c", "d"} {
		bs = append(bs, Diagram{Source: src, PNG: pic})
	}
	// A diagram with no picture is not counted, whatever the budget.
	bs = append(bs, Diagram{Source: "none"}, Diagram{Source: "broken", PNG: []byte("not a png")})
	r := buildWith(t, "", &ExportDoc{Blocks: bs})
	if r.made != 2 { // a (kept for its repeats) and b; c and d go past the budget
		t.Errorf("pictures made = %d, want 2", r.made)
	}
	rep := r.report()
	if rep.DiagramsNotDrawn != 3 { // c, d and the unreadable picture
		t.Errorf("DiagramsNotDrawn = %d, want 3 (c, d, broken)", rep.DiagramsNotDrawn)
	}
	for _, src := range []string{"a", "b", "none"} {
		if r.notDrawn[DiagramHash(src)] {
			t.Errorf("diagram %q is counted as not drawn", src)
		}
	}
	if len(r.c.Errors) > 0 {
		t.Errorf("%d layout errors, first: %v", len(r.c.Errors), r.c.Errors[0])
	}
}

// A picture that is not held for its repeats is made again at the next one, and
// that counts against the budget like any other: it can be refused too.
func TestPDFRemadeDiagramPictureSpendsBudget(t *testing.T) {
	pic := diagramPNG(400, 300)
	px := 400 * 300
	oldMade, oldCache := pdfDiagramMadeBudgetPx, pdfDiagramCacheBudgetPx
	pdfDiagramCacheBudgetPx = px + px/2  // room for one picture
	pdfDiagramMadeBudgetPx = 3*px + px/2 // and three made in all
	t.Cleanup(func() { pdfDiagramMadeBudgetPx, pdfDiagramCacheBudgetPx = oldMade, oldCache })

	var bs []Block
	for _, src := range []string{"a", "b", "a", "b", "a", "b"} {
		bs = append(bs, Diagram{Source: src, PNG: pic})
	}
	r := buildWith(t, "", &ExportDoc{Blocks: bs})
	// a is held for its repeats; b is not (the cache is full), so it is made again
	// at its second occurrence, and refused at its third.
	if r.made != 3 {
		t.Errorf("pictures made = %d, want 3 (a, b, b again)", r.made)
	}
	if rep := r.report(); rep.DiagramsNotDrawn != 1 || !r.notDrawn[DiagramHash("b")] || r.notDrawn[DiagramHash("a")] {
		t.Errorf("DiagramsNotDrawn = %d (b: %v, a: %v), want only b", rep.DiagramsNotDrawn, r.notDrawn[DiagramHash("b")], r.notDrawn[DiagramHash("a")])
	}
}

// The default budgets are twenty and four pictures that fill a page, in pixels.
func TestPDFDiagramPictureBudgetDefault(t *testing.T) {
	w, h := DiagramBoxPx()
	if want := 20 * w * h; pdfDiagramMadeBudgetPx != want {
		t.Errorf("made budget = %d px, want %d", pdfDiagramMadeBudgetPx, want)
	}
	if want := 4 * w * h; pdfDiagramCacheBudgetPx != want {
		t.Errorf("cache budget = %d px, want %d", pdfDiagramCacheBudgetPx, want)
	}
}
