package api

// Postgres-gated tests for the server-wide limit on exports that draw diagram
// pictures. Run:
//
//	ISMS_TEST_DATABASE_URL=... go test ./internal/isms/api/ -run 'TestExportSlots'

import (
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"isms.sh/internal/isms/export"
)

// blockingRender is a renderer stub that counts its calls. When gate is set,
// the first call is held until the channel is closed.
type blockingRender struct {
	mu      sync.Mutex
	calls   int
	entered chan struct{}
	gate    chan struct{}
	err     error
}

func (b *blockingRender) render(format string, d *export.ExportDoc) ([]byte, export.Report, error) {
	b.mu.Lock()
	b.calls++
	first := b.calls == 1
	b.mu.Unlock()
	if first && b.entered != nil {
		b.entered <- struct{}{}
	}
	if first && b.gate != nil {
		<-b.gate
	}
	return fakeExportBytes, export.Report{}, b.err
}

func (b *blockingRender) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

func slotsFx(t *testing.T, tag string, n int) *exFx {
	t.Helper()
	f := newExFx(t, tag)
	f.save(diagramDoc)
	f.s.diagramRenders = make(chan struct{}, n)
	return f
}

func pictureParts(t *testing.T) []exPart {
	return []exPart{goodPart(srcOne, diagTestPNG(t, 4, 4))}
}

// waitEntered waits until the first render is inside the renderer.
func (b *blockingRender) waitEntered(t *testing.T) {
	t.Helper()
	select {
	case <-b.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the first render never started")
	}
}

// A render that draws pictures holds the only slot: the next one is refused at
// once without spending a credit or decoding, while exports that draw no
// picture go on.
func TestExportSlotsBusyRefusalTakesNothing(t *testing.T) {
	f := slotsFx(t, "exsl1", 1)
	// Credit for exactly four at once (8 an hour): the held POST, the GET, the unmatched POST and
	// the POST after the wait. A busy refusal that took one would starve the last.
	f.s.exportLimit = limiterAt(newFakeClock(), 8, 0) // 4 at once
	br := &blockingRender{entered: make(chan struct{}, 1), gate: make(chan struct{})}
	f.s.exportRender = br.render
	var decoded atomic.Int32
	defer func(orig func(io.Reader) (image.Image, error)) { decodeDiagramPNG = orig }(decodeDiagramPNG)
	decodeDiagramPNG = func(r io.Reader) (image.Image, error) {
		decoded.Add(1)
		return png.Decode(r)
	}

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.postParts("?format=pdf", pictureParts(t)...) }()
	br.waitEntered(t)
	if decoded.Load() != 1 {
		t.Fatalf("decodes of the held export = %d, want 1", decoded.Load())
	}

	rec := f.postParts("?format=pdf", pictureParts(t)...)
	if rec.Code != http.StatusServiceUnavailable || exCode(rec) != CodeExportBusy {
		t.Fatalf("second picture export: %d %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Retry-After"); got != "10" {
		t.Errorf("Retry-After = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}
	if decoded.Load() != 1 || br.count() != 1 {
		t.Errorf("a refused export reached decoding or the renderer: decodes %d, renders %d", decoded.Load(), br.count())
	}

	// No picture is drawn: a GET, and a POST whose part matches no diagram.
	if rec := f.get(f.docID, "?format=pdf", "reader"); rec.Code != http.StatusOK {
		t.Errorf("GET while busy: %d %s", rec.Code, rec.Body)
	}
	if rec := f.postParts("?format=pdf", goodPart("graph TD\n  X-->Y", diagTestPNG(t, 4, 4))); rec.Code != http.StatusOK {
		t.Errorf("POST with no matching diagram while busy: %d %s", rec.Code, rec.Body)
	}

	close(br.gate)
	if rec := <-done; rec.Code != http.StatusOK {
		t.Fatalf("held export: %d %s", rec.Code, rec.Body)
	}
	if rec := f.postParts("?format=pdf", pictureParts(t)...); rec.Code != http.StatusOK {
		t.Errorf("after release (the busy refusal must not have taken a credit): %d %s", rec.Code, rec.Body)
	}
}

// Every way out of a picture-drawing export frees its slot: with one slot, the
// POST after each of them must not be answered busy.
func TestExportSlotsReleasedOnEveryPath(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T, f *exFx)
	}{
		{"credit refused", func(t *testing.T, f *exFx) {
			f.s.exportLimit = limiterAt(newFakeClock(), 1, 0)
			if rec := f.get(f.docID, "?format=pdf", "reader"); rec.Code != http.StatusOK {
				t.Fatalf("setup: %d", rec.Code)
			}
			if rec := f.postParts("?format=pdf", pictureParts(t)...); rec.Code != http.StatusTooManyRequests {
				t.Fatalf("want 429: %d %s", rec.Code, rec.Body)
			}
			f.s.exportLimit = nil
		}},
		{"picture fails to decode", func(t *testing.T, f *exFx) {
			rec := f.postParts("?format=pdf", goodPart(srcOne, headerOnlyPNG(10, 10)))
			if rec.Code != http.StatusBadRequest || exCode(rec) != CodeExportDiagramInvalid {
				t.Fatalf("want 400 export_diagram_invalid: %d %s", rec.Code, rec.Body)
			}
		}},
		{"renderer fails", func(t *testing.T, f *exFx) {
			f.s.exportRender = (&blockingRender{err: errors.New("boom")}).render
			if rec := f.postParts("?format=pdf", pictureParts(t)...); rec.Code != http.StatusInternalServerError {
				t.Fatalf("want 500: %d %s", rec.Code, rec.Body)
			}
		}},
		{"client gone", func(t *testing.T, f *exFx) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			f.ctx = ctx
			rec := f.postParts("?format=pdf", pictureParts(t)...)
			f.ctx = nil
			if rec.Code != statusClientClosed {
				t.Fatalf("want 499: %d %s", rec.Code, rec.Body)
			}
		}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := slotsFx(t, "exsl2"+string(rune('a'+i)), 1)
			tc.run(t, f)
			f.s.exportRender = (&blockingRender{}).render
			if rec := f.postParts("?format=pdf", pictureParts(t)...); rec.Code != http.StatusOK {
				t.Errorf("the slot was not given back: %d %s", rec.Code, rec.Body)
			}
		})
	}
}

