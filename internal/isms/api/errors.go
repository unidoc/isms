package api

import (
	"fmt"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/labstack/echo/v4"
)

// Stable error codes for HTTP responses, and the helper that emits them.
//
// The governing rule: the server never owns a translation
// catalogue for anything a client can render. An error response is read by a
// browser that has the locale files loaded, so the server emits a stable
// `code` plus a closed set of `params` and the browser renders the sentence
// from `common.error.<code>`. The English text stays in Go — see errorMessages
// below — because `message` has to keep working for readers that have no
// catalogue at all.
//
// # Why `message` stays populated
//
// internal/isms/client/client.go:97 does
//
//	return nil, fmt.Errorf("API error %d: %s", resp.StatusCode, string(respBody))
//
// — it dumps the raw response body into CLI error output. Emptying `message`,
// or replacing it with a bare code, breaks every CLI error message and every
// server log line at once. `code` and `params` are therefore purely additive:
// a client that ignores them behaves exactly as it does today.
//
// # Wire shape
//
//	{"message": "risk not found", "code": "not_found", "params": {"entity": "risk"}}
//
// This is flat, not nested under `message`, and that is load-bearing. Echo's
// DefaultHTTPErrorHandler wraps a *string* Message in echo.Map{"message": m}
// but serialises any other non-error, non-json.Marshaler value as the response
// body directly (echo.go, `switch m := he.Message.(type)`). So errorBody must
// NOT gain an Error() or MarshalJSON() method — either one silently collapses
// the response back to `{"message": "..."}` and takes `code` with it.
// TestErrorBodyWireShape pins this against an echo instance rather than
// against the struct, so an Echo upgrade that changes the switch fails here.
//
// # Migration
//
// apiError and echo.NewHTTPError coexist. Nothing is converted in one go;
// call sites move one module at a time (issue #212), and an unconverted site
// is indistinguishable to old clients from a converted one.

