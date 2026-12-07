package api

// Postgres-gated tests for the branding upload, delete, files and logo
// handlers. Each test seeds its own org, admin and blob store. Run:
//
//	ISMS_TEST_DATABASE_URL=... go test ./internal/isms/api/ -run Branding

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"isms.sh/internal/isms/blob"
)

// issueSVG is the minimal logo from the bug report: a class-based fill.
const issueSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><style>.a{fill:red}</style><rect class="a" width="10" height="10"/></svg>`

var testPNG = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1, 2, 3, 4}, 16)...)

type brFx struct {
	t     *testing.T
	s     *Server
	orgID int
	uuid  string
	admin string
}

func newBrFx(t *testing.T, tag string) *brFx {
	t.Helper()
	s := trustServer(t)
	s.blobs = blob.NewLocal(t.TempDir())
	o := trustNewOrg(t, s, tag, false)
	f := &brFx{t: t, s: s, orgID: o.id, admin: "admin@" + tag + ".test"}
	seedReviewUser(t, s, o.id, f.admin, "admin")
	org, err := s.db.GetOrganization(context.Background(), o.id)
	if err != nil {
		t.Fatal(err)
	}
	f.uuid = org.UUID
	return f
}

type brResp struct {
	code int
	body []byte
	ct   string
}

func (r brResp) errCode() string {
	var b struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(r.body, &b)
	return b.Code
}

// run calls a handler and then Echo's error handler, so an error answer has
// the wire shape a client sees.
func (f *brFx) run(h echo.HandlerFunc, c echo.Context, rec *httptest.ResponseRecorder) brResp {
	f.t.Helper()
	if err := h(c); err != nil {
		f.s.echo.HTTPErrorHandler(err, c)
	}
	return brResp{rec.Code, rec.Body.Bytes(), rec.Header().Get("Content-Type")}
}

func (f *brFx) upload(role, typ, filename string, data []byte) brResp {
	f.t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if typ != "" {
		_ = w.WriteField("type", typ)
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, filename))
	p, err := w.CreatePart(h)
	if err != nil {
		f.t.Fatal(err)
	}
	_, _ = p.Write(data)
	_ = w.Close()
	c, rec := reviewCtxForPath(f.orgID, http.MethodPost, "/api/v1/admin/branding/upload", "", role, f.admin)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/branding/upload", &buf)
	req.Header.Set(echo.HeaderContentType, w.FormDataContentType())
	c.SetRequest(req)
	return f.run(f.s.handleBrandingUpload, c, rec)
}

func (f *brFx) mustUpload(typ, filename string, data []byte) {
	f.t.Helper()
	if r := f.upload("admin", typ, filename, data); r.code != http.StatusOK {
		f.t.Fatalf("upload %s: %d %s", filename, r.code, r.body)
	}
}

func (f *brFx) logo(query string) brResp {
	f.t.Helper()
	c, rec := reviewCtxForPath(f.orgID, http.MethodGet, "/branding/logo"+query, "", "reader", f.admin)
	return f.run(f.s.handleLogo, c, rec)
}

func (f *brFx) remove(name string) brResp {
	f.t.Helper()
	c, rec := reviewCtxForPath(f.orgID, http.MethodDelete, "/api/v1/admin/branding/"+name, "", "admin", f.admin)
	c.SetParamNames("name")
	c.SetParamValues(name)
	return f.run(f.s.handleBrandingDelete, c, rec)
}

func (f *brFx) files(role string) (brResp, []string, string) {
	f.t.Helper()
	c, rec := reviewCtxForPath(f.orgID, http.MethodGet, "/api/v1/admin/branding/files", "", role, f.admin)
	r := f.run(f.s.handleBrandingFiles, c, rec)
	var b struct {
		Files  []string `json:"files"`
		Active string   `json:"active"`
	}
	if r.code == http.StatusOK {
		if err := json.Unmarshal(r.body, &b); err != nil {
			f.t.Fatalf("files body %s: %v", r.body, err)
		}
		if b.Files == nil {
			f.t.Fatalf("files must be [] not null: %s", r.body)
		}
	}
	return r, b.Files, b.Active
}

func (f *brFx) stored(name string) []byte {
	f.t.Helper()
	b, err := f.s.blobs.Get(context.Background(), f.uuid, "branding/"+name)
	if err != nil {
		return nil
	}
	return b
}

func (f *brFx) active() string {
	v, _ := f.s.db.GetOrgSetting(context.Background(), f.orgID, "branding_logo_active")
	return v
}

func (f *brFx) wantLogo(query, ct string, body []byte) {
	f.t.Helper()
	r := f.logo(query)
	if r.code != http.StatusOK || r.ct != ct || !bytes.Equal(r.body, body) {
		f.t.Errorf("logo%s = %d %q (%d bytes), want %s (%d bytes)", query, r.code, r.ct, len(r.body), ct, len(body))
	}
}

func sortedCopy(in []string) []string {
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

func TestBrandingBrokenSVGKeepsTheOldLogo(t *testing.T) {
	f := newBrFx(t, "brbad")
	f.mustUpload("logo", "logo.svg", []byte(issueSVG))
	before := f.stored("logo.svg")
	if len(before) == 0 {
		t.Fatal("first logo not stored")
	}
	for name, bad := range map[string]string{
		"truncated":  `<svg xmlns="http://www.w3.org/2000/svg"><g><rect/>`,
		"not svg":    `<html xmlns="http://www.w3.org/1999/xhtml"/>`,
		"empty":      ``,
		"entity ref": `<svg xmlns="http://www.w3.org/2000/svg"><text>&nope;</text></svg>`,
	} {
		r := f.upload("admin", "logo", "logo.svg", []byte(bad))
		if r.code != http.StatusBadRequest || r.errCode() != CodeBrandingSVGInvalid {
			t.Errorf("%s: %d %s", name, r.code, r.body)
		}
		if strings.Contains(string(r.body), "not well-formed") || strings.Contains(string(r.body), "entity") {
			t.Errorf("%s: the sanitiser's reason leaked to the client: %s", name, r.body)
		}
		if !bytes.Equal(f.stored("logo.svg"), before) {
			t.Errorf("%s: the stored logo changed", name)
		}
	}
	f.wantLogo("", "image/svg+xml", before)
}

func TestBrandingStoredSVGIsStrictAndKeepsItsCSS(t *testing.T) {
	f := newBrFx(t, "brstrict")
	f.mustUpload("logo", "logo.svg", []byte(issueSVG))
	got := f.stored("logo.svg")
	assertStrictSVG(t, got)
	if !strings.Contains(string(got), ".a{fill:red}") {
		t.Errorf("style lost: %s", got)
	}
	r := f.logo("")
	assertStrictSVG(t, r.body)
}

func TestBrandingSVGAfterPNGKeepsBoth(t *testing.T) {
	f := newBrFx(t, "brsvgpng")
	f.mustUpload("logo", "logo.png", testPNG)
	f.wantLogo("", "image/png", testPNG)
	f.mustUpload("logo", "logo.svg", []byte(issueSVG))
	if f.stored("logo.png") == nil || f.stored("logo.svg") == nil {
		t.Fatal("both logo.png and logo.svg must be stored")
	}
	if a := f.active(); a != "svg" {
		t.Errorf("branding_logo_active = %q, want svg", a)
	}
	svg := f.stored("logo.svg")
	f.wantLogo("", "image/svg+xml", svg)
	f.wantLogo("?variant=png", "image/png", testPNG)
	f.wantLogo("?variant=svg", "image/svg+xml", svg)

	c, _ := reviewCtxForPath(f.orgID, http.MethodGet, "/export", "", "admin", f.admin)
	if got := f.s.exportLogo(c, f.uuid); !bytes.Equal(got, testPNG) {
		t.Errorf("exportLogo = %d bytes, want the PNG (%d bytes)", len(got), len(testPNG))
	}
}

func TestBrandingPNGAfterSVGServesThePNG(t *testing.T) {
	f := newBrFx(t, "brpngsvg")
	f.mustUpload("logo", "logo.svg", []byte(issueSVG))
	svg := f.stored("logo.svg")
	f.mustUpload("logo", "logo.png", testPNG)
	if !bytes.Equal(f.stored("logo.svg"), svg) {
		t.Error("the PNG upload changed or removed the SVG")
	}
	if a := f.active(); a != "png" {
		t.Errorf("branding_logo_active = %q, want png", a)
	}
	f.wantLogo("", "image/png", testPNG)
	f.wantLogo("?variant=svg", "image/svg+xml", svg)
	f.wantLogo("?variant=png", "image/png", testPNG)
}

func TestBrandingVariantParameter(t *testing.T) {
	f := newBrFx(t, "brvar")
	f.mustUpload("logo", "logo.png", testPNG)
	if r := f.logo("?variant=svg"); r.code != http.StatusNotFound {
		t.Errorf("absent svg variant: %d", r.code)
	}
	for _, q := range []string{"?variant=gif", "?variant=svg,png", "?variant=PNG"} {
		if r := f.logo(q); r.code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", q, r.code)
		}
	}
	// With no logo at all there is nothing to serve.
	g := newBrFx(t, "brvar0")
	if r := g.logo(""); r.code != http.StatusNotFound {
		t.Errorf("no logo: %d", r.code)
	}
}

func TestBrandingDeleteTheActiveVariant(t *testing.T) {
	f := newBrFx(t, "brdel")
	f.mustUpload("logo", "logo.png", testPNG)
	f.mustUpload("logo", "logo.svg", []byte(issueSVG))
	svg := f.stored("logo.svg")

	// Deleting the variant that is not active leaves the setting alone.
	if r := f.remove("logo.png"); r.code != http.StatusOK {
		t.Fatalf("delete png: %d %s", r.code, r.body)
	}
	if a := f.active(); a != "svg" {
		t.Errorf("after deleting the inactive png, active = %q, want svg", a)
	}
	f.mustUpload("logo", "logo.png", testPNG) // png is active again
	if r := f.remove("logo.png"); r.code != http.StatusOK {
		t.Fatalf("delete active png: %d %s", r.code, r.body)
	}
	if a := f.active(); a != "" {
		t.Errorf("after deleting the active png, active = %q, want it cleared", a)
	}
	f.wantLogo("", "image/svg+xml", svg)

	f.mustUpload("logo", "logo.png", testPNG)
	if r := f.remove("logo.svg"); r.code != http.StatusOK {
		t.Fatalf("delete svg: %d", r.code)
	}
	f.wantLogo("", "image/png", testPNG)
	if r := f.remove("logo.png"); r.code != http.StatusOK {
		t.Fatalf("delete png: %d", r.code)
	}
	if r := f.logo(""); r.code != http.StatusNotFound {
		t.Errorf("no logo left: %d", r.code)
	}
	if r := f.remove("logo.exe"); r.code != http.StatusBadRequest {
		t.Errorf("bad name: %d", r.code)
	}
}

func TestBrandingBogusActiveSettingIsIgnored(t *testing.T) {
	f := newBrFx(t, "brbogus")
	f.mustUpload("logo", "logo.png", testPNG)
	f.mustUpload("logo", "logo.svg", []byte(issueSVG))
	svg := f.stored("logo.svg")
	ctx := context.Background()
	for _, v := range []string{"gif", "../logo.png", "PNG", " png", "ico"} {
		if err := f.s.db.SetOrgSetting(ctx, f.orgID, "branding_logo_active", v); err != nil {
			t.Fatal(err)
		}
		f.wantLogo("", "image/svg+xml", svg) // the old order: svg first
		_, _, active := f.files("admin")
		if active != "svg" {
			t.Errorf("setting %q: files active = %q, want svg", v, active)
		}
	}
	// A valid setting whose file is gone falls back to what is served.
	if err := f.s.db.SetOrgSetting(ctx, f.orgID, "branding_logo_active", "png"); err != nil {
		t.Fatal(err)
	}
	f.wantLogo("", "image/png", testPNG)
	_ = f.s.blobs.Delete(ctx, f.uuid, "branding/logo.png")
	f.wantLogo("", "image/svg+xml", svg)
	if _, _, active := f.files("admin"); active != "svg" {
		t.Errorf("png setting without a png: active = %q, want svg", active)
	}
}

func TestBrandingLogoICOIsRefused(t *testing.T) {
	f := newBrFx(t, "brico")
	f.mustUpload("logo", "logo.png", testPNG)
	r := f.upload("admin", "logo", "logo.ico", []byte("\x00\x00\x01\x00icon"))
	if r.code != http.StatusBadRequest || r.errCode() != CodeBrandingLogoFormat {
		t.Fatalf("ico logo: %d %s", r.code, r.body)
	}
	if f.stored("logo.ico") != nil {
		t.Error("logo.ico was stored")
	}
	if !bytes.Equal(f.stored("logo.png"), testPNG) {
		t.Error("the PNG logo was removed or changed")
	}
	f.wantLogo("", "image/png", testPNG)
	// The favicon still takes an ico.
	f.mustUpload("favicon", "favicon.ico", []byte("\x00\x00\x01\x00icon"))
	if f.stored("favicon.ico") == nil {
		t.Error("favicon.ico not stored")
	}
}

func TestBrandingUploadNeedsAnAdmin(t *testing.T) {
	f := newBrFx(t, "brrole")
	for _, role := range []string{"manager", "contributor", "reader"} {
		if r := f.upload(role, "logo", "logo.png", testPNG); r.code != http.StatusForbidden {
			t.Errorf("%s upload: %d", role, r.code)
		}
		if r, _, _ := f.files(role); r.code != http.StatusForbidden {
			t.Errorf("%s files: %d", role, r.code)
		}
	}
	if f.stored("logo.png") != nil {
		t.Error("a refused upload stored a file")
	}
}

func TestBrandingFilesListsWhatIsStored(t *testing.T) {
	f := newBrFx(t, "brfiles")
	if r, files, active := f.files("admin"); r.code != http.StatusOK || len(files) != 0 || active != "" {
		t.Fatalf("empty: %d %v %q", r.code, files, active)
	}
	f.mustUpload("logo", "logo.svg", []byte(issueSVG))
	f.mustUpload("logo", "logo.png", testPNG)
	f.mustUpload("favicon", "favicon.png", testPNG)
	_, files, active := f.files("admin")
	if want := []string{"favicon.png", "logo.png", "logo.svg"}; !reflect.DeepEqual(sortedCopy(files), want) || active != "png" {
		t.Errorf("files = %v active = %q, want %v and png", files, active, want)
	}
	// The favicon keeps one file: an svg replaces the png (after its Put).
	f.mustUpload("favicon", "favicon.svg", []byte(issueSVG))
	f.mustUpload("favicon", "favicon.ico", []byte("\x00\x00\x01\x00icon"))
	_, files, _ = f.files("admin")
	if want := []string{"favicon.ico", "logo.png", "logo.svg"}; !reflect.DeepEqual(sortedCopy(files), want) {
		t.Errorf("files = %v, want %v", files, want)
	}
	f.remove("logo.png")
	if _, _, active = f.files("admin"); active != "svg" {
		t.Errorf("active = %q, want svg", active)
	}
}

// failingPut stores nothing and answers every Put with an error.
type failingPut struct{ blob.Store }

func (failingPut) Put(context.Context, string, string, []byte) error {
	return errors.New("disk full")
}

func TestBrandingFailedPutKeepsTheOldFiles(t *testing.T) {
	f := newBrFx(t, "brput")
	f.mustUpload("logo", "logo.png", testPNG)
	f.mustUpload("logo", "logo.svg", []byte(issueSVG))
	f.mustUpload("favicon", "favicon.png", testPNG)
	svg := f.stored("logo.svg")

	f.s.blobs = failingPut{f.s.blobs}
	for _, u := range []struct {
		typ, name string
		data      []byte
	}{
		{"logo", "logo.svg", []byte(issueSVG)},
		{"logo", "logo.png", testPNG},
		{"favicon", "favicon.svg", []byte(issueSVG)},
		{"favicon", "favicon.ico", []byte("\x00\x00\x01\x00icon")},
	} {
		if r := f.upload("admin", u.typ, u.name, u.data); r.code != http.StatusInternalServerError {
			t.Errorf("%s: %d %s", u.name, r.code, r.body)
		}
	}
	f.s.blobs = f.s.blobs.(failingPut).Store
	if !bytes.Equal(f.stored("logo.svg"), svg) || !bytes.Equal(f.stored("logo.png"), testPNG) || !bytes.Equal(f.stored("favicon.png"), testPNG) {
		t.Error("a failed Put changed or removed a stored file")
	}
	if f.stored("favicon.svg") != nil || f.stored("favicon.ico") != nil {
		t.Error("a failed Put stored a file")
	}
	if a := f.active(); a != "svg" {
		t.Errorf("a failed Put changed branding_logo_active to %q", a)
	}
}

func TestBrandingActivityDetailKeepsItsShape(t *testing.T) {
	f := newBrFx(t, "bract")
	f.mustUpload("logo", "logo.svg", []byte(issueSVG))
	acts, err := f.s.db.RecentActivity(context.Background(), f.orgID, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range acts {
		if a.Action == "branding_uploaded" && a.Detail == "Uploaded logo as logo.svg" {
			return
		}
	}
	t.Errorf("no branding_uploaded activity with detail %q in %+v", "Uploaded logo as logo.svg", acts)
}

func (f *brFx) favicon(path string) brResp {
	f.t.Helper()
	c, rec := reviewCtxForPath(f.orgID, http.MethodGet, path, "", "reader", f.admin)
	return f.run(f.s.handleFavicon, c, rec)
}

func (f *brFx) configFavicon() string {
	f.t.Helper()
	c, rec := reviewCtxForPath(f.orgID, http.MethodGet, "/api/v1/config", "", "reader", f.admin)
	if err := f.s.handleGetConfig(c); err != nil {
		f.t.Fatal(err)
	}
	var b struct {
		Branding map[string]string `json:"branding"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		f.t.Fatalf("config %s: %v", rec.Body, err)
	}
	return b.Branding["branding_favicon"]
}

