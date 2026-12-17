import asyncio
import time
from datetime import UTC, datetime, timedelta

import httpx
import pytest

import bus
from bus import envelope
from contract import ContractError
from evaluation import Evaluation, classify, iso, parse_window, slo_status
from queryclient import QueryClient, QueryError
from storage import MemoryStore
from tests.conftest import ORG, example

RULE = "4b3a2918-0f7e-4d6c-9b5a-4f3e2d1c0b9a"
SLO = "2a1b0c9d-8e7f-4a6b-9c5d-4e3f2a1b0c9d"


@pytest.mark.parametrize("value,want", [(None, "nodata"), (5, "ok"), (8, "warn"), (10, "alert"), (99, "alert")])
def test_classify(value, want):
    assert classify(value, {"warn": 8, "crit": 10}) == want


def test_parse_window():
    assert parse_window("5m", timedelta(0)) == timedelta(minutes=5)
    assert parse_window("30d", timedelta(0)) == timedelta(days=30)
    assert parse_window("nope", timedelta(hours=1)) == timedelta(hours=1)


def test_slo_math():
    # 99.9% target, 99.95% attained: half the budget left; a clean last hour.
    current, budget, burn, state = slo_status(9995, 10000, 100, 100, 99.9)
    assert (current, budget, burn, state) == (99.95, 50.0, 0.0, "healthy")
    # Burning: last hour's error rate is 5x the budget's.
    assert slo_status(9995, 10000, 995, 1000, 99.9)[2:] == (5.0, "burning")
    assert slo_status(9980, 10000, 1000, 1000, 99.9)[3] == "exhausted"
    assert slo_status(0, 0, 0, 0, 99.9)[:2] == (100.0, 100.0)  # no data spends nothing


class FakeQuery:
    def __init__(self, values):
        self.values = values
        self.calls = []

    async def query(self, org_id, q, window, now, step=None, signal=""):
        self.calls.append(q)
        v = self.values.get(q, self.values.get("*"))
        return {"kind": "timeseries", "series": [] if v is None else [{"name": "x", "tags": {}, "points": [{"ts": "t", "value": v}]}]}


class FakeNotifier:
    def __init__(self):
        self.alerts = []

    async def rule_alert(self, rule, entered, value, now, transition_id=None):
        self.alerts.append((rule["id"], entered, value))


async def test_rule_state_changes_are_published_and_notified(config, state, published, clock):
    config.rules = {RULE: {"id": RULE, "org_id": ORG, "name": "Errors", "signal": "log", "query": None, "query_string": "level:error",
                           "thresholds": {"warn": 5, "crit": 10, "window": "5m"}, "notify": {"channel_ids": []}, "state": "ok"}}
    q, n = FakeQuery({"*": 12}), FakeNotifier()
    ev = Evaluation(config, state, q, published, n, clock)
    await ev.run()
    await ev.run()  # unchanged: nothing new
    q.values["*"] = 1
    clock.t += 60
    await ev.run()
    states = [m["state"] for m in published.of(bus.RULE_EVALUATED)]
    assert states == ["alert", "ok"] and n.alerts == [(RULE, True, 12.0), (RULE, False, 1.0)]
    assert q.calls[0] == "level:error | count()"


def error_rule(config, rule_id=RULE, query="level:error"):
    config.rules[rule_id] = {"id": rule_id, "org_id": ORG, "name": "Errors", "signal": "log", "query": None, "query_string": query,
                             "thresholds": {"warn": 5, "crit": 10, "window": "5m"}, "notify": {"channel_ids": []}, "state": "ok"}


