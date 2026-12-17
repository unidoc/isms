"""E2E: the document Export dialog.

CI has no UniDoc licence key, so the server's answers are controlled in the
browser with page.route, registered before navigation: /config reports the
licensed formats, the versions list is fake (one version WITHOUT a number and
one labelled), and the export endpoint records the request and answers with a
small fake file or a 403. Everything else is the real app against the real
server.

What this pins: the button shows only when a format is licensed and sits before
Print; the dialog offers the licensed formats and the versions; a chosen
version is sent by its id (`version_id`, never the label, because a version can
have an empty label and "" means the current copy); the file is saved; a refusal
(not licensed, or over the export limit) is shown as a toast and keeps the
dialog open; characters the server's PDF fonts could not print are reported in a
warning after the file is saved; Cancel and Esc close it without a request, and
also cancel a running export (no more drawing, no request, a request on its way
aborted, Download ready again on reopening); a reader can export; with Mermaid
diagrams in the document the browser draws each one as a PNG and sends it as a
multipart `diagram` part named by the diagram's hash (the diagram list and the
export are stubbed, so no licence or server rendering is involved); the stub
answers X-Export-Missing-Diagrams as the server does, and the dialog warns from
it (a diagram that cannot be drawn, a refused set, an unreadable list, a picture
whose hash went stale).

Own file to keep the monolithic test_e2e_browser.py free of per-branch conflicts.

Requires: pip install playwright && playwright install chromium
Run:      pytest tests/test_e2e_export_dialog.py -v
"""
import json
import os
import re
import struct
import zlib
import time
from urllib.parse import parse_qs, urlparse

import pytest
from playwright.sync_api import expect

from test_e2e_browser import api, do_login, ADMIN, R1, BASE, ORG, pw_browser, tokens  # noqa: F401

DOC = "iso27001-4-1"
DOC_URL = f"{BASE}/{ORG}/documents/{DOC}"

PDF_TYPE = "application/pdf"
DOCX_TYPE = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
DENIED = {
    "message": "PDF export is not available on this server",
    "code": "export_not_licensed",
    "params": {"value": "PDF"},
}

RATE_LIMITED = {
    "message": "export limit reached, try again in 30 min",
    "code": "export_rate_limited",
    "params": {"count": "30"},
}

DAY = 86400

HASH = "ab" * 32
FLOWCHART = "graph TD\n  A[Chief Executive] --> B[Security Officer]"


def versions_payload():
    """The shape of GET /documents/:id/versions: {"data": [...]}, newest first."""
    now = int(time.time())
    base = {
        "organization_id": 1, "document_id": DOC, "commit_hash": "0" * 40,
        "file_path": "documents/x.md", "content_hash": "", "message": "",
        "owner": "", "review_cycle_months": 0, "created_by": "e2e-admin@test.local",
    }
    return {"data": [
        dict(base, id=41, version="", created_at=now - DAY),
        dict(base, id=42, version="1.0", created_at=now - 2 * DAY),
    ]}


