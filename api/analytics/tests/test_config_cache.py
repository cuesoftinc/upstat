"""A message can overtake the config.changed that announces its subject (different ordering keys): a miss reloads the snapshot."""

import json

import bus
from config_cache import RELOAD_GAP_SECONDS, ConfigCache
from notifier import Notifier
from storage import MemoryStore
from tests.conftest import ORG, Clock
from tests.test_notifier import CH, FakeSender


class CountingStore(MemoryStore):
    def __init__(self):
        super().__init__()
        self.reads = 0

    async def get(self, key):
        self.reads += 1
        return await super().get(key)


async def snapshot(store, kind, items, version):
    await store.put(f"upstat/test/config/{kind}.json", json.dumps({"version": version, "items": items}).encode(), "application/json")


async def test_a_miss_reloads_the_kind_once_per_gap():
    store, clock = CountingStore(), Clock(100.0)
    cache = ConfigCache(store, "upstat/test", clock=clock)
    assert await cache.find("monitors", "m1") is None  # no snapshot yet: one read
    await snapshot(store, "monitors", [{"id": "m1"}], 1)
    reads = store.reads
    assert await cache.find("monitors", "m1") is None and store.reads == reads  # inside the gap: no read
    clock.t += RELOAD_GAP_SECONDS
    assert await cache.find("monitors", "m1") == {"id": "m1"} and store.reads == reads + 1
    assert await cache.find("monitors", "m1") == {"id": "m1"} and store.reads == reads + 1  # a hit never reads
    assert await cache.find("channels", "c1") is None  # the gap is per kind


async def test_a_verify_request_that_beats_its_config_changed_is_not_lost(published, state, clock):
    store = MemoryStore()
    cache = ConfigCache(store, "upstat/test", clock=Clock(100.0))
    await snapshot(store, "channels", [{"id": CH, "org_id": ORG, "kind": "webhook", "name": "", "target": "https://hooks.example.com/x",
                                         "secret": "s3", "health": "unverified"}], 1)
    sender = FakeSender()
    await Notifier(cache, state, published, sender, "", clock).on_verify({"channel_id": CH, "org_id": ORG, "requested_at": "2026-10-28T12:00:00Z"}, "r1")
    assert [s["event"] for s in sender.sent] == ["channel.verify"] and published.of(bus.DELIVERY)[0]["state"] == "delivered"
