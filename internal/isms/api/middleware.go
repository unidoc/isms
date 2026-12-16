package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/labstack/echo/v4"
	"isms.sh/internal/isms/db"
)

// AuthConfig configures the authentication middleware.
type AuthConfig struct {
	CloudflareTeamDomain string            // e.g. "mycompany.cloudflareaccess.com"
	CloudflareAudience   string            // CF Access Application Audience (AUD) tag — set via ISMS_CF_AUDIENCE
	DB                   *db.DB            // for API token lookups
	Secret               string            // for validating JWT session tokens
	KeyCache             *cfKeyCache       // shared CF JWKS cache (also used by the cf-session handler)
	Provision            cfProvisionConfig // JIT user provisioning on first CF Access login
}

// AuthMiddleware validates authentication on all API routes.
// Two auth methods: Bearer token or Cloudflare Zero Trust. No exceptions.
func AuthMiddleware(cfg AuthConfig) echo.MiddlewareFunc {
	keyCache := cfg.KeyCache
	if keyCache == nil && cfg.CloudflareTeamDomain != "" {
		keyCache = newCFKeyCache(cfg.CloudflareTeamDomain, cfg.CloudflareAudience)
	}
	if keyCache != nil && cfg.CloudflareAudience == "" {
		log.Println("WARNING: ISMS_CF_AUDIENCE not set — Cloudflare Access JWT audience validation is disabled. Any CF Access JWT from any application will be accepted. Set ISMS_CF_AUDIENCE to the Application Audience (AUD) tag from your CF Access dashboard.")
	}

	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			path := c.Request().URL.Path

			// Paths that don't require auth but benefit from org context if a token is present.
			softAuthPaths := path == "/api/v1/config" || strings.HasPrefix(path, "/branding/") ||
				path == "/terms" || path == "/privacy"

			// Hard-skip: no auth processing at all (login, signup, health, etc.)
			if path == "/healthz" ||
				path == "/docs" || path == "/api/openapi.yaml" ||
				path == "/api/v1/auth/login" || path == "/api/v1/auth/signup" || path == "/api/v1/auth/verify-email" ||
				path == "/api/v1/auth/verify-email-change" ||
				path == "/api/v1/auth/forgot-password" || path == "/api/v1/auth/cf-session" ||
				path == "/api/v1/auth/passkey/login/begin" || path == "/api/v1/auth/passkey/login/complete" ||
				path == "/api/v1/auth/oidc/providers" || path == "/api/v1/auth/oidc/authorize" || path == "/api/v1/auth/oidc/callback" ||
				trustPublicPath(path) {
				return next(c)
			}

			// Soft auth: try to extract org context from JWT if present, but never block.
			// This lets /config and /branding/ serve the right org in multi-tenant setups.
			if softAuthPaths {
				// Never on a trust host: its org comes from the host alone.
				if authHeader := c.Request().Header.Get("Authorization"); strings.HasPrefix(authHeader, "Bearer ") && !isTrustHost(c) {
					rawToken := strings.TrimPrefix(authHeader, "Bearer ")
					if cfg.Secret != "" && !strings.HasPrefix(rawToken, "isms_") {
						if claims, err := validateSessionJWT(rawToken, cfg.Secret); err == nil {
							if claims.OrganizationID > 0 {
								c.Set("org_id", claims.OrganizationID)
							}
							c.Set("user_email", claims.Email)
						}
					}
				}
				return next(c)
			}

			// Skip auth for static files (Vue SPA) — but not /api/ or /git/ paths
			if !strings.HasPrefix(path, "/api/") && !strings.HasPrefix(path, "/git/") {
				return next(c)
			}

			// Support Basic auth for git HTTP clients: username is ignored,
			// password is treated as the Bearer token.
			if username, password, ok := c.Request().BasicAuth(); ok && username != "" && password != "" {
				_ = username // git clients send "x-token-auth" or similar; we only care about the password
				c.Request().Header.Set("Authorization", "Bearer "+password)
			}

			// 1. Bearer token auth (API keys or JWT sessions)
			if authHeader := c.Request().Header.Get("Authorization"); strings.HasPrefix(authHeader, "Bearer ") {
				rawToken := strings.TrimPrefix(authHeader, "Bearer ")

				// API key (starts with isms_ prefix) — DB lookup
				if strings.HasPrefix(rawToken, "isms_") {
					if cfg.DB != nil {
						hash := sha256.Sum256([]byte(rawToken))
						tokenHash := hex.EncodeToString(hash[:])
						tok, err := cfg.DB.LookupAPIKey(c.Request().Context(), tokenHash)
						if err == nil && tok != nil {
							// Set user identity from token.
							c.Set("user_email", tok.UserEmail)
							c.Set("api_key_id", tok.ID)
							c.Set("api_key_permissions", tok.Permissions)
							if tok.OrganizationID != nil {
								c.Set("api_key_org", *tok.OrganizationID)
							}

							// Changelog rows read the key from the request context, not the echo context (#335).
							c.SetRequest(c.Request().WithContext(db.WithAPIKeyID(c.Request().Context(), tok.ID)))

							// If OrgResolverMiddleware already set org_id (from subdomain/domain/path),
							// verify the user is a member and set their role.
							if resolvedOrgID, ok := c.Get("org_id").(int); ok && resolvedOrgID > 0 {
								// Enforce org scope: if the token is scoped to a specific org,
								// reject requests targeting a different org.
								if tok.OrganizationID != nil && *tok.OrganizationID != resolvedOrgID {
									return apiError(http.StatusForbidden, CodeAPIKeyWrongOrg)
								}
								role, err := cfg.DB.GetUserRole(c.Request().Context(), resolvedOrgID, tok.UserID)
								if err != nil {
									return apiError(http.StatusForbidden, CodeNotOrgMember)
								}
								c.Set("user_role", role)
							} else if orgUUID := c.Request().Header.Get("X-Organization-UUID"); orgUUID != "" {
								// Best-effort org resolve from header — don't block auth if UUID is wrong
								if org, err := cfg.DB.GetOrganizationByUUID(c.Request().Context(), orgUUID); err == nil {
									// Enforce org scope: if the token is scoped to a specific org,
									// reject requests targeting a different org.
									if tok.OrganizationID != nil && *tok.OrganizationID != org.ID {
										return apiError(http.StatusForbidden, CodeAPIKeyWrongOrg)
									}
									if role, err := cfg.DB.GetUserRole(c.Request().Context(), org.ID, tok.UserID); err == nil {
										c.Set("org_id", org.ID)
										c.Set("user_role", role)
									}
								}
							} else if tok.OrganizationID != nil {
								// No org resolved from subdomain or header, but token is org-scoped.
								// Auto-select the token's org so scoped tokens work without
								// requiring X-Organization-UUID header.
								role, err := cfg.DB.GetUserRole(c.Request().Context(), *tok.OrganizationID, tok.UserID)
								if err == nil {
									c.Set("org_id", *tok.OrganizationID)
									c.Set("user_role", role)
								}
							}

							// An org-scoped key never runs org-less: if its org could not be
							// selected (the user left it, or the request named an unknown
							// org), refuse instead of falling through to routes that grant
							// by URL or by membership elsewhere.
							if tok.OrganizationID != nil {
								if selected, _ := c.Get("org_id").(int); selected != *tok.OrganizationID {
									return apiError(http.StatusForbidden, CodeNotOrgMember)
								}
							}

							// AI kill switch: block agent users when ai_enabled = false
							if resolvedOrgID, ok := c.Get("org_id").(int); ok && resolvedOrgID > 0 {
								if cfg.DB.IsUserAgent(c.Request().Context(), tok.UserEmail) {
									aiEnabled, _ := cfg.DB.GetOrgSetting(c.Request().Context(), resolvedOrgID, "ai_enabled")
									if aiEnabled == "false" {
										return apiError(http.StatusForbidden, CodeAIDisabled)
									}
								}
							}

							return next(c)
						}
					}
					return echo.NewHTTPError(http.StatusUnauthorized, "invalid API key")
				}

				// JWT session token (everything without isms_ prefix)
				if cfg.Secret != "" {
					claims, err := validateSessionJWT(rawToken, cfg.Secret)
					if err == nil {
						// Check JWT blocklist (revoked tokens)
						tokenHash := sha256Hash(rawToken)
						if cfg.DB.IsJWTBlocked(c.Request().Context(), tokenHash) {
							return echo.NewHTTPError(http.StatusUnauthorized, "token revoked")
						}

						// If OrgResolverMiddleware already set org_id (from subdomain/domain),
						// verify the JWT belongs to that org.
						if resolvedOrgID, ok := c.Get("org_id").(int); ok && resolvedOrgID > 0 {
							if claims.OrganizationID != resolvedOrgID {
								return echo.NewHTTPError(http.StatusForbidden, "session does not belong to this organization")
							}
						}
						// Verify user still exists and is active
						jwtUser, jwtErr := cfg.DB.GetUserByEmail(c.Request().Context(), claims.Email)
						if jwtErr != nil || !jwtUser.Active {
							return echo.NewHTTPError(http.StatusUnauthorized, "user not found or inactive")
						}
						c.Set("user_email", claims.Email)
						if claims.SSOOrgID > 0 {
							c.Set("sso_org", claims.SSOOrgID)
						}

						// A single sign-on session is confined to the organization whose
						// provider issued it. It fails closed: if that org is gone or the
						// user was removed, the session is dead, never org-less (an org-less
						// session would pass checks that grant by membership elsewhere).
						if claims.SSOOrgID > 0 {
							if claims.OrganizationID != claims.SSOOrgID {
								return echo.NewHTTPError(http.StatusUnauthorized, "session no longer valid")
							}
							if _, err := cfg.DB.GetUserRole(c.Request().Context(), claims.SSOOrgID, jwtUser.ID); err != nil {
								return echo.NewHTTPError(http.StatusUnauthorized, "session no longer valid")
							}
						}

						// Verify org membership from DB (not JWT claims — they can be stale)
						if claims.OrganizationID > 0 {
							dbRole, roleErr := cfg.DB.GetUserRole(c.Request().Context(), claims.OrganizationID, jwtUser.ID)
							if roleErr != nil {
								// Org gone or user removed — allow request but with no org context
								c.Set("org_id", 0)
								c.Set("user_role", "")
							} else {
								c.Set("org_id", claims.OrganizationID)
								c.Set("user_role", dbRole)

								// AI kill switch for JWT-authenticated agent users
								if jwtUser.IsAgent {
									aiEnabled, _ := cfg.DB.GetOrgSetting(c.Request().Context(), claims.OrganizationID, "ai_enabled")
									if aiEnabled == "false" {
										return apiError(http.StatusForbidden, CodeAIDisabled)
									}
								}
							}
						} else {
							c.Set("org_id", 0)
							c.Set("user_role", "")
						}
						return next(c)
					}
				}

				return apiError(http.StatusUnauthorized, CodeInvalidToken)
			}

			// For git paths: challenge with WWW-Authenticate so git client sends credentials
			if strings.HasPrefix(path, "/git/") {
				c.Response().Header().Set("WWW-Authenticate", `Basic realm="isms"`)
				return echo.NewHTTPError(http.StatusUnauthorized, "authentication required")
			}

			// 2. Cloudflare Zero Trust JWT
			email := c.Request().Header.Get("Cf-Access-Authenticated-User-Email")
			if email == "" {
				return apiError(http.StatusUnauthorized, CodeAPIKeyRequired)
			}

			// CF headers are only trusted when Cloudflare is configured
			if keyCache == nil {
				return apiError(http.StatusUnauthorized, CodeAPIKeyRequired)
			}

			cfName := ""
			{
				jwt := c.Request().Header.Get("Cf-Access-Jwt-Assertion")
				if jwt == "" {
					return echo.NewHTTPError(http.StatusUnauthorized, "missing access token")
				}
				claims, err := keyCache.VerifyJWT(jwt)
				if err != nil {
					return echo.NewHTTPError(http.StatusUnauthorized, fmt.Sprintf("invalid token: %v", err))
				}
				if claims.Email != "" && !strings.EqualFold(claims.Email, email) {
					return apiError(http.StatusUnauthorized, CodeTokenEmailMismatch)
				}
				cfName = claims.Name
			}

			// Resolve (or, when enabled, JIT-provision) the CF-authenticated user.
			c.Set("user_email", email)
			ctx := c.Request().Context()
			user, created, err := resolveCFUser(ctx, cfg.DB, email, cfName, cfg.Provision)
			if err != nil {
				if errors.Is(err, errProvisionFailed) {
					return echo.NewHTTPError(http.StatusInternalServerError, "auto-provision failed")
				}
				return apiError(http.StatusUnauthorized, CodeNotFound, Entity("user"))
			}
			if created {
				log.Printf("[cf-access] auto-provisioned user %s", email)
			}

			// If OrgResolverMiddleware already resolved the org (subdomain/domain/path),
			// use that and verify membership.
			if resolvedOrgID, ok := c.Get("org_id").(int); ok && resolvedOrgID > 0 {
				member, err := cfg.DB.GetOrgMember(ctx, resolvedOrgID, user.ID)
				if err != nil {
					return apiError(http.StatusForbidden, CodeNotOrgMember)
				}
				c.Set("org_id", resolvedOrgID)
				c.Set("user_role", member.Role)

				// AI kill switch for CF-authenticated agent users
				if user.IsAgent {
					aiEnabled, _ := cfg.DB.GetOrgSetting(ctx, resolvedOrgID, "ai_enabled")
					if aiEnabled == "false" {
						return apiError(http.StatusForbidden, CodeAIDisabled)
					}
				}

				return next(c)
			}

			// Resolve org from UUID header only — no slug fallback
			var org *db.Organization
			if orgUUID := c.Request().Header.Get("X-Organization-UUID"); orgUUID != "" {
				var err error
				org, err = cfg.DB.GetOrganizationByUUID(ctx, orgUUID)
				if err != nil {
					return errNotFound("organization")
				}
			}

			var resolvedOrgID int
			if org != nil {
				member, err := cfg.DB.GetOrgMember(ctx, org.ID, user.ID)
				if err != nil {
					return apiError(http.StatusForbidden, CodeNotOrgMember)
				}
				c.Set("org_id", org.ID)
				c.Set("user_role", member.Role)
				resolvedOrgID = org.ID
			} else {
				// No org specified — auto-select if user belongs to exactly one org
				orgs, err := cfg.DB.ListUserOrgs(ctx, user.ID)
				if err != nil || len(orgs) == 0 {
					return echo.NewHTTPError(http.StatusBadRequest, "no organization found for user")
				}
				if len(orgs) > 1 {
					return echo.NewHTTPError(http.StatusBadRequest, "multiple organizations — set X-Organization-UUID header")
				}
				member, err := cfg.DB.GetOrgMember(ctx, orgs[0].ID, user.ID)
				if err != nil {
					return apiError(http.StatusForbidden, CodeNotOrgMember)
				}
				c.Set("org_id", orgs[0].ID)
				c.Set("user_role", member.Role)
				resolvedOrgID = orgs[0].ID
			}

			// AI kill switch for CF-authenticated agent users (all org resolution paths)
			if resolvedOrgID > 0 && user.IsAgent {
				aiEnabled, _ := cfg.DB.GetOrgSetting(ctx, resolvedOrgID, "ai_enabled")
				if aiEnabled == "false" {
					return apiError(http.StatusForbidden, CodeAIDisabled)
				}
			}

			return next(c)
		}
	}
}

