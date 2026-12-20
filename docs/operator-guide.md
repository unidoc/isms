# Operator Guide

Running isms.sh in production. Covers deployment, configuration, backup, upgrades, and day-to-day operations.

## Prerequisites

| Component | Version | Notes |
|-----------|---------|-------|
| PostgreSQL | 14+ | Primary data store for all collaboration, registers, and auth |
| Go | 1.26+ | Only needed if building from source; the `go` line in `go.mod` sets the exact version |
| Data directory | Writable path | Git repos and local blob storage |
| Templates | Disk directory | Separate git repo with standard templates (ISO 27001, etc.) |
| S3 (optional) | Any S3-compatible | Cloudflare R2, AWS S3, MinIO — for blob storage instead of local disk |

The server ships as a single binary with the web UI embedded. No runtime dependencies beyond Postgres.

## Deployment

### Build from source

```bash
go build -o isms ./cmd/isms/

# With version info baked in:
go build -ldflags "-X main.version=1.0.0 -X main.commitHash=$(git rev-parse --short HEAD) -X main.commitCount=$(git rev-list --count HEAD)" -o isms ./cmd/isms/
```

### Single binary

The `isms` binary contains: API server, web UI, CLI, TUI, MCP server, and migration runner. No separate processes needed.

```bash
# Start the server
isms server serve --addr :8080
```

The `--addr` flag defaults to `:8080`. The server auto-runs database migrations on startup.

### Environment file

The server loads environment from a file specified by `ISMS_SERVER_ENV`:

```bash
export ISMS_SERVER_ENV=/etc/isms/server.env
isms server serve
```

CLI (non-server) commands use `ISMS_ENV` instead. You can also pass `--env /path/to/file.env` to any command.

Use `contrib/unidoc.env` as a starting template. Set file permissions to `600`.

### systemd unit

```ini
[Unit]
Description=isms.sh — Intelligent Management System
After=network.target postgresql.service
Requires=postgresql.service

[Service]
Type=simple
User=isms
Group=isms
EnvironmentFile=/etc/isms/server.env
ExecStart=/usr/local/bin/isms server serve --addr :8080
Restart=on-failure
RestartSec=5
LimitNOFILE=65536

# Hardening
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/var/lib/isms
PrivateTmp=true

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now isms
```

### Container

There is no production Dockerfile shipped (only a dev environment in `devenv/`). For container deployment, build from a clone of the repository with a multi-stage Dockerfile.

The binary embeds two build artifacts that are not stored in git: the web UI (`cmd/isms/web/dist`) and the SQL migrations (`cmd/isms/migrations`). The Dockerfile has to produce both before compiling, the same way `just build` does. Without the web UI the compile fails (`pattern web/dist: no matching files found`). Without the migrations the binary builds, but it has no schema to apply and stops at the migration step (`no migrations found in embedded "migrations"`).

```dockerfile
# Web UI. The Go binary embeds the built files.
FROM node:24-slim AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.26 AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./cmd/isms/web/dist
# Copy the SQL migrations into the embed directory, then build with the same
# flags as `just build`. The commit fields fall back to "unknown" and 0 when
# .git is not part of the build context.
RUN ./scripts/sync-migrations.sh \
 && VERSION=$(tr -d '[:space:]' < version.txt) \
 && COMMIT_HASH=$(git rev-parse --short HEAD 2>/dev/null || echo unknown) \
 && COMMIT_COUNT=$(git rev-list --count HEAD 2>/dev/null || echo 0) \
 && CGO_ENABLED=0 go build \
      -ldflags "-X 'main.version=${VERSION}' -X 'main.commitHash=${COMMIT_HASH}' -X 'main.commitCount=${COMMIT_COUNT}'" \
      -o /isms ./cmd/isms/

FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates git && rm -rf /var/lib/apt/lists/*
COPY --from=builder /isms /usr/local/bin/isms
# /data is created owned by the isms user, so a named volume mounted there
# starts out writable by the server.
RUN useradd -r -m isms && mkdir -p /data && chown isms:isms /data
USER isms
ENV ISMS_DATA_DIR=/data
EXPOSE 8080
ENTRYPOINT ["isms", "server", "serve", "--addr", ":8080"]
```

Add a `.dockerignore` next to it, so local build output and dependencies from a working checkout stay out of the build context:

```text
web/node_modules
web/dist
cmd/isms/web/dist
bin
dist
```

