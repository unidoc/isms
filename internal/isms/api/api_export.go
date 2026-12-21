package api

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"log"
	"math"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/labstack/echo/v4"
	"isms.sh/internal/isms/db"
	"isms.sh/internal/isms/export"
	"isms.sh/internal/isms/license"
	"isms.sh/internal/isms/store"
)

// maxExportLogo caps the organisation logo read for an export; a larger logo
// is skipped rather than printed.
const maxExportLogo = 2 << 20

func (s *Server) exportFormats() []string {
	if s.exportCaps != nil {
		return s.exportCaps().Formats()
	}
	return license.Current().Formats()
}

// exportSource is how format is licensed right now.
func (s *Server) exportSource(format string) license.Source {
	if s.exportCaps != nil {
		return s.exportCaps().Source(format)
	}
	return license.Current().Source(format)
}

func (s *Server) renderExport(format string, d *export.ExportDoc) ([]byte, export.Report, error) {
	if s.exportRender != nil {
		return s.exportRender(format, d)
	}
	return export.RenderReport(format, d)
}

// headerExportUnprintable carries the number of distinct characters the PDF
// fonts printed as "?" (export.Report.Unprintable). Absent when there are none,
// and always for DOCX. Clients warn on it after saving the file.
const headerExportUnprintable = "X-Export-Unprintable-Characters"

// headerExportMissingDiagrams carries the number of distinct Mermaid diagrams
// the file prints as a placeholder: every diagram of a GET, and on a POST each
// one without a usable picture (none sent, or sent under a hash that no longer
// matches because the diagram was edited meanwhile), and each one the renderer
// had a picture for but printed as a placeholder (a PDF draws pictures only up
// to a fixed number of pixels). Absent when there are none.
const headerExportMissingDiagrams = "X-Export-Missing-Diagrams"

var exportNameUnsafe = regexp.MustCompile(`[^a-z0-9._-]`)

// exportFilename is "<doc-id>-v<version>.<ext>", "<doc-id>-<date>.<ext>" for a
// version without a number, or "<doc-id>.<ext>", reduced to [a-z0-9._-].
func exportFilename(docID, version, date, ext string) string {
	name := docID
	switch {
	case version != "":
		name += "-v" + version
	case date != "":
		name += "-" + date
	}
	name = exportNameUnsafe.ReplaceAllString(strings.ToLower(name), "-")
	return name + "." + ext
}