class Server:
    """What the page.route handlers saw and what they answer."""

    def __init__(self, formats, deny=False, filename="iso27001-4-1.pdf", content_type=PDF_TYPE,
                 deny_status=403, deny_body=None, unprintable=None, diagrams=None,
                 post_invalid=False, diagrams_status=200, hold_diagrams=False, doc_diagrams=None,
                 stale=False, hold_export=False):
        self.formats = formats
        self.deny = deny
        self.deny_status = deny_status
        self.deny_body = deny_body or DENIED
        self.unprintable = unprintable  # X-Export-Unprintable-Characters, or None
        self.filename = filename
        self.content_type = content_type
        self.diagrams = diagrams or []  # [{hash, source}] the diagram list answers with
        self.post_invalid = post_invalid  # answer the multipart POST with 400 export_diagram_invalid
        self.diagrams_status = diagrams_status  # status of the diagram list
        self.hold_diagrams = hold_diagrams  # leave the diagram list unanswered until release()
        self.held = None
        # The diagrams the document holds, as the server counts them: by default the
        # list's hashes (doc_diagrams = a count when the list is unreadable).
        self.doc_diagrams = doc_diagrams
        self.stale = stale  # every picture's hash no longer matches (the diagram was edited)
        self.hold_export = hold_export  # leave the export unanswered until release_export()
        self.held_export = None
        self.requests = []  # export request URLs
        self.calls = []  # export requests: method, content type and body

    def answer_diagrams(self, route):
        if self.diagrams_status != 200:
            route.fulfill(status=self.diagrams_status, content_type="application/json",
                          body=json.dumps({"message": "boom"}))
            return
        route.fulfill(status=200, content_type="application/json", body=json.dumps({"diagrams": self.diagrams}))

    def release(self):
        """Answer a held diagram list."""
        route, self.held = self.held, None
        self.answer_diagrams(route)

    def release_export(self):
        """Answer a held export; the browser may have aborted it meanwhile."""
        route, self.held_export = self.held_export, None
        try:
            self.answer_export(route)
        except Exception:
            pass

    def missing(self, req):
        """X-Export-Missing-Diagrams as the server counts it: distinct diagrams
        without a usable picture (all of them for a GET)."""
        if self.doc_diagrams is not None:
            total, hashes = self.doc_diagrams, set()
        else:
            hashes = {d["hash"] for d in self.diagrams}
            total = len(hashes)
        if req.method == "POST" and not self.stale:
            sent = {f for _, f, _ in multipart_parts(self.calls[-1])}
            return total - len(hashes & sent)
        return total

    def answer_export(self, route):
        req = route.request
        headers = {"Content-Disposition": f'attachment; filename="{self.filename}"'}
        if self.unprintable is not None:
            headers["X-Export-Unprintable-Characters"] = self.unprintable
        missing = self.missing(req)
        if missing > 0:
            headers["X-Export-Missing-Diagrams"] = str(missing)
        route.fulfill(
            status=200, content_type=self.content_type,
            headers=headers,
            body=b"%PDF-1.4 fake" if self.content_type == PDF_TYPE else b"PK\x03\x04fake",
        )

    def query(self, i=-1):
        return parse_qs(urlparse(self.requests[i]).query)

    def install(self, page):
        def config(route):
            resp = route.fetch()
            body = resp.json()
            body["export_formats"] = self.formats
            route.fulfill(response=resp, json=body)

        def versions(route):
            route.fulfill(status=200, content_type="application/json", body=json.dumps(versions_payload()))

        def diagram_list(route):
            if self.hold_diagrams:
                self.held = route
                return
            self.answer_diagrams(route)

        def export(route):
            self.requests.append(route.request.url)
            req = route.request
            self.calls.append({"method": req.method, "type": req.headers.get("content-type", ""),
                               "body": req.post_data_buffer})
            if self.post_invalid and req.method == "POST":
                route.fulfill(status=400, content_type="application/json",
                              body=json.dumps({"message": "diagram pictures must be PNG files", "code": "export_diagram_invalid"}))
                return
            if self.deny:
                headers = {"Retry-After": "1800"} if self.deny_status == 429 else {}
                route.fulfill(status=self.deny_status, content_type="application/json",
                              headers=headers, body=json.dumps(self.deny_body))
                return
            if self.hold_export:
                self.held_export = route
                return
            self.answer_export(route)

        page.route("**/api/v1/config*", config)
        page.route(re.compile(r".*/api/v1/documents/[^/]+/versions(\?.*)?$"), versions)
        page.route(re.compile(r".*/api/v1/documents/[^/]+/export(\?.*)?$"), export)
        page.route(re.compile(r".*/api/v1/documents/[^/]+/export/diagrams(\?.*)?$"), diagram_list)


@pytest.fixture
def page(pw_browser, tokens):
    ctx = pw_browser.new_context(viewport={"width": 1440, "height": 900}, accept_downloads=True)
    p = ctx.new_page()
    do_login(p, ADMIN[0], ADMIN[1])
    yield p
    ctx.close()


