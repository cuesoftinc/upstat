"""Insights (system-design.md §6.6, S-15): on a transition, immediately, and
on the daily-capped periodic pass, read the monitor's history through
api/query, run the feature builder, risk scorer and isolation-forest
detector, render the narrative and send upstat.insights.generated for
common to persist. The service never touches common's store.

The work runs inside a request (S-14), never in the background: a
transition queues its monitor (insq:<monitor>) and each settle works through
the queue, then the periodic pass in monitor-id order from a stored cursor,
inside the caller's deadline. A pass that is cut off resumes where it
stopped; insights:last records when the last pass started. The periodic
pass is gated per monitor on Postgres (check_counts: aggregates plus staged
rows, #404): nothing new since the monitor's last periodic insight means no
ClickHouse query at all, and the pass runs at most daily however often
settle calls it. Transitions are never gated.
"""

import asyncio
import logging
import time
import uuid
from datetime import UTC, datetime, timedelta

import bus
from analysis.failure_analysis import describe_failures
from analysis.incident_analysis import describe_incident_context
from analysis.latency_analysis import describe_latency
from analysis.status_code_analysis import describe_status_code_anomaly
from analysis.trend_analysis import describe_trend
from ml.feature_builder import build_features
from ml.model_manager import load_model, train_and_persist
from model.check import MonitorCheck
from model.incident_context import IncidentContext
from model.insight import Insight
from service.ml_anomaly_detector import MLAnomalyDetector
from service.risk_scorer import calculate_risk_score
from service.severity_classifier import risk_classifier

log = logging.getLogger(__name__)

TRAINING_WINDOW = timedelta(days=14)
EVERY_SECONDS = 86400  # the periodic pass runs at most daily (S-15)
SWEEP_BUDGET_SECONDS = 20.0
PERIODIC_STAMP_TTL = 90 * 24 * 3600


def _recommended_action(severity: str, anomaly_detected: bool) -> str:
    if severity in {"critical", "high"} or anomaly_detected:
        return "investigate recent failures and latency spikes"
    if severity == "medium":
        return "monitor closely and review recent deploys"
    return "no action needed"


def legacy(rows: list[dict]) -> list[dict]:
    """Check rows in the shape the feature transformer was trained on."""
    return [{"responseTimeMs": float(r.get("response_time_ms", r.get("total_ms", 0)) or 0),
             "status": "up" if r.get("up", r.get("ok")) in (True, 1, "1") else "down",
             "statusCode": int(r.get("status_code") or 0), "attempts": 1} for r in rows]