// GET|POST /api/v1/documents/:docId/export?format=pdf|docx[&version=<v>|current]
//
// The POST variant takes the pictures of the document's Mermaid diagrams as
// multipart `diagram` file parts (see readDiagramParts); a diagram without
// one prints a placeholder, as it does for the GET.
//
// Anyone who can read the document can export it: the same access as
// /documents/:docId/body, and no stricter. The format must be licensed on this
// server. The default version is the working copy (HEAD); an explicit version
// is read from the commit recorded for it, so the draft stamp follows that
// version and not HEAD.
func (s *Server) handleExportDocument(c echo.Context) error {
	ctx := c.Request().Context()
	orgID := getOrgID(c)
	docID := c.Param("docId")

	format := c.QueryParam("format")
	if format != "pdf" && format != "docx" {
		return apiError(http.StatusBadRequest, CodeExportFormatInvalid)
	}
	licensed := false
	for _, f := range s.exportFormats() {
		if f == format {
			licensed = true
		}
	}
	if !licensed {
		return apiError(http.StatusForbidden, CodeExportNotLicensed, Value(strings.ToUpper(format)))
	}

	ld, err := s.loadExportDoc(c, docID)
	if err != nil {
		return err
	}
	d, date := ld.doc, ld.date
	var parts []diagramPart
	if c.Request().Method == http.MethodPost {
		if parts, err = readDiagramParts(c); err != nil {
			return err
		}
	}
	if org, err := s.db.GetOrganization(ctx, orgID); err == nil && org != nil {
		d.Org.Name = s.db.OrgBrandName(ctx, org)
		d.Org.LogoPNG = s.exportLogo(c, org.UUID)
	}
	if color, err := s.db.GetOrgSetting(ctx, orgID, "branding_color"); err == nil {
		d.Org.BrandColor = color
	}

	// A render that draws diagram pictures costs seconds of CPU, so only a
	// bounded number run at once on the server. Only a POST with a picture for
	// a diagram this version holds draws any; a GET, or a POST whose parts match
	// no diagram, prints placeholders and is never limited. The slot is taken
	// without waiting, before the credit, so a busy server refuses without
	// spending one, and it is held until the handler returns, whichever way.
	refs := export.Diagrams(d.Blocks)
	wanted := map[string]bool{}
	for _, r := range refs {
		wanted[r.Hash] = true
	}
	drawsPictures := false
	for _, p := range parts {
		if wanted[p.hash] {
			drawsPictures = true
			break
		}
	}
	releaseSlot := func() {}
	if drawsPictures {
		var got bool
		releaseSlot, got = s.tryTakeDiagramRender()
		if !got {
			h := c.Response().Header()
			h.Set("Retry-After", "10")
			h.Set("Cache-Control", "no-store")
			return apiError(http.StatusServiceUnavailable, CodeExportBusy)
		}
		defer releaseSlot()
	}

	// A metered render spends a credit: take one from the caller's and the
	// organization's allowance only now, after every check that can refuse. An
	// offline licence is not credit-based, so its formats have no limit.
	release, wait, ok := func() {}, time.Duration(0), true
	if s.exportSource(format) != license.SourceOffline {
		release, wait, ok = s.exportLimit.take(exportLimitUser(c), orgID)
	}
	if !ok {
		mins := int(math.Ceil(wait.Minutes()))
		if mins < 1 {
			mins = 1
		}
		h := c.Response().Header()
		h.Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		h.Set("Cache-Control", "no-store")
		return apiError(http.StatusTooManyRequests, CodeExportRateLimited, Count(mins))
	}

	// The costly part of the pictures, after the credit: only the first picture
	// of each diagram the document holds is decoded. Once a picture has been
	// decoded, or has failed to decode, the credit is spent: a picture that fails
	// only at its end, or a client that leaves half-way, must not make the
	// decoding free. A client that leaves before any decoding (say, while waiting
	// for a slot) gets it back.
	var pngs map[string][]byte
	if parts != nil {
		if pngs, err = decodeDiagramPictures(ctx, parts, wanted); err != nil {
			// Only the context's own error says no decoding started: a picture
			// that fails to decode while the client leaves keeps the credit.
			if len(pngs) == 0 && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
				release()
			}
			return exportStopped(err)
		}
		export.AttachDiagrams(d.Blocks, pngs)
	}
	missing := 0
	for _, r := range refs {
		if _, ok := pngs[r.Hash]; !ok {
			missing++
		}
	}

	// A client that has gone gets no file, so nothing is rendered. The credit
	// goes back only when no picture was decoded.
	if err := ctx.Err(); err != nil {
		if len(pngs) == 0 {
			release()
		}
		return exportStopped(err)
	}

	out, report, err := s.renderExport(format, d)
	// The slot guards the CPU work, which ends here; a client that is slow to
	// take the file must not keep it. The deferred release is then a no-op.
	releaseSlot()
	if err != nil {
		release()
		if errors.Is(err, export.ErrUnlicensed) {
			return apiError(http.StatusForbidden, CodeExportNotLicensed, Value(strings.ToUpper(format)))
		}
		log.Printf("export %s as %s failed: %v", docID, format, err)
		return apiError(http.StatusInternalServerError, CodeExportFailed)
	}

	// A client that left during the render is not served and not recorded (no
	// file reached anyone), and it is no failure; the credit stays spent, as the
	// render was done.
	if err := ctx.Err(); err != nil {
		return exportStopped(err)
	}

	// Fail closed: an export the activity trail cannot record is not served.
	// A plain write, not logAndNotify: an export never posts to chat. The limit
	// token is deliberately kept on this path: the render succeeded, so the
	// credit is spent even though the file is not served.
	what := "(current)"
	switch {
	case d.VersionLabel != "":
		what = "version " + d.VersionLabel
	case date != "":
		what = "version of " + date
	}
	if err := s.db.LogActivity(ctx, orgID, &db.Activity{
		DocumentID: docID,
		Actor:      getUserEmail(c),
		Action:     "document_exported",
		Detail:     "Exported " + docID + " " + what + " as " + strings.ToUpper(format),
	}); err != nil {
		log.Printf("export %s: recording activity: %v", docID, err)
		return apiError(http.StatusInternalServerError, CodeExportFailed)
	}

	name := exportFilename(docID, d.VersionLabel, date, export.Ext(format))
	disp := mime.FormatMediaType("attachment", map[string]string{"filename": name})
	if disp == "" {
		disp = "attachment"
	}
	h := c.Response().Header()
	h.Set("Content-Disposition", disp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	// Diagrams given a picture that the renderer still printed as the placeholder
	// (past its picture budget, or a picture it could not read) are missing too;
	// none of them is counted above, which only saw the diagrams without one.
	missing += report.DiagramsNotDrawn
	if report.Unprintable > 0 {
		h.Set(headerExportUnprintable, strconv.Itoa(report.Unprintable))
	}
	if missing > 0 {
		h.Set(headerExportMissingDiagrams, strconv.Itoa(missing))
	}
	return c.Blob(http.StatusOK, export.MIMEType(format), out)
}