// RoleMiddleware restricts write operations to manager/admin roles
// and enforces API key permissions (read, write, read-write).
// Requires AuthMiddleware to have already set user_role on the context.
func (s *Server) RoleMiddleware() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			method := c.Request().Method

			// Enforce API key permissions if set (Bearer token auth path)
			if perms, ok := c.Get("api_key_permissions").(string); ok && perms != "" {
				isRead := method == "GET" || method == "HEAD" || method == "OPTIONS" || isExportPost(c)
				if perms == "read" && !isRead {
					return echo.NewHTTPError(http.StatusForbidden, "read-only API key")
				}
				if perms == "write" && isRead {
					return echo.NewHTTPError(http.StatusForbidden, "write-only API key")
				}
			}

			// Only check role on write operations
			if method == "GET" || method == "HEAD" || method == "OPTIONS" {
				return next(c)
			}

			// Skip role check for git (handled by git handlers) and auth endpoints
			path := c.Request().URL.Path
			if strings.HasPrefix(path, "/git/") || strings.HasPrefix(path, "/api/v1/auth/") || path == "/api/v1/organizations" {
				return next(c)
			}

			// Role must have been set by AuthMiddleware (token or CF path)
			role, _ := c.Get("user_role").(string)
			if role == "reader" {
				// Allow readers to perform review actions (assignment-based auth in handlers)
				if strings.Contains(path, "/reviews/") && (strings.HasSuffix(path, "/approve") ||
					strings.HasSuffix(path, "/comment") || strings.HasSuffix(path, "/content")) {
					return next(c)
				}
				// Allow readers to comment on documents and to resolve comments
				// they are entitled to; both handlers authorize per-comment
				// (handleAddCommentDB / handleResolveCommentDB). Deliberately not
				// a bare `/api/v1/comments` prefix — that also exempted
				// /comments/:id/accept and /reject, and would exempt any future
				// route under the prefix. `strings.Contains` on "/comments/" is
				// avoided too, since /api/v1/entity-comments/:id/resolve would
				// match it.
				if path == "/api/v1/comments" ||
					(strings.HasPrefix(path, "/api/v1/comments/") && strings.HasSuffix(path, "/resolve")) {
					return next(c)
				}
				// A reader may export a document, with the pictures of its
				// diagrams in a POST body: the export handler is as read-only
				// as the GET, whatever the verb.
				if isExportPost(c) {
					return next(c)
				}
				// A member's own weekly-digest preference: it changes nothing
				// but their own mail, and the handler only ever touches the
				// caller's membership.
				if path == "/api/v1/me/digest" {
					return next(c)
				}
				return echo.NewHTTPError(http.StatusForbidden, "read-only access")
			}

			return next(c)
		}
	}
}