@pytest.fixture
def reader_page(pw_browser, tokens):
    ctx = pw_browser.new_context(viewport={"width": 1440, "height": 900}, accept_downloads=True)
    p = ctx.new_page()
    do_login(p, R1[0], R1[1])
    yield p
    ctx.close()


def open_doc(page, srv):
    srv.install(page)
    page.goto(DOC_URL)
    expect(page.get_by_role("button", name="Print document")).to_be_visible(timeout=20000)


def export_button(page):
    return page.get_by_role("button", name="Export", exact=True)


def open_dialog(page):
    export_button(page).click()
    dialog = page.locator("div.fixed.inset-0.z-50").filter(has=page.get_by_role("heading", name="Export document"))
    expect(dialog).to_be_visible(timeout=10000)
    return dialog


def download_button(dialog):
    return dialog.get_by_role("button", name="Download", exact=True)


def version_options(dialog):
    sel = dialog.locator("#export-version")
    return sel.locator("option").evaluate_all("els => els.map(e => [e.value, e.textContent.trim()])")


class TestExportDialog:

    # 1
    def test_hidden_when_nothing_is_licensed(self, page):
        open_doc(page, Server(formats=[]))
        expect(export_button(page)).to_have_count(0)
        expect(page.get_by_role("button", name="Print document")).to_be_visible()

    # 2
    def test_visible_with_formats_and_versions(self, page):
        open_doc(page, Server(formats=["pdf", "docx"]))
        expect(export_button(page)).to_be_visible(timeout=10000)
        # Export is the button immediately before Print in the toolbar.
        names = page.locator("div.sticky button").evaluate_all(
            "els => els.map(e => (e.textContent || '').trim() || e.getAttribute('title') || '')")
        assert "Export" in names and "Print document" in names, names
        assert names.index("Export") + 1 == names.index("Print document"), names

        dialog = open_dialog(page)
        radios = dialog.get_by_role("radio")
        expect(radios).to_have_count(2)
        expect(dialog.get_by_role("radio", name="PDF")).to_be_checked()
        expect(dialog.get_by_role("radio", name="DOCX")).not_to_be_checked()

        # The versions arrive after the dialog opens; evaluate_all does not
        # wait, so wait for them before reading the options.
        expect(dialog.locator("#export-version option")).to_have_count(3)
        opts = version_options(dialog)
        assert [o[0] for o in opts] == ["", "41", "42"], opts
        assert opts[0][1] == "Current version"
        assert opts[1][1].startswith("No version number —"), opts[1]
        assert opts[2][1].startswith("1.0 —"), opts[2]
        assert len({o[0] for o in opts}) == len(opts), "two options share a value"

    # 3
    def test_download_current_pdf(self, page):
        srv = Server(formats=["pdf", "docx"], filename="iso27001-4-1.pdf")
        open_doc(page, srv)
        dialog = open_dialog(page)
        with page.expect_download(timeout=10000) as dl:
            download_button(dialog).click()
        assert dl.value.suggested_filename == "iso27001-4-1.pdf"
        assert len(srv.requests) == 1
        q = srv.query()
        assert q.get("format") == ["pdf"], q
        assert "version" not in q and "version_id" not in q, q
        expect(dialog).to_have_count(0)

    # 4: the regression: a version with an empty label
    def test_download_version_without_a_number_as_docx(self, page):
        srv = Server(formats=["pdf", "docx"], filename="iso27001-4-1-2026-11-17.docx", content_type=DOCX_TYPE)
        open_doc(page, srv)
        dialog = open_dialog(page)
        dialog.get_by_role("radio", name="DOCX").check()
        dialog.locator("#export-version").select_option(value="41")
        with page.expect_download(timeout=10000) as dl:
            download_button(dialog).click()
        assert dl.value.suggested_filename == "iso27001-4-1-2026-11-17.docx"
        q = srv.query()
        assert q.get("format") == ["docx"] and q.get("version_id") == ["41"], q
        assert "version" not in q, f"the label parameter must not be sent: {q}"
        expect(dialog).to_have_count(0)

    # 5
    def test_download_labelled_version(self, page):
        srv = Server(formats=["pdf"], filename="iso27001-4-1-v1.0.pdf")
        open_doc(page, srv)
        dialog = open_dialog(page)
        dialog.locator("#export-version").select_option(value="42")
        with page.expect_download(timeout=10000) as dl:
            download_button(dialog).click()
        assert dl.value.suggested_filename == "iso27001-4-1-v1.0.pdf"
        q = srv.query()
        assert q.get("version_id") == ["42"] and "version" not in q, q
        # With one licensed format only that format is offered.
        expect(dialog).to_have_count(0)

    # 6
    def test_refusal_shows_a_toast_and_keeps_the_dialog_open(self, page):
        srv = Server(formats=["pdf", "docx"], deny=True)
        open_doc(page, srv)
        downloads = []
        page.on("download", lambda d: downloads.append(d))
        dialog = open_dialog(page)
        download_button(dialog).click()
        toast = page.get_by_text("Export failed")
        expect(toast.first).to_be_visible(timeout=10000)
        expect(page.get_by_text("PDF export is not available on this server").first).to_be_visible()
        expect(dialog).to_be_visible()
        expect(download_button(dialog)).to_be_enabled()
        page.wait_for_timeout(1500)  # a download would have fired by now
        assert downloads == [], downloads
        assert len(srv.requests) == 1

    # 6b: over the export limit
    def test_rate_limit_shows_when_to_retry(self, page):
        srv = Server(formats=["pdf", "docx"], deny=True, deny_status=429, deny_body=RATE_LIMITED)
        open_doc(page, srv)
        dialog = open_dialog(page)
        download_button(dialog).click()
        expect(page.get_by_text("export limit reached, try again in 30 min").first).to_be_visible(timeout=10000)
        expect(dialog).to_be_visible()
        expect(download_button(dialog)).to_be_enabled()

    # 6c: the file is saved, then a warning names the unprintable characters
    def test_unprintable_characters_warn_after_saving(self, page):
        srv = Server(formats=["pdf", "docx"], unprintable="8")
        open_doc(page, srv)
        dialog = open_dialog(page)
        with page.expect_download(timeout=10000) as dl:
            download_button(dialog).click()
        assert dl.value.suggested_filename == "iso27001-4-1.pdf"
        expect(dialog).to_have_count(0)
        expect(page.get_by_text("8 characters are not in the server's PDF fonts").first).to_be_visible(timeout=10000)

    # 6d: no header, no warning
    def test_no_warning_for_a_faithful_pdf(self, page):
        srv = Server(formats=["pdf"])
        open_doc(page, srv)
        dialog = open_dialog(page)
        with page.expect_download(timeout=10000):
            download_button(dialog).click()
        expect(dialog).to_have_count(0)
        page.wait_for_timeout(1000)
        expect(page.get_by_text("not in the server's PDF fonts")).to_have_count(0)

    # 7
    def test_cancel_and_escape_close_without_a_request(self, page):
        srv = Server(formats=["pdf", "docx"])
        open_doc(page, srv)
        dialog = open_dialog(page)
        dialog.get_by_role("button", name="Cancel", exact=True).click()
        expect(dialog).to_have_count(0)
        dialog = open_dialog(page)
        page.keyboard.press("Escape")
        expect(dialog).to_have_count(0)
        assert srv.requests == []

    # 7b: Esc while the diagrams are prepared cancels the export, as Cancel does.
    def test_escape_while_preparing_sends_nothing(self, page):
        srv = Server(formats=["pdf"], diagrams=[{"hash": HASH, "source": FLOWCHART}], hold_diagrams=True)
        open_doc(page, srv)
        downloads = []
        page.on("download", lambda d: downloads.append(d))
        dialog = open_dialog(page)
        download_button(dialog).click()
        expect(dialog.get_by_role("button", name="Preparing diagrams...")).to_be_visible(timeout=10000)
        page.keyboard.press("Escape")
        expect(dialog).to_have_count(0)
        page.wait_for_timeout(300)
        assert srv.held is not None, "the diagram list was never asked for"
        srv.release()
        page.wait_for_timeout(4000)  # drawing and a request would have happened by now
        assert srv.requests == [], srv.requests
        assert downloads == [], downloads