// exportLoad is a document read for export: the model without the organisation's
// branding, and the date (UTC) a recorded version without a number is named by.
type exportLoad struct {
	doc  *export.ExportDoc
	date string
}

// loadExportDoc reads the document at the version the request names (`version`
// or `version_id`, else the working copy) and parses it into the export model.
// The export and the diagram list share it, so both see the same document.
func (s *Server) loadExportDoc(c echo.Context, docID string) (*exportLoad, error) {
	ctx := c.Request().Context()
	orgID := getOrgID(c)
	st, err := s.storeForOrg(ctx, orgID)
	if err != nil {
		return nil, storeForOrgError(err)
	}
	path := st.FindDocumentByID(docID)
	if path == "" {
		return nil, echo.NewHTTPError(http.StatusNotFound, "document not found: "+docID)
	}

	// A version is addressed by its label (`version`) or its row id (`version_id`).
	// An empty label, which every template document's first approval has, can only
	// be addressed by id: "" means the current working copy.
	version := strings.TrimSpace(c.QueryParam("version"))
	idParam := strings.TrimSpace(c.QueryParam("version_id"))
	if idParam != "" && version != "" {
		return nil, apiError(http.StatusBadRequest, CodeExportVersionAmbiguous)
	}
	versionID := 0
	if idParam != "" {
		n, err := strconv.Atoi(idParam)
		if err != nil || n <= 0 {
			return nil, apiError(http.StatusBadRequest, CodeExportVersionInvalid)
		}
		versionID = n
	}
	var pf *store.DocumentFile
	var row *db.DocumentVersion // the recorded version being exported, if any
	if versionID == 0 && (version == "" || version == "current") {
		version = ""
		pf, err = st.LoadDocument(path)
		if err != nil {
			log.Printf("export %s: loading document: %v", docID, err)
			return nil, apiError(http.StatusInternalServerError, CodeExportFailed)
		}
	} else {
		var v *db.DocumentVersion
		var err error
		if versionID != 0 {
			v, err = s.db.GetVersionByID(ctx, orgID, docID, versionID)
		} else {
			v, err = s.db.GetVersion(ctx, orgID, docID, version)
		}
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, apiError(http.StatusNotFound, CodeExportVersionNotFound)
			}
			log.Printf("export %s: looking up version %s%d: %v", docID, version, versionID, err)
			return nil, apiError(http.StatusInternalServerError, CodeExportFailed)
		}
		row = v
		raw, err := st.ReadFileAtRef(v.CommitHash, v.FilePath)
		if err != nil {
			log.Printf("export %s: reading version %d: %v", docID, v.ID, err)
			return nil, apiError(http.StatusInternalServerError, CodeExportFailed)
		}
		if pf, err = store.ParseDocument(v.FilePath, raw); err != nil {
			log.Printf("export %s: parsing version %d: %v", docID, v.ID, err)
			return nil, apiError(http.StatusInternalServerError, CodeExportFailed)
		}
	}

	blocks, err := export.Parse([]byte(pf.Body))
	if err != nil {
		log.Printf("export %s: parsing body: %v", docID, err)
		return nil, apiError(http.StatusInternalServerError, CodeExportFailed)
	}
	d := &export.ExportDoc{
		Meta:         pf.Frontmatter,
		VersionLabel: pf.Frontmatter.Version,
		GeneratedAt:  time.Now().UTC(),
		Blocks:       blocks,
	}
	if d.VersionLabel == "" {
		d.VersionLabel = version
	}
	// A recorded version whose document carries no version number is named by the
	// date it was recorded (UTC), in the file name and the activity trail; its
	// cover shows "-" for the number.
	date := ""
	if row != nil {
		if d.VersionLabel == "" {
			d.VersionLabel = row.Version
		}
		if d.VersionLabel == "" {
			date = row.CreatedAt.Time.UTC().Format("2006-01-02")
		}
	}
	return &exportLoad{doc: d, date: date}, nil
}