async def test_nodata_does_not_recover_an_alerting_rule(config, state, published, clock):
    error_rule(config)
    q, n = FakeQuery({"*": 12}), FakeNotifier()
    ev = Evaluation(config, state, q, published, n, clock)
    await ev.run()
    q.values["*"] = None  # the query answers, with nothing in it
    for _ in range(2):
        clock.t += 60
        await ev.run()
    assert [m["state"] for m in published.of(bus.RULE_EVALUATED)] == ["alert"] and n.alerts == [(RULE, True, 12.0)]
    q.values["*"] = 1
    clock.t += 60
    await ev.run()
    assert [m["state"] for m in published.of(bus.RULE_EVALUATED)] == ["alert", "ok"] and n.alerts[-1] == (RULE, False, 1.0)


async def test_nodata_is_published_for_a_rule_that_was_not_alerting(config, state, published, clock):
    error_rule(config)
    q, n = FakeQuery({"*": None}), FakeNotifier()
    await Evaluation(config, state, q, published, n, clock).run()
    assert [m["state"] for m in published.of(bus.RULE_EVALUATED)] == ["nodata"] and n.alerts == []


class FlakyPublish:
    """Fails the first call, then delegates."""

    def __init__(self, published):
        self.published, self.calls = published, 0

    async def __call__(self, event, key, data, request_id):
        self.calls += 1
        if self.calls == 1:
            raise RuntimeError("kafka is away")
        await self.published(event, key, data, request_id)


async def test_a_failed_publish_is_repeated_with_the_same_time_and_notified_once(config, state, published, clock):
    error_rule(config)
    first_at = iso(datetime.fromtimestamp(clock.t, UTC))
    q, n = FakeQuery({"*": 12}), FakeNotifier()
    ev = Evaluation(config, state, q, FlakyPublish(published), n, clock)
    assert (await ev.run())["failed"] == 1  # the change is stored, not lost
    assert published.of(bus.RULE_EVALUATED) == [] and n.alerts == []
    clock.t += 60
    assert (await ev.run())["failed"] == 0
    [s] = published.of(bus.RULE_EVALUATED)
    assert s["state"] == "alert" and s["triggered"] and s["at"] == first_at
    assert n.alerts == [(RULE, True, 12.0)]
    clock.t += 60
    await ev.run()
    assert len(published.of(bus.RULE_EVALUATED)) == 1 and len(n.alerts) == 1 and await state.keys("rulepend:") == []


class FailingQuery(FakeQuery):
    def __init__(self, values, failing, error):
        super().__init__(values)
        self.failing, self.error = failing, error

    async def query(self, org_id, q, window, now, step=None, signal=""):
        if self.failing in q:
            raise self.error
        return await super().query(org_id, q, window, now, step, signal)


async def test_a_query_timeout_costs_only_that_rule(config, state, published, clock):
    other = "5b4a3928-1f8e-4d7c-8c6b-5f4e3d2c1b0a"
    error_rule(config, RULE, "service:slow")
    error_rule(config, other, "level:error")
    q = FailingQuery({"*": 12}, "service:slow", httpx.ReadTimeout("slow"))
    result = await Evaluation(config, state, q, published, FakeNotifier(), clock).run()
    assert result == {"rules": 1, "failed": 1, "skipped": 0}
    assert [m["rule_id"] for m in published.of(bus.RULE_EVALUATED)] == [other]


class HangingQuery(FakeQuery):
    async def query(self, *args, **kwargs):
        await asyncio.sleep(30)


async def test_the_deadline_cuts_a_hanging_rule_and_skips_the_rest(config, state, published, clock):
    other = "5b4a3928-1f8e-4d7c-8c6b-5f4e3d2c1b0a"
    error_rule(config, RULE)
    error_rule(config, other)
    ev = Evaluation(config, state, HangingQuery({}), published, FakeNotifier(), clock)
    started = time.monotonic()
    result = await ev.run(deadline=started + 0.2)
    assert time.monotonic() - started < 2 and result == {"rules": 0, "failed": 1, "skipped": 1}
    spent = await Evaluation(config, state, FakeQuery({"*": 1}), published, FakeNotifier(), clock).run(deadline=time.monotonic() - 1)
    assert spent == {"rules": 0, "failed": 0, "skipped": 2}