// Codes. Declared as constants so the catalogue is greppable and a typo is a
// compile error rather than a code the client has no message for.
//
// These strings are part of the wire contract. Renaming one silently drops a
// client back to the English `message` — no error anywhere — so treat them as
// frozen once shipped, the same way notification wire keys are (see
// notification_keys.go).
const (
	// Parameterised families. Three patterns absorb most of the tail: of the
	// 328 distinct literals measured across this package, ~110 are
	// "<entity> not found", ~20 are "invalid <entity> id" and ~8 are
	// "<field> is required".
	CodeNotFound        = "not_found"
	CodeNotFoundInOrg   = "not_found_in_org"
	CodeInvalidEntityID = "invalid_entity_id"
	CodeRequired        = "required"
	CodeFieldEmpty      = "field_empty"

	// Malformed input.
	CodeInvalidID      = "invalid_id"
	CodeInvalidRequest = "invalid_request"
	CodeInvalidRole    = "invalid_role"
	CodeInvalidStatus  = "invalid_status"

	// Authentication.
	CodeInvalidCredentials     = "invalid_credentials"
	CodeInvalidToken           = "invalid_token"
	CodeInvalidOTPCode         = "invalid_otp_code"
	CodeInvalidConfirmLink     = "invalid_confirm_link"
	CodeTokenEmailMismatch     = "token_email_mismatch"
	CodeNotAuthenticated       = "not_authenticated"
	CodeTooManyAttempts        = "too_many_attempts"
	CodePasswordTooShort       = "password_too_short"
	CodeCurrentPasswordNeeded  = "current_password_required"
	CodeCurrentPasswordWrong   = "current_password_incorrect"
	CodeEmailAndPasswordNeeded = "email_and_password_required"
	CodeEmailInUse             = "email_in_use"
	CodeNotYourPasskey         = "not_your_passkey"
	CodeAPIKeyRequired         = "api_key_required"
	CodeAPIKeyWrongOrg         = "api_key_wrong_org"

	// Organization membership and authorization.
	CodeNotOrgMember           = "not_org_member"
	CodeProviderOtherOrg       = "provider_other_org"
	CodeManagerOrAdminRequired = "manager_or_admin_required"

	// Documents and reviews.
	CodeDocumentNotApproved  = "document_not_approved"
	CodeDocumentModified     = "document_modified"
	CodeDocumentFileNotFound = "document_file_not_found"
	CodeNotesRequired        = "notes_required"
	CodeReviewWrongStatus    = "review_wrong_status"
	CodeReviewAlreadyStatus  = "review_already_status"

	// CodeReviewAwaitingPublication: the document's review is approved, not yet
	// published, and the file is unchanged since it was sent — there is nothing
	// to resend. CodeReviewAlreadyActive: a send lost the race for the
	// one-active-review-per-document slot.
	CodeReviewAwaitingPublication = "review_awaiting_publication"
	CodeReviewAlreadyActive       = "review_already_active"
	CodeReviewHasReviewerEdits    = "review_has_reviewer_edits"
	// CodeReviewChangedSinceApproval: an approval that counts was given on other
	// text than the text publishing would put in place; send it for review again.
	CodeReviewChangedSinceApproval = "review_changed_since_approval"
	// CodeReviewApprovedNoEdits: an approved review's text cannot change (content
	// edit, accepted suggestion); publish it or close it and send it again.
	CodeReviewApprovedNoEdits = "review_approved_no_edits"

	// CodeReviewHasProposedRevision: forwarding a changes-requested review that
	// holds a proposed revision; the author could accept and publish it without
	// the new reviewer.
	CodeReviewHasProposedRevision = "review_has_proposed_revision"

	// Change requests.
	CodeChangeInvalidTransition = "change_invalid_transition"
	CodeChangeTaskAlreadyLive   = "change_task_already_live"

	// Programs.
	CodeProgramKeyRetired = "program_key_retired"
	CodeProgramKeyTaken   = "program_key_taken"

	// Comments.
	CodeCommentHasReplies = "comment_has_replies"

	// Document export: the format is not pdf or docx; the format is not licensed
	// on this server (or the licence was lost while rendering); the requested
	// version does not exist; rendering failed (details are only logged).
	CodeExportFormatInvalid    = "export_format_invalid"
	CodeExportNotLicensed      = "export_not_licensed"
	CodeExportVersionNotFound  = "export_version_not_found"
	CodeExportFailed           = "export_failed"
	CodeExportVersionAmbiguous = "export_version_ambiguous"
	CodeExportVersionInvalid   = "export_version_invalid"
	CodeExportRateLimited      = "export_rate_limited"
	CodeExportDiagramInvalid   = "export_diagram_invalid"
	CodeExportBusy             = "export_busy"

	// Branding upload: the SVG could not be read as a plain SVG document (the
	// reason is only logged); a logo must be a PNG or an SVG.
	CodeBrandingSVGInvalid = "branding_svg_invalid"
	CodeBrandingLogoFormat = "branding_logo_format"

	// Approval policy: the path pattern has a ".." segment or a "*" other than as
	// the whole pattern or a trailing "/*".
	CodePolicyPatternInvalid = "policy_pattern_invalid"
	// Approval policy: the path pattern names a folder called "documents" directly
	// under documents/, which cannot be told apart from the documents/ prefix.
	CodePolicyPatternDocumentsFolder = "policy_pattern_documents_folder"
	// Approval policy: a required role is not admin, manager, contributor or
	// reader; {value} is the role as normalized (trimmed, lowercase).
	CodePolicyRoleInvalid = "policy_role_invalid"

	// Trust center.
	CodeTrustNoApprovedVersion = "trust_no_approved_version"
	CodeTrustDocumentRetired   = "trust_document_retired"
	CodeTrustAlreadyPublished  = "trust_already_published"
	CodeTrustOrderStale        = "trust_order_stale"
	// CodeTrustDocumentHasOtherRole: the document is already a card, FAQ or
	// updates item, and one document has one role in the trust center.
	CodeTrustDocumentHasOtherRole = "trust_document_has_other_role"
	// CodeTrustContentExists: a FAQ or updates item already exists; CodeTrustCardLimit:
	// the organization has the most cards it can have.
	CodeTrustContentExists = "trust_content_exists"
	CodeTrustCardLimit     = "trust_card_limit"
	// CodeTrustClassificationConfirm: a confidential or restricted document
	// would become readable by anyone; the caller must confirm it.
	CodeTrustClassificationConfirm = "trust_classification_confirm"
	// Certifications (#521): the uploaded file is not a PDF, PNG or JPEG; no file
	// was sent where one is needed; a certification has both or neither of a url
	// and a file; a date is not YYYY-MM-DD.
	CodeTrustFileType            = "trust_file_type"
	CodeTrustFileRequired        = "trust_file_required"
	CodeTrustCertificationSource = "trust_certification_source"
	CodeTrustDateInvalid         = "trust_date_invalid"
	// CodeTrustCertificationAlreadyPublished is CodeTrustAlreadyPublished for a
	// certification, whose message names the right noun.
	CodeTrustCertificationAlreadyPublished = "trust_certification_already_published"

	// Trust center visitor sign-in. CodeTrustLinkInvalid covers an unknown,
	// used, expired and other-organization link alike: the visitor cannot tell
	// them apart.
	CodeTrustSignInUnavailable      = "trust_sign_in_unavailable"
	CodeTrustEmailDomainBlocked     = "trust_email_domain_blocked"
	CodeTrustLinkInvalid            = "trust_link_invalid"
	CodeTrustVisitorBlocked         = "trust_visitor_blocked"
	CodeTrustVisitorProfileRequired = "trust_visitor_profile_required"
	// CodeTrustOverviewNotPublic: the document chosen as the public overview is
	// published at a level that is not public.
	CodeTrustOverviewNotPublic = "trust_overview_not_public"
	// CodeTrustNDAOutdated: the visitor accepted an NDA version that is no longer
	// the current one; the response carries the current one (#525).
	CodeTrustNDAOutdated = "trust_nda_outdated"
	// Access requests (#527): the visitor has the most open requests allowed
	// (params.count); an item is not a restricted item that can be requested, which
	// covers an unknown, hidden, unservable and not restricted one alike.
	CodeTrustRequestLimit              = "trust_request_limit"
	CodeTrustRequestItemNotRequestable = "trust_request_item_not_requestable"
	// Deciding access requests (#527): the item was decided already; it is no
	// longer a published, visible, restricted item (approving it is refused,
	// denying it is fine); the grant to revoke is not active (never approved,
	// revoked, or past its end date).
	CodeTrustRequestItemNotPending  = "trust_request_item_not_pending"
	CodeTrustRequestItemUnavailable = "trust_request_item_unavailable"
	CodeTrustGrantNotActive         = "trust_grant_not_active"
	// Subprocessors (#522): the supplier is terminated or has no data access
	// (params.value says which); it is already on the list.
	CodeTrustSubprocessorIneligible       = "trust_subprocessor_ineligible"
	CodeTrustSubprocessorAlreadyPublished = "trust_subprocessor_already_published"

	// Organization settings.
	CodeAIDisabled        = "ai_disabled"
	CodeUnsupportedLocale = "unsupported_locale"

	// CodeInternalError: the request failed inside the server. Its cause is
	// only logged, under the request id the body names (params.ref); see
	// httpErrorHandler.
	CodeInternalError = "internal_error"
)