// Without slots (nil) nothing is limited: two picture exports render together.
func TestExportSlotsNilMeansNoLimit(t *testing.T) {
	f := newExFx(t, "exsl3")
	f.save(diagramDoc)
	f.s.diagramRenders = nil
	br := &blockingRender{entered: make(chan struct{}, 2), gate: make(chan struct{})}
	f.s.exportRender = br.render
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.postParts("?format=pdf", pictureParts(t)...) }()
	br.waitEntered(t)
	rec := f.postParts("?format=pdf", pictureParts(t)...)
	if rec.Code != http.StatusOK || br.count() != 2 {
		t.Errorf("second export: %d, renders %d: %s", rec.Code, br.count(), rec.Body)
	}
	close(br.gate)
	if rec := <-done; rec.Code != http.StatusOK {
		t.Errorf("first export: %d %s", rec.Code, rec.Body)
	}
}

// stuckWriter is a response writer whose body Write waits until released, like
// a client that reads the download very slowly.
type stuckWriter struct {
	http.ResponseWriter
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *stuckWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return w.ResponseWriter.Write(p)
}

// The slot guards CPU work, so it is given back when the render ends: a client
// that is slow to take the file must not keep it.
func TestExportSlotsFreeWhileTheDownloadIsStuck(t *testing.T) {
	f := slotsFx(t, "exsl4", 1)
	ct, body := exMultipartBody(t, pictureParts(t))
	c, rec := reviewCtxForPath(f.o.id, http.MethodPost, "/api/v1/documents/"+f.docID+"/export?format=pdf", "", "reader", f.admin)
	c.Request().Body = nopCloser{body}
	c.Request().Header.Set("Content-Type", ct)
	c.SetParamNames("docId")
	c.SetParamValues(f.docID)
	sw := &stuckWriter{ResponseWriter: rec, entered: make(chan struct{}), release: make(chan struct{})}
	c.Response().Writer = sw
	// Release on any failure path, so a failing test does not leave the goroutine blocked.
	t.Cleanup(func() {
		select {
		case <-sw.release:
		default:
			close(sw.release)
		}
	})

	done := make(chan error, 1)
	go func() { done <- f.s.handleExportDocument(c) }()
	select {
	case <-sw.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the first export never reached its response write")
	}

	if rec2 := f.postParts("?format=pdf", pictureParts(t)...); rec2.Code != http.StatusOK {
		t.Errorf("second export while the first download is stuck: %d %s", rec2.Code, rec2.Body)
	}
	close(sw.release)
	if err := <-done; err != nil {
		t.Fatalf("first export: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Errorf("first export: %d", rec.Code)
	}
}
