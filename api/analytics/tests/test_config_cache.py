"""A message can overtake the config.changed that announces its subject (different ordering keys): a miss reloads the snapshot."""

import json

import bus
from config_cache import RELOAD_GAP_SECONDS, REMEMBERED_MISSES, ConfigCache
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


async def test_a_miss_reloads_the_kind_once_per_id_per_gap():
    store, clock = CountingStore(), Clock(100.0)
    cache = ConfigCache(store, "upstat/test", clock=clock)
    assert await cache.find("monitors", "m1") is None  # no snapshot yet: one read
    await snapshot(store, "monitors", [{"id": "m1"}, {"id": "m2"}], 1)
    reads = store.reads
    assert await cache.find("monitors", "m1") is None and store.reads == reads  # the same id inside the gap: no read
    assert await cache.find("monitors", "m2") == {"id": "m2"} and store.reads == reads + 1  # another id is not held back by it
    assert await cache.find("monitors", "m1") == {"id": "m1"} and store.reads == reads + 1  # a hit never reads
    assert await cache.find("monitors", "m3") is None and store.reads == reads + 2
    assert await cache.find("monitors", "m3") is None and store.reads == reads + 2
    clock.t += RELOAD_GAP_SECONDS
    assert await cache.find("monitors", "m3") is None and store.reads == reads + 3  # the gap is over: one more read


async def test_two_channels_created_a_second_apart_are_both_found():
    store, clock = CountingStore(), Clock(100.0)
    cache = ConfigCache(store, "upstat/test", clock=clock)
    await snapshot(store, "channels", [{"id": "c1"}], 1)
    assert await cache.find("channels", "c1") == {"id": "c1"}
    await snapshot(store, "channels", [{"id": "c1"}, {"id": "c2"}], 2)
    clock.t += 1
    assert await cache.find("channels", "c2") == {"id": "c2"}


async def test_a_snapshot_that_cannot_be_read_is_a_miss_not_an_error():
    class Away(MemoryStore):
        async def get(self, key):
            raise OSError("store is away")

    cache = ConfigCache(Away(), "upstat/test", clock=Clock(100.0))
    assert await cache.find("channels", "c1") is None


async def test_the_memory_of_unknown_ids_is_capped():
    cache = ConfigCache(MemoryStore(), "upstat/test", clock=Clock(100.0))
    for i in range(REMEMBERED_MISSES + 50):
        await cache.find("monitors", f"gone-{i}")
    assert len(cache._missed_at) == REMEMBERED_MISSES


async def test_a_verify_request_that_beats_its_config_changed_is_not_lost(published, state, clock):
    store = MemoryStore()
    cache = ConfigCache(store, "upstat/test", clock=Clock(100.0))
    await snapshot(store, "channels", [{"id": CH, "org_id": ORG, "kind": "webhook", "name": "", "target": "https://hooks.example.com/x",
                                         "secret": "s3", "health": "unverified"}], 1)
    sender = FakeSender()
    await Notifier(cache, state, published, sender, "", clock).on_verify({"channel_id": CH, "org_id": ORG, "requested_at": "2026-10-28T12:00:00Z"}, "r1")
    assert [s["event"] for s in sender.sent] == ["channel.verify"] and published.of(bus.DELIVERY)[0]["state"] == "delivered"