// Limits on the diagram pictures sent with an export (POST).
const (
	maxDiagramParts = 50
	maxDiagramBytes = 2 << 20 // one picture
	maxDiagramTotal = 8 << 20 // all pictures
	maxDiagramSide  = 4000    // pixels, width and height
)

// diagramName is the file name of a picture part: the diagram's hash.
var diagramName = regexp.MustCompile(`^[0-9a-f]{64}$`)

func diagramInvalid() error { return apiError(http.StatusBadRequest, CodeExportDiagramInvalid) }

// diagramPart is one picture part of an export POST, as sent.
type diagramPart struct {
	hash string
	data []byte
}

// readDiagramParts reads the multipart body of an export POST. The body is
// streamed, not buffered to disk. Every part must be a file part named
// `diagram` whose file name is a diagram hash; the part count and sizes are
// checked while reading. Then every part, wanted or not, gets a cheap check of
// its header: a PNG of 1..4000 pixels a side, 8-bit RGB or RGBA (all a browser
// canvas makes).
// Nothing is decoded here.
func readDiagramParts(c echo.Context) ([]diagramPart, error) {
	mr, err := c.Request().MultipartReader()
	if err != nil {
		return nil, diagramInvalid()
	}
	var parts []diagramPart
	total := 0
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, diagramInvalid()
		}
		if len(parts) == maxDiagramParts || p.FormName() != "diagram" || !diagramName.MatchString(p.FileName()) {
			return nil, diagramInvalid()
		}
		b, err := io.ReadAll(io.LimitReader(p, maxDiagramBytes+1))
		if err != nil || len(b) > maxDiagramBytes {
			return nil, diagramInvalid()
		}
		if total += len(b); total > maxDiagramTotal {
			return nil, diagramInvalid()
		}
		parts = append(parts, diagramPart{p.FileName(), b})
	}
	for _, p := range parts {
		cfg, format, err := image.DecodeConfig(bytes.NewReader(p.data))
		if err != nil || format != "png" || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > maxDiagramSide || cfg.Height > maxDiagramSide {
			return nil, diagramInvalid()
		}
		// What a browser canvas makes: 8-bit RGB (decoded as RGBA) or RGBA (NRGBA).
		// Paletted and grey pictures are as cheap to send as they are slow to
		// scale, and 16-bit ones slow to decode.
		if cfg.ColorModel != color.RGBAModel && cfg.ColorModel != color.NRGBAModel {
			return nil, diagramInvalid()
		}
	}
	return parts, nil
}

// statusClientClosed is the (nginx) status for a client that went away before
// the answer; nobody reads it.
const statusClientClosed = 499

// exportStopped maps the error that stopped an export after the credit was
// taken: a client that has gone is not an internal error (and is not logged as
// one), anything else is returned as it is.
func exportStopped(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return echo.NewHTTPError(statusClientClosed)
	}
	return err
}

// diagramDecodeSlots bounds how many pictures the whole server decodes, scales
// and encodes at once. One 4000 x 4000 picture takes about half a second of CPU
// and, with the scaler's buffer, over 200 MB while it is worked on; the export
// limit counts requests, not the work running in parallel, and an offline
// licence has no limit at all. A picture of a typical diagram takes a few
// milliseconds, so exports rarely wait here.
var diagramDecodeSlots = make(chan struct{}, 2)