// errorMessages is the English rendering of every code, and — because the
// placeholders are read back out of it — the declaration of which params each
// code carries. #244 needed a hand-maintained param table because notification
// params are assembled conditionally at each call site; here the template is
// the contract, so the two cannot drift.
//
// Placeholders use vue-i18n's `{name}` syntax deliberately: the parity test
// diffs placeholder sets between these templates and `common.error.*` in
// web/src/locales/en/common.json, which only works if both sides spell them
// the same way.
//
// Only codes appearing at two or more call sites are catalogued here. That
// boundary is deliberate: a code invented for a single sentence nobody has
// converted yet is a guess about wording that converting its module will
// revise. Converting
// a single-occurrence literal means adding its code and its `common.error.*`
// key in the same commit, which the parity test enforces.
var errorMessages = map[string]string{
	CodeNotFound:        "{entity} not found",
	CodeNotFoundInOrg:   "{entity} not found in this organization",
	CodeInvalidEntityID: "invalid {entity} id",
	CodeRequired:        "{field} is required",
	CodeFieldEmpty:      "{field} cannot be empty",

	CodeInvalidID:      "invalid id",
	CodeInvalidRequest: "invalid request",
	CodeInvalidRole:    "invalid role",
	CodeInvalidStatus:  "invalid status: {value}",

	CodeInvalidCredentials:     "invalid credentials",
	CodeInvalidToken:           "invalid token",
	CodeInvalidOTPCode:         "invalid OTP code",
	CodeInvalidConfirmLink:     "invalid or expired confirmation link",
	CodeTokenEmailMismatch:     "token email mismatch",
	CodeNotAuthenticated:       "not authenticated",
	CodeTooManyAttempts:        "too many attempts, try again later",
	CodePasswordTooShort:       "password must be at least {count} characters",
	CodeCurrentPasswordNeeded:  "current password required",
	CodeCurrentPasswordWrong:   "current password is incorrect",
	CodeEmailAndPasswordNeeded: "email and password required",
	CodeEmailInUse:             "that email address is already in use",
	CodeNotYourPasskey:         "not your passkey",
	CodeAPIKeyRequired:         "API key required. Use: isms server api-key create",
	CodeAPIKeyWrongOrg:         "API key is not authorized for this organization",

	CodeNotOrgMember:           "not a member of this organization",
	CodeProviderOtherOrg:       "provider belongs to another organization",
	CodeManagerOrAdminRequired: "requires manager or admin role",

	CodeDocumentModified:     "the document was modified by another user — please refresh and try again",
	CodeDocumentFileNotFound: "document file not found",
	CodeNotesRequired:        "notes are required — describe what was reviewed and confirmed",
	CodeReviewWrongStatus:    "review is {status}",
	CodeReviewAlreadyStatus:  "review is already {status}",

	CodeReviewAwaitingPublication:  "this document already has an approved review awaiting publication",
	CodeReviewAlreadyActive:        "this document already has a review in progress",
	CodeReviewHasReviewerEdits:     "this review contains reviewer edits that would overwrite later changes to the document — close it to start a new review",
	CodeReviewChangedSinceApproval: "the review text changed after it was approved; send the document for review again so the reviewers approve the current text",
	CodeReviewApprovedNoEdits:      "this review is approved, so its text can no longer change; publish it as it is, or close it and send the document for review again",
	CodeReviewHasProposedRevision:  "this review has a proposed revision waiting for the author — the author must accept it or resubmit before reviewers can be added",

	CodeChangeInvalidTransition: "change is {status}, cannot move to {value}",
	CodeChangeTaskAlreadyLive:   "{ref} already has an open implementation task",

	CodeProgramKeyRetired: "the key {ref} belonged to a deleted program that had objectives and can't be reused",
	CodeProgramKeyTaken:   "a program with the key {ref} already exists",

	CodeCommentHasReplies: "this comment still has replies ({count}) — delete them first",

	CodeExportFormatInvalid:                "format must be pdf or docx",
	CodeExportNotLicensed:                  "{value} export is not available on this server",
	CodeExportVersionNotFound:              "that version of the document does not exist",
	CodeExportFailed:                       "export failed",
	CodeExportVersionAmbiguous:             "give either version or version_id, not both",
	CodeExportVersionInvalid:               "version_id must be a positive whole number",
	CodeExportRateLimited:                  "export limit reached, try again in {count} min",
	CodeExportBusy:                         "the server is busy with other diagram exports; try again in a few seconds",
	CodeExportDiagramInvalid:               "diagram pictures must be PNG files: at most 50, each at most 4000 x 4000 pixels and 2 MiB, 8 MiB in all",
	CodeBrandingSVGInvalid:                 "the SVG file could not be read; export it again as plain SVG (no DTD) and upload it again",
	CodeBrandingLogoFormat:                 "the logo must be a PNG or SVG file",
	CodePolicyPatternInvalid:               "the path pattern may not contain .. and may only use * as the whole pattern or as a trailing /*",
	CodePolicyPatternDocumentsFolder:       "a path pattern cannot name a top-level folder called documents (it reads as the documents/ prefix); rename that folder to give it a policy",
	CodePolicyRoleInvalid:                  "{value} is not a role: use admin, manager, contributor or reader",
	CodeDocumentNotApproved:                "only approved documents can be confirmed — a document that has changed since its approval needs a full review",
	CodeTrustNoApprovedVersion:             "this document has no approved version to publish",
	CodeTrustDocumentRetired:               "a retired document cannot be published",
	CodeTrustAlreadyPublished:              "this document is already published in the trust center",
	CodeTrustOrderStale:                    "the trust center changed while you were reordering — reload and try again",
	CodeTrustDocumentHasOtherRole:          "this document is already published in the trust center as a card, FAQ or updates item",
	CodeTrustContentExists:                 "the trust center already has an item of this kind — there is one FAQ and one updates list",
	CodeTrustCardLimit:                     "the trust center already has {count} cards, the most it can have",
	CodeTrustClassificationConfirm:         "this document is classified {value}; confirm to publish it to anyone on the internet",
	CodeTrustFileType:                      "only PDF, PNG or JPEG files are accepted",
	CodeTrustFileRequired:                  "choose a file to upload",
	CodeTrustCertificationSource:           "provide either a link or a file, not both",
	CodeTrustDateInvalid:                   "{field} must be a date written as YYYY-MM-DD",
	CodeTrustCertificationAlreadyPublished: "this certification is already published in the trust center",

	CodeTrustSignInUnavailable:      "sign-in by email is not available for this trust center",
	CodeTrustEmailDomainBlocked:     "email addresses at {value} cannot be used to sign in — use your work email",
	CodeTrustLinkInvalid:            "this sign-in link is invalid or has expired — request a new one",
	CodeTrustVisitorBlocked:         "this email address cannot sign in to this trust center",
	CodeTrustVisitorProfileRequired: "enter your name and company to continue",
	CodeTrustOverviewNotPublic:      "this document is published as gated or restricted, so it cannot be the public overview",
	CodeTrustNDAOutdated:            "the NDA has changed since you opened it — read the current version and accept it again",

	CodeTrustRequestLimit:              "you already have {count} open access requests — wait for a decision before asking for more",
	CodeTrustRequestItemNotRequestable: "one of the items cannot be requested",
	CodeTrustRequestItemNotPending:     "this item was already decided — reload the request",
	CodeTrustRequestItemUnavailable:    "this item is no longer published as restricted, so it cannot be approved — deny it instead",
	CodeTrustGrantNotActive:            "this access is not active: it was never approved, or it was revoked or has ended",

	CodeTrustSubprocessorIneligible:       "this supplier cannot be published as a subprocessor ({value})",
	CodeTrustSubprocessorAlreadyPublished: "this supplier is already published as a subprocessor",

	CodeAIDisabled:        "AI features are disabled for this organization",
	CodeUnsupportedLocale: "unsupported locale",

	CodeInternalError: "internal server error (request id {ref})",
}

