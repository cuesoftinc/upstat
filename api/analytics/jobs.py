"""POST /internal/jobs/{name} for Cloud Scheduler (as api/common): a Google
OIDC token whose audience is SCHEDULER_AUDIENCE and whose verified email is
SCHEDULER_INVOKER_EMAIL. Unset configuration fails closed.

  evaluate  every minute: tick deadlines, nodata timers, flapping exits,
            renotify, metric/log/trace/SLO rules and SLOs
  insights  every minute: works the queue a transition fills (insq:), then the hourly pass for every active monitor, which
            gates itself on insights:last (an hourly pass that is cut off resumes from its cursor on the next call)
"""

import asyncio
import logging
import time
from collections.abc import Awaitable, Callable

from fastapi import APIRouter, Request
from fastapi.responses import JSONResponse

log = logging.getLogger(__name__)


def _error(status: int, code: str, message: str) -> JSONResponse:
    return JSONResponse({"error": {"code": code, "message": message, "details": {}}}, status_code=status)


def verify_google_token(token: str, audience: str) -> dict:
    import google.auth.transport.requests
    import google.oauth2.id_token

    return google.oauth2.id_token.verify_oauth2_token(token, google.auth.transport.requests.Request(), audience)


async def reject_caller(request: Request, audience: str, invoker: str, what: str, verify=verify_google_token) -> JSONResponse | None:
    """The error response for a caller that is not `invoker` presenting a Google OIDC token for `audience`, or None when it is.
    Unset audience or invoker fails closed (503)."""
    if not audience or not invoker:
        log.error("%s auth not configured", what)
        return _error(503, "unavailable", f"{what.capitalize()} auth is not configured")
    scheme, _, token = request.headers.get("authorization", "").partition(" ")
    if scheme.lower() != "bearer" or not token.strip():
        return _error(401, "unauthorized", "Missing bearer token")
    try:
        claims = await asyncio.to_thread(verify, token.strip(), audience.rstrip("/"))
    except Exception:
        log.warning("%s token rejected", what)
        return _error(401, "unauthorized", "Invalid token")
    if not claims.get("email_verified") or claims.get("email") != invoker:
        return _error(403, "forbidden", "Caller is not allowed")
    return None


def router(jobs: dict[str, Callable[[], Awaitable[object]]], audience: str, invoker: str, verify=verify_google_token) -> APIRouter:
    r = APIRouter()

    @r.post("/internal/jobs/{name}")
    async def run(name: str, request: Request):
        if (rejected := await reject_caller(request, audience, invoker, "scheduler", verify)) is not None:
            return rejected
        job = jobs.get(name)
        if job is None:
            return _error(404, "not_found", "Not found")
        started = time.monotonic()
        try:
            await job()
        except Exception:
            log.exception("job failed", extra={"job": name})
            return _error(500, "internal", "Something went wrong")
        return {"job": name, "ms": int((time.monotonic() - started) * 1000)}

    return r
