"""E2E (#523): topic cards, the FAQ and the updates on the public trust center page.

The trust API is answered in the browser with page.route, registered before
navigation, like test_e2e_trust_center_nda.py: the slug is made up and every
trust call for it is mocked. Everything else is the real app (the built page,
the i18n files) against the real server.

What this pins: the cards render as tiles with their bullets and a Source link;
clicking Source goes to that document's page in the app; the FAQ entries are
closed disclosures and one expands to show its answer; the updates are listed
newest first with the calendar day of the date string, and "Show all updates"
reveals the rest.

Requires: pip install playwright && playwright install chromium
Run:      pytest tests/test_e2e_trust_center_cards.py -v
"""
import json
import re

from playwright.sync_api import expect

from test_e2e_browser import BASE, pw_browser  # noqa: F401

SLUG = "cards-e2e"
POLICY = "11111111-1111-4111-8111-111111111111"
CARD, FAQ, UPDATES = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "cccccccc-cccc-4ccc-8ccc-cccccccccccc"


def row(id_, kind, **extra):
    return {"id": id_, "kind": kind, "section": "", "sort_order": 1, "access_level": "public",
            "version": "0.2", "approved_at": 1760000000, **extra}


ITEMS = [
    row(POLICY, "document", title="Information Security Policy", version="1.0", content_hash="d" * 64),
    row(CARD, "card", title="Encryption", items=[
        {"html": "Data is encrypted <strong>at rest</strong> and in transit", "source": None},
        {"html": "Keys are managed in a KMS", "source": {"id": POLICY, "title": "Information Security Policy"}},
    ]),
    row(FAQ, "faq", title="Common questions", entries=[
        {"question": "Where is data stored?", "html": "<p>In the EU, always.</p>"},
        {"question": "Do you encrypt backups?", "html": "<p>Yes.</p>"},
    ]),
    row(UPDATES, "update", title="Security updates", notices=[
        {"date": f"2026-11-{15 - i:02d}", "title": f"Notice {i}", "html": f"<p>body {i}</p>"} for i in range(7)
    ]),
]


def handle(route):
    req = route.request
    path = req.url.split("/api/v1/trust/" + SLUG, 1)[1].split("?")[0]

    def send(status, body):
        route.fulfill(status=status, content_type="application/json", body=json.dumps(body))

    if path == "":
        send(200, {"title": "", "security_contact": "sec@acme.test", "branding_name": "Acme",
                   "branding_color": "", "default_locale": "en", "show_powered_by": False,
                   "overview": None, "visitor_sign_in": False, "nda_required": False})
    elif path == "/items":
        send(200, ITEMS)
    elif path == "/visitor":
        send(200, {"visitor": None, "nda": None})
    elif path == f"/documents/{POLICY}":
        send(200, {"id": POLICY, "title": "Information Security Policy", "version": "1.0",
                   "approved_at": 1760000000, "content_hash": "d" * 64, "html": "<p>The policy text.</p>"})
    else:
        send(404, {"message": "item not found", "code": "not_found"})


def open_page(pw_browser):
    # West of UTC: new Date('2026-11-15') would be the 14th here.
    ctx = pw_browser.new_context(viewport={"width": 1100, "height": 900}, timezone_id="America/Los_Angeles")
    page = ctx.new_page()
    page.route(re.compile(r".*/api/v1/trust/" + SLUG + r"(/.*)?(\?.*)?$"), handle)
    page.goto(f"{BASE}/{SLUG}/trust")
    return ctx, page


def test_cards_faq_and_updates_render_and_work(pw_browser):
    ctx, page = open_page(pw_browser)
    try:
        cards = page.locator('[data-trust="cards"]')
        expect(cards).to_be_visible(timeout=15000)
        tile = cards.locator('[data-trust="card"]')
        expect(tile).to_have_count(1)
        expect(tile.locator('[data-trust="card-title"]')).to_have_text("Encryption")
        expect(tile.locator('[data-trust="card-item"]')).to_have_count(2)
        expect(tile.locator('[data-trust="card-item"]').first.locator("strong")).to_have_text("at rest")

        # The FAQ: closed disclosures; one expands.
        faq = page.locator('[data-trust="faq"]')
        expect(faq.locator('[data-trust="faq-title"]')).to_have_text("Common questions")
        entries = faq.locator('details[data-trust="faq-entry"]')
        expect(entries).to_have_count(2)
        expect(entries.first).not_to_have_attribute("open", re.compile(".*"))
        expect(faq.locator('[data-trust="faq-answer"]').first).not_to_be_visible()
        entries.first.locator("summary").click()
        expect(faq.locator('[data-trust="faq-answer"]').first).to_be_visible()
        expect(faq.locator('[data-trust="faq-answer"]').first).to_contain_text("In the EU, always.")

        # Updates: newest first, the calendar day as written, five shown, then all.
        updates = page.locator('[data-trust="updates"]')
        notices = updates.locator('[data-trust="notice"]')
        expect(notices).to_have_count(5)
        expect(notices.first.locator('[data-trust="notice-date"]')).to_have_text("Nov 15, 2026")
        expect(notices.first.locator('[data-trust="notice-title"]')).to_have_text("Notice 0")
        updates.locator('[data-trust="updates-toggle"]').click()
        expect(notices).to_have_count(7)

        # Source goes to that document's page in the app.
        tile.locator('[data-trust="card-source"]').click()
        expect(page).to_have_url(re.compile(rf"/{SLUG}/trust/documents/{POLICY}$"))
        expect(page.locator('[data-trust="doc-body"]')).to_contain_text("The policy text.")
    finally:
        ctx.close()
