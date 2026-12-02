"""E2E (#527): access requests for restricted trust center items.

CI's server has no SMTP, so a visitor can never sign in for real and a request
can never be confirmed by mail. The PUBLIC part therefore answers the trust API in
the browser with page.route, registered before navigation: a small stand-in keeps
the visitor's requests and answers the visitor, items, requests and document
routes the way the real server does. Everything else is the real app (the built
page, the i18n files) against the real server.

What the public part pins: a signed-in visitor asks for a restricted document, the
panel sends the right body, the item reads "Requested"; once a manager approves
(the stand-in flips the state) the item opens like a gated one, with its end date.

The MANAGER part runs against the real server: the Requests tab and the Inbox tab
for the admin, and no Inbox tab for a reader.

Own slug, no organization needed for the public part: every trust call for it is
mocked.

Requires: pip install playwright && playwright install chromium
Run:      pytest tests/test_e2e_trust_center_requests.py -v
"""
import json
import re
import time

from playwright.sync_api import expect

from test_e2e_browser import api, do_login, ADMIN, R1, BASE, ORG, pw_browser, tokens  # noqa: F401

SLUG = "req-e2e"
RESTRICTED_DOC = "33333333-3333-4333-8333-333333333333"
PUBLIC_DOC = "11111111-1111-4111-8111-111111111111"
VISITOR = {"email": "ada@auditco.test", "name": "Ada", "company": "Audit Co"}
DAY = 86400