async def test_the_rule_cursor_moves_past_the_rules_evaluated(config, state, published, clock):
    other = "5b4a3928-1f8e-4d7c-8c6b-5f4e3d2c1b0a"
    error_rule(config, RULE, "service:slow")
    error_rule(config, other, "level:error")
    q = FailingQuery({"*": 1}, "service:slow", httpx.ReadTimeout("slow"))
    ev = Evaluation(config, state, q, published, FakeNotifier(), clock)
    await ev.run(deadline=time.monotonic() + 60)
    assert (await state.get("rules:cursor"))["at"] == 2


async def test_check_slo(config, state, published, clock):
    config.slos = {SLO: {"id": SLO, "org_id": ORG, "name": "Homepage", "sli_source": "check", "target": 99.0, "window": "30d",
                         "monitor_id": "5c2a9d1e-3b4f-4a6c-8d7e-9f0a1b2c3d4e", "query": "", "state": "healthy"}}
    q = FakeQuery({"check:5c2a9d1e-3b4f-4a6c-8d7e-9f0a1b2c3d4e status:up | count()": 990,
                   "check:5c2a9d1e-3b4f-4a6c-8d7e-9f0a1b2c3d4e | count()": 1000})
    await Evaluation(config, state, q, published, FakeNotifier(), clock).run()
    [s] = published.of(bus.SLO_EVALUATED)
    assert (s["current"], s["budget_remaining_pct"], s["state"]) == (99.0, 0.0, "exhausted") and s["exhausted_at"]


class QuietOrgQuery(FakeQuery):
    """FakeQuery plus the #404 Postgres reads: watermarks frozen, counts set."""

    def __init__(self, values, *, watermark="2026-01-01T00:00:00Z", counts=None):
        super().__init__(values)
        self.watermark = watermark
        self.counts = counts or {"checks": "0", "passing": "0"}
        self.watermark_calls = 0
        self.count_calls = 0

    async def watermarks(self, org_id):
        self.watermark_calls += 1
        return {"org_id": org_id, "watermarks": {"logs": self.watermark, "traces": self.watermark, "metrics": self.watermark, "checks": self.watermark}}

    async def check_counts(self, org_id, monitor_id, start, end):
        self.count_calls += 1
        return dict(self.counts)


async def test_quiet_org_costs_zero_clickhouse_calls(config, state, published, clock):
    """#404 done-when: a quiet org's rules and SLOs make no ClickHouse calls."""
    error_rule(config)
    config.slos = {SLO: {"id": SLO, "org_id": ORG, "name": "Homepage", "sli_source": "check", "target": 99.0, "window": "30d",
                         "monitor_id": "5c2a9d1e-3b4f-4a6c-8d7e-9f0a1b2c3d4e", "query": "", "state": "healthy"}}
    q = QuietOrgQuery({"*": 12})
    ev = Evaluation(config, state, q, published, FakeNotifier(), clock)
    await ev.run()  # first pass: watermark unseen, so it queries once
    first_calls = len(q.calls)
    assert first_calls > 0
    clock.t += 60
    first_slo_calls = len(q.calls)
    await ev.run()  # second pass: watermark unchanged, SLO window not yet due
    clock.t += 300
    await ev.run()  # SLO due: computed from Postgres counts, still no CH query
    assert len(q.calls) == first_slo_calls, f"quiet pass queried ClickHouse: {q.calls[first_slo_calls:]}"
    assert q.count_calls > 0  # check SLO read Postgres aggregates instead


async def test_new_ingest_requeries_clickhouse(config, state, published, clock):
    """#404: when the watermark advances, the next pass queries again."""
    error_rule(config)
    q = QuietOrgQuery({"*": 12})
    ev = Evaluation(config, state, q, published, FakeNotifier(), clock)
    await ev.run()
    baseline = len(q.calls)
    clock.t += 60
    await ev.run()
    assert len(q.calls) == baseline  # unchanged watermark: skipped
    q.watermark = "2026-01-01T00:01:00Z"
    clock.t += 60
    await ev.run()
    assert len(q.calls) > baseline  # advanced watermark: queried again