// The closed param set. An open-ended bag makes the client's translate-params
// step unenforceable: the renderer has to know, for every param name, whether
// the value is an identifier that needs a catalogue lookup or a value to
// splice in raw. Six names, each with exactly one rule:
//
//	entity -> common.entity_inline.<value>
//	field  -> common.field.<value>
//	status -> common.enum_inline.status.<value>
//	count  -> spliced raw; it is a number, not an identifier
//	value  -> spliced raw; it is the caller's own input echoed back
//	ref    -> spliced raw; it is an entity's human identifier, such as CR-2
//
// `status` is not an arbitrary name — it is the name of an existing enum group
// in common.json, which is what lets the renderer derive the lookup path from
// the param name with no second mapping. That is the same convention #244
// settled on for notification params.
//
// `value` exists because the lookup-or-raw question has two answers and the
// first four names only covered one of them. "invalid status: draught" echoes
// what the caller sent so they can see their typo; that string is by
// construction NOT an enum member, so routing it through `status` would mean
// every lookup misses and an unbounded caller-supplied string is spliced into
// an otherwise translated sentence — the leak this catalogue exists to
// prevent, dressed as a translation. Two rules, not one, is the honest model;
// a seventh name is still a design decision rather than a call-site
// convenience.
//
// `ref` is the sixth name, added for the same reason `value` was: "CR-2
// already has an open implementation task" names a record, and that
// identifier is neither the caller's input nor a member of any set the
// catalogue can enumerate.
const (
	ParamEntity = "entity"
	ParamField  = "field"
	ParamStatus = "status"
	ParamCount  = "count"
	ParamValue  = "value"
	ParamRef    = "ref"
)