// requireRole checks that the current user has one of the specified roles.
// Returns nil if the role matches, or a 403 error if not.
func requireRole(c echo.Context, roles ...string) error {
	role, _ := c.Get("user_role").(string)
	for _, r := range roles {
		if role == r {
			return nil
		}
	}
	return echo.NewHTTPError(http.StatusForbidden, "insufficient permissions")
}

// RLSMiddleware wraps each org-scoped request in a transaction with SET LOCAL for RLS.
// This ensures pooled connections never leak org context between requests.
// The transaction is committed on success, rolled back on error.
func (s *Server) RLSMiddleware() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			orgID := getOrgID(c)
			if orgID <= 0 {
				return next(c)
			}

			var handlerErr error
			txErr := s.db.WithOrgTx(c.Request().Context(), orgID, func(ctx context.Context, tx pgx.Tx) error {
				// Store tx in context so handlers CAN use it for RLS-scoped queries.
				// Handlers that use d.pool directly still work (app-layer WHERE clause),
				// but won't benefit from RLS. Migrate handlers to use tx over time.
				c.Set("org_tx", tx)
				handlerErr = next(c)
				if handlerErr != nil {
					return handlerErr
				}
				return nil
			})
			if txErr != nil && handlerErr == nil {
				return txErr
			}
			return handlerErr
		}
	}
}

