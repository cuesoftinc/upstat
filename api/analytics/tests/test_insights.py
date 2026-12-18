"""#403: the periodic insight pass is daily-capped and Postgres-gated, and
anomaly models persist in the object store instead of /tmp.

A "ClickHouse query" here is anything the generator asks api/query for:
history() or query() (the training read). check_counts() is the #404
Postgres read through api/common and must never cost one.
"""

import pickle
import time

import pytest

from ml.model_manager import load_model, model_key, train_and_persist
from service.insight_generator import EVERY_SECONDS, PERIODIC_STAMP_TTL, InsightGenerator
from service.ml_anomaly_detector import MLAnomalyDetector
from storage import MemoryStore


def legacy_rows(n: int) -> list[dict]:
    """Rows in the shape the feature transformer was trained on."""
    return [{"responseTimeMs": 100.0 + (i % 7), "status": "up", "statusCode": 200, "attempts": 1} for i in range(n)]


def check_row(up: bool = True, rt: int = 100) -> dict:
    return {"up": up, "response_time_ms": rt, "status_code": 200 if up else 500}


class CountingQuery:
    """Fakes api/query: records every ClickHouse-facing call."""

    def __init__(self, counts: int = 0, counts_error: Exception | None = None):
        self.history_calls = 0
        self.query_calls = 0
        self.counts_calls = 0
        self._counts = counts
        self._counts_error = counts_error

    async def history(self, org_id, monitor_id):
        self.history_calls += 1
        return {"recent_checks": [check_row() for _ in range(5)]}

    async def query(self, org_id, q, window, now, step=None, signal=""):
        self.query_calls += 1
        cols = ["response_time_ms", "up", "status_code"]
        rows = [(100, 1, 200)] * 30
        return {"columns": cols, "rows": rows, "series": []}

    async def check_counts(self, org_id, monitor_id, start, end):
        self.counts_calls += 1
        if self._counts_error is not None:
            raise self._counts_error
        return {"checks": self._counts, "passing": self._counts}

    @property
    def clickhouse_calls(self) -> int:
        return self.history_calls + self.query_calls


class RecordingState:
    """Wraps MemoryState and records stamp writes, including their TTLs."""

    def __init__(self, inner):
        self.inner = inner
        self.puts: list[tuple[str, dict, int]] = []

    async def get(self, key):
        return await self.inner.get(key)

    async def put(self, key, value, ttl=604800):
        self.puts.append((key, dict(value), ttl))
        await self.inner.put(key, value, ttl=ttl)

    async def delete(self, key):
        await self.inner.delete(key)

    async def keys(self, prefix):
        return await self.inner.keys(prefix)


class Narrator:
    async def render(self, insight) -> str:
        return "narrative"


def make_generator(config, state, query, published, clock, store=None):
    async def publish(event, key, data, request_id):
        published.messages.append((event, key, data, request_id))

    return InsightGenerator(config, state, query, Narrator(), publish, clock=clock,
                            store=store, storage_prefix="upstat/stg")


async def test_quiet_monitor_makes_zero_clickhouse_calls(config, state, published, clock):
    # A previous periodic insight stamped the monitor; since then Postgres
    # (aggregates + staged rows) says no new checks arrived.
    mon = next(iter(config.monitors))
    await state.put(f"inslast:{mon}", {"at": int(clock.t) - 3600})
    recording = RecordingState(state)
    q = CountingQuery(counts=0)
    gen = make_generator(config, recording, q, published, clock)
    clock.t += EVERY_SECONDS + 1  # past the daily cap, so the pass is due
    await gen.run(time.monotonic() + 60)
    assert q.counts_calls == 1  # the Postgres gate ran...
    assert q.clickhouse_calls == 0  # ...and ClickHouse was never asked
    assert published.of("upstat.insights.generated") == []
    # A verified quiet interval refreshes the stamp with the long TTL, so a
    # dormant monitor does not expire back to a fail-open history read.
    assert (f"inslast:{mon}", {"at": int(clock.t)}, PERIODIC_STAMP_TTL) in recording.puts


async def test_new_data_generates_and_stamps(config, state, published, clock):
    mon = next(iter(config.monitors))
    await state.put(f"inslast:{mon}", {"at": int(clock.t) - 3600})
    q = CountingQuery(counts=3)
    gen = make_generator(config, state, q, published, clock)
    clock.t += EVERY_SECONDS + 1
    done = await gen.run(time.monotonic() + 60)
    assert done["insights"] == 1
    assert q.history_calls == 1
    assert len(published.of("upstat.insights.generated")) == 1
    stamp = await state.get(f"inslast:{mon}")
    assert stamp is not None and stamp["at"] == int(clock.t)


async def test_daily_cap_skips_second_pass_same_day(config, state, published, clock):
    q = CountingQuery(counts=99)  # new data galore, but at most daily
    gen = make_generator(config, state, q, published, clock)
    first = await gen.run(time.monotonic() + 60)
    assert first["insights"] == 1 and q.clickhouse_calls > 0
    q.history_calls = q.query_calls = q.counts_calls = 0
    again = await gen.run(time.monotonic() + 60)
    assert again["insights"] == 0
    assert q.clickhouse_calls == 0 and q.counts_calls == 0


