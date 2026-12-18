package api

// Postgres-gated tests for GET /documents/:docId/export/diagrams and the
// multipart variant of POST /documents/:docId/export. Run:
//
//	ISMS_TEST_DATABASE_URL=... go test ./internal/isms/api/ -run 'TestExportDiagram'

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"isms.sh/internal/isms/export"
)

const (
	srcOne = "graph TD\n  A-->B"
	srcTwo = "graph LR\n  C-->D"
)

// diagramDoc holds two diagrams: one at the top level, one in a list item.
const diagramDoc = "# Diagrams\n\n```mermaid\n" + srcOne + "\n```\n\n- item\n\n  ```mermaid\n  graph LR\n    C-->D\n  ```\n"

// exPart is one part of a multipart export request.
type exPart struct {
	field, filename string
	data            []byte
}

func goodPart(src string, data []byte) exPart {
	return exPart{field: "diagram", filename: export.DiagramHash(src), data: data}
}

func diagTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// headerOnlyPNG is a PNG whose header says w x h and that has no pixel data.
func headerOnlyPNG(w, h uint32) []byte {
	chunk := func(typ string, data []byte) []byte {
		var b bytes.Buffer
		_ = binary.Write(&b, binary.BigEndian, uint32(len(data)))
		b.WriteString(typ)
		b.Write(data)
		_ = binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE(append([]byte(typ), data...)))
		return b.Bytes()
	}
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8], ihdr[9] = 8, 2 // 8 bits, truecolour
	out := []byte("\x89PNG\r\n\x1a\n")
	out = append(out, chunk("IHDR", ihdr)...)
	return append(out, chunk("IEND", nil)...)
}

func exMultipartBody(t *testing.T, parts []exPart) (string, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, p := range parts {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, p.field, p.filename))
		h.Set("Content-Type", "application/octet-stream")
		w, err := mw.CreatePart(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(p.data)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return mw.FormDataContentType(), &buf
}

// post runs the export handler as a POST with the given content type and body.
func (f *exFx) post(docID, query, role, ctype string, body *bytes.Buffer) *httptest.ResponseRecorder {
	f.t.Helper()
	c, rec := reviewCtxForPath(f.o.id, http.MethodPost, "/api/v1/documents/"+docID+"/export"+query, "", role, f.admin)
	c.Request().Body = nopCloser{body}
	c.Request().Header.Set("Content-Type", ctype)
	f.withCtx(c)
	c.SetParamNames("docId")
	c.SetParamValues(docID)
	if err := f.s.handleExportDocument(c); err != nil {
		f.s.echo.HTTPErrorHandler(err, c)
	}
	return rec
}

type nopCloser struct{ *bytes.Buffer }

func (nopCloser) Close() error { return nil }

func (f *exFx) postParts(query string, parts ...exPart) *httptest.ResponseRecorder {
	f.t.Helper()
	ct, body := exMultipartBody(f.t, parts)
	return f.post(f.docID, query, "reader", ct, body)
}

func (f *exFx) diagrams(docID, query, role string) *httptest.ResponseRecorder {
	f.t.Helper()
	c, rec := reviewCtxForPath(f.o.id, http.MethodGet, "/api/v1/documents/"+docID+"/export/diagrams"+query, "", role, f.admin)
	c.SetParamNames("docId")
	c.SetParamValues(docID)
	if err := f.s.handleExportDiagrams(c); err != nil {
		f.s.echo.HTTPErrorHandler(err, c)
	}
	return rec
}

type diagramList struct {
	Diagrams []struct {
		Hash   string `json:"hash"`
		Source string `json:"source"`
	} `json:"diagrams"`
}