// errorStatusValues declares which `status` members each code carrying that
// param can actually send.
//
// This is the half TestParamValuesHaveCatalogueKeys cannot reach. That test
// reads `Status("…")` literals out of the source, and no real call site has
// one — they all pass a variable (`review.Status`). So for the one param whose
// values are least predictable, the source scan is vacuous. Declaring the
// members here restores the check, the same way #244 declared notification
// params per key rather than trusting a package-wide vocabulary.
//
// Hand-maintained, and pinned by TestErrorStatusValuesCoverEveryStatusCode so
// a new status-carrying code cannot ship without an entry.
var errorStatusValues = map[string][]string{
	// review.Status, whose state machine is documented in CLAUDE.md:
	// open -> approved | changes_requested -> open, approved -> merged,
	// approved -> open (resubmit after the file changed), and
	// any active status -> closed. `draft` is reachable through the document
	// status the same field carries at :912.
	CodeReviewWrongStatus:   {"draft", "open", "in_review", "approved", "changes_requested", "merged", "closed"},
	CodeReviewAlreadyStatus: {"approved", "changes_requested", "merged", "closed"},

	// db.ChangeRequest.Status — the "from" side of a rejected transition can be
	// any of db.ChangeStatuses, since the guard runs no matter which status the
	// change currently holds.
	CodeChangeInvalidTransition: {"proposed", "approved", "rejected", "in_progress", "implemented", "closed"},
}

