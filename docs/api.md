# Upstat — API Surface

> Current surface verified against the service route registrations and the web
> app. Most routes are HTTP/JSON; OTLP ingests also accept protobuf.
> [api/openapi.yaml](api/openapi.yaml) is the contract. This file maps it to the PRD and defines the target additions.
> Markers: **[Current]**, **[PRD]**, **[Proposed]**.

## 1. Current surface **[Current]**

### HTTP services

| Endpoint | Notes |
| --- | --- |
| `GET /health`, `GET /ready` (all services) | probes; `functions/probe` answers `{"status":"up","region":...}` for either |
| `GET /v1/monitors`, `POST /v1/monitors` (api/common) | list and create; session cookie or `Authorization: Bearer`; owner-scoped |
| `GET /v1/monitors/{id}`, `PATCH /v1/monitors/{id}`, `DELETE /v1/monitors/{id}` (api/common) | read, update (name, target, type) and delete; owner-scoped; 404 `not_found` for another owner's monitor |
| `GET /v1/monitors/{id}/checks` (api/common) | session-authenticated and owner-scoped; returns `monitor_id`, a 90-day `days` strip, the last 50 `recent_checks` from the last 7 days and `uptime_90d_pct` |
| `GET /v1/status/{slug}` (api/common) | public status page: `slug`, `org_name`, `overall`, `updated_at`, `components` (`status`, `days`, `uptime_pct`, `p95_ms`) and up to 90 days of `incidents`; 404 `not_found` for an unknown slug |
| `GET /v1/auth/sso/google?cv=`, `GET /v1/auth/sso/google/callback` (api/common) | Google sign-in: PKCE start, state-checked callback that redirects to the web app `/auth/callback?handoff=` |
| `POST /v1/auth/sso/exchange`, `GET /v1/auth/me`, `POST /v1/auth/logout` (api/common) | handoff-for-session exchange (sets the session cookie), identity read, cookie clear; credentialed CORS for allowed origins |
| `POST /v1/events`, `POST /v1/traces`, `POST /v1/metrics`, `POST /v1/logs` (api/observability :8081) | product/RUM ingest and OTLP/HTTP export; property-key and origin checks |
| `POST /internal/jobs/{name}` (api/common, api/analytics), `POST /internal/settle` (api/analytics) | scheduler jobs (`run-checks`, `prune`, `evaluate`, `insights`) and the settle drain; service auth |
| `POST /check`, `POST /run` (functions/probe) | one HTTP check and one synthetic run, called by api/common; service auth |

Most errors use one envelope: `{"error":{"code","message","details"}}` with stable
snake_case codes (`bad_shape`, `not_found`, `internal`). Exceptions: OTLP
forwards the collector response unchanged, and api/common scheduler jobs return
`{"error":"..."}`.

## 1a. Service topology **[Current]**

