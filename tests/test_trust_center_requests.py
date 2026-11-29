"""Trust center access requests (#527), the visitor side, over HTTP as far as CI's
server can go.

The CI server has no SMTP, so a request from a visitor who is not signed in
cannot send its sign-in link, and the rest of the flow (draft, mail, redeem,
signed-in create, merge, limit, status listing) is covered by the database tests
in internal/isms/api/trust_requests_visitor_pg_test.go against a fake SMTP sink.
What is checked here is the endpoint shape of a server WITHOUT mail: the form is
validated first (400), then refused as unavailable (503), and the listing and the
unsupported routes answer the single 404.

Everything runs in a DEDICATED organization with its trust center enabled; the
shared conftest organization must keep its trust center off.
"""
import uuid

import pytest
import requests

PASSWORD = "TestPass123!"


def _tag():
    return uuid.uuid4().hex[:8]


def _login(api_url, email, org=None):
    body = {"email": email, "password": PASSWORD}
    if org:
        body["organization"] = org
    r = requests.post(f"{api_url}/auth/login", json=body)
    assert r.status_code == 200, r.text
    return {"Authorization": f"Bearer {r.json()['token']}", "Content-Type": "application/json"}


@pytest.fixture(scope="module")
def rq(api_url):
    """A fresh organization with its trust center on and one restricted certification link."""
    t = _tag()
    slug = f"tcr-{t}"
    email = f"tcr-admin-{t}@isms-test.local"
    r = requests.post(f"{api_url}/auth/signup", json={"email": email, "password": PASSWORD, "name": "tcr"})
    assert r.status_code in (200, 201), r.text
    admin = _login(api_url, email)
    r = requests.post(f"{api_url}/organizations", headers=admin, json={"name": f"TC Requests {t}", "slug": slug})
    assert r.status_code in (200, 201), r.text
    admin = _login(api_url, email, slug)
    r = requests.put(f"{api_url}/trust-center/settings", headers=admin, json={"enabled": True, "title": "Requests"})
    assert r.status_code == 200, r.text
    s = requests.get(f"{api_url}/trust-center/settings", headers=admin).json()
    r = requests.post(f"{api_url}/trust-center/certifications", headers=admin, json={
        "label": "SOC 2 report", "link_type": "audit_report", "url": "https://example.com/soc2",
        "publish": True, "access_level": "restricted"})
    assert r.status_code == 201, r.text
    r2 = requests.post(f"{api_url}/trust-center/certifications", headers=admin, json={
        "label": "Gated pen test", "link_type": "penetration_test", "url": "https://example.com/pt",
        "publish": True, "access_level": "gated"})
    assert r2.status_code == 201, r2.text
    return {"slug": slug, "admin": admin, "item": r.json()["item"]["id"], "gated": r2.json()["item"]["id"],
            "mail": s["email_configured"]}


def _no_smtp_only(rq):
    if rq["mail"]:
        pytest.skip("this server can send mail; the assertions describe a server without it")


def _form(rq, **over):
    body = {"email": "someone@acme-corp.test", "name": "Ada", "company": "Acme", "reason": "auditor",
            "message": "for the audit", "items": [rq["item"]]}
    body.update(over)
    return body


def test_form_without_mail_is_unavailable_after_valid_input(api_url, rq):
    _no_smtp_only(rq)
    r = requests.post(f"{api_url}/trust/{rq['slug']}/requests", json=_form(rq))
    assert r.status_code == 503, r.text
    assert r.json()["code"] == "trust_sign_in_unavailable"
    assert "set-cookie" not in {k.lower() for k in r.headers}


def test_form_is_validated_before_anything_else(api_url, rq):
    url = f"{api_url}/trust/{rq['slug']}/requests"
    bad = {
        "bad reason": _form(rq, reason="friend"),
        "no reason": _form(rq, reason=""),
        "no items": _form(rq, items=[]),
        "21 items": _form(rq, items=[rq["item"]] * 21),
        "long message": _form(rq, message="m" * 2001),
        "no name": _form(rq, name=" "),
        "no company": _form(rq, company=""),
    }
    for why, body in bad.items():
        r = requests.post(url, json=body)
        assert r.status_code == 400, f"{why}: {r.status_code} {r.text}"
        assert r.json()["code"] == "invalid_request", why
    # A 2000-character message is fine (it reaches the mail check, 503 without mail).
    if not rq["mail"]:
        assert requests.post(url, json=_form(rq, message="m" * 2000)).status_code == 503


def test_items_that_cannot_be_requested_are_one_answer(api_url, rq):
    url = f"{api_url}/trust/{rq['slug']}/requests"
    for why, item in {
        "gated": rq["gated"],
        "unknown": str(uuid.uuid4()),
        "not an id": "nope",
    }.items():
        r = requests.post(url, json=_form(rq, items=[rq["item"], item]))
        assert r.status_code == 400, f"{why}: {r.text}"
        assert r.json()["code"] == "trust_request_item_not_requestable", why


def test_a_made_up_cookie_is_not_signed_in(api_url, rq):
    # With an unknown session the request takes the not-signed-in path.
    r = requests.post(f"{api_url}/trust/{rq['slug']}/requests", json={"reason": "other", "items": [rq["item"]]},
                      cookies={"isms_trust_visitor": "0" * 64})
    assert r.status_code == 400, r.text