// validateOrgMember checks that an email belongs to a member of the current org.
// Returns nil for empty emails (optional fields). Use for owner_id, assignee_id, etc.
func (s *Server) validateOrgMember(c echo.Context, email string) error {
	return s.validateOrgMemberIn(c.Request().Context(), getOrgID(c), email)
}

// validateOrgMemberIn is validateOrgMember for code without an echo.Context
// (suggestion apply handlers, #200). Same rules, same 400.
func (s *Server) validateOrgMemberIn(ctx context.Context, orgID int, email string) error {
	if email == "" || email == "system" {
		return nil
	}
	if _, err := s.db.ValidateOrgUser(ctx, orgID, email); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	return nil
}

// validateAssignedMember is validateOrgMemberIn for the effective owner or
// assignee of a record created by suggestion apply (#200): the acting user is
// a member by construction and is not re-checked; any other value must be an
// org member. Empty and "system" are allowed.
func (s *Server) validateAssignedMember(ctx context.Context, orgID int, email, actor string) error {
	if email == actor {
		return nil
	}
	return s.validateOrgMemberIn(ctx, orgID, email)
}

// validateEnum checks that value is in the allowed slice, returning a 400 if not.
// Empty values are accepted as "unset" — caller decides if that's allowed.
func validateEnum(field, value string, allowed []string) error {
	if value == "" {
		return nil
	}
	for _, v := range allowed {
		if v == value {
			return nil
		}
	}
	return echo.NewHTTPError(http.StatusBadRequest, fmt.Sprintf("invalid %s: %q (allowed: %v)", field, value, allowed))
}