| Surface | Service | Port | Hostname | Auth / CORS |
| --- | --- | --- | --- | --- |
| `/v1/events` | **api/observability** (Node) | 8081 | `ingest.upstat.cuesoft.io` | property key + origin allowlist |
| `/v1/stats`, `/v1/query`, `/v1/logs*`, `/v1/traces*`, `/v1/services`, `/v1/metrics*`, `/v1/rum*`, `/v1/usage` | **api/query** (Go, read-only ClickHouse), forwarded untouched by api/common at `QUERY_URL` | 8083 (query's listen port; at the API host clients reach common, which forwards) | `api-upstat.cuesoft.io` (via common) | session or internal token; caller session/bearer forwarded as-is, api/query authenticates and scopes itself; at the API host common is the sole CORS point |
| `/v1/channels`, `/v1/rules`, `/v1/monitors/*/rules` | **api/common** (Go, HTTP mux with h2c) | 8080 | `api-upstat.cuesoft.io` | session; standard CORS |
| OTLP/gRPC + OTLP/HTTP | **api/observability** | 4317 / 8081 | `ingest.upstat.cuesoft.io` / `otlp.ingest.upstat.cuesoft.io` | ingest key, no browser CORS |
| `upstat.js` static | web | 3000 | `upstat.cuesoft.io/upstat.js` | n/a (public asset) |

## 2. Target surface — monitors & alerts

The alert surface is HTTP (**U-5: HTTP-only for new surfaces**) —
`POST /v1/channels`, `/v1/channels/{id}/verify`,
`POST /v1/channels/{id}/rotate`,
`POST /v1/channels/{id}/verify/confirm`, and `/v1/monitors/{id}/rules` per
[flows/alert.md](flows/alert.md) and [openapi.yaml](api/openapi.yaml).
Webhook channel signing secrets are returned once on create/rotate as
`signing_secret` (never on list/get); rotating resets the channel to
`unverified`. Email verification completes only through the confirm route.

## 3. Target surface — events & stats (M2/M3, the ecosystem "D2" contract) **[Proposed]**

Plain HTTP/JSON, so browser beacons and sibling servers need no special
client for two counters.

### 3.1 Ingestion

```
POST /v1/events
Authorization: Bearer <property_public_key>     (write-only key)
Origin: enforced against the property allowlist  (browser calls)

{
  "events": [
    {
      "name": "page_view" | "demo_start" | "github_click"
              | "upload_success" | "report_generation" | <registered name>,
      "ts": "2026-07-15T12:00:00Z",          // optional, server default now()
      "dims": {                               // closed vocabulary, all optional
        "path": "/pricing",
        "referrer_host": "google.com",
        "device_class": "mobile" | "desktop" | "tablet",
        "country": "NG"
      }
    }
  ]
}
→ 202 {accepted: n, rejected: m}
```

Rules: batch ≤ 100. **Mixed-batch semantics [Decided]:** the endpoint returns
`202 {accepted: n, rejected: m, rejections: [{index, code}]}` — per-item
rejection codes (`unknown_event`, `unknown_dim`, `ts_out_of_range`,
`bad_shape`) so sibling consumers can debug; whole-request 4xx is reserved
for auth (`401`), origin (`403 origin_not_allowed`, including `Origin: null`),
rate (`429`), body size (`413`), a busy instance or an unavailable store
(`503` with `Retry-After`), and malformed JSON (`400`). Unknown dims reject the item (privacy by schema);
per-key rate limits; `visitor_hash` computed server-side (cookieless,
browser events only — see §3.4a).

### 3.2 The tracking script (UPS-003 install surface)

```html
<script defer src="https://upstat.cuesoft.io/upstat.js"
        data-property="pk_live_…"></script>
<script>upstat("event", "demo_start")</script>
```

Auto page-views (incl. SPA history changes) + manual custom events.

### 3.3 Stats query (dashboards + sibling products' own metric reads)

```
GET /v1/stats?property=…&name=page_view&period=hour|day&from=RFC3339&to=RFC3339&dim=path
Authorization: session bearer (owner), not the public key
→ 200 {
    series: [{bucket: RFC3339, count, uniques}],
    totals: {count, uniques_daily_avg},
    uniques_additive: false,
    by_dim?: [{value, count}]        // when &dim= given; top 50 by count
  }
```

Contract: max range 92 days (`422 range_too_large`); one `dim` per query
(multi-dim = multiple queries); `period=hour` limited to ≤ 8-day ranges;
no pagination (bounded by range); errors: `404 not_found` (property not
owned), `422 invalid_period | range_too_large | ts_out_of_range`.

### 3.4 Consumer registry (who sends what)

| Consumer | Events (registered names) | Constraint |
| --- | --- | --- |
| Sibling measurements product, web (landing) | `page_view`, `demo_start`, `github_click`, `try_cloud_click`, `self_host_click` | counters only |
| Sibling measurements product, api | `auth_signin_completed`, `auth_signin_failed`, `vault_capture_started`, `vault_qc_failed{code}`, `vault_session_saved{method}`, `vault_manual_entry`, `request_started`, `request_submitted`, `request_paid`, `request_delivered`, `request_disputed{reason}`, `consent_recorded{document}` | counters + listed dims only — never measurement values or amounts |
| Sibling expenses product, web (landing) | `page_view`, `try_cloud_click`, `self_host_click`, `github_click`, `demo_interact` | counters only |
| Sibling expenses product, api | `auth_signin_completed`, `auth_migration_completed`, `auth_migration_stranded`, `upload_success{file_type}`, `import_confirmed`, `import_discarded`, `report_generation{kind}`, `bank_link_created`, `bank_sync_completed`, `bank_reauth_required`, `consent_recorded{document}` | counters + `file_type`/`kind` dims only — never amounts/descriptions/institutions |
| upstat itself | `page_view` on upstat.cuesoft.io, `try_cloud_click`, `self_host_click`, `github_click` (landing CTAs — registered 2026-07-18 ahead of W2 instrumentation, per §3.4a registry-first), `auth_signin_completed`, `auth_migration_completed`, `monitor_created`, `monitor_state_changed{to}` | dogfooding (§5 reliability showcase); landing events counters only |

### 3.4a Registry-as-schema **[Decided — closes the dims contradiction]**

The registry table IS the ingest schema: the §3.1 "closed vocabulary" =
`page_view`'s browser dims (`path`, `referrer_host`, `device_class`,
`country`) **plus, per registered event, exactly the dim keys named in its
registry row** (e.g. `vault_qc_failed{code}` admits `code` with the
capture-qc enum; `upload_success{file_type}` admits `file_type`). The ingest
validator resolves the event name against the registry and rejects any dim
not registered for that event (`unknown_dim`). Value enums live with the
registry row's source doc.

