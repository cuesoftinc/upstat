"""The evaluator's and notifier's working state (§5.1): per-monitor state,
open ticks, cooldown stamps and flapping windows. It lives in the shared
Valkey (keys upstat:*) so any instance can pick up a monitor, and is
rebuildable from the monitors snapshot: losing it is survivable (§9.2).
Without Valkey (tests, a single local instance) it stays in memory.
"""

import json
import logging
import time

log = logging.getLogger(__name__)

TTL_SECONDS = 7 * 24 * 3600
WARN_EVERY_SECONDS = 300


class _Throttle:
    """One warning per message and error kind every WARN_EVERY_SECONDS; the
    count held back rides on the next one."""

    def __init__(self, clock=time.monotonic):
        self._clock = clock
        self._seen: dict[tuple, tuple[float, int]] = {}

    def warn(self, message: str, **extra) -> None:
        sig = (message, extra.get("error"))
        now = self._clock()
        last, held = self._seen.get(sig, (None, 0))
        if last is not None and now - last < WARN_EVERY_SECONDS:
            self._seen[sig] = (last, held + 1)
            return
        self._seen[sig] = (now, 0)
        if held:
            extra["suppressed"] = held
        log.warning(message, extra=extra)


class MemoryState:
    def __init__(self):
        self._data: dict[str, str] = {}

    async def get(self, key: str) -> dict | None:
        raw = self._data.get(key)
        return json.loads(raw) if raw else None

    async def put(self, key: str, value: dict, ttl: int = TTL_SECONDS) -> None:
        self._data[key] = json.dumps(value)

    async def delete(self, key: str) -> None:
        self._data.pop(key, None)

    async def keys(self, prefix: str) -> list[str]:
        return [k for k in self._data if k.startswith(prefix)]

    async def aclose(self) -> None:
        return None


class ValkeyState:
    """The same interface on Valkey. Reads that fail act as empty and
    writes that fail are logged: the notifier then fails open (sends)."""

    def __init__(self, client, prefix: str, clock=time.monotonic):
        self._r = client
        self._p = prefix
        self._warn = _Throttle(clock).warn

    async def get(self, key: str) -> dict | None:
        try:
            raw = await self._r.get(self._p + key)
        except Exception as exc:
            self._warn("valkey read failed; treating as empty", key=key.split(":", 1)[0], error=type(exc).__name__)
            return None
        return json.loads(raw) if raw else None

    async def put(self, key: str, value: dict, ttl: int = TTL_SECONDS) -> None:
        try:
            await self._r.set(self._p + key, json.dumps(value), ex=ttl)
        except Exception as exc:
            self._warn("valkey write failed", key=key.split(":", 1)[0], error=type(exc).__name__)

    async def delete(self, key: str) -> None:
        try:
            await self._r.delete(self._p + key)
        except Exception as exc:
            self._warn("valkey delete failed", error=type(exc).__name__)

    async def keys(self, prefix: str) -> list[str]:
        try:
            return [k.decode().removeprefix(self._p) if isinstance(k, bytes) else k.removeprefix(self._p)
                    async for k in self._r.scan_iter(match=self._p + prefix + "*", count=500)]
        except Exception as exc:
            self._warn("valkey scan failed", error=type(exc).__name__)
            return []

    async def ping(self) -> None:
        await self._r.ping()

    async def aclose(self) -> None:
        await self._r.aclose()


def from_settings(settings):
    if not settings.redis_host:
        return MemoryState()
    import redis.asyncio as redis

    client = redis.Redis(host=settings.redis_host, port=settings.redis_port, username=settings.redis_username or None,
                         password=settings.redis_password or None, db=settings.redis_db, ssl=settings.redis_tls,
                         socket_timeout=2, socket_connect_timeout=2)
    return ValkeyState(client, settings.redis_key_prefix + "analytics:")