func TestExportDiagramsList(t *testing.T) {
	f := newExFx(t, "exdl")
	f.save("# Old\n\n```mermaid\nold source\n```\n")
	f.approve()
	versions, err := f.s.db.ListVersions(context.Background(), f.o.id, f.docID)
	if err != nil || len(versions) == 0 {
		t.Fatalf("versions: %v %v", versions, err)
	}
	oldID := versions[0].ID
	f.save(diagramDoc)

	rec := f.diagrams(f.docID, "", "reader")
	if rec.Code != http.StatusOK {
		t.Fatalf("diagrams: %d %s", rec.Code, rec.Body)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q", cc)
	}
	var got diagramList
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Diagrams) != 2 || got.Diagrams[0].Source != srcOne || got.Diagrams[1].Source != srcTwo {
		t.Fatalf("diagrams = %+v", got)
	}
	for _, d := range got.Diagrams {
		if d.Hash != export.DiagramHash(d.Source) {
			t.Errorf("hash of %q = %s", d.Source, d.Hash)
		}
	}

	rec = f.diagrams(f.docID, fmt.Sprintf("?version_id=%d", oldID), "reader")
	got = diagramList{}
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if rec.Code != http.StatusOK || len(got.Diagrams) != 1 || got.Diagrams[0].Source != "old source" {
		t.Errorf("old version: %d %s", rec.Code, rec.Body)
	}

	// Same refusals as the export.
	if rec := f.diagrams(f.docID, "?version_id=999999", "reader"); rec.Code != http.StatusNotFound || exCode(rec) != CodeExportVersionNotFound {
		t.Errorf("unknown version: %d %s", rec.Code, rec.Body)
	}
	if rec := f.diagrams(f.docID, "?version=1&version_id=1", "reader"); rec.Code != http.StatusBadRequest || exCode(rec) != CodeExportVersionAmbiguous {
		t.Errorf("ambiguous: %d %s", rec.Code, rec.Body)
	}
	if rec := f.diagrams("no-such-doc", "", "reader"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown document: %d %s", rec.Code, rec.Body)
	}

	// No licensed format, no activity, no credit.
	caps := f.caps
	f.caps.PDF, f.caps.DOCX = "", ""
	f.s.exportLimit = limiterAt(newFakeClock(), 2, 0) // 1 at once
	if rec := f.diagrams(f.docID, "", "reader"); rec.Code != http.StatusOK {
		t.Errorf("unlicensed server: %d %s", rec.Code, rec.Body)
	}
	if n := len(f.activity()); n != 0 {
		t.Errorf("activity rows = %d, want 0", n)
	}
	if len(f.docs) != 0 {
		t.Error("the renderer ran")
	}
	f.caps = caps
	if rec := f.get(f.docID, "?format=pdf", "reader"); rec.Code != http.StatusOK {
		t.Errorf("the credit was spent: %d %s", rec.Code, rec.Body)
	}
}