**Uniques eligibility:** server-emitted events (sibling `api` rows) carry the
*server's* IP/UA — they are `unique_ineligible: true` in the registry and
excluded from uniques math (analytics-math.md §4a); only browser events count
visitors.

Pending registration (added now): sibling measurements product `request_quoted`,
`request_declined{reason}`, `payout_released` (flows/designer.md);
sibling expenses product `statement_confirmed{kind}` (flows/statement-mapping.md).
`auth_migration_stranded` is REMOVED from the registry (it is a support-ticket
tag, not an ingest event).

This table is the **master event registry** for the ecosystem — sibling repos'
instrumentation sections reference it; adding an event means updating this
table first (same PR discipline as error codes, engineering.md §1).
New event names are registered per property (no free-form names) — keeps the
schema-as-privacy-boundary enforceable.

## 4. Gap analysis — requirement → current → needed

| Requirement | Current | Gap |
| --- | --- | --- |
| UPS-001 landing | `/` exists; Figma design available | apply design + demo cards (web only) |
| UPS-002 app entry | auth + dashboard work | CTAs; D1 later |
| UPS-003 setup docs | self-host docs only | user guides for monitors/script/alerts/retention — after those features exist |
| UPS-004 example cards | components exist | landing embed with demo data |
| UPS-005 privacy | nothing | privacy page + D3 clause |
| MON-001 alerts | status flips silently | AlertService + worker dispatch + channels |
| ANA-001 ingestion + script | nothing | §3.1–3.2 |
| ANA-002 real dashboards | mock routes | `/v1/stats` + traffic page rewire |
| ECO-TRACK (D2) | nothing | §3 shipped = sibling products unblocked |

## 5. Conventions

Shared ecosystem conventions (error envelope, pagination, idempotency) apply
to the HTTP surfaces as written in the shared api conventions. **[Proposed]**

---

## 6. Observability platform surface (2026-07-16) **[Proposed]** — deltas

| Group | Surface |
| --- | --- |
| Ingestion | OTLP/gRPC + OTLP/HTTP (`/v1/otlp/{traces,metrics,logs}`), authn `Upstat-Ingest-Key`; StatsD UDP/TCP shim; existing `/v1/events` + vitals payloads (RUM SDK) |
| Query | `POST /v1/query` (shared grammar → timeseries/log/trace results; powers explorers, dashboards, monitor evaluator) |
| Dashboards | CRUD + portable JSON import/export |
| Monitors | rule CRUD (signal-generic), `POST /v1/monitors/{id}/test` (24h replay), triggered-feed |
| Incidents | declare/update/resolve, timeline entries, postmortem attach |
| SLOs | CRUD + status/burn endpoints |
| Service catalog | CRUD + telemetry-presence summary |
| Keys | ingest-key CRUD with scopes/quotas |

All surfaces are HTTP/JSON. RUM/browser SDK (`upstat.js`) extends
the Phase-1 script with web-vitals + error capture — same property keys.