class FakeTrust:
    def __init__(self, signed_in=True):
        self.signed_in = signed_in
        self.session_bodies = []
        self.requests = []
        self.post_bodies = []
        self.granted = False
        # The end instant: 00:00 UTC of a day in the future, so "until" is the day before.
        self.end = (int(time.time()) // DAY + 30) * DAY

    def items(self):
        return [
            {"id": PUBLIC_DOC, "kind": "document", "section": "", "sort_order": 1, "access_level": "public",
             "title": "Public Policy", "version": "1.0", "approved_at": 1760000000, "content_hash": "a" * 64},
            {"id": RESTRICTED_DOC, "kind": "document", "section": "", "sort_order": 2, "access_level": "restricted",
             "title": "Penetration test", "version": "1.0", "approved_at": 1760000000, "content_hash": "b" * 64},
        ]

    def approve(self):
        self.granted = True
        for r in self.requests:
            for it in r["items"]:
                it.update(status="approved", expires_at=self.end, decided_at=int(time.time()))

    def handle(self, route):
        req = route.request
        path = req.url.split("/api/v1/trust/" + SLUG, 1)[1].split("?")[0]

        def send(status, body):
            route.fulfill(status=status, content_type="application/json", body=json.dumps(body))

        not_found = {"message": "item not found", "code": "not_found"}
        if path == "":
            send(200, {"title": "", "security_contact": "sec@acme.test", "branding_name": "Acme",
                       "branding_color": "", "default_locale": "en", "show_powered_by": False,
                       "overview": None, "visitor_sign_in": True, "nda_required": False})
        elif path == "/items":
            send(200, self.items())
        elif path == "/visitor":
            send(200, {"visitor": VISITOR, "nda": {"status": "none"}} if self.signed_in else {"visitor": None, "nda": None})
        elif path == "/visitor/link/inspect":
            # A link that came from the request form: the profile is already known.
            send(200, {"email": VISITOR["email"], "needs_profile": False})
        elif path == "/visitor/session":
            self.session_bodies.append(json.loads(req.post_data or "{}"))
            self.signed_in = True
            self.requests.append({"id": 1, "created_at": int(time.time()), "reason": "auditor", "message": "",
                                  "status": "pending", "items": [{"item_id": RESTRICTED_DOC, "kind": "document",
                                  "title": "Penetration test", "status": "pending", "expires_at": None, "decided_at": None}]})
            send(200, {"visitor": VISITOR, "nda": {"status": "none"},
                       "request": {"status": "created", "request": self.requests[0]}})
        elif path == "/requests" and req.method == "GET":
            send(200, self.requests) if self.signed_in else send(404, not_found)
        elif path == "/requests" and req.method == "POST":
            body = json.loads(req.post_data or "{}")
            self.post_bodies.append(body)
            titles = {i["id"]: i["title"] for i in self.items()}
            request = {"id": len(self.requests) + 1, "created_at": int(time.time()), "reason": body["reason"],
                       "message": body["message"], "status": "pending",
                       "items": [{"item_id": i, "kind": "document", "title": titles[i], "status": "pending",
                                  "expires_at": None, "decided_at": None} for i in body["items"]]}
            self.requests.append(request)
            send(201, {"status": "created", "request": request})
        elif path.startswith("/documents/"):
            doc = path.rsplit("/", 1)[1]
            if doc == PUBLIC_DOC or (doc == RESTRICTED_DOC and self.granted):
                send(200, {"id": doc, "title": "Penetration test", "version": "1.0", "approved_at": 1760000000,
                           "content_hash": "b" * 64, "html": "<p>The findings.</p>"})
            else:
                send(404, not_found)
        else:
            send(404, not_found)


def open_page(pw_browser, fake, path=""):
    ctx = pw_browser.new_context(viewport={"width": 1100, "height": 900})
    page = ctx.new_page()
    page.route(re.compile(r".*/api/v1/trust/" + SLUG + r"(/.*)?(\?.*)?$"), fake.handle)
    page.goto(f"{BASE}/{SLUG}/trust{path}")
    return ctx, page


def doc_row(page, title):
    return page.locator('[data-trust="row"]', has_text=title)


def test_signed_in_visitor_requests_a_restricted_document_and_reads_it_once_approved(pw_browser):
    fake = FakeTrust()
    ctx, page = open_page(pw_browser, fake)
    try:
        row = doc_row(page, "Penetration test")
        expect(row.locator('[data-trust="request-access"]')).to_have_text("Request access", timeout=15000)
        # With sign-in on, the restricted row asks for access instead of showing the contact.
        expect(row).not_to_contain_text("Contact")
        expect(doc_row(page, "Public Policy").locator('[data-trust="view"]')).to_be_visible()

        row.locator('[data-trust="request-access"]').click()
        panel = page.locator('[data-trust="request-panel"]')
        expect(panel).to_be_visible()
        # Signed in: no email, name or company are asked again.
        expect(panel.locator('[data-trust="request-email"]')).to_have_count(0)
        expect(panel.locator(f'[data-trust-item="{RESTRICTED_DOC}"]')).to_be_checked()
        panel.locator('[data-trust="request-submit"]').click()
        expect(panel.locator('[data-trust="request-error"]')).to_have_text("Choose a reason.")
        panel.locator('[data-trust="request-reason"]').select_option("auditor")
        panel.locator('[data-trust="request-message"]').fill("Annual supplier audit.")
        expect(panel.locator('[data-trust="request-count"]')).to_have_text("22 / 2000")
        panel.locator('[data-trust="request-submit"]').click()

        expect(page.locator('[data-trust="request-notice"]')).to_contain_text("Your request was sent")
        expect(panel).to_have_count(0)
        expect(row.locator('[data-trust="request-state"]')).to_have_text("Requested — waiting for a decision")
        expect(row.locator('[data-trust="request-access"]')).to_have_count(0)
        assert fake.post_bodies == [{"reason": "auditor", "message": "Annual supplier audit.", "items": [RESTRICTED_DOC]}]
        expect(page.locator('[data-trust="my-request"]')).to_have_count(1)

        # A manager approves: the item opens like a gated one, with its last day.
        fake.approve()
        page.reload()
        view = doc_row(page, "Penetration test").locator('[data-trust="view"]')
        expect(view).to_be_visible(timeout=15000)
        last_day = time.strftime("%b %-d, %Y", time.gmtime(fake.end - DAY))
        expect(doc_row(page, "Penetration test").locator('[data-trust="grant-note"]')).to_have_text(f"Access until {last_day}")
        view.click()
        expect(page.locator('[data-trust="doc-body"]')).to_contain_text("The findings.")
    finally:
        ctx.close()


def test_the_restricted_document_page_is_locked_with_a_request_action_until_approved(pw_browser):
    fake = FakeTrust()
    ctx, page = open_page(pw_browser, fake, f"/documents/{RESTRICTED_DOC}")
    try:
        locked = page.locator('[data-trust="locked"]')
        expect(locked).to_be_visible(timeout=15000)
        expect(locked.locator('[data-trust="request-access"]')).to_be_visible()
    finally:
        ctx.close()


def test_the_emailed_link_confirms_the_request_and_the_trust_page_says_so_once(pw_browser):
    """The link from the request form: no name or company asked again, then the banner."""
    fake = FakeTrust(signed_in=False)
    token = "ab" * 32
    ctx, page = open_page(pw_browser, fake, f"/sign-in#visitor_token={token}")
    try:
        expect(page.locator('[data-trust="confirm"]')).to_be_visible(timeout=15000)
        expect(page.locator('[data-trust="name"]')).to_have_count(0)
        expect(page.locator('[data-trust="company"]')).to_have_count(0)
        page.locator('[data-trust="confirm-submit"]').click()
        # In-app navigation to the trust page: the banner survives it.
        notice = page.locator('[data-trust="request-notice"]')
        expect(notice).to_contain_text("Your request was sent. We will email you when it has been decided.", timeout=15000)
        expect(doc_row(page, "Penetration test").locator('[data-trust="request-state"]')).to_have_text("Requested \u2014 waiting for a decision")
        assert fake.session_bodies == [{"token": token}]
        # Said once: a reload has no banner.
        page.reload()
        expect(page.locator('[data-trust="visitor"]')).to_be_visible(timeout=15000)
        expect(page.locator('[data-trust="request-notice"]')).to_have_count(0)
    finally:
        ctx.close()


def _page(pw_browser, creds, width=1440):
    ctx = pw_browser.new_context(viewport={"width": width, "height": 900})
    p = ctx.new_page()
    do_login(p, creds[0], creds[1])
    return ctx, p


def test_manager_requests_tab_shows_the_empty_state_and_the_visitors_tab_links_to_it(pw_browser, tokens):
    ctx, page = _page(pw_browser, ADMIN)
    try:
        page.goto(f"{BASE}/{ORG}/trust-center?tab=requests")
        tab = page.locator('[data-trust-tab="requests"]')
        expect(tab).to_be_visible(timeout=15000)
        expect(tab).to_have_attribute("aria-selected", "true")
        expect(page.locator('[data-trust="requests-empty"]')).to_have_text("No open access requests.", timeout=15000)
        # The tab sits between Visitors and Access log.
        order = page.locator("[data-trust-tab]").evaluate_all("els => els.map(e => e.getAttribute('data-trust-tab'))")
        assert order == ["content", "visitors", "requests", "access", "settings"]
        page.locator('[data-trust-filter="all"]').click()
        expect(page.locator('[data-trust="requests-empty"]')).to_have_text("No access requests yet.")
    finally:
        ctx.close()


def test_inbox_shows_the_trust_requests_tab_to_the_admin_only(pw_browser, tokens):
    ctx, page = _page(pw_browser, ADMIN)
    try:
        page.goto(f"{BASE}/{ORG}/inbox")
        tab = page.get_by_role("button", name=re.compile("^Trust requests"))
        expect(tab).to_be_visible(timeout=15000)
        tab.click()
        expect(page.get_by_text("No open trust center access requests.")).to_be_visible()
    finally:
        ctx.close()
    ctx, page = _page(pw_browser, R1)
    try:
        page.goto(f"{BASE}/{ORG}/inbox")
        expect(page.get_by_role("button", name=re.compile("^Comments"))).to_be_visible(timeout=15000)
        expect(page.get_by_role("button", name=re.compile("^Trust requests"))).to_have_count(0)
    finally:
        ctx.close()
