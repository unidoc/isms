"""E2E (#526): the Access log tab and the retention setting.

CI's server has no SMTP, so no visitor can sign in and the log has no rows; the
rows, filters, paging and CSV content are covered by the Go tests and the node
tests. What only a browser shows against a server with no mail:

  - the Access log tab opens (also through ?tab=access) and shows its empty state;
  - the filters render;
  - Download CSV produces a file that starts with the header line;
  - the retention select in Settings shows 3, saves 5 and still shows 5 after a
    reload (and is put back to 3).

Requires: pip install playwright && playwright install chromium
Run:      pytest tests/test_e2e_trust_center_access_log.py -v
"""
import pytest
from playwright.sync_api import expect

from test_e2e_browser import api, ADMIN, BASE, ORG, pw_browser, tokens  # noqa: F401
from test_e2e_trust_center_manager import _page, open_manager

CSV_HEADER = ("time,action,visitor_id,visitor_email,visitor_name,visitor_company,visitor_erased,actor,item_kind,"
              "item_title,item_ref,item_public_id,version,content_hash,commit_hash,file_path,file_name,file_sha256,ip")


@pytest.fixture
def admin_page(pw_browser, tokens):
    ctx, p = _page(pw_browser, ADMIN)
    yield p
    ctx.close()


def test_access_log_tab_shows_the_empty_state_and_the_filters(admin_page):
    open_manager(admin_page)
    admin_page.locator('[data-trust-tab="access"]').click()
    assert "tab=access" in admin_page.url
    expect(admin_page.locator('[data-trust="access-empty"]')).to_be_visible(timeout=15000)
    for f in ("filter-visitor", "filter-item", "filter-action", "filter-since", "filter-until"):
        expect(admin_page.locator(f'[data-trust="{f}"]')).to_be_visible()
    expect(admin_page.locator('[data-trust="access-utc-hint"]')).to_contain_text("UTC")
    # The Visitors tab and the Settings tab are still there, in order.
    tabs = admin_page.locator("[data-trust-tab]").evaluate_all("els => els.map(e => e.getAttribute('data-trust-tab'))")
    assert tabs == ["content", "visitors", "requests", "access", "settings"]


def test_the_access_tab_opens_from_the_url(admin_page):
    open_manager(admin_page, "access")
    expect(admin_page.locator('[data-trust-tab="access"]')).to_have_attribute("aria-selected", "true")
    expect(admin_page.locator('[data-trust="access-empty"]')).to_be_visible(timeout=15000)


def test_download_csv_starts_with_the_header_line(admin_page):
    open_manager(admin_page, "access")
    expect(admin_page.locator('[data-trust="access-empty"]')).to_be_visible(timeout=15000)
    with admin_page.expect_download() as dl:
        admin_page.locator('[data-trust="access-csv"]').click()
    d = dl.value
    assert d.suggested_filename.startswith("trust-access-log-") and d.suggested_filename.endswith(".csv"), d.suggested_filename
    with open(d.path(), encoding="utf-8") as f:
        assert f.read().splitlines()[0] == CSV_HEADER


def test_retention_defaults_to_3_saves_5_and_survives_a_reload(admin_page, tokens):
    t = tokens["admin"]
    try:
        open_manager(admin_page, "settings")
        sel = admin_page.locator('[data-trust="retention"]')
        expect(sel).to_have_value("3", timeout=15000)
        sel.select_option("5")
        admin_page.locator('[data-trust="save"]').click()
        expect(admin_page.locator('[data-trust="saved"]')).to_be_visible()
        admin_page.reload()
        expect(admin_page.locator('[data-trust="retention"]')).to_have_value("5", timeout=15000)
        assert api("get", "/trust-center/settings", t, expect_status=200).json()["access_log_retention_years"] == 5
    finally:
        api("put", "/trust-center/settings", t, json={"access_log_retention_years": 3})