def test_the_request_body_must_be_json(api_url, rq):
    r = requests.post(f"{api_url}/trust/{rq['slug']}/requests", data="reason=other",
                      headers={"Content-Type": "application/x-www-form-urlencoded"})
    assert r.status_code == 400, r.text


def test_listing_is_the_single_404_when_not_signed_in(api_url, rq):
    want = requests.get(f"{api_url}/trust/no-such-org-{_tag()}").content
    for kwargs in ({}, {"cookies": {"isms_trust_visitor": "0" * 64}}, {"headers": {"Authorization": "Bearer " + "0" * 64}}):
        r = requests.get(f"{api_url}/trust/{rq['slug']}/requests", **kwargs)
        assert r.status_code == 404, r.text
        assert r.content == want
        assert r.headers.get("Cache-Control") == "no-store"


def test_other_methods_and_paths_are_the_single_404(api_url, rq):
    want = requests.get(f"{api_url}/trust/no-such-org-{_tag()}").content
    base = f"{api_url}/trust/{rq['slug']}"
    for method, path in [("PUT", "/requests"), ("DELETE", "/requests"), ("GET", "/requests/1"), ("POST", "/requests/1"),
                         ("GET", "/request")]:
        r = requests.request(method, base + path, json={})
        assert r.status_code == 404, f"{method} {path}: {r.status_code}"
        assert r.content == want


def test_requests_are_the_single_404_when_the_trust_center_is_off(api_url):
    t = _tag()
    email = f"tcr-off-{t}@isms-test.local"
    r = requests.post(f"{api_url}/auth/signup", json={"email": email, "password": PASSWORD, "name": "off"})
    assert r.status_code in (200, 201), r.text
    admin = _login(api_url, email)
    slug = f"tcr-off-{t}"
    assert requests.post(f"{api_url}/organizations", headers=admin, json={"name": f"Off {t}", "slug": slug}).status_code in (200, 201)
    want = requests.get(f"{api_url}/trust/no-such-org-{_tag()}").content
    for method in ("GET", "POST"):
        r = requests.request(method, f"{api_url}/trust/{slug}/requests", json={"reason": "other", "items": [str(uuid.uuid4())]})
        assert r.status_code == 404 and r.content == want


# ---- manager side (#527) -------------------------------------------------------
# CI has no signed-in visitors, so there are no requests to decide: what is checked
# is the shape of the empty list, the argument errors, the 404 of unknown ids and
# the roles. The decide, revoke, email and level-change rules are covered by
# internal/isms/api/trust_requests_manager_pg_test.go.


def _member(api_url, rq, role):
    """A member of the fixture organization with the given role, as request headers."""
    t = _tag()
    email = f"tcr-{role}-{t}@isms-test.local"
    r = requests.post(f"{api_url}/auth/signup", json={"email": email, "password": PASSWORD, "name": role})
    assert r.status_code in (200, 201), r.text
    r = requests.post(f"{api_url}/users", headers=rq["admin"], json={"email": email, "name": role, "role": role})
    assert r.status_code in (200, 201), r.text
    return _login(api_url, email, rq["slug"])


def test_manager_list_is_empty_and_shaped(api_url, rq):
    r = requests.get(f"{api_url}/trust-center/requests", headers=rq["admin"])
    assert r.status_code == 200, r.text
    assert r.json() == {"requests": [], "next_before": None}
    r = requests.get(f"{api_url}/trust-center/requests?status=all&limit=200&before=5&visitor_id=1", headers=rq["admin"])
    assert r.status_code == 200 and r.json() == {"requests": [], "next_before": None}


def test_manager_list_rejects_bad_arguments(api_url, rq):
    for q in ("status=bogus", "limit=0", "limit=201", "limit=x", "before=0", "before=x", "visitor_id=x", "visitor_id=0"):
        r = requests.get(f"{api_url}/trust-center/requests?{q}", headers=rq["admin"])
        assert r.status_code == 400, f"{q}: {r.status_code} {r.text}"


def test_decide_and_revoke_on_unknown_ids_are_404(api_url, rq):
    body = {"decisions": [{"item": 1, "decision": "deny"}]}
    for rid in ("999999999", "0", "abc"):
        r = requests.post(f"{api_url}/trust-center/requests/{rid}/decide", headers=rq["admin"], json=body)
        assert r.status_code == 404, f"decide {rid}: {r.status_code} {r.text}"
        r = requests.post(f"{api_url}/trust-center/requests/items/{rid}/revoke", headers=rq["admin"])
        assert r.status_code == 404, f"revoke {rid}: {r.status_code} {r.text}"


@pytest.mark.parametrize("role", ["reader", "contributor"])
def test_request_routes_are_for_managers(api_url, rq, role):
    h = _member(api_url, rq, role)
    body = {"decisions": [{"item": 1, "decision": "deny"}]}
    assert requests.get(f"{api_url}/trust-center/requests", headers=h).status_code == 403
    assert requests.post(f"{api_url}/trust-center/requests/1/decide", headers=h, json=body).status_code == 403
    assert requests.post(f"{api_url}/trust-center/requests/items/1/revoke", headers=h).status_code == 403


def test_request_routes_need_a_login(api_url):
    assert requests.get(f"{api_url}/trust-center/requests").status_code == 401
    assert requests.post(f"{api_url}/trust-center/requests/1/decide", json={}).status_code == 401
    assert requests.post(f"{api_url}/trust-center/requests/items/1/revoke").status_code == 401