async def test_two_rules_sharing_a_signal_both_query_on_new_data(config, state, published, clock):
    """#404 review blocking: per-pass memoization — the stamp must not make
    the second same-signal rule skip within the same pass."""
    other = "5b4a3928-1f8e-4d7c-8c6b-5f4e3d2c1b0a"
    error_rule(config, RULE, "level:error")
    error_rule(config, other, "service:api level:error")
    q = QuietOrgQuery({"*": 12})
    ev = Evaluation(config, state, q, published, FakeNotifier(), clock)
    await ev.run()
    queried = {m["rule_id"] for m in published.of(bus.RULE_EVALUATED)}
    assert queried == {RULE, other}, f"both rules must query on new data: {queried}"


async def test_failed_query_retries_next_pass(config, state, published, clock):
    """#404 review blocking: a failed ClickHouse query must not stamp the
    watermark — the next pass retries instead of suppressing the new data."""
    error_rule(config)
    q = QuietOrgQuery({"*": 12})
    calls = {"n": 0}
    real_query = q.query

    async def flaky_query(*args, **kwargs):
        calls["n"] += 1
        if calls["n"] == 1:
            raise RuntimeError("clickhouse away")
        return await real_query(*args, **kwargs)

    q.query = flaky_query
    ev = Evaluation(config, state, q, published, FakeNotifier(), clock)
    await ev.run()  # query fails; watermark must NOT be stamped
    assert published.of(bus.RULE_EVALUATED) == []
    clock.t += 60
    await ev.run()  # retries because the stamp never landed
    assert [m["state"] for m in published.of(bus.RULE_EVALUATED)] == ["alert"]


async def test_watermark_fetch_failure_fails_open(config, state, published, clock):
    """#404 review: a broken watermark read must not suppress queries."""
    error_rule(config)
    q = QuietOrgQuery({"*": 12})

    async def broken_watermarks(org_id):
        raise RuntimeError("common unavailable")

    q.watermarks = broken_watermarks
    await Evaluation(config, state, q, published, FakeNotifier(), clock).run()
    assert [m["state"] for m in published.of(bus.RULE_EVALUATED)] == ["alert"]


async def test_check_sli_postgres_failure_falls_back_to_clickhouse(config, state, published, clock):
    """#404 review: a failed Postgres aggregate read logs and falls back."""
    config.slos = {SLO: {"id": SLO, "org_id": ORG, "name": "Homepage", "sli_source": "check", "target": 99.0, "window": "30d",
                         "monitor_id": "5c2a9d1e-3b4f-4a6c-8d7e-9f0a1b2c3d4e", "query": "", "state": "healthy"}}
    q = QuietOrgQuery({"check:5c2a9d1e-3b4f-4a6c-8d7e-9f0a1b2c3d4e status:up | count()": 99,
                       "check:5c2a9d1e-3b4f-4a6c-8d7e-9f0a1b2c3d4e | count()": 100})

    async def broken_count(*args):
        raise RuntimeError("postgres unavailable")

    q.check_counts = broken_count
    await Evaluation(config, state, q, published, FakeNotifier(), clock).run()
    [s] = published.of(bus.SLO_EVALUATED)
    assert s["current"] == 99.0 and len(q.calls) == 4  # 30d + 1h windows, both fell back


async def test_check_sli_malformed_postgres_read_falls_back(config, state, published, clock):
    """#404 final audit: an empty/malformed common response must not read as
    zero checks (which would report a 100% healthy SLO)."""
    config.slos = {SLO: {"id": SLO, "org_id": ORG, "name": "Homepage", "sli_source": "check", "target": 99.0, "window": "30d",
                          "monitor_id": "5c2a9d1e-3b4f-4a6c-8d7e-9f0a1b2c3d4e", "query": "", "state": "healthy"}}
    q = QuietOrgQuery({"check:5c2a9d1e-3b4f-4a6c-8d7e-9f0a1b2c3d4e status:up | count()": 99,
                        "check:5c2a9d1e-3b4f-4a6c-8d7e-9f0a1b2c3d4e | count()": 100})

    async def empty_count(*args):
        return {}

    q.check_counts = empty_count
    await Evaluation(config, state, q, published, FakeNotifier(), clock).run()
    [s] = published.of(bus.SLO_EVALUATED)
    assert s["current"] == 99.0 and len(q.calls) == 4