func TestBrandingSVGFaviconIsServed(t *testing.T) {
	f := newBrFx(t, "brfsvg")
	if got := f.configFavicon(); got != "" {
		t.Fatalf("branding_favicon before any upload = %q", got)
	}
	f.mustUpload("favicon", "favicon.svg", []byte(issueSVG))
	svg := f.stored("favicon.svg")
	if len(svg) == 0 {
		t.Fatal("favicon.svg not stored")
	}
	assertStrictSVG(t, svg)
	for _, p := range []string{"/favicon.ico", "/branding/favicon.ico"} {
		r := f.favicon(p)
		if r.code != http.StatusOK || r.ct != "image/svg+xml" || !bytes.Equal(r.body, svg) {
			t.Errorf("%s = %d %q (%d bytes), want 200 image/svg+xml with the stored bytes", p, r.code, r.ct, len(r.body))
		}
	}
	if got := f.configFavicon(); got != "/branding/favicon.ico" {
		t.Errorf("branding_favicon = %q, want /branding/favicon.ico", got)
	}
}

func TestBrandingPNGFaviconReplacesTheSVG(t *testing.T) {
	f := newBrFx(t, "brfpng")
	f.mustUpload("favicon", "favicon.svg", []byte(issueSVG))
	f.mustUpload("favicon", "favicon.png", testPNG)
	if f.stored("favicon.svg") != nil {
		t.Error("favicon.svg was not removed by the PNG upload")
	}
	r := f.favicon("/favicon.ico")
	if r.code != http.StatusOK || r.ct != "image/png" || !bytes.Equal(r.body, testPNG) {
		t.Errorf("/favicon.ico = %d %q, want 200 image/png", r.code, r.ct)
	}
	if got := f.configFavicon(); got != "/branding/favicon.ico" {
		t.Errorf("branding_favicon = %q", got)
	}
}

func TestBrandingLegacySVGFaviconWinsOverPNG(t *testing.T) {
	f := newBrFx(t, "brflegacy")
	ctx := context.Background()
	if err := f.s.blobs.Put(ctx, f.uuid, "branding/favicon.png", testPNG); err != nil {
		t.Fatal(err)
	}
	svg := []byte(issueSVG)
	if err := f.s.blobs.Put(ctx, f.uuid, "branding/favicon.svg", svg); err != nil {
		t.Fatal(err)
	}
	r := f.favicon("/favicon.ico")
	if r.code != http.StatusOK || r.ct != "image/svg+xml" || !bytes.Equal(r.body, svg) {
		t.Errorf("/favicon.ico = %d %q, want the SVG", r.code, r.ct)
	}
}

func TestBrandingFaviconWithNothingStoredIs404(t *testing.T) {
	f := newBrFx(t, "brf404")
	if r := f.favicon("/favicon.ico"); r.code != http.StatusNotFound {
		t.Errorf("/favicon.ico = %d", r.code)
	}
}