class InsightGenerator:
    def __init__(self, config, state, query, narrator, publish, clock=time.time, store=None, storage_prefix: str = ""):
        self._config = config
        self._state = state
        self._query = query
        self._narrator = narrator
        self._publish = publish
        self._clock = clock
        self._store = store
        self._prefix = storage_prefix

    async def on_transition(self, msg: dict, request_id: str | None) -> None:
        """Records the incident and queues the monitor; run() does the work."""
        if msg["to"] == "down":
            hist = await self._state.get(f"incidents:{msg['monitor_id']}") or {"downs": []}
            hist["downs"] = (hist["downs"] + [self._clock()])[-50:]
            await self._state.put(f"incidents:{msg['monitor_id']}", hist, ttl=90 * 24 * 3600)
        if msg["to"] in ("down", "up", "nodata"):
            await self._state.put(f"insq:{msg['monitor_id']}", {"org_id": msg["org_id"], "active": msg["to"] == "down"}, ttl=24 * 3600)

    async def sweep(self, budget: float = SWEEP_BUDGET_SECONDS) -> int:
        """The scheduled entry: one bounded slice of the insight work."""
        return (await self.run(time.monotonic() + budget))["insights"]

    async def run(self, deadline: float) -> dict:
        """Queued insights, then the periodic pass; deadline is a time.monotonic
        value. ``insights`` counts queued monitors worked through plus
        periodic insights generated; gated or failed monitors do not count."""
        done = 0
        for key in sorted(await self._state.keys("insq:")):
            if time.monotonic() >= deadline:
                break
            job = await self._state.get(key)
            if job:
                await self._bounded(key.removeprefix("insq:"), job["org_id"], job["active"], deadline)
                done += 1
            await self._state.delete(key)
        return {"insights": done + await self._hourly(deadline)}

    async def _hourly(self, deadline: float) -> int:
        cursor = await self._state.get("insights:cursor")
        if cursor is None:
            last = await self._state.get("insights:last")
            if last and self._clock() - last.get("at", 0) < EVERY_SECONDS:
                return 0
            cursor = {"after": "", "started": self._clock()}
        done = 0
        for monitor in sorted((m for m in self._config.monitors.values() if m.get("active", True)), key=lambda m: m["id"]):
            if monitor["id"] <= cursor["after"]:
                continue
            if time.monotonic() >= deadline:
                return done  # the cursor stays: the next pass resumes here
            if await self._periodic_due(monitor["id"], monitor["org_id"], deadline):
                try:
                    generated = await asyncio.wait_for(
                        self.generate(monitor["id"], monitor["org_id"], active=monitor.get("status") == "down"),
                        max(deadline - time.monotonic(), 0.1))
                except Exception as exc:
                    log.warning("insight failed", extra={"monitor_id": monitor["id"], "error": type(exc).__name__})
                    return done  # do not advance past a failed monitor: the
                    # resume retries it instead of dropping it for the day
                # Stamp on any non-raising completion, including "no recent
                # checks": otherwise a data-less monitor pays a history()
                # read every pass forever. Failures above stay unstamped.
                await self._state.put(f"inslast:{monitor['id']}", {"at": int(self._clock())}, ttl=PERIODIC_STAMP_TTL)
                if generated is not None:
                    done += 1
            cursor["after"] = monitor["id"]
            await self._state.put("insights:cursor", cursor)
        await self._state.delete("insights:cursor")
        await self._state.put("insights:last", {"at": cursor["started"]})
        return done

    async def _periodic_due(self, monitor_id: str, org_id: str, deadline: float | None = None) -> bool:
        """Postgres-only gate (#403/#404): has this monitor completed checks
        since its last periodic insight? Zero new checks skips the pass with
        no ClickHouse query. Any read failure or malformed answer fails open
        to generating, mirroring evaluation._counts; with no stamp yet the
        monitor generates once and stamps, then is gated thereafter. The
        Postgres read is bounded by the caller's deadline so a slow common
        cannot overrun the pass budget."""

        async def decide() -> bool:
            stamp = await self._state.get(f"inslast:{monitor_id}")
            if stamp is None:
                return True
            # Per-monitor daily cap (S-15): a monitor stamped within the
            # last day is skipped before any read, cursor state aside.
            if self._clock() - float(stamp.get("at", 0)) < EVERY_SECONDS:
                return False
            counts = getattr(self._query, "check_counts", None)
            if counts is None:
                return True
            since = datetime.fromtimestamp(float(stamp.get("at", 0)), UTC)
            out = await counts(org_id, monitor_id, since, datetime.fromtimestamp(self._clock(), UTC))
            checks = out.get("checks")
            if isinstance(checks, bool) or not isinstance(checks, int):
                raise ValueError("malformed check-counts response")
            if checks == 0:
                # Postgres proved this interval quiet. Refresh the stamp at
                # the current clock so a long-quiet monitor remains gated
                # after the ordinary state TTL instead of expiring to a
                # fail-open history read.
                await self._state.put(
                    f"inslast:{monitor_id}", {"at": int(self._clock())}, ttl=PERIODIC_STAMP_TTL
                )
            return checks > 0

        try:
            if deadline is None:
                return await decide()
            return await asyncio.wait_for(decide(), max(deadline - time.monotonic(), 0.1))
        except Exception as exc:
            log.warning("insight new-data gate failed; generating anyway",
                        extra={"monitor_id": monitor_id, "error": type(exc).__name__})
            return True

    async def _bounded(self, monitor_id: str, org_id: str, active: bool, deadline: float) -> None:
        try:
            await asyncio.wait_for(self.generate(monitor_id, org_id, active=active), max(deadline - time.monotonic(), 0.1))
        except Exception as exc:
            log.warning("insight failed", extra={"monitor_id": monitor_id, "error": type(exc).__name__})

    async def _context(self, monitor_id: str, active: bool) -> IncidentContext:
        downs = (await self._state.get(f"incidents:{monitor_id}") or {}).get("downs", [])
        last = int(self._clock() - downs[-1]) if downs else None
        recent = sum(1 for t in downs if self._clock() - t < 7 * 24 * 3600)
        return IncidentContext(monitor_id=monitor_id, active_incident_count=1 if active else 0,
                               historical_incident_count=len(downs), recent_incident_count=recent, time_since_last_incident_seconds=last)

    async def generate(self, monitor_id: str, org_id: str, active: bool = False) -> Insight | None:
        history = await self._query.history(org_id, monitor_id)
        recent = history.get("recent_checks") or []
        if not recent:
            return None
        checks = [MonitorCheck(success=bool(c["up"]), response_time_ms=int(c["response_time_ms"]), status_code=c.get("status_code"))
                  for c in recent]
        features = build_features(checks)
        context = await self._context(monitor_id, active)
        risk = calculate_risk_score(features, context)
        severity = risk_classifier(risk, context)
        # Persisted model first (S-15): the 14-day training read happens only
        # on a store miss, so a warm model costs no ClickHouse training query.
        artifacts = None
        if self._store is not None:
            try:
                artifacts = await load_model(self._store, self._prefix, monitor_id)
                if artifacts is None:
                    training = await self._training_rows(org_id, monitor_id)
                    if training:
                        artifacts = await train_and_persist(self._store, self._prefix, monitor_id, legacy(training))
            except Exception as exc:
                log.warning("insight model store failed; scoring without a model",
                            extra={"monitor_id": monitor_id, "error": type(exc).__name__})
                artifacts = None
        # Scoring is CPU work: keep it off the event loop.
        ml = await asyncio.to_thread(lambda: MLAnomalyDetector(monitor_id, artifacts).predict_anomaly(legacy(recent)))
        signals = [s for s in (describe_incident_context(context), describe_failures(features), describe_latency(features),
                               describe_trend(features), describe_status_code_anomaly(features)) if s]
        monitor = self._config.monitors.get(monitor_id) or {}
        insight = Insight(monitor_id=monitor_id, monitor_name=monitor.get("name", monitor_id), risk_score=risk,
                          anomaly_detected=bool(ml["is_anomaly"]), severity=severity,
                          summary=", ".join(signals) if signals else "no reliability issues detected",
                          recommended_action=_recommended_action(severity, bool(ml["is_anomaly"])))
        narrative = await self._narrator.render(insight)
        insight_id = str(uuid.uuid4())
        data = {"id": insight_id, "org_id": org_id, "monitor_id": monitor_id, "risk_score": int(risk), "severity": severity,
                "anomaly_detected": insight.anomaly_detected, "summary": insight.summary[:2000], "narrative": narrative[:4000],
                "recommended_action": insight.recommended_action[:2000],
                "generated_at": datetime.now(UTC).isoformat().replace("+00:00", "Z")}
        await self._publish(bus.INSIGHT, monitor_id, data, insight_id)
        log.info("insight generated", extra={"monitor_id": monitor_id, "risk": risk, "severity": severity})
        return insight

    async def _training_rows(self, org_id: str, monitor_id: str) -> list[dict]:
        """Up to 1,000 recent check rows (the raw stream) to train on."""
        now = datetime.fromtimestamp(self._clock(), UTC)
        try:
            table = await self._query.query(org_id, f"check:{monitor_id}", TRAINING_WINDOW, now, signal="checks")
        except Exception:
            log.warning("training history unavailable", extra={"monitor_id": monitor_id})
            return []
        cols = table.get("columns") or []
        rows = [dict(zip(cols, row, strict=False)) for row in table.get("rows") or []]
        return list(reversed(rows))  # oldest first