// pgxHTTPError maps a pgx error into an Echo HTTPError.  CHECK, foreign key,
// unique and not-null violations become 400s and 409s with a fixed message;
// everything else becomes a 500, whose body httpErrorHandler replaces with the
// request id.  Returns nil if err is nil.
//
// The 4xx messages never carry pgErr.Message: it names the table, column and
// constraint, which are internal details (#296, #497). The full text is
// logged instead.
//
// Use this at the top of any write handler that does a single DB call:
//
//	if err := s.db.UpdateThing(...); err != nil {
//	    return pgxHTTPError(err)
//	}
//
// For tx-wrapped writes, pass the txErr through the same helper.
func pgxHTTPError(err error) error {
	if err == nil {
		return nil
	}
	// Input validation raised inside the db package (e.g. Risk.Validate) is a
	// client error, not a server failure.
	var ve *db.ValidationError
	if errors.As(err, &ve) {
		return echo.NewHTTPError(http.StatusBadRequest, ve.Error())
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		status, msg := 0, ""
		switch pgErr.Code {
		case "23514": // CHECK violation
			status, msg = http.StatusBadRequest, "invalid value"
		case "23503": // foreign key violation
			status, msg = http.StatusBadRequest, "referenced record not found"
		case "23505": // unique violation
			status, msg = http.StatusConflict, "duplicate value"
		case "23502": // not-null violation
			status, msg = http.StatusBadRequest, "required field missing"
		}
		if status != 0 {
			log.Printf("pgxHTTPError: answered %d %q for: %v", status, msg, err)
			return echo.NewHTTPError(status, msg)
		}
	}
	return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
}

// sha256Hash returns the hex-encoded SHA-256 hash of a string.
func sha256Hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// isExportPost reports whether the request is the POST of a document export,
// which carries diagram pictures and reads exactly what the GET reads. It goes by
// the route the request matched, not by its path: Echo routes on the raw path, so
// a decoded path can name a different route. Readers and read-only API keys may
// make it; a write-only key may not.
func isExportPost(c echo.Context) bool {
	return c.Request().Method == http.MethodPost && c.Path() == "/api/v1/documents/:docId/export"
}
