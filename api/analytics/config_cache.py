"""The config snapshots analytics decides with (system-design.md §6.8 as
amended by X-11): monitors, rules, channels and SLOs, each a JSON object
common rewrites under <prefix>/config/<kind>.json. Loaded on start,
reloaded when upstat.config.changed names a kind; Postgres is never read."""

import asyncio
import json
import logging
import time
from collections.abc import Callable
from dataclasses import dataclass, field

from storage import ObjectMissing, ObjectStore

log = logging.getLogger(__name__)

KINDS = ("monitors", "rules", "channels", "slos")
RELOAD_GAP_SECONDS = 5.0  # an id that misses triggers a reload of its kind at most this often
REMEMBERED_MISSES = 1024  # ids kept for that, at most


@dataclass
class ConfigCache:
    store: ObjectStore
    prefix: str
    monitors: dict[str, dict] = field(default_factory=dict)
    rules: dict[str, dict] = field(default_factory=dict)
    channels: dict[str, dict] = field(default_factory=dict)
    slos: dict[str, dict] = field(default_factory=dict)
    versions: dict[str, int] = field(default_factory=dict)
    clock: Callable[[], float] = field(default_factory=lambda: time.monotonic, repr=False)
    _missed_at: dict[tuple[str, str], float] = field(default_factory=dict, repr=False)
    _reloading: dict[str, asyncio.Task] = field(default_factory=dict, repr=False)

    async def load(self) -> None:
        for kind in KINDS:
            await self.reload(kind)

    async def reload(self, kind: str) -> bool:
        """Reload one kind; other kinds (orgs, members, ...) are not ours."""
        if kind not in KINDS:
            return False
        try:
            doc = json.loads(await self.store.get(f"{self.prefix}/config/{kind}.json"))
        except ObjectMissing:
            doc = {"version": 0, "items": []}
        version = int(doc.get("version", 0))
        if version < self.versions.get(kind, 0):
            return False  # an older snapshot arrived late
        setattr(self, kind, {item["id"]: item for item in doc.get("items") or []})
        self.versions[kind] = version
        log.info("config reloaded", extra={"kind": kind, "items": len(doc.get("items") or [])})
        return True

    async def find(self, kind: str, item_id: str) -> dict | None:
        """One monitor, channel, rule or SLO by id. Messages on different ordering keys can overtake the config.changed that
        announces their subject (a verify request for a channel made a moment ago), so a miss reloads that kind's snapshot
        before the id is treated as unknown. Lookups of one kind that overlap share one reload. An id that still misses after
        a completed reload is not reloaded for again for RELOAD_GAP_SECONDS, so two new ids a second apart each get one and a
        flood of one unknown id costs one read; a reload that was cut short or failed stamps nothing. A snapshot that cannot
        be read is a miss, never an error: the caller is partway through a delivery and must not be interrupted."""
        item = getattr(self, kind).get(item_id)
        if item is not None:
            return item
        now = self.clock()
        last = self._missed_at.get((kind, item_id))
        if last is not None and now - last < RELOAD_GAP_SECONDS:
            return None
        try:
            await self._reload_shared(kind)
        except Exception as exc:
            log.warning("config reload on a miss failed", extra={"kind": kind, "error": type(exc).__name__})
            return None
        item = getattr(self, kind).get(item_id)
        if item is None:
            self._remember_miss(kind, item_id, self.clock())
        return item

    async def _reload_shared(self, kind: str) -> None:
        """One reload of `kind` at a time. It runs as its own task, so a caller that is cancelled does not abandon it for the
        others waiting on it."""
        task = self._reloading.get(kind)
        if task is None:
            task = asyncio.ensure_future(self.reload(kind))
            self._reloading[kind] = task

            def finished(done: asyncio.Task) -> None:
                if self._reloading.get(kind) is done:
                    del self._reloading[kind]
                if not done.cancelled():
                    done.exception()  # retrieved here; each waiter sees it through the shield

            task.add_done_callback(finished)
        await asyncio.shield(task)

    def _remember_miss(self, kind: str, item_id: str, now: float) -> None:
        self._missed_at.pop((kind, item_id), None)
        self._missed_at[(kind, item_id)] = now  # newest last
        if len(self._missed_at) > REMEMBERED_MISSES:
            for key in [k for k, at in self._missed_at.items() if now - at >= RELOAD_GAP_SECONDS]:
                del self._missed_at[key]
            while len(self._missed_at) > REMEMBERED_MISSES:
                del self._missed_at[next(iter(self._missed_at))]  # the oldest

    def org_rules(self, org_id: str, signal: str | None = None) -> list[dict]:
        return [r for r in self.rules.values() if r["org_id"] == org_id and (signal is None or r["signal"] == signal)]