// diagTest16 is a small 16-bit-per-channel PNG: "rgba", "nrgba" or "gray".
func diagTest16(t *testing.T, w, h int, kind string) []byte {
	t.Helper()
	var img image.Image
	r := image.Rect(0, 0, w, h)
	switch kind {
	case "gray":
		img = image.NewGray16(r)
	case "nrgba":
		img = image.NewNRGBA64(r)
	default:
		img = image.NewRGBA64(r)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func diagTestEncode(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// What a browser canvas makes is accepted: opaque 8-bit RGB, and 8-bit RGBA.
func TestExportPostAcceptsRGBAndRGBA(t *testing.T) {
	f := newExFx(t, "exprgb")
	f.save(diagramDoc)
	opaque := image.NewRGBA(image.Rect(0, 0, 6, 6))
	for i := range opaque.Pix {
		opaque.Pix[i] = 255
	}
	cases := map[string][]byte{"opaque RGB": diagTestEncode(t, opaque), "RGBA": diagTestEncode(t, image.NewNRGBA(image.Rect(0, 0, 6, 6)))}
	for name, data := range cases {
		if rec := f.postParts("?format=pdf", goodPart(srcOne, data)); rec.Code != http.StatusOK {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}

// A client that has gone is not an internal error: no 500, and nothing for the
// error handler to log as one.
func TestExportStopped(t *testing.T) {
	for _, err := range []error{context.Canceled, fmt.Errorf("wrapped: %w", context.DeadlineExceeded)} {
		he, ok := exportStopped(err).(*echo.HTTPError)
		if !ok || he.Code != statusClientClosed {
			t.Errorf("%v -> %v", err, exportStopped(err))
		}
	}
	other := diagramInvalid()
	if exportStopped(other) != other {
		t.Error("another error must pass through")
	}
}

func TestExportDiagramsNone(t *testing.T) {
	f := newExFx(t, "exdn")
	f.save("# No diagrams\n\n```go\nx\n```\n")
	rec := f.diagrams(f.docID, "", "reader")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"diagrams":[]}` {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func TestExportPostAttachesPictures(t *testing.T) {
	f := newExFx(t, "expa")
	f.save(diagramDoc)
	junk := append(diagTestPNG(t, 20, 10), []byte("JUNK-AFTER-IEND")...)

	rec := f.postParts("?format=pdf", goodPart(srcOne, junk), goodPart(srcTwo, diagTestPNG(t, 8, 8)))
	if rec.Code != http.StatusOK {
		t.Fatalf("post: %d %s", rec.Code, rec.Body)
	}
	ds := diagramBlocks(f.last().Blocks)
	if len(ds) != 2 || ds[0].PNG == nil || ds[1].PNG == nil {
		t.Fatalf("diagrams = %+v", ds)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(ds[0].PNG))
	if err != nil || cfg.Width != 20 || cfg.Height != 10 {
		t.Errorf("first picture: %+v %v", cfg, err)
	}
	if bytes.Equal(ds[0].PNG, junk) || bytes.Contains(ds[0].PNG, []byte("JUNK-AFTER-IEND")) {
		t.Error("the picture was not re-encoded")
	}

	// One hash leaves the other without a picture; an unknown hash is ignored.
	rec = f.postParts("?format=pdf", goodPart(srcTwo, diagTestPNG(t, 8, 8)),
		exPart{field: "diagram", filename: strings.Repeat("0", 64), data: diagTestPNG(t, 4, 4)})
	if rec.Code != http.StatusOK {
		t.Fatalf("one hash: %d %s", rec.Code, rec.Body)
	}
	ds = diagramBlocks(f.last().Blocks)
	if ds[0].PNG != nil || ds[1].PNG == nil {
		t.Errorf("one hash: %v %v", ds[0].PNG != nil, ds[1].PNG != nil)
	}

	// The first of two parts with one hash wins.
	first, second := diagTestPNG(t, 5, 5), diagTestPNG(t, 6, 6)
	f.postParts("?format=pdf", goodPart(srcOne, first), goodPart(srcOne, second))
	cfg, _ = png.DecodeConfig(bytes.NewReader(diagramBlocks(f.last().Blocks)[0].PNG))
	if cfg.Width != 5 {
		t.Errorf("duplicate hash: width %d, want 5", cfg.Width)
	}

	// The largest accepted picture is 4000 px a side.
	if rec := f.postParts("?format=pdf", goodPart(srcOne, diagTestPNG(t, 4000, 1))); rec.Code != http.StatusOK {
		t.Errorf("4000 px wide: %d %s", rec.Code, rec.Body)
	}

	// Zero parts is a plain export.
	rec = f.postParts("?format=pdf")
	if rec.Code != http.StatusOK {
		t.Fatalf("zero parts: %d %s", rec.Code, rec.Body)
	}
	for _, d := range diagramBlocks(f.last().Blocks) {
		if d.PNG != nil {
			t.Error("zero parts attached a picture")
		}
	}
}

func diagramBlocks(bs []export.Block) []export.Diagram {
	var out []export.Diagram
	for _, b := range bs {
		switch b := b.(type) {
		case export.Diagram:
			out = append(out, b)
		case export.List:
			for _, it := range b.Items {
				out = append(out, diagramBlocks(it.Blocks)...)
			}
		case export.Quote:
			out = append(out, diagramBlocks(b.Blocks)...)
		}
	}
	return out
}

func TestExportPostRefusals(t *testing.T) {
	f := newExFx(t, "exprf")
	f.save(diagramDoc)
	f.s.exportLimit = limiterAt(newFakeClock(), 4, 0) // 2 at once

	var jpg bytes.Buffer
	_ = jpeg.Encode(&jpg, image.NewRGBA(image.Rect(0, 0, 4, 4)), nil)
	// Valid pictures padded with trailing bytes, so only the size checks can
	// refuse them.
	pad := func(n int) []byte { return append(diagTestPNG(t, 4, 4), bytes.Repeat([]byte{1}, n)...) }
	big := pad(2 << 20)
	chunk := pad(1900 << 10)
	var many []exPart
	for i := 0; i < 51; i++ {
		many = append(many, exPart{field: "diagram", filename: fmt.Sprintf("%064x", i), data: diagTestPNG(t, 2, 2)})
	}
	var five []exPart
	for i := 0; i < 5; i++ {
		five = append(five, exPart{field: "diagram", filename: fmt.Sprintf("%064x", i), data: chunk})
	}
	ok := diagTestPNG(t, 4, 4)
	h := export.DiagramHash(srcOne)
	cases := []struct {
		name  string
		parts []exPart
	}{
		{"wrong field", []exPart{{field: "file", filename: h, data: ok}}},
		{"filename not a hash", []exPart{{field: "diagram", filename: "not-a-hash", data: ok}}},
		{"uppercase hex", []exPart{{field: "diagram", filename: strings.ToUpper(h), data: ok}}},
		{"63 characters", []exPart{{field: "diagram", filename: h[:63], data: ok}}},
		{"jpeg", []exPart{goodPart(srcOne, jpg.Bytes())}},
		{"not an image", []exPart{goodPart(srcOne, []byte("nope"))}},
		{"4001 px wide, full picture", []exPart{goodPart(srcOne, diagTestPNG(t, 4001, 1))}},
		{"4001 px high, full picture", []exPart{goodPart(srcOne, diagTestPNG(t, 1, 4001))}},
		{"paletted", []exPart{goodPart(srcOne, diagTestEncode(t, image.NewPaletted(image.Rect(0, 0, 4, 4), color.Palette{color.Black, color.White})))}},
		{"8-bit gray", []exPart{goodPart(srcOne, diagTestEncode(t, image.NewGray(image.Rect(0, 0, 4, 4))))}},
		{"16-bit RGBA", []exPart{goodPart(srcOne, diagTest16(t, 4, 4, "rgba"))}},
		{"16-bit gray", []exPart{goodPart(srcOne, diagTest16(t, 4, 4, "gray"))}},
		{"16-bit under an unknown hash", []exPart{{field: "diagram", filename: strings.Repeat("0", 64), data: diagTest16(t, 4, 4, "nrgba")}}},
		{"4001 px wide", []exPart{goodPart(srcOne, headerOnlyPNG(4001, 10))}},
		{"4001 px high", []exPart{goodPart(srcOne, headerOnlyPNG(10, 4001))}},
		{"zero width", []exPart{goodPart(srcOne, headerOnlyPNG(0, 10))}},
		{"51 parts", many},
		{"part over 2 MiB", []exPart{goodPart(srcOne, big)}},
		{"over 8 MiB in all", five},
	}
	for _, tc := range cases {
		rec := f.postParts("?format=pdf", tc.parts...)
		if rec.Code != http.StatusBadRequest || exCode(rec) != CodeExportDiagramInvalid {
			t.Errorf("%s: %d %s", tc.name, rec.Code, rec.Body)
		}
	}
	rec := f.post(f.docID, "?format=pdf", "reader", "application/json", bytes.NewBufferString("{}"))
	if rec.Code != http.StatusBadRequest || exCode(rec) != CodeExportDiagramInvalid {
		t.Errorf("not multipart: %d %s", rec.Code, rec.Body)
	}
	if len(f.docs) != 0 {
		t.Error("the renderer ran for a refused POST")
	}
	if n := len(f.activity()); n != 0 {
		t.Errorf("activity rows = %d, want 0", n)
	}
	// No refusal spent a credit: both are still there.
	for i := 0; i < 2; i++ {
		if rec := f.get(f.docID, "?format=pdf", "reader"); rec.Code != http.StatusOK {
			t.Fatalf("export %d: %d %s", i+1, rec.Code, rec.Body)
		}
	}
}

// A picture bigger than any diagram prints at is scaled down to the page body
// before it is embedded, and keeps its transparency.
func TestExportPostShrinksBigPictures(t *testing.T) {
	f := newExFx(t, "exps")
	f.save(diagramDoc)
	big := image.NewNRGBA(image.Rect(0, 0, 4000, 4000))
	var buf bytes.Buffer
	if err := png.Encode(&buf, big); err != nil {
		t.Fatal(err)
	}
	if rec := f.postParts("?format=pdf", goodPart(srcOne, buf.Bytes())); rec.Code != http.StatusOK {
		t.Fatalf("post: %d %s", rec.Code, rec.Body)
	}
	got := diagramBlocks(f.last().Blocks)[0].PNG
	img, err := png.Decode(bytes.NewReader(got))
	if err != nil {
		t.Fatal(err)
	}
	maxW, maxH := export.DiagramBoxPx()
	if b := img.Bounds(); b.Dx() > maxW || b.Dy() > maxH || b.Dx() < 1000 {
		t.Errorf("stored picture is %v, want inside %d x %d and not tiny", b, maxW, maxH)
	}
	if _, _, _, a := img.At(1, 1).RGBA(); a != 0 {
		t.Errorf("transparency lost: alpha %d", a)
	}
}

func TestExportPostSpendsOneCredit(t *testing.T) {
	f := newExFx(t, "expc")
	f.save(diagramDoc)
	f.s.exportLimit = limiterAt(newFakeClock(), 4, 0) // 2 at once

	rec := f.postParts("?format=pdf", goodPart(srcOne, diagTestPNG(t, 4, 4)), goodPart(srcTwo, diagTestPNG(t, 4, 4)))
	if rec.Code != http.StatusOK {
		t.Fatalf("post: %d %s", rec.Code, rec.Body)
	}
	if n := len(f.activity()); n != 1 {
		t.Errorf("activity rows = %d, want 1", n)
	}
	if rec := f.get(f.docID, "?format=pdf", "reader"); rec.Code != http.StatusOK {
		t.Fatalf("second export: %d %s", rec.Code, rec.Body)
	}
	if rec := f.get(f.docID, "?format=pdf", "reader"); rec.Code != http.StatusTooManyRequests {
		t.Errorf("third export: %d, want 429 (the POST must cost one credit)", rec.Code)
	}
}

// Only the first picture of each diagram the document holds is decoded: a part
// for another hash, or a second part for a hash, only has its header checked.
// A header-only PNG passes that check and fails any decode.
func TestExportPostDecodesOnlyWhatIsUsed(t *testing.T) {
	f := newExFx(t, "expd")
	f.save(diagramDoc)
	f.s.exportLimit = limiterAt(newFakeClock(), 4, 0) // 2 at once
	corrupt := headerOnlyPNG(10, 10)
	good := diagTestPNG(t, 6, 6)

	if rec := f.postParts("?format=pdf", exPart{field: "diagram", filename: strings.Repeat("0", 64), data: corrupt}, goodPart(srcOne, good)); rec.Code != http.StatusOK {
		t.Errorf("corrupt picture under an unknown hash: %d %s", rec.Code, rec.Body)
	}
	if rec := f.postParts("?format=pdf", goodPart(srcOne, good), goodPart(srcOne, corrupt)); rec.Code != http.StatusOK {
		t.Errorf("corrupt second picture for a hash: %d %s", rec.Code, rec.Body)
	}
	if cfg, _ := png.DecodeConfig(bytes.NewReader(diagramBlocks(f.last().Blocks)[0].PNG)); cfg.Width != 6 {
		t.Errorf("the first picture must win, width = %d", cfg.Width)
	}
	// The same corrupt data under a hash the document holds is refused after
	// the credit was taken, and the credit stays spent: decoding had started, and
	// a picture that fails only at its end must not make the decoding free.
	f.docs = nil
	f.s.exportLimit = limiterAt(newFakeClock(), 4, 0) // 2 at once
	rec := f.postParts("?format=pdf", goodPart(srcTwo, corrupt))
	if rec.Code != http.StatusBadRequest || exCode(rec) != CodeExportDiagramInvalid {
		t.Errorf("corrupt picture under a known hash: %d %s", rec.Code, rec.Body)
	}
	if len(f.docs) != 0 || len(f.activity()) != 2 /* the two successful POSTs */ {
		t.Errorf("the refusal rendered or logged: docs %d, activity %d", len(f.docs), len(f.activity()))
	}
	if rec := f.get(f.docID, "?format=pdf", "reader"); rec.Code != http.StatusOK {
		t.Fatalf("export after the refusal: %d %s", rec.Code, rec.Body)
	}
	if rec := f.get(f.docID, "?format=pdf", "reader"); rec.Code != http.StatusTooManyRequests {
		t.Errorf("second export after the refusal: %d, want 429 (the refused decode must cost its credit)", rec.Code)
	}
}

// Every picture waits for a slot of diagramDecodeSlots: with all slots taken
// nothing is decoded, a client that gives up while waiting leaves without
// decoding, and a freed slot lets the next one through.
func TestDecodeDiagramPicturesWaitsForASlot(t *testing.T) {
	h := export.DiagramHash(srcOne)
	wanted := map[string]bool{h: true}
	fillDecodeSlots(t)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	// Corrupt data: were it decoded, the error would be diagram-invalid.
	if _, err := decodeDiagramPictures(ctx, []diagramPart{{h, headerOnlyPNG(4, 4)}}, wanted); err != context.DeadlineExceeded {
		t.Errorf("all slots taken: err = %v, want context.DeadlineExceeded", err)
	}
	good := diagTestPNG(t, 4, 4)
	done := make(chan error, 1)
	go func() {
		_, err := decodeDiagramPictures(context.Background(), []diagramPart{{h, good}}, wanted)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("decoded without a slot: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	<-diagramDecodeSlots
	if err := <-done; err != nil {
		t.Errorf("after a slot was freed: %v", err)
	}
}

// fillDecodeSlots takes every slot of diagramDecodeSlots until the test ends,
// so no picture can be decoded meanwhile; the cleanup frees what is still held,
// also when the test fails half-way.
func fillDecodeSlots(t *testing.T) {
	t.Helper()
	for i := 0; i < cap(diagramDecodeSlots); i++ {
		diagramDecodeSlots <- struct{}{}
	}
	t.Cleanup(func() {
		for len(diagramDecodeSlots) > 0 {
			<-diagramDecodeSlots
		}
	})
}

// A POST whose client leaves while its pictures wait for a slot gets 499 and
// its credit back: nothing was decoded. A picture that fails to decode keeps the
// credit spent (TestExportPostDecodesOnlyWhatIsUsed).
func TestExportPostGoneWhileWaitingGetsItsCreditBack(t *testing.T) {
	f := newExFx(t, "expw")
	f.save(diagramDoc)
	f.s.exportLimit = limiterAt(newFakeClock(), 4, 0) // 2 at once
	fillDecodeSlots(t)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	f.ctx = ctx
	if rec := f.postParts("?format=pdf", goodPart(srcOne, diagTestPNG(t, 4, 4))); rec.Code != statusClientClosed {
		t.Errorf("gone while waiting: %d %s", rec.Code, rec.Body)
	}
	f.ctx = nil
	if len(f.docs) != 0 || len(f.activity()) != 0 {
		t.Errorf("rendered or logged: docs %d, activity %d", len(f.docs), len(f.activity()))
	}
	for i := 0; i < 2; i++ {
		if rec := f.get(f.docID, "?format=pdf", "reader"); rec.Code != http.StatusOK {
			t.Fatalf("export %d after the cancelled POST: %d %s", i+1, rec.Code, rec.Body)
		}
	}
}

// A POST whose client leaves while a picture is decoded, and whose picture then
// fails to decode, keeps its credit spent: decoding had started. Otherwise a
// client could keep the decode slots busy with pictures that fail at their end
// and never be charged.
func TestExportPostGoneDuringAFailingDecodeKeepsTheCredit(t *testing.T) {
	f := newExFx(t, "expf")
	f.save(diagramDoc)
	f.s.exportLimit = limiterAt(newFakeClock(), 4, 0) // 2 at once
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	decoded := 0
	defer func(orig func(io.Reader) (image.Image, error)) { decodeDiagramPNG = orig }(decodeDiagramPNG)
	decodeDiagramPNG = func(r io.Reader) (image.Image, error) {
		decoded++
		cancel() // the client leaves while the picture is decoded
		return png.Decode(r)
	}
	f.ctx = ctx
	rec := f.postParts("?format=pdf", goodPart(srcOne, headerOnlyPNG(10, 10)))
	f.ctx = nil
	if decoded != 1 {
		t.Fatalf("decodes = %d, want 1", decoded)
	}
	if rec.Code != http.StatusBadRequest || exCode(rec) != CodeExportDiagramInvalid {
		t.Errorf("gone during a failing decode: %d %s", rec.Code, rec.Body)
	}
	if len(f.docs) != 0 || len(f.activity()) != 0 {
		t.Errorf("rendered or logged: docs %d, activity %d", len(f.docs), len(f.activity()))
	}
	if rec := f.get(f.docID, "?format=pdf", "reader"); rec.Code != http.StatusOK {
		t.Fatalf("export after the cancelled POST: %d %s", rec.Code, rec.Body)
	}
	if rec := f.get(f.docID, "?format=pdf", "reader"); rec.Code != http.StatusTooManyRequests {
		t.Errorf("second export after the cancelled POST: %d, want 429 (the failed decode must cost its credit)", rec.Code)
	}
}

// X-Export-Missing-Diagrams counts the distinct diagrams the file prints as a
// placeholder: all of them for a GET, those without a usable picture for a POST
// (a picture under a hash the document no longer holds is one). None: absent.
func TestExportMissingDiagramsHeader(t *testing.T) {
	f := newExFx(t, "expm")
	f.save(diagramDoc)
	stale := exPart{field: "diagram", filename: strings.Repeat("0", 64), data: diagTestPNG(t, 4, 4)}
	cases := []struct {
		name string
		run  func() *httptest.ResponseRecorder
		want string
	}{
		{"GET", func() *httptest.ResponseRecorder { return f.get(f.docID, "?format=pdf", "reader") }, "2"},
		{"POST both", func() *httptest.ResponseRecorder {
			return f.postParts("?format=pdf", goodPart(srcOne, diagTestPNG(t, 4, 4)), goodPart(srcTwo, diagTestPNG(t, 4, 4)))
		}, ""},
		{"POST one and a stale hash", func() *httptest.ResponseRecorder {
			return f.postParts("?format=pdf", goodPart(srcOne, diagTestPNG(t, 4, 4)), stale)
		}, "1"},
		{"POST only a stale hash", func() *httptest.ResponseRecorder { return f.postParts("?format=pdf", stale) }, "2"},
	}
	for _, tc := range cases {
		rec := tc.run()
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.name, rec.Code, rec.Body)
		}
		if got := rec.Header().Get(headerExportMissingDiagrams); got != tc.want {
			t.Errorf("%s: %s = %q, want %q", tc.name, headerExportMissingDiagrams, got, tc.want)
		}
	}
	f.save("# No diagrams\n")
	if rec := f.get(f.docID, "?format=pdf", "reader"); rec.Code != http.StatusOK || rec.Header().Get(headerExportMissingDiagrams) != "" {
		t.Errorf("no diagrams: %d %q", rec.Code, rec.Header().Get(headerExportMissingDiagrams))
	}
}

// Diagrams the renderer was given a picture for and printed as the placeholder
// (past its picture budget) are counted in the header with the ones that had no
// picture to begin with.
func TestExportMissingDiagramsHeaderCountsNotDrawn(t *testing.T) {
	f := newExFx(t, "expn")
	f.save(diagramDoc)
	orig := f.s.exportRender
	var notDrawn int
	f.s.exportRender = func(format string, d *export.ExportDoc) ([]byte, export.Report, error) {
		b, rep, err := orig(format, d)
		rep.DiagramsNotDrawn = notDrawn
		return b, rep, err
	}
	both := func() *httptest.ResponseRecorder {
		return f.postParts("?format=pdf", goodPart(srcOne, diagTestPNG(t, 4, 4)), goodPart(srcTwo, diagTestPNG(t, 4, 4)))
	}
	one := func() *httptest.ResponseRecorder {
		return f.postParts("?format=pdf", goodPart(srcOne, diagTestPNG(t, 4, 4)))
	}
	cases := []struct {
		name     string
		notDrawn int
		run      func() *httptest.ResponseRecorder
		want     string
	}{
		{"both pictures, none dropped", 0, both, ""},
		{"both pictures, one dropped", 1, both, "1"},
		{"both pictures, both dropped", 2, both, "2"},
		{"one picture sent, it was dropped", 1, one, "2"},
		{"one picture sent, none dropped", 0, one, "1"},
	}
	for _, tc := range cases {
		notDrawn = tc.notDrawn
		rec := tc.run()
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.name, rec.Code, rec.Body)
		}
		if got := rec.Header().Get(headerExportMissingDiagrams); got != tc.want {
			t.Errorf("%s: %s = %q, want %q", tc.name, headerExportMissingDiagrams, got, tc.want)
		}
	}
}

// A client that has gone gets no file and no activity row. Before the render
// nothing is rendered and a GET's credit goes back; a client that leaves during
// the render keeps its credit spent (the render was done). Neither is a 500.
func TestExportClientGone(t *testing.T) {
	f := newExFx(t, "expg")
	f.save(diagramDoc)
	f.s.exportLimit = limiterAt(newFakeClock(), 4, 0) // 2 at once

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.ctx = ctx
	if rec := f.get(f.docID, "?format=pdf", "reader"); rec.Code != statusClientClosed {
		t.Errorf("gone before the render: %d %s", rec.Code, rec.Body)
	}
	if len(f.docs) != 0 {
		t.Error("rendered for a client that had gone")
	}

	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	f.ctx = ctx
	f.render = func(string, *export.ExportDoc) ([]byte, error) {
		cancel() // the client leaves while the file is rendered
		return fakeExportBytes, nil
	}
	if rec := f.get(f.docID, "?format=pdf", "reader"); rec.Code != statusClientClosed {
		t.Errorf("gone during the render: %d %s", rec.Code, rec.Body)
	}
	if len(f.docs) != 1 {
		t.Errorf("renders = %d, want 1", len(f.docs))
	}
	f.ctx, f.render = nil, nil
	if n := len(f.activity()); n != 0 {
		t.Errorf("activity rows = %d, want 0 (no file reached anyone)", n)
	}
	// Two credits: the first request gave its credit back, the second spent one.
	if rec := f.get(f.docID, "?format=pdf", "reader"); rec.Code != http.StatusOK {
		t.Fatalf("export after the cancelled ones: %d %s", rec.Code, rec.Body)
	}
	if rec := f.get(f.docID, "?format=pdf", "reader"); rec.Code != http.StatusTooManyRequests {
		t.Errorf("third export: %d, want 429 (a render for a client that left costs its credit)", rec.Code)
	}
}

// A client that has gone stops the work before a picture is decoded.
func TestDecodeDiagramPicturesStopsOnACancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h := export.DiagramHash(srcOne)
	// Corrupt data: were it decoded, the error would be diagram-invalid.
	_, err := decodeDiagramPictures(ctx, []diagramPart{{h, headerOnlyPNG(4, 4)}}, map[string]bool{h: true})
	if err != context.Canceled {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	pngs, err := decodeDiagramPictures(context.Background(), []diagramPart{{h, diagTestPNG(t, 4, 4)}}, map[string]bool{h: true})
	if err != nil || len(pngs) != 1 {
		t.Errorf("live context: %v %v", pngs, err)
	}
}

// The reader exemption and the API-key rule follow the matched route, not the
// path: the real router decides what a request is. Each case says whether the
// request reached its handler.
func TestExportPostRoleAndKeyRules(t *testing.T) {
	s := &Server{}
	e := echo.New()
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set("user_role", c.Request().Header.Get("X-Role"))
			if p := c.Request().Header.Get("X-Perms"); p != "" {
				c.Set("api_key_permissions", p)
			}
			return next(c)
		}
	})
	e.Use(s.RoleMiddleware())
	reached := false
	h := func(c echo.Context) error { reached = true; return c.NoContent(http.StatusOK) }
	e.GET("/api/v1/documents/:docId/export", h)
	e.POST("/api/v1/documents/:docId/export", h)
	e.GET("/api/v1/documents/:docId/export/diagrams", h)
	e.POST("/api/v1/documents/:docId/content", h)
	e.DELETE("/api/v1/documents/:docId", h)
	for _, tc := range []struct {
		name, method, path, role, perms string
		reached                         bool
	}{
		{"reader POST export", "POST", "/documents/x/export", "reader", "", true},
		{"reader DELETE %2Fexport", "DELETE", "/documents/x%2Fexport", "reader", "", false},
		{"reader POST export/", "POST", "/documents/x/export/", "reader", "", false},
		{"reader PUT export", "PUT", "/documents/x/export", "reader", "", false},
		{"reader POST content", "POST", "/documents/x/content", "reader", "", false},
		{"reader POST diagrams", "POST", "/documents/x/export/diagrams", "reader", "", false},
		{"read key GET export", "GET", "/documents/x/export", "contributor", "read", true},
		{"read key POST export", "POST", "/documents/x/export", "contributor", "read", true},
		{"read key POST content", "POST", "/documents/x/content", "contributor", "read", false},
		{"write key GET export", "GET", "/documents/x/export", "contributor", "write", false},
		{"write key POST export", "POST", "/documents/x/export", "contributor", "write", false},
		{"write key POST content", "POST", "/documents/x/content", "contributor", "write", true},
		{"read-write key POST export", "POST", "/documents/x/export", "reader", "read-write", true},
	} {
		reached = false
		req := httptest.NewRequest(tc.method, "/api/v1"+tc.path, nil)
		req.Header.Set("X-Role", tc.role)
		if tc.perms != "" {
			req.Header.Set("X-Perms", tc.perms)
		}
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		if reached != tc.reached {
			t.Errorf("%s: reached = %v (status %d), want %v", tc.name, reached, rec.Code, tc.reached)
		}
		if tc.name == "reader DELETE %2Fexport" && rec.Code != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", tc.name, rec.Code)
		}
		if tc.name == "write key POST export" && !strings.Contains(rec.Body.String(), "write-only API key") {
			t.Errorf("%s: body %s", tc.name, rec.Body)
		}
	}
}
