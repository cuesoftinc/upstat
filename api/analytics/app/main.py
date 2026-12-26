"""api/analytics: every decision Upstat makes (system-design.md §4, D2) —
the uptime evaluator (quorum, state machine, nodata), the notifier (rules,
cooldown, flapping, webhooks and Brevo), metric/log/trace/SLO rules and
SLOs, and insights (anomaly detection, risk, the Vertex narrative). It owns
no store: config arrives as snapshots, telemetry through api/query, and
every decision goes to api/common over the shared bus.

Alerts never wait on insights: a settle works through the insight queue only
after it has evaluated and delivered, and inside what is left of its budget.
"""

import asyncio
import logging
import os
import time
from contextlib import asynccontextmanager

from fastapi import FastAPI
from redis.exceptions import RedisError

import bus
import bus.pubsub
import settle
import state as state_store
from app.config import get_settings
from app.logs import configure_logging
from bus.kafka import Consumer, Dispatcher, Producer
from bus.wake import Waker
from config_cache import ConfigCache
from contract import Contract
from evaluation import Evaluation
from evaluator import Evaluator
from jobs import router as jobs_router
from narrative import Narrator
from notifier import Notifier
from notifier.channels import Sender
from queryclient import QueryClient
from service.insight_generator import InsightGenerator
from startup import START_SECONDS, wait_for
from storage import from_settings

log = logging.getLogger("analytics")
TICK_SECONDS = 15


@asynccontextmanager
async def lifespan(app: FastAPI):
    settings = get_settings()
    configure_logging(settings.log_level)
    contract = Contract(settings.contract_dir)
    store = from_settings(settings)
    working = state_store.from_settings(settings)
    deadline = time.monotonic() + START_SECONDS
    config = ConfigCache(store, settings.storage_prefix)
    await wait_for("config snapshots", config.load, deadline)
    if hasattr(working, "ping"):
        await wait_for("valkey", working.ping, deadline, retry_on=(RedisError, OSError, TimeoutError), required=False)
    pubsub = settings.bus_driver == "pubsub"
    # Pub/Sub: a push wakes common, so nothing wakes it from here. Kafka: common's consumers need a nudge on scale to zero.
    producer = bus.pubsub.Publisher(settings, contract, store) if pubsub else Producer(settings, contract, store)
    waker = None if pubsub else Waker(settings.wake_common_url)

    async def publish(event: str, key: str, data: dict, request_id: str | None) -> None:
        await producer.send(event, key, data, request_id)
        if waker:
            waker.soon(event)

    query = QueryClient(settings.query_url, settings.internal_token, on_cloud_run=bool(os.environ.get("K_SERVICE")))
    sender = Sender(settings.brevo_api_key, settings.brevo_from_email, settings.brevo_from_name, settings.allow_private_webhooks)
    notifier = Notifier(config, working, publish, sender, settings.web_url)
    evaluator = Evaluator(config, working, publish)
    evaluation = Evaluation(config, working, query, publish, notifier)
    narrator = Narrator(settings)
    insights = InsightGenerator(config, working, query, narrator, publish)

    async def on_config(msg: dict, request_id: str | None) -> None:
        await config.reload(msg["kind"])

    async def on_transition(msg: dict, request_id: str | None) -> None:
        await notifier.on_transition(msg, request_id)
        try:
            await insights.on_transition(msg, None)
        except Exception:
            log.exception("insight queueing failed", extra={"monitor_id": msg["monitor_id"]})

    handlers = {
        bus.CONFIG_CHANGED: on_config,
        bus.SYNTHETIC_RESULT: evaluator.on_result,
        bus.VERIFY_REQUESTED: notifier.on_verify,
        bus.TRANSITION: on_transition,
    }
    # Kafka: the consumer owns the Dispatcher. Pub/Sub: the push route calls it, and nothing reads a lane from here.
    consumer = None if pubsub else Consumer("analytics", handlers, settings, contract, store, working)
    dispatcher = Dispatcher(handlers, contract, store, working) if pubsub else None
    redrive = dispatcher.redrive if dispatcher else consumer.redrive

    async def evaluate(deadline: float | None = None) -> None:
        """Every step runs alone: one failing never skips the rest. deadline
        is a time.monotonic value."""
        steps = (("redrive", lambda: redrive(deadline)), ("evaluator", evaluator.sweep), ("flapping", notifier.sweep),
                 ("renotify", notifier.renotify), ("retries", lambda: notifier.retry_due(deadline)), ("rules", lambda: evaluation.run(deadline)))
        for name, step in steps:
            try:
                await step()
            except Exception:
                log.exception("evaluate step failed", extra={"step": name})

    await wait_for("producer", producer.start, deadline)
    if consumer:
        await wait_for("consumer", consumer.start, deadline)
        app.state.bus_ready = lambda: consumer.running
    else:
        app.state.bus_ready = lambda: True
        app.include_router(bus.pubsub.router(dispatcher, settings.pubsub_push_audience, settings.pubsub_push_invoker_email))
    app.include_router(jobs_router({"evaluate": evaluate, "insights": insights.sweep}, settings.scheduler_audience,
                                   settings.scheduler_invoker_email))

    async def run_settle(budget: float) -> dict:
        """One settle (S-14): drain, evaluate, insights, drain. Pub/Sub has no lane to drain: push delivers on its own."""
        async def drained(seconds: float) -> bool:
            return True

        return await settle.settle_pass(budget, consumer.wait_caught_up if consumer else drained, evaluate, insights.run)

    app.include_router(settle.router(run_settle, settings.internal_token, settings.internal_audience, settings.internal_invoker_list))

    loop_task = None
    if settings.worker_enabled:
        async def tick() -> None:
            while True:
                try:
                    await evaluate()
                    await insights.sweep()
                except Exception:
                    log.exception("evaluate tick failed")
                await asyncio.sleep(TICK_SECONDS)

        loop_task = asyncio.create_task(tick())
    log.info("starting", extra={"narrative": narrator.provider, "email": bool(settings.brevo_api_key)})
    try:
        yield
    finally:
        if loop_task:
            loop_task.cancel()
        if consumer:
            await consumer.stop()
        await producer.stop()
        if waker:
            await waker.aclose()
        await sender.aclose()
        await query.aclose()
        await narrator.aclose()
        await working.aclose()


app = FastAPI(title="upstat-api-analytics", lifespan=lifespan, docs_url=None, redoc_url=None, openapi_url=None)


@app.get("/health")
async def health():
    return {"status": "up"}


@app.get("/ready")
async def ready():
    bus_ready = getattr(app.state, "bus_ready", None)
    if bus_ready is None or not bus_ready():
        from fastapi.responses import JSONResponse

        return JSONResponse({"status": "not ready"}, status_code=503)
    return {"status": "ready"}