Build the image, then run it with the same server env file the systemd unit uses (see [Environment file](#environment-file) and [Configuration](#configuration)). The server applies pending migrations on startup.

```bash
docker build -t isms .
docker run -d --name isms -p 127.0.0.1:8080:8080 \
  --env-file /etc/isms/server.env \
  -e ISMS_DATA_DIR=/data \
  -e ISMS_TEMPLATE_PATH=/templates \
  -e ISMS_WEB_DIR= \
  -v isms-data:/data \
  -v /opt/isms-templates:/templates:ro \
  isms
```

Four things differ from running the binary directly:

- The `-e` flags win over any host paths in the env file. Two of them point the data and template directories at the container's mounts. The third blanks `ISMS_WEB_DIR`, which `contrib/unidoc.env` sets to a host path. The UI is embedded in the binary, and a web directory that doesn't exist inside the container would replace it. The server treats an empty value as unset, so keep that flag even if your env file doesn't set the variable.
- `-p 127.0.0.1:8080:8080` publishes the port on the host's loopback only, for a reverse proxy on the same host. Drop the `127.0.0.1:` to publish it on all interfaces.
- Docker reads `--env-file` literally: one `KEY=value` per line, no `export`, no quotes. `DATABASE_URL` has to name a host the container can reach, not `localhost`.
- The container needs `git` installed, because the server uses go-git, which may shell out for wire protocol operations.

### Reverse proxy

The server is an HTTP service — put it behind a reverse proxy for TLS termination.

**nginx:**

```nginx
server {
    listen 443 ssl http2;
    server_name isms.company.com;

    ssl_certificate     /etc/letsencrypt/live/isms.company.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/isms.company.com/privkey.pem;

    client_max_body_size 50m;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
    }
}
```

**Caddy:**

```
isms.company.com {
    reverse_proxy localhost:8080
}
```

Caddy handles TLS automatically via Let's Encrypt.

**Client IP address.** The per-IP sign-in and trust center limits and the recorded login attempts use the client's IP address. The server uses the connection address unless the request comes from a trusted proxy (`ISMS_TRUSTED_PROXIES`). For a request from a trusted proxy it takes, in order:

1. `CF-Connecting-IP`, only with `ISMS_TRUST_CLOUDFLARE`;
2. the nearest `X-Forwarded-For` entry that is not a trusted proxy, read from the right;
3. `X-Real-IP`, only when there is no `X-Forwarded-For`.

If none applies, the address is the proxy's own connection address.

- The nginx and Caddy examples above work as they are when the proxy runs on the same host or a private network.
- The proxy must set or append `X-Forwarded-For`, as the nginx example does with `proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;`. A proxy that only sets `X-Real-IP` and passes the client's own `X-Forwarded-For` through lets the client choose its address.
- If the server is also reachable directly on a private or VPN network, set `ISMS_TRUSTED_PROXIES` to just the proxy's address (for example `127.0.0.1`). Otherwise a client on that network can still choose its address.
- In a container, requests from a proxy on the host usually arrive from the Docker network's gateway address (for example `172.17.0.1` on the default bridge), not from `127.0.0.1`. Use the gateway address there.
- Behind Cloudflare and nginx, without `ISMS_TRUST_CLOUDFLARE` every user appears as a Cloudflare edge address, so the per-IP limits are shared. Set `ISMS_TRUST_CLOUDFLARE=1` (only under the condition given for that variable). Do not list Cloudflare's ranges in `ISMS_TRUSTED_PROXIES`: the Workers of any Cloudflare account connect from them and can set these headers. The server logs a warning when it sees `CF-Connecting-IP` from a trusted proxy while `ISMS_TRUST_CLOUDFLARE` is off.

Set `ISMS_BASE_URL=https://isms.company.com` so the server generates correct links for emails, passkeys, and CORS.

### Custom domains

An organization can be reached on a host of its own in two ways. Both are set by the server operator on the server host; there is no self-service setup yet.

**App custom domain.** The organization's whole app (login, documents, registers) is served on a host of its own, for example `isms.mycompany.com`. It can only be set when the organization is created:

```bash
isms server org create --name "My Company" --slug myco --domain isms.mycompany.com
```

**Trust domain.** The organization's public trust center is served on its own host, for example `trust.mycompany.com`, in addition to its usual address (`/<slug>/trust`, or `/trust` on its subdomain):

```bash
isms server org set-trust-domain --org myco --domain trust.mycompany.com
isms server org set-trust-domain --org myco --clear
```

The command prints the old and new value. A change applies on the next request; no restart is needed. `isms server org list` shows each organization's trust domain.

The host must be a plain host name such as `trust.mycompany.com`: letters, digits and hyphens in at least two dot-separated labels, written in punycode if it is not ASCII. The command refuses a scheme (`https://`), a port, a path, a wildcard, an IP address, `localhost`, the app's own host (`ISMS_DOMAIN`, or the host of `ISMS_BASE_URL`) or anything under it (`www.` and tenant subdomains included), and a host that another organization already uses as its app domain or trust domain. A deleted organization does not block its hosts.

A trust domain needs `ISMS_BASE_URL` (or `ISMS_DOMAIN`) set on the server, as visitor sign-in links already do: the server recognises custom and trust domains only when it knows its own address, and without it a trust domain is ignored and that host serves the plain app.

To put a trust domain into service:

1. **DNS.** Point the host at the server (or at the reverse proxy in front of it) with an A, AAAA or CNAME record.
2. **TLS.** Get a certificate for the host and install it on the reverse proxy, as for the app host. The server does not terminate TLS or request certificates. Automatic certificates for customers' trust domains on isms.sh Cloud are not part of this feature.
3. **Reverse proxy.** Route the host to the server and pass the original `Host` header unchanged (`proxy_set_header Host $host;` in the nginx example above; Caddy does this by default). The server tells the organizations apart by that header.
4. **`ISMS_BASE_URL`** stays the address of the app. Do not change it.

On the trust host the server answers only the trust center: the page (`/`, `/sign-in` and `/documents/<id>`), the public trust API, the organization's logo and favicon, and the web app's static files. Everything else is a plain 404: there is no login page, no member API, no git access, no `/docs` and no health check (point health probes at the app host). The organization's usual trust center address keeps working. Visitors who sign in on the trust host get a sign-in link that opens on that host, and their session stays on it.

## Configuration

All configuration is via environment variables. See `contrib/unidoc.env` for the complete template.

### Required

| Variable | Description |
|----------|-------------|
| `DATABASE_URL` | PostgreSQL connection string. Example: `postgres://user:pass@localhost/isms?sslmode=disable` |
| `ISMS_SECRET` | Secret key for JWT signing and AES-256-GCM encryption of secrets at rest (OIDC client secrets, OTP secrets, sensitive settings). Minimum 32 characters. Generate with: `openssl rand -hex 32` |
| `ISMS_STORAGE_BACKEND` | `file` (local disk) or `s3` (S3-compatible). Required — the server will not start without it. |
| `ISMS_DATA_DIR` | Base directory for git repos and local blob storage. Default: `./data`. When an org is created, its bare git repo goes to `$ISMS_DATA_DIR/repos/{slug}.git`. |

### Templates

| Variable | Description |
|----------|-------------|
| `ISMS_TEMPLATE_PATH` | Path to the template directory on disk (a separate git repo containing standard templates). Required for scaffolding new templates into orgs. Without it, template listing and scaffolding will fail. |

### Server / Web

| Variable | Description |
|----------|-------------|
| `ISMS_BASE_URL` | Public URL of the instance (e.g. `https://isms.company.com`). Used for CORS origins, passkey RP origins, email links, and notification links. |
| `ISMS_WEB_DIR` | Path to the Vue `dist/` directory on disk. If unset, the server uses the embedded web UI built into the binary. Only needed for development or custom builds. |
| `ISMS_CORS_ORIGIN` | Override CORS allowed origins (comma-separated). Defaults to `ISMS_BASE_URL`. Falls back to `http://localhost:*` if neither is set. |
| `ISMS_DOMAIN` | Base domain for subdomain-based org resolution (e.g. `isms.sh` makes `acme.isms.sh` resolve to the `acme` org). Only needed for multi-tenant SaaS deployment. |
| `ISMS_RATE_LIMIT` | Auth rate limiting. Unset: failed logins are capped at 5 per email and 20 per IP address in a 15-minute window. A positive number replaces the per-IP cap. `0` disables both limits, the trust center limit and the trust center sign-in link limit below; for testing only. See [Rate limiting in development/testing](#rate-limiting-in-developmenttesting). |
| `ISMS_TRUST_RATE_LIMIT` | Requests per minute per IP address on the public trust center API (`/api/v1/trust/...`, no sign-in). Default 120, with a short burst allowance for loading a page. A positive number replaces it; unset or invalid keeps the default. `ISMS_RATE_LIMIT=0` turns it off. Over the limit a request gets `429` with a `Retry-After` header. The limit is in memory per server process; the address is the client IP described under Reverse proxy. |
| `ISMS_TRUSTED_PROXIES` | Comma-separated IP addresses and CIDR ranges of the reverse proxies whose forwarding headers are believed (see Client IP address under Reverse proxy). Unset: loopback, private (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `fc00::/7`) and link-local addresses. A value replaces that default. An invalid entry stops the server at startup. A request from any other address is identified by its connection address and its headers are ignored. |
| `ISMS_TRUST_CLOUDFLARE` | `1` or `true` believes `CF-Connecting-IP` from a trusted proxy. Set it only when the server can be reached only through Cloudflare (Cloudflare Tunnel, or Authenticated Origin Pulls). A firewall that admits Cloudflare's ranges is not enough, because a Worker of any Cloudflare account connects from them. Otherwise a client that reaches the origin directly could choose its address. |
| `ISMS_TRUST_SIGNIN_ORG_HOURLY` | Most trust center sign-in emails one organization can send per hour. A backstop against abuse, far above real use. Default 500; a positive number replaces it, unset or invalid keeps the default. When it is reached, further requests still get the normal answer but no email is sent, and managers see a "sign-in emails are paused" warning on the trust center screen with the time they resume. See [Trust center visitor sign-in](#trust-center-visitor-sign-in). |
| `ISMS_JWT_LIFETIME` | JWT session duration. Default: `24h`. Go duration format (e.g. `720h` for 30 days). |

### S3 storage (required when `ISMS_STORAGE_BACKEND=s3`)

| Variable | Description |
|----------|-------------|
| `ISMS_S3_BUCKET` | S3 bucket name |
| `ISMS_S3_REGION` | AWS region or `auto` for Cloudflare R2 |
| `ISMS_S3_ENDPOINT` | Custom endpoint URL (e.g. `https://xyz.r2.cloudflarestorage.com` for R2) |
| `ISMS_S3_ACCESS_KEY` | Access key ID |
| `ISMS_S3_SECRET_KEY` | Secret access key |

### Authentication

| Variable | Description |
|----------|-------------|
| `CLOUDFLARE_TEAM_DOMAIN` | Cloudflare Access team domain (e.g. `mycompany.cloudflareaccess.com`). Enables CF Zero Trust authentication. |
| `ISMS_CF_AUDIENCE` | CF Access Application Audience (AUD) tag. **Set this when using CF Access** — without it, any CF Access JWT from any application is accepted. |
| `ISMS_CF_AUTO_PROVISION` | Set to `1`/`true` to create the **user record** automatically on their first Cloudflare Access login (JIT). Off by default. The user is created with no org membership — an admin (or the CLI) then adds them to the right organization and role. **Only safe when your CF Access policy is the source of truth for who may reach ISMS** — see the warning below. |
| `ISMS_USER_SIGNUP` | Set to `1` to enable self-registration. Off by default. |
| `ISMS_SKIP_EMAIL_VERIFY` | Set to `1` to skip email verification on signup (users are active immediately). For dev/eval only. |

### SMTP (email notifications)

| Variable | Description |
|----------|-------------|
| `SMTP_HOST` | SMTP server hostname |
| `SMTP_PORT` | SMTP port (default: 587) |
| `SMTP_USER` | SMTP username |
| `SMTP_PASSWORD` | SMTP password |
| `SMTP_FROM` | From address for outgoing emails |

Email is used for review notifications, invite links, and verification. Without SMTP configured, email-dependent features silently skip sending, and inviting someone by email is refused; use Admin > Invite > Create invite link instead (see the README, "Adding people without email").

Each org's email is sent under its own name: the sender display name and the brand in the subject and body are the org's **Organization Display Name** (Admin → Branding) when one is set, otherwise the org name. The envelope sender stays the `SMTP_FROM` address, so SPF and DKIM are unaffected. `isms server test-email --org <slug>` previews the From header a given org's mail will carry.

### Trust center visitor sign-in

Visitors to an organization's public trust center can sign in with their email address to read the documents, topic cards, FAQ and updates, and download the certifications and reports, published as "gated". They enter their email and get a one-time sign-in link; the first time, they also give a name and company.

- **SMTP is required.** The link is sent by email, so visitors can only sign in when SMTP is configured (see above). Without it, the trust center page shows no sign-in option, gated documents and certifications show the security contact instead, and managers see an "Email is not configured" warning on the trust center screen.
- **Visitors are not users.** They get no account, no role and no organization membership, and never appear in the user list. They can only read what the trust center publishes for them: gated documents, topic cards, the FAQ, updates, certifications and reports. Restricted items stay locked unless a manager approves an access request (see [Trust center access requests](#trust-center-access-requests)). Managers see and control visitors on the trust center screen, Visitors tab: end a visitor's sessions, or block and unblock them (blocking ends their sessions at once).
- **Links and sessions.** A sign-in link is valid for 15 minutes and works once. A sign-in lasts 7 days, or until a manager ends it or the visitor signs out.
- **Blocked email domains.** By default, addresses at common personal email providers (Gmail, Outlook, Yahoo and similar) cannot sign in, so visitors use a work address. Managers can change the list, or allow every domain, in the trust center settings.
- **Privacy notice.** Managers can set a privacy notice link in the trust center settings; it is shown on the sign-in form.
- **Click-through NDA.** Managers can pick a document in the trust center settings as an NDA (or have one created with Set up NDA). Gated items then need sign-in and an acceptance of the NDA's current approved version; approving a new version asks visitors again. Email domains on the skip list (`example.com` for that domain only, `*.example.com` for its subdomains) skip the NDA. An NDA that has no approved version locks gated items for every visitor until one is approved.

Sign-in link requests are rate limited; see [Rate limiting in development/testing](#rate-limiting-in-developmenttesting).

### Deleted documents and their history

When a document is deleted (in the app, by removing a template, or by a git push), its recorded versions are archived: they are kept for audit but are never listed, exported, served on the trust center or counted for review reminders again, and its open reviews are closed. A new document that later uses the same id starts with an empty history. Documents deleted before this existed are handled once, in the background, the first time the server starts: for each organization it reads the repository and archives the versions of every document that is no longer there, and logs how many. An organization whose repository cannot be read, or has no commits while versions are recorded, is skipped and tried again at the next start; nothing is archived on a doubtful read.

### Trust center access requests

A visitor can ask for the items published as "restricted", and a manager decides each item on its own. Restricted items stay locked for everyone else.

- **How a visitor asks.** Each restricted document, certification or report shows a Request access action. One form asks which items, why (existing customer, prospective customer, auditor or other) and an optional message of up to 2000 characters; a visitor who is not signed in also gives work email, name and company. The request reaches managers only after the visitor uses the link emailed to that address: until then it is a short-lived draft that no manager screen shows and that never becomes a visitor profile. A signed-in visitor's request is created at once. Without SMTP on the server the form is not offered and the restricted items show the security contact instead, because a request cannot be verified without mail.
- **What managers see.** Requests are listed on the trust center screen, Requests tab (Open or All, and per visitor from the Visitors tab, Access action), and open ones on the Inbox "Trust requests" tab, which only managers and admins see. The weekly digest has a section for them, and the `get_pending_actions` MCP tool lists the open ones read-only, without the visitor's message. Agents cannot approve, deny or revoke: those calls are refused for agent users.
- **Deciding.** Each pending item is approved or denied separately, and one save sends the choices made on a request. An approval needs an end date: the last day of access, 90 days from today by default, valid through the end of that day in UTC, or no end date. The visitor gets one email (English, like the sign-in email) listing what was approved and what was not; the email carries no manager address.
- **Revoking and expiry.** A manager can revoke an approved item at any time and access stops at once. Access also stops by itself at the end date: the end date is checked on every read, so nothing depends on a scheduled run. `isms server manager` only marks the grant expired and writes the log entry.
- **Limits.** A visitor can have 5 open requests. Asking again for an item that is already pending or already granted is merged into the existing state instead of creating a second request.
- **When an item changes.** Changing an item's access level away from restricted ends its active grants (marked revoked, by the manager who changed it) and leaves its pending requests marked as no longer available, which a manager can only deny (a hidden item's pending requests read the same until it is shown again). Hiding an item and showing it again, or renewing a certification, keeps the grants. A grant never overrides an item that is unpublished, hidden, expired or retired.
- **The NDA still applies.** A granted restricted item needs the same sign-in and NDA acceptance as a gated one; an NDA that is unavailable locks it too.
- **Logging.** Requests, approvals, denials, revocations and expiries are written to the access log, and the reads of a granted item are logged like those of a gated one. A granted certification that is a link to another site is handed out in the item list and is not logged, because the visit happens on the other site.
- **Erasure.** Erasing a visitor on the Visitors tab also deletes their requests, including the message they wrote.

### Trust center access log

The trust center keeps an access log of what visitors do and what managers do to visitors. Managers read it on the trust center screen, Access log tab: newest first, with filters for visitor, item, action and dates (UTC days), a per-visitor History link on the Visitors tab, and a CSV export of the current filters.

- **What is logged.** Visitor sign-ins; NDA acceptances, and the first time a visitor is let through the NDA by an allowed email domain; every view of a gated document and every download of a gated certification or report file, with the version served (version, content hash and the git commit and path) or the file name and its SHA-256; a manager blocking, unblocking, ending the sessions of, or erasing a visitor, with the manager's email; and access requests (requested, approved, denied, revoked, and expired when the end date has passed), with the manager's email where a manager acted. Each entry also records the IP address of whoever acted: the visitor, or the manager for a manager action.
- **What is not logged.** Public items, for anyone, signed in or not. The manager preview. Reading the item list, the overview or the NDA text. A gated certification that is a link to another site is handed out in the item list and the visit itself happens elsewhere, so it is not logged. Gated topic cards, the FAQ and updates are not logged either: their text comes inside the item list, so a signed-in visitor reading them leaves no entry (their sign-in and NDA acceptance are still logged).
- **A read is logged before it is served.** If the entry cannot be written, the document or file is not served (the visitor gets an error).
- **Retention.** Entries are kept for 1 to 10 years, 3 by default, set in the trust center settings. `isms server manager` (the daily cron, see [Scheduled housekeeping](#scheduled-housekeeping)) deletes older entries; without it nothing is ever deleted. Lowering the setting deletes the older entries at the next run.
- **Erasure.** Erasing a visitor on the Visitors tab deletes their profile (name, company), sign-in links, sessions and NDA acceptances. Their own log entries are kept with the IP address removed, so the record of what was read stays; the entries a manager's action wrote keep the manager's address, which is not the visitor's data. An `erased` entry with the manager's email (and no IP address) is added. Erasing a blocked visitor is allowed and removes the block; the person can then sign in again as a new visitor.
- **CSV export.** The export holds every entry of the current filters (not just the loaded page). Cells that a spreadsheet would run as a formula (starting with `=`, `+`, `-`, `@`, a tab or a carriage return) are prefixed with a single quote.
- **The log cannot be edited.** A database trigger refuses every update except removing an IP address, and refuses deleting an entry before the retention has passed (an entry is also removed when its organization is deleted). There is no API to change or delete entries.

### Notifications

Slack and Matrix notifications are configured **per-organization** in the web UI under **Admin > Settings**. There are no server-level env vars for notifications — each org manages its own webhook URLs and tokens.

### Weekly digest

The weekly digest is sent by `isms server manager`, which the server never runs on its own: a deployment must schedule it (see [Scheduled housekeeping](#scheduled-housekeeping)). Without it, no digest is sent.

**The weekly digest** lists what is waiting on a member (the same items as their Inbox: reviews to review or resubmit, comments awaiting a reply, tasks, changes, incidents and corrective actions assigned to them, and suggestions for managers) plus a count of overdue items across the organization. It is sent once per member, per organization, per ISO week, from Monday 08:00 UTC on, and only when something is waiting on that member; a member with nothing pending gets no email that week, and an item arriving later the same week does not trigger one. Agents, inactive users and members who turned the digest off are skipped.

The digest needs `SMTP_HOST`, `SMTP_FROM` (see above) and `ISMS_BASE_URL` in the manager's environment, and honours `ISMS_SUBDOMAIN_ROUTING=1` like the server. If SMTP or `ISMS_BASE_URL` is missing the step is skipped (the manager says so unless run with `--quiet`) rather than sending mail without links. A message that fails to send is retried on the next run.

Each member can turn the digest off for an organization under **Settings > Weekly digest**; the choice applies to that organization only. It is on by default.

### Git commit signing (optional)

| Variable | Description |
|----------|-------------|
| `ISMS_SIGNING_KEY` | Path to an SSH private key for signing git commits |
| `ISMS_SIGNING_NAME` | Committer name for signed commits (default: `isms.sh`) |
| `ISMS_SIGNING_EMAIL` | Committer email for signed commits (default: `git@isms.sh`) |

When set, all git commits made by the server are signed with this SSH key.

### Platform branding (optional)

| Variable | Description |
|----------|-------------|
| `ISMS_TERMS_FILE` | Path to a markdown file with Terms of Service |
| `ISMS_PRIVACY_FILE` | Path to a markdown file with Privacy Policy |
| `ISMS_HIDE_POWERED_BY` | Set to `1` to hide the "Powered by isms.sh" branding |

### Document export licence (optional)

| Variable | Description |
|----------|-------------|
| `ISMS_UNIDOC_API_KEY` | UniDoc metered API key. Licenses PDF and DOCX export. `UNIDOC_API_KEY` is accepted as a legacy alias; if both are set, `ISMS_UNIDOC_API_KEY` wins. |
| `ISMS_UNIDOC_METERED_CACHE` | Set to `0`, `false` or `off` to ask the licence libraries to persist less usage state (default: on). The state directory is still needed. |
| `UNIDOC_LICENSE_DIR` | Directory for the licence libraries' metered state. Default: `unidoc` under `ISMS_DATA_DIR`. It must be writable. |
| `ISMS_EXPORT_FONT_DIR` | Directory of TrueType fonts for PDF export (see below). Unset: the standard PDF fonts. |
| `ISMS_EXPORT_LIMIT_USER_HOURLY` | Exports per member per hour (default 30; `0` = no per-member limit). Metered key only: an offline key has no export limits. See "Export limits" below. |
| `ISMS_EXPORT_LIMIT_ORG_DAILY` | Exports per organization per day (default 500; `0` = no per-organization limit). Metered key only. |
| `ISMS_EXPORT_DIAGRAM_RENDERS` | How many exports that draw Mermaid diagram pictures may render at once on this server (default half the CPUs available to the server process, i.e. GOMAXPROCS, at least 2; `0` = no limit). Applies under any licence; `ISMS_RATE_LIMIT=0` does not turn it off. See "Export limits" below. |

One metered key covers both PDF and DOCX. The server validates it against
UniDoc's cloud in the background at start, so startup never waits for it. A
format appears in `export_formats` of `GET /api/v1/config` once its validation
succeeds; if the cloud is unreachable the server retries after 1 minute, 5
minutes, 15 minutes and then hourly. An invalid key is logged once and not
retried. Without a key, no export format is offered.

Things to plan for:

- Usage is reported to UniDoc while the server runs, so it needs outbound
  network access to `cloud.unidoc.io`.
- The libraries keep metered usage state in files. By default the server keeps
  them in `unidoc` under `ISMS_DATA_DIR` (created with mode 0700), which is
  already your persistent, writable volume, so a read-only root filesystem and an
  unwritable home directory need no extra setup. Set `UNIDOC_LICENSE_DIR` to put
  the state elsewhere; an explicit value is used as given. The server logs the
  directory it uses (never the key).
- The state directory must be writable. It is checked at start by writing and
  removing a temporary file. If it cannot be written, the server logs one warning
  naming the directory and the fix, and offers no export format (`export_formats`
  stays empty, the Export button is hidden, and the endpoint answers 403
  `export_not_licensed`), because licensing would succeed and every export would
  then fail.
- `ISMS_UNIDOC_METERED_CACHE=0` is not a substitute for a writable directory:
  the libraries still write their state file there; with it off they persist
  less. Leave it unset unless UniDoc asks otherwise.
- Do not combine an API key with any offline licence source (see "Offline
  keys" below). Set together, the server logs a warning naming the variables
  (never their values) and turns export off, and does not contact UniDoc.

#### Offline keys

An offline key needs no network, so it suits air-gapped installs. Use either an
offline key or the metered key, not both.

| Variable | Description |
|----------|-------------|
| `ISMS_UNIDOC_LICENSE_KEY` | Offline key applied to both libraries (a UniSuite key, or a single-product key). |
| `ISMS_UNIPDF_LICENSE_KEY`, `ISMS_UNIOFFICE_LICENSE_KEY` | Optional: that library uses this key instead of the shared one. |
| `ISMS_UNIDOC_LICENSE_CUSTOMER_NAME` | Customer name the key was issued to. |
| `ISMS_UNIPDF_LICENSE_CUSTOMER_NAME`, `ISMS_UNIOFFICE_LICENSE_CUSTOMER_NAME` | Optional: customer name for that library; falls back to `ISMS_UNIDOC_LICENSE_CUSTOMER_NAME`. |

Every key variable also has a `_FILE` variant (for example
`ISMS_UNIDOC_LICENSE_KEY_FILE`) holding the path of a file that contains the key.
Use it. A key is several lines long, and not every way of setting variables
keeps the line breaks:

- The server's own env file (`ISMS_SERVER_ENV`) and `docker run --env-file` read
  one line per variable. A key written inline there is cut at its first line and
  rejected (`footer not found`); a key joined onto one line is rejected too
  (`malformed licence key`).
- systemd's `EnvironmentFile=` and Docker Compose's `env_file:` can carry a
  double-quoted value over several lines, but a `_FILE` works everywhere.

The file must be readable by the user the server runs as. With the systemd unit
above (`User=isms`, `ProtectHome=true`) it cannot live under `/home`; in a
container, mount it and give the path inside the container. For example:

```bash
sudo install -d -o root -g isms -m 0750 /etc/isms/licence
sudo install -o root -g isms -m 0640 unidoc.key /etc/isms/licence/unidoc.key
```

```bash
# /etc/isms/server.env
ISMS_UNIDOC_LICENSE_KEY_FILE=/etc/isms/licence/unidoc.key
ISMS_UNIDOC_LICENSE_CUSTOMER_NAME=Acme Ltd
```

For Docker, add `-v /etc/isms/licence/unidoc.key:/run/secrets/unidoc.key:ro`
and set `ISMS_UNIDOC_LICENSE_KEY_FILE=/run/secrets/unidoc.key`. The container's
`isms` user does not share the host's user and group ids, so make sure the
mounted file is readable by it; otherwise the log says `permission denied`.

Rules:

- A key needs a customer name. Without one the server does not try the key.
- The customer name must match the name the key was issued to. Letter case does
  not matter; any other difference does. `docker run --env-file` keeps quotes as
  part of the value, so write the name there without quotes (the server's env
  file, systemd and Compose remove surrounding quotes).
- The licence is read once, at start. Restart the server after changing a key,
  its file or a customer name.
- A per-library key replaces the shared key for that library. If it is rejected,
  the library stays off; the shared key is not tried instead.
- A variable and its `_FILE` variant together are a configuration error for that
  variable. A `_FILE` that cannot be read (or is empty) turns that library off.
- Blank or whitespace-only values count as unset.
- The vendor variables (`UNIPDF_LICENSE_PATH` with `UNIPDF_CUSTOMER_NAME`,
  `UNIOFFICE_LICENSE_PATH` with `UNIOFFICE_CUSTOMER_NAME`) still work on their own.
  A vendor variable that is set owns its library: if the library did not accept it,
  that format is off and any `ISMS_*` key for the same library is ignored.
  The libraries read their variables when the process starts, before the server
  reads its `ISMS_SERVER_ENV` file, so a vendor variable set only in that file is
  never seen and is reported as not accepted. Put vendor variables in the process
  environment (systemd `EnvironmentFile=`, `docker run -e` or `--env-file`,
  Compose `environment:` or `env_file:`), or use the `ISMS_*` variables, which
  work from either place.
- An API key together with any of the above, even a wrong one, is refused: the
  check is on the variable being set, not on the key being valid. This includes
  the legacy `UNIDOC_API_KEY`, so remove a leftover one when moving to an offline
  key.

A key that is wrong never stops the server and never appears in the log. A
rejected key turns off only its library, and `/config` then lists only the formats
that are licensed. Log lines (the first words are `export licence:`):

- `UniPDF did not accept ISMS_UNIDOC_LICENSE_KEY: not a UniDoc licence key; PDF export is off`
  (other reasons: `malformed licence key`, `signature check failed`, or the
  library's own message).
- `UniPDF did not accept ISMS_UNIDOC_LICENSE_KEY_FILE: customer name mismatch, expected '<name on the key>', but got '<name given>'; PDF export is off`
- `ISMS_UNIDOC_LICENSE_KEY is set without a customer name for UniPDF; set ISMS_UNIPDF_LICENSE_CUSTOMER_NAME or ISMS_UNIDOC_LICENSE_CUSTOMER_NAME; PDF export is off`
- `cannot read ISMS_UNIDOC_LICENSE_KEY_FILE (/path): no such file or directory; PDF export is off`
  (or `permission denied`; an empty file logs `ISMS_UNIDOC_LICENSE_KEY_FILE (/path) is empty`)
- `ISMS_UNIDOC_LICENSE_KEY and ISMS_UNIDOC_LICENSE_KEY_FILE are both set; set only one; PDF export is off`
- `UNIPDF_LICENSE_PATH is set but UniPDF did not accept that licence (check the file and UNIPDF_CUSTOMER_NAME); PDF export is off`
- `PDF export licensed from ISMS_UNIDOC_LICENSE_KEY_FILE (offline)` when it
  worked (the line names the variable the key came from).
- `ISMS_UNIDOC_API_KEY and ISMS_UNIDOC_LICENSE_KEY are both set; use one licence type. PDF/DOCX export is off.`

To check without reading the log, `GET /api/v1/config` (no sign-in needed) lists
the licensed formats in `export_formats`.

#### Offline key expiry and upgrades

An offline key has an expiry date, but the libraries compare a non-trial key's
expiry with their own release date, not with today's date. A server keeps
exporting after the date has passed, for as long as it runs the same release.

An upgrade can change that. A newer release may bundle a library version released
after your key expired; that library rejects the key and the format turns off:

- `UniPDF did not accept ISMS_UNIDOC_LICENSE_KEY_FILE: invalid license: The license has already expired. ...; PDF export is off`

A release published before your key's expiry date cannot bundle a library
released after it, so it is safe. Before upgrading to a release published after
that date, install a renewed key. Trial keys are different: they are compared
with today's date and stop working when they expire.

#### Export limits

These limits apply only to formats licensed with a metered key, where every PDF
or DOCX export spends one metered credit. An offline key is not credit-based, so
its formats have no export limits and the two variables have no effect. Any
member who can read a document can export it, including with a read-only API
key. Two limits cap the spend:

- **Per member:** `ISMS_EXPORT_LIMIT_USER_HOURLY` exports per hour (default 30),
  counted by the member's email across all their organizations. An API key
  counts as the member who owns it.
- **Per organization:** `ISMS_EXPORT_LIMIT_ORG_DAILY` exports per day (default
  500).

Exports that draw Mermaid diagram pictures (a PDF or DOCX request that carries
pictures matching a diagram of the document) are also held to a server-wide
number of renders at once, `ISMS_EXPORT_DIAGRAM_RENDERS` (default half the CPUs
available to the server process, i.e. GOMAXPROCS, at least 2; `0` = no limit),
because each can take several seconds of CPU. This applies under any licence,
and `ISMS_RATE_LIMIT=0` does not turn it off. When every slot is busy the
request is refused at once with `503` `export_busy` and `Retry-After: 10`; no
credit is spent, and the web dialog shows the message. Exports without pictures
(a GET, the CLI) are never held back. These `503` answers are expected when
several people export diagram-heavy documents at the same time, not a server
fault: alerts on 5xx answers can leave out a `503` to a `POST` on
`/api/v1/documents/<id>/export`, and if these answers are frequent and the server
has CPU to spare, raise `ISMS_EXPORT_DIAGRAM_RENDERS`.

Each limit is a bucket that holds half the configured number (rounded up) and
refills evenly at the full rate. With the defaults a member can export 15
documents at once, then about one every two minutes, and never more than 45 in
any hour; an organization can export 250 at once and never more than 750 in any
day. Over
a limit the endpoint answers `429` with code `export_rate_limited` and a
`Retry-After` header (seconds); the web dialog and the CLI show when to try
again. Only an export that is about to be rendered counts: a request refused for
a bad format, a missing licence, document or version costs nothing, and a render
that fails is given back. Diagram pictures sent from the web page are decoded
after the credit is taken, at most two at a time for the whole server: once a
picture has been decoded, or has failed to decode, the credit is spent. A client
that leaves (the person cancels the export) before any of that gets its credit
back; one that leaves during the render does not, but no activity is recorded,
as no file was delivered.

A PDF render draws pictures of diagrams up to the pixels of 20 full pages, about
half a second of work for each full page of picture, so at most the time of 20
such pages; the rest print a placeholder. A diagram that repeats reuses its
picture while pictures of up to 4 full pages are kept for repeats; one not kept
is made again and counts against the limit. The server does not limit how many
renders run at once.

`0` turns that one limit off; a value that is not a whole number logs a warning
and keeps the default. `ISMS_RATE_LIMIT=0` turns both off. The counts are kept in
memory per server process, so a restart resets them and several server processes
each count separately: with several replicas behind a load balancer the
effective limit is the configured number times the number of replicas. Divide
the numbers by the replica count if the total matters.

#### PDF fonts

PDF export draws text with fonts read from disk; no font is built into the
binary. Point `ISMS_EXPORT_FONT_DIR` at a directory of TrueType (`.ttf`) files
with these names (lower case):

| File | Used for |
|------|----------|
| `sans-regular.ttf` | body text; **required** to use the directory at all |
| `sans-bold.ttf` | bold text, headings, table headers |
| `sans-italic.ttf` | italic text |
| `sans-bolditalic.ttf` | bold italic text |
| `mono-regular.ttf` | code |

Every file except `sans-regular.ttf` is optional; a missing one falls back to
`sans-regular.ttf`. Fonts are read once and the PDF embeds only the glyphs a
document uses, so files stay small. OpenType fonts with PostScript (CFF)
outlines load, but only TrueType is supported.

Without a usable directory (unset, no `sans-regular.ttf`, or a file that is not
a valid font) the export uses the standard PDF fonts (Helvetica and Courier) and
still succeeds. Those fonts cover Western European text (Latin-1 and the Windows
code page 1252 symbols); any other character, such as Polish letters outside
Latin-1, Cyrillic, Greek or CJK, is printed as `?`. To print those scripts, supply
fonts that contain them. A free family such as Noto Sans and Noto Sans Mono (SIL
Open Font License, from the official Noto project at fonts.google.com/noto) works;
copy its regular, bold, italic, bold italic and mono files to the names above.
The server logs which fonts it chose, and why, the first time a PDF is exported.

A PDF with characters the fonts cannot print is still saved, and the person who
exported it is told: the web dialog shows a warning with the number of distinct
characters printed as `?`, and the CLI prints the same on stderr. Either one
suggests DOCX (whose text is drawn by the reader's own fonts) or asking you to
set `ISMS_EXPORT_FONT_DIR`. The count reaches clients in the
`X-Export-Unprintable-Characters` response header. Likewise, a Mermaid diagram
without a picture prints as a placeholder (always from the CLI), and so does
one past the picture limit of a PDF (the pixels of 20 full pages of pictures in
one export; a repeat reuses its picture only while it is kept, see above); the
number of such diagrams reaches clients in `X-Export-Missing-Diagrams`; the web
dialog warns with it, and the CLI prints the number on stderr and points to the
web page.

### CLI-only variables

These are used by the CLI client, not the server:

| Variable | Description |
|----------|-------------|
| `ISMS_API_URL` | API endpoint URL. If unset, derived from `ISMS_BASE_URL` + `/api`. |
| `ISMS_API_TOKEN` | Bearer token for CLI authentication (also accepted as `ISMS_API_KEY`) |
| `ISMS_ORGANIZATION` | Organization UUID for CLI operations |
| `ISMS_ROOT` | Local git repo root directory for CLI |
| `ISMS_USER` | User email for CLI task attribution |
| `ISMS_ENV` | Path to env file for CLI commands |
| `ISMS_SERVER_ENV` | Path to env file for `isms server` commands |
| `CF_ACCESS_CLIENT_ID` | Cloudflare Access service token client ID (for CLI through CF Zero Trust) |
| `CF_ACCESS_CLIENT_SECRET` | Cloudflare Access service token client secret |

## Dates and time zones

The server always works in UTC, whatever the host's `TZ` or the PostgreSQL server's `TimeZone` setting. There is nothing to configure.

- Every `isms server ...` command pins the process to UTC, and `isms server serve` logs `time zone: UTC (host TZ=...)` at startup. Server log timestamps are therefore UTC, and so are the times printed by admin commands run as `isms server ...` (`user list`, `org list`, `api-key list`, the `manager` output), because those commands are pinned to UTC too.
- Every database connection is set to UTC when it opens, overriding the connection string and the server default, so `CURRENT_DATE` and date comparisons in queries are on the UTC day.
- Calendar dates (due dates, review and next-review dates, planned and end dates, contract expiry, valid-until) are UTC calendar days. Every team member sees the same date, in the web app and the CLI.
- Timestamps (created, updated, started, completed, last seen) are shown in each viewer's own time zone, in both the web app and the CLI.
- An item is overdue once its due day has ended on the UTC day: an item due 1 Jan is overdue from 2 Jan 00:00 UTC. The web app, the CLI, the overdue list, the weekly digest and the `manager` housekeeping all use this one rule.

## First run

### 1. Create the database

```bash
createdb isms
```

### 2. Set minimum configuration

```bash
cat > /etc/isms/server.env << 'EOF'
DATABASE_URL=postgres://isms:password@localhost/isms?sslmode=disable
ISMS_SECRET=<output-of-openssl-rand-hex-32>
ISMS_STORAGE_BACKEND=file
ISMS_DATA_DIR=/var/lib/isms/data
ISMS_TEMPLATE_PATH=/opt/isms-templates
ISMS_BASE_URL=https://isms.company.com
EOF
chmod 600 /etc/isms/server.env
```

### 3. Start the server

```bash
export ISMS_SERVER_ENV=/etc/isms/server.env
isms server serve --addr :8080
```

On first start, the server automatically creates the `schema_migrations` table and applies all pending migrations. You will see output like:

```
Running database migrations...
  Applying 20260327000000_initial_schema.sql...
  Applied 1 migration(s).
```

Migrations are embedded in the binary and tracked in the `schema_migrations` table. They are idempotent — running the server again skips already-applied migrations.

You can also run migrations separately without starting the server:

```bash
isms server migrate
```

### 4. Create the first organization and admin user

```bash
# Create a user
isms server user create --email admin@company.com --name "Admin Name" --password 'changeme'

# Create an organization (auto-initializes a bare git repo at $ISMS_DATA_DIR/repos/myco.git)
isms server org create --name "My Company" --slug myco

# Add the user as admin
isms server org add-member --org myco --email admin@company.com --role admin
```

### 5. Create an API token for CLI access

```bash
isms server api-key create --name cli --email admin@company.com --org myco
```

Save the printed token. It will not be shown again.

### 6. Scaffold a template

Log into the web UI at your `ISMS_BASE_URL`, navigate to Documents, and click a template card (e.g. ISO 27001). Alternatively, use the CLI:

```bash
export ISMS_ENV=/path/to/client.env
isms init --template iso27001
```

## Backup and restore

### What to back up

Three data stores need coordinated backup:

1. **PostgreSQL** — users, orgs, reviews, risks, assets, all registers, audit trail
2. **Git repositories** — `$ISMS_DATA_DIR/repos/` — bare git repos (one per org)
3. **Blob store** — `$ISMS_DATA_DIR/` (if `ISMS_STORAGE_BACKEND=file`) or your S3 bucket — branding assets, evidence files

### Backup procedure

```bash
#!/bin/bash
# Coordinated backup — run from cron
BACKUP_DIR=/var/backups/isms
TIMESTAMP=$(date +%Y%m%d_%H%M%S)

mkdir -p "$BACKUP_DIR"

# 1. PostgreSQL dump
pg_dump -Fc isms > "$BACKUP_DIR/isms-pg-$TIMESTAMP.dump"

# 2. Git repos (rsync for incremental)
rsync -a /var/lib/isms/data/repos/ "$BACKUP_DIR/repos/"

# 3. Blob store (local file backend)
rsync -a /var/lib/isms/data/ "$BACKUP_DIR/blobs/" --exclude repos/

# For S3 backend, use your provider's backup mechanism or:
# aws s3 sync s3://your-bucket "$BACKUP_DIR/s3/"
```

### Restore procedure

```bash
# 1. Restore PostgreSQL
pg_restore -d isms --clean --if-exists isms-pg-20260416_030000.dump

# 2. Restore git repos
rsync -a /var/backups/isms/repos/ /var/lib/isms/data/repos/

# 3. Restore blobs
rsync -a /var/backups/isms/blobs/ /var/lib/isms/data/ --exclude repos/

# 4. Start the server — migrations will run if the binary is newer
isms server serve --addr :8080
```

The git repos must match the Postgres state. The `organizations` table stores the `repo_path` for each org. If that path no longer opens (for example after moving the data directory), the server falls back to `$ISMS_DATA_DIR/repos/<slug>.git` and logs a warning naming both paths. The stored path wins whenever it still opens, so remove or move any old copy left there. The database row is never rewritten automatically; see [Git repo not found for organization](#git-repo-not-found-for-organization) to make the new location permanent.

## Upgrade procedure

1. Stop the server (or let systemd handle the restart):

```bash
sudo systemctl stop isms
```

2. Replace the binary:

```bash
sudo cp isms-new /usr/local/bin/isms
sudo chmod +x /usr/local/bin/isms
```

3. Start the server:

```bash
sudo systemctl start isms
```

Migrations run automatically on startup. The server logs which migrations are applied. If no new migrations exist, you'll see `No pending migrations.`

4. Verify:

```bash
isms version
curl -s https://isms.company.com/healthz
# → ok
```

There is no downgrade mechanism. Take a backup before upgrading.

### Upgrading from a release before UTC dates

On a server that ran west of UTC (a host `TZ` such as `America/New_York`), a date sent as an epoch number to a date-only field could be saved one day early, and each later save of the same record could move the date back another day. This covers the web app and any API, MCP or CLI client. The affected fields are due dates on tasks, corrective actions and audit findings, review and next-review dates, audit planned and end dates, and supplier contract expiry. Stored dates are not changed automatically: after upgrading, check those dates on records created or saved on such a server, and correct any that are a day or more early.

Organizations whose PostgreSQL `TimeZone` was not UTC will also see overdue boundaries move: items now become overdue at 00:00 UTC after the due day instead of at midnight in the database's zone.

### Upgrading: client IP behind proxies

Forwarding headers (`X-Forwarded-For`, `X-Real-IP`, `CF-Connecting-IP`) are now believed only from trusted proxies. The default covers a proxy on the same host or a private network. Cloudflare deployments set `ISMS_TRUST_CLOUDFLARE=1` (under the condition given for that variable); until then the server logs a warning when `CF-Connecting-IP` arrives from a trusted proxy. A proxy on a public address must be listed in `ISMS_TRUSTED_PROXIES`, or every user appears as the proxy's address and shares its per-IP limits. List them together with the proxy's own address (for example `127.0.0.1`), because the value replaces the default. Login attempts and other addresses recorded before the upgrade are kept as they were and may hold client-chosen values.

## Monitoring

### Health endpoint

```
GET /healthz → 200 "ok"
```

This endpoint is unauthenticated (excluded from auth middleware). Use it for load balancer health checks and uptime monitoring.

```bash
curl -f http://localhost:8080/healthz || echo "ISMS is down"
```

### Logs

The server uses Echo's logger middleware and Go's `log` package. Output goes to stdout/stderr. With systemd, logs go to the journal:

```bash
journalctl -u isms -f
```

Structured log lines include HTTP method, path, status code, and latency for every request.

#### Finding the cause of a server error

When a request fails inside the server, the user sees only a request id, for example
`internal server error (request id 0f8fad5bd9cb469fa16570867728950e)`. The web app shows the same id as
its reference. The cause (a database error, a repository that does not open, a panic) never goes to the
user; it is logged under that id. Search the log for it:

```bash
journalctl -u isms | grep 0f8fad5bd9cb469fa16570867728950e
```

Two lines match: `internal server error: request_id=<id> <method> <path>: <cause>`, and the request's access-log
line, whose `id` field is the same id.

Every response carries the id in its `X-Request-ID` header. If your reverse proxy sends an `X-Request-ID` of
8 to 64 letters, digits, `.`, `_` or `-`, the server uses it, so the proxy's log and the server's log share
the id. With nginx, add `proxy_set_header X-Request-ID $request_id;`. Any other value is replaced with a
generated id.

### What to watch

- **Health endpoint** — `/healthz` returning 200
- **Process alive** — systemd restart count, process uptime
- **PostgreSQL connections** — the server uses pgx connection pooling; watch `pg_stat_activity` for connection count
- **Disk space** — git repos grow with every document edit; blob store grows with evidence uploads
- **Migration failures** — if the server fails to start after upgrade, check logs for migration errors

## Scheduled housekeeping

`isms server manager` runs the platform's automated housekeeping for every organization. The server does not schedule it: run it from cron (or any scheduler) with the same environment as the server, including `DATABASE_URL`. Running it often creates no duplicates while a task is open; once that task is completed or cancelled, an item that is still overdue gets a new task on the next run. An item stops producing tasks when its review is recorded (its next review date moves forward) or, for a contract, when its expiry date is updated.

Each run:

- Creates review tasks for overdue risks, suppliers, systems, legal requirements, documents past their review cycle, and objectives with overdue check-ins.
- Creates renewal tasks for supplier contracts and supplier evidence links that are expiring or expired.
- Backfills missing next-review dates on suppliers and systems.
- Notifies on supplier contracts 30 days, 7 days, and 0 days from expiry.
- Emails each member their weekly digest (see [Weekly digest](#weekly-digest)).
- Marks trust center access grants past their end date as expired and logs each in the access log. Access already stops at the end date without this run; it only brings the stored status and the log up to date.
- Deletes trust center access log entries older than each organization's retention (see [Trust center access log](#trust-center-access-log)).

Tasks are assigned to the item's owner. An item with no owner is skipped and reported as unassigned (the dashboard's Create Tasks button assigns those to whoever clicks it). A task that cannot be created is reported as failed and logged. If an organization's overdue data cannot be read, that organization's run creates no tasks and reports an error (printed even with `--quiet`), while its contract-expiry notifications are still sent. The first run on an existing installation creates a task for every item that is overdue at that moment, so expect a one-off batch. Each review task is linked to the record it reviews and shows on both Links tabs; contract and certificate renewals link to the supplier. A run, and the Create Tasks button, also link an existing open review task that they skip, so older review tasks without a link get one, and a link removed by hand comes back while the task is open and the item is overdue. Trust center certification renewals have no record to link.

```bash
# Every hour, printing only when something was done or failed
0 * * * * /usr/local/bin/isms server manager --quiet

# Daily at 8am, with a summary
0 8 * * * /usr/local/bin/isms server manager
```

## Secret rotation

### ISMS_SECRET

`ISMS_SECRET` is used for two things:

1. **JWT signing** — all active web sessions are signed with HMAC-SHA256 using this secret
2. **AES-256-GCM encryption** — OIDC client secrets, OTP (TOTP) secrets, and sensitive org settings are encrypted at rest with a key derived from this secret

**Changing ISMS_SECRET will:**

- Invalidate all active JWT sessions (users must log in again)
- Make all encrypted OIDC client secrets unreadable (SSO login will break until re-entered)
- Make all OTP secrets unreadable (users with TOTP enabled will be locked out until OTP is disabled and re-enrolled)
- Make any encrypted org settings unreadable

**Rotation procedure:**

1. Back up the database
2. Note all OIDC provider configurations (you will need to re-enter client secrets)
3. Identify users with TOTP enabled
4. Stop the server
5. Update `ISMS_SECRET` to the new value
6. Start the server
7. Re-enter OIDC client secrets in Admin > SSO for each organization
8. Notify users with TOTP to re-enroll (admin can disable OTP for a user via the database, then the user re-enables it)

There is no automatic re-encryption tool. Plan secret rotation during a maintenance window.

### API tokens

API tokens are stored as SHA-256 hashes. They are not affected by `ISMS_SECRET` rotation. To revoke a token:

```bash
isms server api-key list
isms server api-key revoke <key-id> --email owner@company.com
```

### OIDC client secrets

OIDC client secrets are encrypted in the database with `ISMS_SECRET`. To rotate an OIDC secret, update it in Admin > SSO in the web UI (which re-encrypts with the current secret).

## Disaster recovery

### Full restore from backup

1. Provision a new server with PostgreSQL
2. Create the database: `createdb isms`
3. Restore the Postgres dump: `pg_restore -d isms isms-pg-TIMESTAMP.dump`
4. Restore git repos to `$ISMS_DATA_DIR/repos/<slug>.git` (the server finds them there even if the stored `repo_path` is stale; use `isms server org set-repo-path` for repos kept elsewhere)
5. Restore blob store files
6. Deploy the same (or newer) binary
7. Set environment variables (same `ISMS_SECRET` — if you lost it, see secret rotation above)
8. Start the server

### Re-creating from scratch

If you have no backup but need to get running again:

1. Deploy the binary and start with a fresh database — migrations create the schema
2. Create org and users via the CLI
3. Scaffold templates
4. All Postgres data (reviews, risks, audit trail, etc.) is lost
5. If you have the git repos, document content is preserved — the server will read documents from the existing repos

## Daily, weekly, and monthly operations

### Daily

- Check `/healthz` is responding (automated monitoring)
- Review the **Inbox** in the web UI or via `isms inbox` for pending reviews and notifications
- Check `isms overdue` or the **Dashboard** for overdue tasks and review cycles

### Weekly

- Review open tasks: `isms status` or Dashboard > Tasks
- Check for stale reviews (open for too long without action)
- Review incident register for anything needing follow-up
- Run `isms server api-key list` to check for unused tokens

### Monthly

- Review risk register — re-assess risks approaching review dates
- Check supplier review dates
- Review legal register for upcoming compliance deadlines
- Verify backups by test-restoring to a staging instance
- Check disk usage on the data directory
- Review the audit programme calendar

### Checking references

Records link to each other (a risk to a legal requirement, an incident to a task, and so on). The API only accepts a link whose two ends exist, but links saved by older versions may point at nothing, and a link to a record that was later deleted stays behind. Some links are also stored under the other spelling of a record (a program by row id instead of its key, an objective by row id instead of its display id, an audit, finding or audit programme by bare number instead of `AUDIT-`, `FIND-` or `AP-`), which can show the same record twice on a Links tab. Run the check after upgrading, since links made by older versions may be stored that way, and now and then afterwards:

```bash
isms server references check            # report only, changes nothing
isms server references check --org acme # one organization
isms server references check --fix      # delete the broken links, rewrite or merge the rest
```

The report lists each broken link with the reason: a bare number instead of an identifier, a record that does not exist, a record that was deleted, or a document that is not in the repo. Links under the other spelling of a record are listed after them, with the id they should have and whether `--fix` rewrites them or merges them into the link that already uses it (the merged link stays manual if either was). Comment mentions stored that way are rewritten too. If a lookup itself fails (an organization's git repo is missing on this machine, or the database errors), those links are listed as `unchecked` and are never deleted, even with `--fix`.

The command exits 0 when every link resolves and uses its canonical id (with `--fix`: when every broken link was deleted, every other link was rewritten or merged, and none was unchecked) and 1 when broken, unchecked or non-canonical links remain. Run it on the server machine with the server's environment, since it needs `DATABASE_URL` and read access to every organization's repo.

### Annually

- Full document review cycle — use `isms overdue` to generate tasks for documents past their review date
- Internal audit execution
- Management review preparation
- Rotate `ISMS_SECRET` if required by your security policy (see secret rotation section)

## Troubleshooting

### Server won't start: "DATABASE_URL is required"

The `DATABASE_URL` environment variable is not set. Ensure your env file is loaded:

```bash
export ISMS_SERVER_ENV=/etc/isms/server.env
```

### Server won't start: "ISMS_SECRET is required" or "ISMS_SECRET must be at least 32 characters"

Generate a secret: `openssl rand -hex 32` (produces 64 hex characters).

### Server won't start: "ISMS_STORAGE_BACKEND is required"

Set `ISMS_STORAGE_BACKEND=file` or `ISMS_STORAGE_BACKEND=s3` in your environment.

### Migration failure on startup

Check the log output for the specific SQL error. Common causes:
- Database user lacks `CREATE TABLE` privileges
- Connecting to the wrong database
- Partial migration from a previous interrupted run — check `schema_migrations` table for the last applied version

If a migration is partially applied, you may need to manually fix the database state and insert the version into `schema_migrations`.

### "ISMS_TEMPLATE_PATH not set" when scaffolding

The template directory is not configured. Set `ISMS_TEMPLATE_PATH` to the directory containing your templates (typically a cloned `isms-templates` repo).

### SSO / OIDC login fails after secret rotation

OIDC client secrets are encrypted with `ISMS_SECRET`. After rotation, re-enter the client secret in Admin > SSO for each OIDC provider.

### Users locked out after secret rotation (TOTP)

OTP secrets are encrypted with `ISMS_SECRET`. An admin needs to disable OTP for affected users (via direct database update on the `users` table, clearing the `otp_secret` and `otp_enabled` columns), then users re-enroll.

### WebAuthn / passkeys not working

Passkeys require `ISMS_BASE_URL` to be set correctly. The Relying Party ID is derived from the hostname in `ISMS_BASE_URL`. If this doesn't match the domain users access, passkey registration and login will fail.

The passkey prompt shows the org's display name (the `branding_name` setting, or the org name), fixed at the time the passkey was registered. Renaming the org afterwards doesn't change what already-registered passkeys show.

### CORS errors in browser

Set `ISMS_BASE_URL` to the URL users access (e.g. `https://isms.company.com`). The server uses this as the CORS allowed origin. For multiple origins, use `ISMS_CORS_ORIGIN=https://origin1.com,https://origin2.com`.

### Rate limiting in development/testing

Rate limiting counts failed logins (a wrong email or password, or a failed passkey login) over a rolling 15-minute window. It does not limit ordinary API traffic. There are two limits:

- **Per email:** after 5 failed logins, further logins for that email get `429 Too Many Requests`. A successful login clears that email's count.
- **Per IP address:** after 20 failed logins, that address gets `429` from all the sign-in endpoints: login, signup, email verification, forgot-password, passkey login, OIDC sign-in and the Cloudflare Access session. Set `ISMS_RATE_LIMIT` to a positive number to change this cap. The per-email limit stays at 5.

Disable both with `ISMS_RATE_LIMIT=0`. The integration test suite needs this on the server, because it runs many failed logins on purpose.

The public trust center API has its own limit, separate from the two above: requests per minute per IP address, not failed logins. See `ISMS_TRUST_RATE_LIMIT`. `ISMS_RATE_LIMIT=0` disables it too.

PDF/DOCX export has per-member and per-organization limits, because with a metered key each export spends a credit; they do not apply under an offline key. See "Export limits" under the document export licence. `ISMS_RATE_LIMIT=0` disables them too. The limit on diagram renders running at once (`ISMS_EXPORT_DIAGRAM_RENDERS`) is separate and stays on.

Trust center visitor sign-in has limits of its own, because anyone on the internet can ask for a link to be emailed:

- **Per IP address:** at most 10 sign-in link requests per 15 minutes on the link endpoint; over that a request gets `429` with a `Retry-After` header. Other trust center requests do not count. `ISMS_RATE_LIMIT=0` turns this limit off.
- **Per email address:** at most 3 links per address per 15 minutes within one organization, and at most 10 per address per hour across all organizations, so one inbox cannot be flooded. Over either limit the request is answered as usual but no email is sent.
- **Per organization:** at most `ISMS_TRUST_SIGNIN_ORG_HOURLY` emails per hour (default 500), a backstop. When it is reached, no more are sent until a slot frees up, and managers see a "sign-in emails are paused" warning with the time they resume.

The address and organization limits are counted in the database, so they hold across server processes and restarts. The per-IP limit is in memory per server process, and the address is the client IP described under Reverse proxy, as for `ISMS_TRUST_RATE_LIMIT`. The per-address and per-organization limits do not depend on the IP address.

### CF Access warning: "ISMS_CF_AUDIENCE not set"

When `CLOUDFLARE_TEAM_DOMAIN` is set but `ISMS_CF_AUDIENCE` is not, the server logs a warning on startup. Without the audience check, any CF Access JWT from any application on your team domain is accepted. Set `ISMS_CF_AUDIENCE` to the Application Audience (AUD) tag from your CF Access dashboard.

### Cloudflare Access as web login (Zero Trust SSO)

With `CLOUDFLARE_TEAM_DOMAIN` + `ISMS_CF_AUDIENCE` set and ISMS published behind a CF Access application, a user who has already passed CF Access (e.g. via Entra at the CF layer) is logged into the **web app** automatically — no separate ISMS login. On load the SPA calls `GET /api/v1/auth/cf-session`; behind CF Access the proxy adds the identity headers, the server **validates the Access JWT** (not just the email header), resolves the user, and mints an ISMS session. The same CF identity also authenticates the API, CLI, and git.

By default the user must already exist in ISMS and be a member of the org. To skip the manual "create the user" step, enable JIT provisioning:

```
ISMS_CF_AUTO_PROVISION=1
```

With this on, the first CF Access login **creates the user record** (no org, no role). They can authenticate, but can't load an org's data until an **admin adds them to the right organization** — Admin → Members, or:

```
isms server org add-member --org acme --email user@acme.com --role reader
```

There is intentionally **no default org/role**: which org someone belongs to, and at what role, is a deliberate decision, not an env-var guess.

**Security tradeoff — read before enabling JIT.** Auto-provisioning is safe **only when your CF Access policy is the source of truth for who may reach ISMS.** If a route is left unprotected, or a CF Access token leaks, an unintended user could create an account. Mitigations: it's opt-in (default off); a provisioned user has **no org access at all** until an admin grants it (so a stray account can see nothing); and the Access JWT is always cryptographically verified — a missing/invalid token never provisions.

### Git repo not found for organization

The `organizations` table stores `repo_path` for each org. If the stored path does not open as a git repository, the server and `isms server references check` fall back to `$ISMS_DATA_DIR/repos/<slug>.git` and log a warning naming both paths. If neither opens, the error names both paths. The server never creates a missing repo.

The stored path wins whenever it still opens, so an old copy left at the old location keeps being used: remove or move it. The database row is never rewritten automatically. To make the new location permanent (this is required for orgs created with `--repo-path` outside the data directory), run:

```bash
isms server org set-repo-path --org myco --path /new/path/repos/myco.git
```

The path must open as a git repository. Restart the server afterwards, because it keeps each org's repo open for the life of the process.

### Checking database migration state

```sql
SELECT version, applied_at FROM schema_migrations ORDER BY version;
```