# 8
class TestExportAsReader:

    def test_reader_can_export_the_current_pdf(self, reader_page):
        page = reader_page
        srv = Server(formats=["pdf"], filename="iso27001-4-1.pdf")
        open_doc(page, srv)
        expect(export_button(page)).to_be_visible(timeout=10000)
        dialog = open_dialog(page)
        with page.expect_download(timeout=10000) as dl:
            download_button(dialog).click()
        assert dl.value.suggested_filename == "iso27001-4-1.pdf"
        q = srv.query()
        assert q.get("format") == ["pdf"] and "version_id" not in q, q


def multipart_parts(call):
    """The parts of a recorded multipart request: [(field name, file name, bytes)]."""
    m = re.search(r"boundary=(.+)$", call["type"])
    assert m, call["type"]
    out = []
    for chunk in call["body"].split(b"--" + m.group(1).encode())[1:-1]:
        head, _, data = chunk.partition(b"\r\n\r\n")
        name = re.search(rb'name="([^"]*)"', head)
        fname = re.search(rb'filename="([^"]*)"', head)
        out.append((name.group(1).decode(), fname.group(1).decode() if fname else None, data[:-2]))
    return out


def png_corner_alpha(png):
    """(colour type, alpha of the top-left pixel) of an 8-bit RGBA PNG.

    The first pixel of the first row has no left or upper neighbour, so every
    PNG filter leaves its bytes as they are: no unfiltering is needed."""
    assert png[:8] == b"\x89PNG\r\n\x1a\n"
    pos, idat, ctype, depth = 8, b"", None, None
    while pos < len(png):
        n, kind = struct.unpack(">I4s", png[pos:pos + 8])
        body = png[pos + 8:pos + 8 + n]
        if kind == b"IHDR":
            depth, ctype = body[8], body[9]
        elif kind == b"IDAT":
            idat += body
        pos += 12 + n
    assert depth == 8, depth
    if ctype != 6:
        return ctype, None
    row = zlib.decompress(idat)
    return ctype, row[1 + 3]  # skip the filter byte; R, G, B, then A