// ErrorParam is a single param, constructible only through the functions
// below. This is what makes the closed set a compile-time property rather than
// a comment: apiError takes ...ErrorParam, not ...any, so a call site cannot
// invent a name.
type ErrorParam struct {
	Key   string
	Value string
}

// Entity names what the error is about: "risk", "corrective_action". The value
// is the snake_case identifier, not display text — the client looks it up in
// common.entity_inline.*, and every value used here must have a key there
// (TestErrorEntityValuesHaveKeys).
func Entity(v string) ErrorParam { return ErrorParam{ParamEntity, v} }

// Field names an input field, using the JSON field name the API accepts
// ("title", "path_pattern", "new_email") so the message points at something
// the caller actually sent.
func Field(v string) ErrorParam { return ErrorParam{ParamField, v} }

// Status is a member of the `status` enum group.
func Status(v string) ErrorParam { return ErrorParam{ParamStatus, v} }

// Count is a bare number — a length, a limit, a threshold. Never translated.
func Count(n int) ErrorParam { return ErrorParam{ParamCount, strconv.Itoa(n)} }

// Value echoes the caller's own input back at them: the rejected status, the
// unparseable ref. Never translated and never looked up, because it is not
// drawn from any set the catalogue could enumerate. Use it only for input the
// caller supplied; anything drawn from a known set belongs in Entity, Field or
// Status, where the client can translate it.
func Value(v string) ErrorParam { return ErrorParam{ParamValue, v} }

// Ref is an entity's human identifier, such as "CR-2", or an identifier the
// server issues, such as the request id of an internal_error. Never translated
// and never looked up: it is a name the organization's data or the server
// supplies, so it is spliced raw. Not for caller input (that is Value) and not
// for anything drawn from a known set (Entity, Field, Status).
func Ref(v string) ErrorParam { return ErrorParam{ParamRef, v} }

// errorBody is the response payload. It must not implement error or
// json.Marshaler; see the wire-shape note at the top of this file.
type errorBody struct {
	Message string            `json:"message"`
	Code    string            `json:"code"`
	Params  map[string]string `json:"params,omitempty"`
}

// String keeps *echo.HTTPError.Error() readable: it formats Message with %v,
// which reaches this method rather than dumping the struct. Server logs and
// test failures then read "code=404, message=risk not found" exactly as they
// did before.
func (b errorBody) String() string { return b.Message }

var placeholderRE = regexp.MustCompile(`\{([^{}]+)\}`)

