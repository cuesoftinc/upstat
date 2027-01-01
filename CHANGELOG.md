# Changelog

All notable changes to Upstat are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/).

## [Unreleased]

### Fixed

- Slack incoming webhooks receive a `text` message instead of the versioned envelope, which Slack rejected: `&`, `<` and `>` are escaped so monitor names cannot mention channels, and a recovery adds a `Duration:` line (#373).

- Webhook down/recovered payloads now carry the open incident's `id` and `started_at` instead of `null`: the evaluator mints a deterministic incident id on each down transition and common creates the auto-incident with it, so the payload names the same incident the dashboard shows (#374).
- A down transition whose `incident_id` is not a UUID still opens its incident, with an id from the database, and logs the invalid value (#552).
- A payload the collector refuses with a 4xx now gets the shared error envelope from the OTLP/HTTP gateway, with the collector's status, instead of the collector's own body, and so does an unknown path (#470).

- The API host (`api-upstat.cuesoft.io`) now serves the telemetry query reads: api/common forwards `/v1/query`, `/v1/stats`, `/v1/logs*`, `/v1/traces*`, `/v1/services`, `/v1/metrics*`, `/v1/rum*` and `/v1/usage` to api/query instead of answering 404, so sibling products can read stats from the API host with their session (#364). When `QUERY_URL` is unset or api/query is unreachable, those roots answer `502 backend_unavailable` instead.
- Common no longer wakes ClickHouse on a cold start when the Postgres ledger shows the schema current (#401, sub-issue of #333).
- A Valkey key prefix without a trailing colon now gets one in every service.
- Analytics warns once per five minutes for a repeating Valkey failure.

### Added

- Every page has a distinct, page-first document title (`<Page> | Upstat`): the root layout sets the title template, section layouts pass it down, and `/dashboard` has its own "Overview" title (#491).
- Enter the emailed six-digit code in the app to verify email channels.
- Email alert channels require a one-time six-digit code, with a 15-minute expiry and three attempts, before they can be used (#368).
- `gitbook-docs.yaml` for GitBook's site-wide Git Sync, `.gitattributes` keeping shell scripts LF, and `web/.gitignore` ignores the `AGENTS.md` that `next dev` writes (#441).
- Dependabot updates the two Go modules together in one grouped PR, so an api/common bump no longer breaks api/query's build (#441).
- Backend rebuilt on the system design: common, query, gateway, analytics.
- Telemetry query service reading ClickHouse with org row policies.
- OTLP ingest gateway over HTTP and gRPC with per-key quotas.
- Analytics service evaluating checks, rules and SLOs, then sending alerts.
- Regional probe services in us-central1 and us-east4.
- Daily prune job for expired telemetry and check history.

- Monitor CRUD, recent checks and status page endpoints on api-common.
- Webhook alert channels return a one-time `signing_secret` on create and support `POST /v1/channels/{id}/rotate` (admin-only) to replace the secret and reset verification.
- `POST /internal/jobs/run-checks` on api/common, guarded by scheduler OIDC token.
- `WORKER_ENABLED` flag to turn off the in-process monitor loop.
- Staging estate documented: Cloud Run, Cloud Scheduler, Valkey and the `stg` secrets config.
- Release workflow deploys both API services to Sandbox on merge to main.
- Datadog service catalog entry for the Upstat system.
- `@axe-core/playwright` a11y smoke coverage for home, `/signin`, and the
  dashboard home route — the axe-core gate the sibling repos already run (#209).
- Web app manifest at `/manifest.webmanifest`: install identity — product
  name, theme colors, and icons (#206).
- Settings goes route-backed tabs: General | Members | Keys & properties |
  Integrations | Data & privacy | Appearance | Usage — seven deep-linkable
  tabs (#188).
- Self-host install snippet goes tabbed: Docker Compose and Helm (#184).
- SEO plumbing: sitemap, `robots.txt`, canonical URLs, an Open Graph card, and
  a real brand favicon in place of the placeholder (#195).

- Full observability web application (monitors, incidents, logs, metrics, RUM,
  and public status pages) built from the shared component registry over a
  mock CRUD API, with multi-organization onboarding.
- Synthetics builder (HTTP, multi-step, and browser checks) with a
  step-by-step run view; a status-page builder; log pattern grouping; usage
  metering; and an RUM session drill-down.
- Portable dashboards (export/import as versioned JSON), correlated logs
  inside the trace/span view, "declare incident" directly from an alert, and
  a mobile navigation-rail drawer.
- A Features pillar dropdown in the marketing nav, a colorblind-safe chart
  mode with accompanying data tables, virtualized log streams, postmortem
  authoring, and grouped monitor views.
- Interactive Scalar API reference at `/docs/api`, rendered live from the
  repository's OpenAPI spec.
- Tri-state theme control (light / dark / system).

- Production service bootstrap: `/health` + `/ready`, structured `slog` logging,
  and signal-cancelled graceful shutdown (Go); FastAPI `lifespan` (observability).
- Merged the `web/.deprecated` dashboard into the main app: home at `/` and
  product dashboard at `/dashboard/*` (the merge's initial `/login`/`/signup`
  routes were retired later in this same cycle in favor of `/signin` — see
  Changed/Removed below).
- Local Docker stack: root `docker-compose.yml` (mongo, api-common:8080,
  api-observability:8081, envoy:8082, web:3000) and `.env.example`.
- Standardized repository structure and shared CueLABS™ community-health files, a
  scoped Dependabot config, `.editorconfig`, root `Makefile`, `scripts/`, and
  `docs/overview.md` + `docs/setup.md`.

- `.cuelabs/project.yaml` — the CueLABS project manifest (standards
  catalog v2): declares surface truth — web active; `api/common` + `api/observability` and mobile flutter planned —
  so standards tooling audits declared state instead of inferring it (#213).

### Changed

- Every service scales to zero; alerts settle inside the check run.
- Manifest declares Google sign-in, Kafka and the session JWT deviation.
- The web reads its API base from `NEXT_PUBLIC_API_URL` instead of `NEXT_PUBLIC_API_BASE`.
- `NEXT_PUBLIC_TEST_MODE` is switched on with `true` instead of `1`.
- Observability reads monitors and checks from api-common over HTTP.
- Docs describe provisioning without naming internal repositories.
- Parity convergence: web deps aligned to the sibling pin set (Next
  16.2.11, React/React-DOM 19.2.8, `@types/node` ^24, `@testing-library/jest-dom`
  ^7, prettier ^3.9.6, `@scalar/api-reference-react` ^0.9.59, `@vitejs/plugin-react`
  ^6.0.4, plus a `repository` field); generic time/PRNG helpers moved out of
  `mocks/util.ts` into `web/src/lib/format.ts` + `random.ts`; the mock reset
  test seam moved to `/api/mock/v1/testing/reset`; `auth/test-mode.ts` renamed
  `test-mode-provider.ts` (`SESSION_KEY`); `api/common` on Go 1.26 (Dockerfile
  `golang:1.26-alpine`, binary renamed `upstat` → `app`); CI `setup-node` on
  24; eslint gained the org's `@mui`/`@emotion`/`dayjs`/`moment` import bans
  plus `eslint-plugin-testing-library`/`@testing-library/dom`; Dependabot's
  npm block gained apparule's major-version ignore list (#209).
- The command palette and the keyboard-shortcut overlay ride the same dialog
  primitive as the rest of the overlay set — focus is trapped while they are
  open; dismissal and focus-restore behavior are unchanged (#206).
- The demo chart's crosshair tooltip follows the hero loop without shifting
  layout — home CLS lands at ~0 (#206).
- The skip-to-content link converges on the canonical implementation
  (#206).
- `/docs/api`'s Scalar reference now loads on user intent instead of shipping
  eagerly with the route (#198).
- Tree-shape parity: env reads route through typed `config/env.ts`
  accessors, the gRPC client rehomes under `models/repositories/`, and the
  root layout's fallback description matches the shipped OG tagline (#199).
- Dashboard CLS (NavRail width settling before first paint, reserved widget
  frame heights, a stable `IncidentBanner` slot) and home TBT (below-the-fold
  demo panels mount on intersection) both land inside budget (#201).

- Dead-code and env-plumbing cleanup: removed dead exports, scaffold assets,
  an unused dependency, and the dead `NEXT_PUBLIC_BASE_URL` env plumbing
  (docs now name the real var); piped Playwright's `webServer` output so CI
  server deaths are diagnosable (#190, #191, #193).

- Marketing content pass: the nav/footer "Dashboards" slot became "Platform"
  (linking to the pillar grid), duplicate community CTAs were consolidated to
  three canonical spots, and `/login` was retired in favor of `/signin`.
- Mobile-responsive pass across the dashboard, status pages, and home: no
  document-level side-scroll at 390px, a collapsed top-bar utility cluster,
  and single-column stacking for widget/stat grids.
- Floating layers (popovers, dropdowns, menus, notification/time-picker
  panels) never overflow the viewport.
- Demo-realism pass: deploy-correlated telemetry, a coherent activity feed,
  and accessible live-region announcements.

- Canonical Go module path `github.com/cuesoftinc/upstat/api/common`; dotted Go
  filenames renamed to snake_case; flagged log calls moved to slog; observability
  entrypoint moved to `app/main.py`; per-service README/.gitignore/.env.example
  standardized; Envoy image pinned.
- Architecture doc paths (incl. mermaid click links) updated for the
  `cmd/server` + `internal/` and `app/` restructures; the gRPC API doc now
  covers `GetRecentChecks` and the companion `InsightService` proto and drops
  removed SMTP config; Helm values document the external MongoDB requirement
  and gained an optional `envFrom` secret hook; `calendar.type.ts` renamed to
  `calendar.types.ts` to match the `.types.ts` convention.

- Migrated `api/common` to `cmd/server` + `internal/` (singular packages,
  `snake_case.go`); `api/observability` to singular folders + `lifespan`.
- Standardized web naming (kebab-case folders + modules, PascalCase components).
- Aligned README + docs (overview, setup) to the shared CueLABS™ section
  structure; run commands use `make up` / `go run ./cmd/server`.
- Renamed the Python service `api/reliability-service` → `api/observability`.
- Folded the standalone `deploy/envoy` config into the `deploy/helm` chart.
- Aligned `.gitignore`, `.editorconfig`, and `.dockerignore` to the shared
  standard; renamed `CHANGELOG` → `CHANGELOG.md`.

- `SECURITY.md` and `CONTRIBUTING.md` synced to the v2 standards
  templates: the security policy gains the private-vulnerability-reporting
  flow with the dedicated `security@cuesoft.io` mailbox, and contributor
  setup routes through the README, `.env.example`, and `make help` (#213).

### Removed

- Product gRPC services, protobuf clients and the Envoy gRPC-Web proxy.
- `api/common/Makefile` (no sibling repo carries one — the root `Makefile`
  is the org entrypoint) and the duplicated `src/generated/` block in
  `web/.prettierignore` (#209).
- The legacy quarantine tree (pre-registry login/signup, dashboard, and
  component trees).

- 24MB committed build binary, trained `.pkl` artifacts (now git-ignored), junk
  placeholder files, the orphaned legacy dashboard/login/signup component trees,
  dead Python modules (`insight_sender`, `anomaly_detector`, `isolation_forest`,
  `grpc_main`, `incident`), dead email helpers + their SMTP plumbing, and the
  unused axios dependency.

- The superseded `web/.deprecated` tree, dead `LayoutShell`, and a stray
  `k8s/deployment.yaml`.
- Misplaced GitHub Actions workflow files, a committed 24 MB build binary, and a
  build-error log.

### Fixed

- Release deploys also retry while the region is out of CPU quota.
- A failed probe deploy in one region no longer cancels the other region.
- The dashboards, incidents, SLOs and Settings pages now show an error with a retry (and a no-access message on a 403) when a request fails, instead of an empty state or a loading skeleton that never ends, with a test for each page (#416).
- The telemetry pages' error states are covered by a test for each page (#415).
- The logs, metrics, traces, services and RUM pages now show an error with a retry (and a no-access message on a 403) when a request fails, instead of the empty or onboarding state or a loading skeleton that never ends (#415).
- The monitors, uptime and synthetic check pages now show an error with a retry (and a no-access message on a 403) when a request fails, instead of an empty list or a loading skeleton that never ends (#414).
- A render error in a page now shows a branded error page with Try again and Dashboard links (#435).
- Onboarding caches the first `true` `has_data` answer on the org, so
  polling no longer wakes ClickHouse after an org has sent telemetry (#405).
- Deploys retry image pull errors for 45 minutes instead of 20.
- Common waits for an idle ClickHouse to wake before migrating.
- Release deploys retry while Cloud Run cannot pull a fresh image.
- Skip-to-content now mounts once from the root layout instead of only the
  dashboard shell, so marketing routes (`/`, `/signin`, `/docs/api`, public
  status pages, the 404) get the canonical first-focusable link
  too — every route's `<main>` carries the matching `id="main"` +
  `tabIndex={-1}` target, and the e2e coverage now locks the flow on a
  marketing route in addition to the dashboard (#211).
- Docs currency pass: corrected the dark/light design-token inversion, the
  redis and managed-Postgres-vs-current-state mismatches, Resend→Brevo (X-7),
  and the mock-CRUD-vs-gRPC-Web control-plane framing across the README and
  docs/ (web-implementation, architecture, overview, setup); reconciled the
  legacy-signin retirement failure mode with engineering.md and the
  mobile-scope statements in prd.md; stripped changelog-style archaeology
  language from prd/roadmap/pages/design in favor of describing the current
  system only (history stays in this file) (#209).
- Session-restore gate hardening (flows/auth.md §2, ratified 2026-07-22):
  the dashboard now sits behind a session gate (nothing app-side paints
  until the restored session settles, and a signed-out visitor is replaced
  to `/signin`), while `/signin` gains the reverse guard (a signed-in
  visitor is replaced to `/dashboard` and never sees the CTA). A failed
  session read reads as signed out instead of throwing past the seam; the
  provider contract (return `null`, never throw) is documented on
  `AuthProvider.currentUser()`, and the e2e cold-start pair locks both
  directions (#208).
- Accessibility closeout: footer links meet the 24px target-size minimum,
  the cloud-vs-self-host comparison table names its feature column for
  assistive tech, a skip-to-content link fronts the app shell, and the
  command palette opens on ⌘K as well as "/" (#204).
- Contrast-token canon: AA-compliant `-text` variants for the tinted-chip
  recipe, plus a new `on-crit` token (#196).
- Signin gains the sibling-parity legal consent line (#200).

- Figma↔code convergence pass: home content, charts, pills sweep, `NavRail`,
  brand mark, banner, `FacetGroup` header, landing font-smoothing/type lock,
  `TimePicker` panel anatomy, monitors editor panel whitespace, the `?run=`
  lock, and `IncidentBanner` chrome-strip placement (#180, #181, #182, #185,
  #186, #192).
- Self-host checklist now names the shipping database (MongoDB) instead of
  the earlier target (#189).
- Accessibility: pinch-zoom restored, nav-rail links corrected, and command
  palette dismissal/focus restore fixed (#194).

- An unset theme preference now boots the design default instead of forcing
  a theme choice; the `/docs/api` header now coexists cleanly with the rest
  of the app shell.
- System QA pass: usability, accuracy, and interaction fixes across the app.

- Google sign-in session now works end-to-end: `ProtectedRoute`/logout/header
  read the `upstat_token`/`upstat_user` cookies the login flow sets (they read
  a `localStorage` key nothing wrote); route protection enforced dashboard-wide
  via the layout.
- Observability gRPC error paths used `grpc.aio.StatusCode` (AttributeError at
  runtime); signup page wires results to state instead of console logs.
- Helm chart deploys the actual stack (it shipped a foreign demo image and
  deployed none of Upstat's services); terraform is cluster-agnostic
  (kubeconfig-based) instead of GKE-specific.
- api-common was never given `MONGO_DB` by compose/helm/env examples, so every
  Mongo call targeted an empty database name; Envoy's upstream host is now the
  `api-common` service name (the old `upstat_backend` alias only existed on the
  compose network, breaking gRPC-Web on Kubernetes); doc run commands corrected
  (`go run ./cmd/server`, `uvicorn app.main:app`).
- API errors use the shared envelope for anonymous requests, unknown routes
  and unsupported methods; wrong-method requests keep `405` and the `Allow`
  header (#426).

### Security

- Unauthenticated `GetUser` without a password no longer returns any user's
  profile by email (enumeration/PII); JWT signing refuses an empty secret and
  propagates errors; Envoy admin bound to loopback and CORS narrowed from `*`.

- Bumped `golang.org/x/net` and `golang.org/x/crypto`; sanitized ML model file
  paths (path-injection); dismissed non-exploitable advisories in the retained
  `web/.deprecated` code.