async def test_resumed_pass_keeps_per_monitor_cap(config, state, published, clock):
    # A pass cut off mid-way leaves a cursor; when it resumes hours later
    # (still within the day), already-stamped monitors must not regenerate
    # just because the global insights:last has not been written yet.
    mon = next(iter(config.monitors))
    await state.put(f"inslast:{mon}", {"at": int(clock.t) - 3600})
    await state.put("insights:cursor", {"after": "", "started": clock.t - 3600})
    q = CountingQuery(counts=99)
    gen = make_generator(config, state, q, published, clock)
    await gen.run(time.monotonic() + 60)
    assert q.counts_calls == 0 and q.clickhouse_calls == 0
    assert published.of("upstat.insights.generated") == []


async def test_no_recent_checks_still_stamps(config, state, published, clock):
    # generate() returning None (no recent checks) must stamp too, or the
    # monitor pays a history() read on every pass forever.
    mon = next(iter(config.monitors))

    class Empty(CountingQuery):
        async def history(self, org_id, monitor_id):
            self.history_calls += 1
            return {"recent_checks": []}

    gen = make_generator(config, state, Empty(), published, clock)
    await gen.run(time.monotonic() + 60)
    assert (await state.get(f"inslast:{mon}")) is not None
    assert published.of("upstat.insights.generated") == []


async def test_gate_failure_fails_open(config, state, published, clock):
    mon = next(iter(config.monitors))
    await state.put(f"inslast:{mon}", {"at": int(clock.t) - 3600})
    q = CountingQuery(counts_error=RuntimeError("common down"))
    gen = make_generator(config, state, q, published, clock)
    clock.t += EVERY_SECONDS + 1
    await gen.run(time.monotonic() + 60)
    assert len(published.of("upstat.insights.generated")) == 1


async def test_malformed_counts_fail_open(config, state, published, clock):
    mon = next(iter(config.monitors))
    await state.put(f"inslast:{mon}", {"at": int(clock.t) - 3600})

    class Weird(CountingQuery):
        async def check_counts(self, org_id, monitor_id, start, end):
            return {"passing": 1}  # no "checks": malformed, like #404

    gen = make_generator(config, state, Weird(), published, clock)
    clock.t += EVERY_SECONDS + 1
    await gen.run(time.monotonic() + 60)
    assert len(published.of("upstat.insights.generated")) == 1


async def test_transition_queues_immediately_regardless_of_gate(config, state, published, clock):
    mon = next(iter(config.monitors))
    org = config.monitors[mon]["org_id"]
    await state.put(f"inslast:{mon}", {"at": int(clock.t)})  # stamped just now
    q = CountingQuery(counts=0)  # periodic gate would skip...
    gen = make_generator(config, state, q, published, clock)
    # ...but a transition is queued and generated at once (run before the
    # daily cap matters), and does not re-stamp the periodic state.
    stamped_at = int(clock.t)
    clock.t += 7200  # move time so a transition re-stamp would be visible
    await gen.on_transition({"monitor_id": mon, "org_id": org, "to": "down"}, None)
    await gen.run(time.monotonic() + 60)
    assert len(published.of("upstat.insights.generated")) == 1
    assert (await state.get(f"inslast:{mon}"))["at"] == stamped_at


async def test_model_round_trips_through_store_without_retraining():
    store = MemoryStore()
    checks = legacy_rows(40)
    trained = await train_and_persist(store, "upstat/stg", "mon-1", checks)
    assert trained is not None
    assert sorted(store.objects) == ["upstat/stg/models/mon-1.pkl"]  # one blob
    # Second load is a store hit: no put happens (no retrain), and the
    # loaded artifacts actually predict.
    puts = 0
    real_put = store.put

    async def counting_put(key, data, content_type):
        nonlocal puts
        puts += 1
        await real_put(key, data, content_type)

    store.put = counting_put
    loaded = await load_model(store, "upstat/stg", "mon-1")
    assert loaded is not None and puts == 0
    result = MLAnomalyDetector("mon-1", loaded).predict_anomaly(legacy_rows(3))
    assert result["anomaly_score"] >= 0.0


async def test_malformed_model_blob_is_a_store_miss():
    store = MemoryStore()
    await store.put("upstat/stg/models/mon-1.pkl", pickle.dumps(("foreign", "blob", 3)), "application/octet-stream")
    assert await load_model(store, "upstat/stg", "mon-1") is None
    assert await load_model(store, "upstat/stg", "mon-2") is None


async def test_insufficient_data_never_persists():
    store = MemoryStore()
    assert await train_and_persist(store, "upstat/stg", "mon-1", legacy_rows(5)) is None
    assert store.objects == {}


async def test_invalid_monitor_id_rejected():
    with pytest.raises(ValueError):
        model_key("upstat/stg", "../escape")
    assert await load_model(MemoryStore(), "upstat/stg", "../escape") is None


async def test_warm_model_skips_training_read(config, state, published, clock):
    store = MemoryStore()
    assert await train_and_persist(store, "upstat/stg", next(iter(config.monitors)), legacy_rows(40)) is not None
    q = CountingQuery(counts=5)
    gen = make_generator(config, state, q, published, clock, store=store)
    mon = next(iter(config.monitors))
    await state.put(f"inslast:{mon}", {"at": int(clock.t) - 3600})
    clock.t += EVERY_SECONDS + 1
    await gen.run(time.monotonic() + 60)
    assert q.query_calls == 0  # no 14-day training read on a warm model
    assert len(published.of("upstat.insights.generated")) == 1