class TestExportDiagrams:

    def test_diagrams_are_drawn_and_sent_as_png_parts(self, page):
        srv = Server(formats=["pdf"], diagrams=[{"hash": HASH, "source": FLOWCHART}])
        open_doc(page, srv)
        dialog = open_dialog(page)
        with page.expect_download(timeout=30000) as dl:
            download_button(dialog).click()
        assert dl.value.suggested_filename == "iso27001-4-1.pdf"
        assert len(srv.calls) == 1
        call = srv.calls[0]
        assert call["method"] == "POST" and call["type"].startswith("multipart/form-data"), call["type"]
        parts = multipart_parts(call)
        assert [(n, f) for n, f, _ in parts] == [("diagram", HASH)], parts
        png = parts[0][2]
        assert png.startswith(b"\x89PNG"), png[:8]
        # A transparent background: RGBA, and the corner (empty space) has no alpha.
        assert png_corner_alpha(png) == (6, 0), png_corner_alpha(png)
        out = os.environ.get("ISMS_TEST_PNG_OUT")
        if out:
            with open(out, "wb") as fh:
                fh.write(png)
        assert srv.query()["format"] == ["pdf"]
        expect(page.get_by_text("could not be drawn")).to_have_count(0)

    def test_a_diagram_that_cannot_be_drawn_is_left_out_with_a_warning(self, page):
        srv = Server(formats=["pdf"], diagrams=[{"hash": HASH, "source": "flowchart ???"}])
        open_doc(page, srv)
        dialog = open_dialog(page)
        with page.expect_download(timeout=30000):
            download_button(dialog).click()
        assert [c["method"] for c in srv.calls] == ["GET"], srv.calls
        expect(page.get_by_text("1 diagram could not be drawn and shows a placeholder in the file.").first).to_be_visible(timeout=10000)

    def test_one_bad_diagram_does_not_stop_the_good_one(self, page):
        other = "cd" * 32
        srv = Server(formats=["pdf"], diagrams=[{"hash": HASH, "source": "flowchart ???"}, {"hash": other, "source": FLOWCHART}])
        open_doc(page, srv)
        dialog = open_dialog(page)
        with page.expect_download(timeout=30000):
            download_button(dialog).click()
        parts = multipart_parts(srv.calls[0])
        assert [(n, f) for n, f, _ in parts] == [("diagram", other)], parts
        expect(page.get_by_text("1 diagram could not be drawn").first).to_be_visible(timeout=10000)

    def test_no_diagrams_is_the_plain_get(self, page):
        srv = Server(formats=["pdf"], diagrams=[])
        open_doc(page, srv)
        dialog = open_dialog(page)
        with page.expect_download(timeout=10000):
            download_button(dialog).click()
        assert [c["method"] for c in srv.calls] == ["GET"], srv.calls
        expect(page.get_by_text("could not be drawn")).to_have_count(0)

    def test_real_diagrams_are_drawn_as_valid_pngs(self, page):
        """C4 (xlink:href without a namespace), a non-breaking space and a very wide
        diagram all go through the real rasterizer path."""
        c4 = ('C4Context\n  title System context\n  Person(user, "Auditor", "Reads the policy")\n'
              '  System(app, "ISMS", "Holds the documents")\n  Rel(user, app, "Reads")')
        seq = "sequenceDiagram\n  Alice->>Bob: Hello#nbsp;World\n  Bob-->>Alice: Fine"
        wide = "graph LR\n" + "\n".join(f"  N{i}[Node number {i}] --> N{i + 1}[Node number {i + 1}]" for i in range(40))
        hashes = ["11" * 32, "22" * 32, "33" * 32]
        srv = Server(formats=["pdf"], diagrams=[{"hash": h, "source": s}
                                                for h, s in zip(hashes, [c4, seq, wide])])
        open_doc(page, srv)
        dialog = open_dialog(page)
        with page.expect_download(timeout=60000):
            download_button(dialog).click()
        parts = multipart_parts(srv.calls[0])
        assert [(n, f) for n, f, _ in parts] == [("diagram", h) for h in hashes], [(n, f) for n, f, _ in parts]
        for _, f, png in parts:
            assert png.startswith(b"\x89PNG"), f
            w, h = struct.unpack(">II", png[16:24])
            assert 1 <= w <= 4000 and 1 <= h <= 4000, (f, w, h)
        page.wait_for_timeout(500)
        expect(page.get_by_text("could not be drawn")).to_have_count(0)

    def test_a_refused_set_is_retried_as_a_get_and_counted(self, page):
        srv = Server(formats=["pdf"], post_invalid=True,
                     diagrams=[{"hash": "11" * 32, "source": FLOWCHART}, {"hash": "22" * 32, "source": FLOWCHART}])
        open_doc(page, srv)
        dialog = open_dialog(page)
        with page.expect_download(timeout=30000):
            download_button(dialog).click()
        assert [c["method"] for c in srv.calls] == ["POST", "GET"], srv.calls
        expect(page.get_by_text("2 diagrams could not be drawn and show a placeholder in the file.").first).to_be_visible(timeout=10000)

    def test_an_unreadable_diagram_list_exports_with_a_warning(self, page):
        srv = Server(formats=["pdf"], diagrams_status=500, doc_diagrams=2)
        open_doc(page, srv)
        dialog = open_dialog(page)
        with page.expect_download(timeout=30000):
            download_button(dialog).click()
        assert [c["method"] for c in srv.calls] == ["GET"], srv.calls
        expect(page.get_by_text("2 diagrams could not be drawn and show a placeholder in the file.").first).to_be_visible(timeout=10000)

    def test_cancel_while_preparing_sends_nothing(self, page):
        srv = Server(formats=["pdf"], diagrams=[{"hash": HASH, "source": FLOWCHART}], hold_diagrams=True)
        open_doc(page, srv)
        downloads = []
        page.on("download", lambda d: downloads.append(d))
        dialog = open_dialog(page)
        download_button_busy = dialog.get_by_role("button", name="Preparing diagrams...")
        dialog.get_by_role("button", name="Download", exact=True).click()
        expect(download_button_busy).to_be_visible(timeout=10000)
        dialog.get_by_role("button", name="Cancel", exact=True).click()
        expect(dialog).to_have_count(0)
        page.wait_for_timeout(300)
        assert srv.held is not None, "the diagram list was never asked for"
        srv.release()
        page.wait_for_timeout(4000)  # drawing and a request would have happened by now
        assert srv.requests == [], srv.requests
        assert downloads == [], downloads
        expect(page.get_by_text("Export failed")).to_have_count(0)

    def test_a_stale_picture_is_warned_about(self, page):
        """The diagram was edited between the list and the export: the server
        prints a placeholder for it and says so in X-Export-Missing-Diagrams."""
        srv = Server(formats=["pdf"], diagrams=[{"hash": HASH, "source": FLOWCHART}], stale=True)
        open_doc(page, srv)
        dialog = open_dialog(page)
        with page.expect_download(timeout=30000):
            download_button(dialog).click()
        assert [c["method"] for c in srv.calls] == ["POST"], srv.calls
        expect(page.get_by_text("1 diagram could not be drawn and shows a placeholder in the file.").first).to_be_visible(timeout=10000)

    def test_cancel_then_reopen_is_ready_at_once(self, page):
        srv = Server(formats=["pdf"], diagrams=[{"hash": HASH, "source": FLOWCHART}], hold_diagrams=True)
        open_doc(page, srv)
        dialog = open_dialog(page)
        download_button(dialog).click()
        expect(dialog.get_by_role("button", name="Preparing diagrams...")).to_be_visible(timeout=10000)
        dialog.get_by_role("button", name="Cancel", exact=True).click()
        expect(dialog).to_have_count(0)
        dialog = open_dialog(page)
        expect(download_button(dialog)).to_be_enabled(timeout=2000)
        srv.release()  # the old run's list arrives late and changes nothing
        page.wait_for_timeout(3000)
        expect(download_button(dialog)).to_be_enabled()
        assert srv.requests == [], srv.requests

    def test_cancel_while_downloading_aborts_the_request(self, page):
        srv = Server(formats=["pdf"], diagrams=[{"hash": HASH, "source": FLOWCHART}], hold_export=True)
        open_doc(page, srv)
        downloads, failed = [], []
        page.on("download", lambda d: downloads.append(d))
        page.on("requestfailed", lambda r: failed.append(r.url) if "/export?" in r.url else None)
        dialog = open_dialog(page)
        download_button(dialog).click()
        expect(dialog.get_by_role("button", name="Downloading...")).to_be_visible(timeout=30000)
        for _ in range(50):  # the POST reaches the route a moment after the label changes
            if srv.held_export is not None:
                break
            page.wait_for_timeout(100)
        assert srv.held_export is not None, "the export request was never sent"
        dialog.get_by_role("button", name="Cancel", exact=True).click()
        expect(dialog).to_have_count(0)
        page.wait_for_timeout(500)
        assert len(failed) == 1, failed  # aborted by the browser
        srv.release_export()
        page.wait_for_timeout(1500)
        assert downloads == [], downloads
        assert [c["method"] for c in srv.calls] == ["POST"], srv.calls
        expect(page.get_by_text("Export failed")).to_have_count(0)