async def test_queryclient_missing_common_url_is_an_error():
    """COMMON_URL unset raises, so evaluation falls back to ClickHouse."""

    def no_http(request):
        pytest.fail("ingest read made an HTTP request without COMMON_URL")

    client = QueryClient("http://query.invalid", common_url="", client=httpx.AsyncClient(transport=httpx.MockTransport(no_http)))
    now = datetime.now(UTC)
    with pytest.raises(QueryError):
        await client.check_counts(ORG, "monitor", now - timedelta(minutes=5), now)
    with pytest.raises(QueryError):
        await client.watermarks(ORG)
    await client.aclose()


async def test_quiet_latency_slo_makes_no_clickhouse_calls(config, state, published, clock):
    """#404: a latency SLO for a quiet org skips ClickHouse entirely."""
    config.slos = {SLO: {"id": SLO, "org_id": ORG, "name": "API latency", "sli_source": "latency", "target": 99.0, "window": "30d",
                         "monitor_id": "", "query": "service:api", "state": "healthy"}}
    q = QuietOrgQuery({"*": 5})
    ev = Evaluation(config, state, q, published, FakeNotifier(), clock)
    await ev.run()
    baseline = len(q.calls)
    clock.t += 300  # SLO due again
    await ev.run()
    assert len(q.calls) == baseline, f"quiet latency SLO queried ClickHouse: {q.calls[baseline:]}"


async def test_quiet_metric_ratio_slo_makes_no_clickhouse_calls(config, state, published, clock):
    """#404 final audit: a metric-ratio SLO has no single watermark, so it
    skips only when every signal is known and unchanged since the last pass."""
    config.slos = {SLO: {"id": SLO, "org_id": ORG, "name": "Requests", "sli_source": "metric_ratio", "target": 99.0, "window": "30d",
                          "monitor_id": "", "query": "http_requests status:2xx / http_requests", "state": "healthy"}}
    q = QuietOrgQuery({"*": 100})
    ev = Evaluation(config, state, q, published, FakeNotifier(), clock)
    await ev.run()
    baseline = len(q.calls)
    assert baseline == 4  # 30d + 1h windows, good and total each

    clock.t += 300  # SLO due again, no telemetry in any signal
    await ev.run()
    assert len(q.calls) == baseline, f"quiet metric-ratio SLO queried ClickHouse: {q.calls[baseline:]}"

    q.watermark = "2026-01-01T00:01:00Z"  # one signal advances
    clock.t += 300
    await ev.run()
    assert len(q.calls) == baseline + 4


async def test_envelope_round_trip_and_examples(contract):
    store = MemoryStore()
    data = example("monitor.transition")["data"]
    env = await envelope.wrap(bus.TRANSITION, data, contract, store, "upstat/test", "req")
    assert "data" not in env and env["data_ref"]["key"].startswith("upstat/test/compute/")
    event, got, request_id = await envelope.unwrap(bus.TOPIC_RESULTS, env, contract, store)
    assert (event, got, request_id) == (bus.TRANSITION, data, "req")
    for name in ("synthetics.result", "alerting.verify_requested", "monitor.transition", "alerting.delivery", "rule.evaluated",
                 "slo.evaluated", "insights.generated", "config.changed"):
        msg = example(name)
        contract.validate_envelope(msg)
        contract.validate_data(msg["type"], msg["data"])
    with pytest.raises(ContractError):
        contract.validate_data(bus.TRANSITION, {**data, "to": "sideways"})
