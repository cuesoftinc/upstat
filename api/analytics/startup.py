"""Startup waits for dependencies a new instance cannot reach yet."""

import asyncio
import logging
import time
from collections.abc import Awaitable, Callable

from aiokafka.errors import KafkaConnectionError
from google.api_core.exceptions import GatewayTimeout, RetryError, ServiceUnavailable

log = logging.getLogger(__name__)

# A new Cloud Run revision on Direct VPC egress has no outbound route for its first 40 to 55 s; the startup probe
# allows 240 s, and one attempt can run past the deadline.
START_SECONDS = 150.0
START_PAUSE = 2.0
START_PAUSE_MAX = 8.0

UNREACHABLE = (KafkaConnectionError, ServiceUnavailable, GatewayTimeout, RetryError, OSError, TimeoutError)


async def wait_for(
    name: str,
    call: Callable[[], Awaitable[object]],
    deadline: float,
    retry_on: tuple[type[BaseException], ...] = UNREACHABLE,
    required: bool = True,
) -> None:
    """Calls `call` until it lands, pausing 2 s doubling to 8 s. At the time.monotonic value `deadline` a required
    dependency re-raises its last error and an optional one is logged and skipped. Other errors are not retried."""
    pause = START_PAUSE
    while True:
        try:
            await call()
            return
        except retry_on as exc:
            if time.monotonic() + pause >= deadline:
                if required:
                    raise
                log.warning("dependency not reachable at startup; continuing", extra={"dependency": name, "error": type(exc).__name__})
                return
            log.warning("dependency not reachable yet; retrying", extra={"dependency": name, "error": type(exc).__name__, "retry_in": pause})
            await asyncio.sleep(pause)
            pause = min(pause * 2, START_PAUSE_MAX)