// apiError builds an *echo.HTTPError carrying a stable code alongside the
// English message, which is rendered here from the code's template.
//
// An unknown code, or a param the template has no slot for, is a programming
// error that the tests in this package catch at build time. At runtime it
// degrades rather than panicking — an operator losing a word from an error
// message is better than an operator losing the request — so an unknown code
// falls back to the code itself as the message, and a surplus param is
// dropped from the message but kept on the wire.
func apiError(status int, code string, params ...ErrorParam) *echo.HTTPError {
	msg, ok := errorMessages[code]
	if !ok {
		msg = code
	}

	var p map[string]string
	for _, param := range params {
		if p == nil {
			p = make(map[string]string, len(params))
		}
		p[param.Key] = param.Value
		// The message is English prose, so it wants "corrective action",
		// while the wire keeps the identifier the client looks up. Both come
		// from the same call, which is the point: the two cannot disagree.
		msg = strings.ReplaceAll(msg, "{"+param.Key+"}", humanizeParam(param))
	}

	// A slot the call site did not fill would otherwise ship to the reader
	// verbatim — "{entity} not found" — in the message AND, because the
	// client renders from the same param map, in the browser too. The type
	// system cannot catch this: Entity and Field are both ErrorParam, so
	// passing the wrong one, or none, compiles.
	//
	// TestCallSitesMatchTheirCodes catches it at build time. This is the
	// runtime net for a path that test cannot see, and it follows the trade
	// this codebase already settled for the same question in
	// internal/isms/db/notifications.go: a degraded message beats a lost
	// response. Dropping the slot leaves "not found", which is poor; leaving
	// it renders punctuation at the reader.
	if strings.ContainsRune(msg, '{') {
		if leftover := placeholderRE.FindAllString(msg, -1); len(leftover) > 0 {
			log.Printf("apiError: code %q left %v unfilled — the call site is missing a param; see errorMessages", code, leftover)
			msg = strings.TrimSpace(collapseSpaces(placeholderRE.ReplaceAllString(msg, "")))
		}
	}

	return echo.NewHTTPError(status, errorBody{Message: msg, Code: code, Params: p})
}

var spaceRE = regexp.MustCompile(`\s{2,}`)

func collapseSpaces(s string) string { return spaceRE.ReplaceAllString(s, " ") }

// humanizeParam turns a snake_case identifier into the English words the
// message template expects. Raw params pass through untouched.
//
// The de-slug is not enough on its own: `oidc_provider` becomes "oidc
// provider", quietly regressing the "OIDC provider not found" that
// api_oidc.go and api_admin.go ship today. The locale file authors the inline
// form correctly, so without the overrides below the browser would be right
// and the CLI wrong — one code, one language, two texts. Same failure for any
// identifier whose English form is not derivable from its spelling, which in
// practice means acronyms.
func humanizeParam(p ErrorParam) string {
	switch p.Key {
	case ParamCount, ParamValue, ParamRef:
		return p.Value
	}
	if override, ok := paramMessageOverrides[p.Value]; ok {
		return override
	}
	return strings.ReplaceAll(p.Value, "_", " ")
}

// paramMessageOverrides is the English prose for identifiers the de-slug gets
// wrong. Kept small on purpose: an entry here is a claim that Go and the `en`
// locale file agree, which TestOverridesMatchTheEnglishCatalogue checks rather
// than assumes.
var paramMessageOverrides = map[string]string{
	"checkin":       "check-in",
	"oidc_provider": "OIDC provider",
	"api_key":       "API key",
	"document_id":   "document ID",
	"url":           "URL",
}

// ErrorCodes is every code this build can emit, sorted. Derived from
// errorMessages rather than maintained beside it, so the two cannot fall out
// of step the way a hand-written slice would.
func ErrorCodes() []string {
	codes := make([]string, 0, len(errorMessages))
	for code := range errorMessages {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	return codes
}

// ErrorCodeParams reports the param names a code carries, read out of its
// English template. This is the declaration the parity test compares against
// web/src/locales/en/common.json: a translation that invents a slot the
// English sentence does not have renders it blank, and a translation missing a
// slot drops whatever it named.
func ErrorCodeParams(code string) []string {
	msg, ok := errorMessages[code]
	if !ok {
		return nil
	}
	var names []string
	for _, m := range placeholderRE.FindAllStringSubmatch(msg, -1) {
		names = append(names, m[1])
	}
	sort.Strings(names)
	return names
}

// Convenience wrappers for the three families that carry most of the traffic.
// They exist so the common case reads as one call rather than three arguments
// of ceremony, and so the status code cannot be got wrong per site.
func errNotFound(entity string) *echo.HTTPError {
	return apiError(http.StatusNotFound, CodeNotFound, Entity(entity))
}

func errInvalidEntityID(entity string) *echo.HTTPError {
	return apiError(http.StatusBadRequest, CodeInvalidEntityID, Entity(entity))
}

func errRequired(field string) *echo.HTTPError {
	return apiError(http.StatusBadRequest, CodeRequired, Field(field))
}

var _ fmt.Stringer = errorBody{}