// decodeDiagramPNG decodes one picture; a variable so a test can act while a
// decode runs.
var decodeDiagramPNG = png.Decode

// decodeDiagramPictures turns the parts into hash -> PNG for the hashes in
// wanted: the first part of each is decoded, scaled down to the largest size a
// diagram prints at (export.FitDiagramPicture) and encoded again, which also
// drops every other chunk and anything after the image. A part for a hash the document does
// not hold, and a later part for a hash already taken, is never decoded. Each
// picture waits for a slot in diagramDecodeSlots. It stops with the context's
// error when the client has gone, also while waiting; on any error it returns
// the pictures done so far with it.
func decodeDiagramPictures(ctx context.Context, parts []diagramPart, wanted map[string]bool) (map[string][]byte, error) {
	pngs := map[string][]byte{}
	for _, p := range parts {
		if !wanted[p.hash] {
			continue
		}
		if _, dup := pngs[p.hash]; dup {
			continue
		}
		out, err := fitDiagramPNG(ctx, p.data)
		if err != nil {
			return pngs, err
		}
		pngs[p.hash] = out
	}
	return pngs, nil
}

// fitDiagramPNG decodes one picture, shrinks it to the print box and encodes it
// again, holding a slot of diagramDecodeSlots while it does.
func fitDiagramPNG(ctx context.Context, data []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case diagramDecodeSlots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-diagramDecodeSlots }()
	img, err := decodeDiagramPNG(bytes.NewReader(data))
	if err != nil {
		return nil, diagramInvalid()
	}
	var out bytes.Buffer
	if err := png.Encode(&out, export.FitDiagramPicture(img)); err != nil {
		return nil, diagramInvalid()
	}
	return out.Bytes(), nil
}

type exportDiagramJSON struct {
	Hash   string `json:"hash"`
	Source string `json:"source"`
}

// GET /api/v1/documents/:docId/export/diagrams[?version=<v>|version_id=<id>]
//
// The Mermaid diagrams of the version an export would print, in document order,
// once per distinct hash: what a browser needs to draw the pictures it sends
// with POST /documents/:docId/export. Any reader, the same access as the
// export; it needs no licensed format, takes no export credit and writes no
// activity.
func (s *Server) handleExportDiagrams(c echo.Context) error {
	ld, err := s.loadExportDoc(c, c.Param("docId"))
	if err != nil {
		return err
	}
	out := []exportDiagramJSON{}
	for _, r := range export.Diagrams(ld.doc.Blocks) {
		out = append(out, exportDiagramJSON{Hash: r.Hash, Source: r.Source})
	}
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.JSON(http.StatusOK, map[string]any{"diagrams": out})
}

// exportLimitUser is who an export is counted against: the member's email,
// lower-cased (an API key carries its owner's), or the API key itself when it
// has no email, so no request goes uncounted. A request with neither gets "",
// so all such requests share one bucket. The route needs authentication, which
// sets one or the other, so that is not expected; sharing is the safe failure
// (stricter, never unlimited).
func exportLimitUser(c echo.Context) string {
	if email := strings.ToLower(strings.TrimSpace(getUserEmail(c))); email != "" {
		return email
	}
	if id, ok := c.Get("api_key_id").(int); ok {
		return "api-key:" + strconv.Itoa(id)
	}
	return ""
}

// exportLogo returns the organisation's PNG logo, or nil when there is none,
// it is larger than maxExportLogo, or it cannot be read. The SVG logo is never
// read: only a raster logo is printed.
func (s *Server) exportLogo(c echo.Context, orgUUID string) []byte {
	if s.blobs == nil || orgUUID == "" {
		return nil
	}
	ctx := c.Request().Context()
	if ok, _ := s.blobs.Exists(ctx, orgUUID, "branding/logo.png"); !ok {
		return nil
	}
	rc, size, err := s.blobs.Open(ctx, orgUUID, "branding/logo.png")
	if err != nil {
		return nil
	}
	defer rc.Close()
	if size > maxExportLogo {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(rc, maxExportLogo+1))
	if err != nil || len(b) > maxExportLogo {
		return nil
	}
	return b
}
