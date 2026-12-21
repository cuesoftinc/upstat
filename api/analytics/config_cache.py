"""The config snapshots analytics decides with (system-design.md §6.8 as
amended by X-11): monitors, rules, channels and SLOs, each a JSON object
common rewrites under <prefix>/config/<kind>.json. Loaded on start,
reloaded when upstat.config.changed names a kind; Postgres is never read."""

import json
import logging
import time
from collections.abc import Callable
from dataclasses import dataclass, field

from storage import ObjectMissing, ObjectStore

log = logging.getLogger(__name__)

KINDS = ("monitors", "rules", "channels", "slos")
RELOAD_GAP_SECONDS = 5.0  # a lookup that misses reloads its kind at most this often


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
    _reloaded_at: dict[str, float] = field(default_factory=dict, repr=False)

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
        announces their subject (a verify request for a channel made a moment ago), so a miss reloads that kind's snapshot once,
        at most once per RELOAD_GAP_SECONDS, before the id is treated as unknown."""
        item = getattr(self, kind).get(item_id)
        last = self._reloaded_at.get(kind)
        if item is None and (last is None or self.clock() - last >= RELOAD_GAP_SECONDS):
            await self.reload(kind)  # a failed read leaves the gap unstamped, so the redelivery tries again
            self._reloaded_at[kind] = self.clock()
            item = getattr(self, kind).get(item_id)
        return item

    def org_rules(self, org_id: str, signal: str | None = None) -> list[dict]:
        return [r for r in self.rules.values() if r["org_id"] == org_id and (signal is None or r["signal"] == signal)]
