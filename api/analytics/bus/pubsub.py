"""Google Pub/Sub driver (BUS_DRIVER=pubsub): the publisher and the push route.

Publishing keeps what the Kafka Producer promised: the envelope is validated,
its payload goes through the claim-check, and send() returns only once the
message is durably accepted (the Kafka path waits for the broker ack, this one
for the publish future). The ordering key is today's Kafka key, so a monitor's
messages stay in order on subscriptions that ask for it.

Receiving is a push route fed by two subscriptions (the requests lane and the
results lane). It runs the same Dispatcher as the Kafka consumer and answers
204 wherever the consumer would have committed the offset; only a message
the Dispatcher did not finish (cancelled, or the working state is away) gets
a 5xx, so Pub/Sub redelivers it and, after its attempt limit, dead-letters it.
"""

import asyncio
import base64
import binascii
import json
import logging
import threading

from fastapi import APIRouter, Request, Response
from fastapi.responses import JSONResponse
from google.api_core import exceptions as gax
from google.api_core import retry as retries

import bus
from app.config import Settings
from bus import TOPIC_FOR, envelope
from bus.kafka import Dispatcher
from contract import Contract
from jobs import reject_caller, verify_google_token
from storage import ObjectStore

log = logging.getLogger(__name__)

# With message ordering on, the client retries a publish for ~136 years unless told otherwise. This service runs one request
# at a time, so a publish that cannot land must fail inside the push ack deadline instead of holding that slot; Pub/Sub then
# redelivers the message. PUBLISH_BUDGET_SECONDS bounds the retries, the wait adds a little for the last attempt.
PUBLISH_BUDGET_SECONDS = 30.0
PUBLISH_RPC_TIMEOUT_SECONDS = 10.0
PUBLISH_WAIT_SECONDS = PUBLISH_BUDGET_SECONDS + 5.0
RETRYABLE = (gax.Aborted, gax.Cancelled, gax.DeadlineExceeded, gax.InternalServerError, gax.ResourceExhausted, gax.ServiceUnavailable, gax.Unknown)


class Publisher:
    """Publishes validated envelopes to the lane's Pub/Sub topic, ordered by key."""

    def __init__(self, settings: Settings, contract: Contract, store: ObjectStore, client=None):
        self._settings = settings
        self._contract = contract
        self._store = store
        self._client = client
        self._topic_names = {bus.TOPIC_REQUESTS: settings.pubsub_topic_requests, bus.TOPIC_RESULTS: settings.pubsub_topic_results}
        self._paths: dict[str, str] = {}
        self._retry = retries.Retry(predicate=retries.if_exception_type(*RETRYABLE), initial=0.1, maximum=5.0, multiplier=4,
                                    timeout=PUBLISH_BUDGET_SECONDS)

    async def start(self) -> None:
        if self._client is None:
            await asyncio.to_thread(self._build)  # reads the ADC credentials, which can touch the network

    def _build(self) -> None:
        from google.cloud import pubsub_v1

        self._client = pubsub_v1.PublisherClient(publisher_options=pubsub_v1.types.PublisherOptions(enable_message_ordering=True))
        self._paths = {lane: self._client.topic_path(self._settings.pubsub_project_id, name) for lane, name in self._topic_names.items()}

    async def stop(self) -> None:
        if self._client is not None:
            await asyncio.to_thread(self._client.stop)  # waits for batches in flight

    def _path(self, lane: str) -> str:
        if lane not in self._paths:  # an injected client: no start() built the paths
            self._paths[lane] = self._client.topic_path(self._settings.pubsub_project_id, self._topic_names[lane])
        return self._paths[lane]

    async def send(self, event: str, key: str, data: dict, request_id: str | None = None) -> None:
        message = await envelope.wrap(event, data, self._contract, self._store, self._settings.storage_prefix, request_id)
        path = self._path(TOPIC_FOR[event])
        attributes = {"type": event, "schema_version": str(message["version"])}
        if request_id:
            attributes["request_id"] = request_id
        body = json.dumps(message, separators=(",", ":")).encode()
        future = self._client.publish(path, body, ordering_key=key, retry=self._retry, timeout=PUBLISH_RPC_TIMEOUT_SECONDS, **attributes)
        # Recovery hangs on the future, not on this coroutine: if the caller is cancelled while the publish is in flight, a
        # later failure must still un-pause the key.
        future.add_done_callback(lambda done: self._recover(done, path, key))
        await asyncio.wait_for(asyncio.wrap_future(future), PUBLISH_WAIT_SECONDS)

    def _recover(self, future, path: str, key: str) -> None:
        """A failed ordered publish pauses its key, and every later message for the key fails until it is resumed."""
        if future.cancelled() or future.exception() is None:
            return
        # Off the publisher's own thread: resume_publish takes its locks.
        threading.Thread(target=self._resume, args=(path, key), daemon=True, name="pubsub-resume").start()

    def _resume(self, path: str, key: str) -> None:
        try:
            self._client.resume_publish(path, key)
        except (RuntimeError, ValueError):
            pass  # not paused (another failed message already resumed it), never seen, or the client is stopped


def lane_topic(subscription: object, value: object) -> str | None:
    """The Kafka topic name the Dispatcher knows the message's lane by. The subscription says which lane fed it (its
    name contains "requests" or "results"); failing that, the lane the envelope's type belongs on."""
    name = subscription.rsplit("/", 1)[-1] if isinstance(subscription, str) else ""
    if "requests" in name:
        return bus.TOPIC_REQUESTS
    if "results" in name:
        return bus.TOPIC_RESULTS
    return TOPIC_FOR.get(envelope.event_of(value) or "")


def _decode(body: object) -> tuple[object, object] | None:
    """(subscription, envelope) from a push body, or None when it is not one that redelivery could fix."""
    if not isinstance(body, dict) or not isinstance(body.get("message"), dict):
        return None
    try:
        raw = base64.b64decode(body["message"]["data"], validate=True)
        return body.get("subscription"), json.loads(raw.decode())
    except (KeyError, TypeError, ValueError, binascii.Error):
        return None


def router(dispatcher: Dispatcher, audience: str, invoker: str, verify=verify_google_token) -> APIRouter:
    r = APIRouter()

    @r.post("/internal/pubsub")
    async def push(request: Request):
        if (rejected := await reject_caller(request, audience, invoker, "pubsub push", verify)) is not None:
            return rejected
        try:
            body = await request.json()
        except ValueError:
            body = None
        decoded = _decode(body)
        topic = lane_topic(*decoded) if decoded else None
        if decoded is None or topic is None:
            # Redelivery cannot fix it, so ack it as the Kafka consumer committed a record it could not use.
            log.error("dropping malformed push message")
            return Response(status_code=204)
        subscription, value = decoded
        try:
            await dispatcher.handle(topic, value)
        except asyncio.CancelledError:
            log.warning("push handling cancelled; leaving the message for redelivery", extra={"subscription": subscription})
            return JSONResponse({"error": {"code": "unavailable", "message": "Cancelled", "details": {}}}, status_code=503)
        except Exception:
            log.exception("push handling failed; leaving the message for redelivery", extra={"subscription": subscription})
            return JSONResponse({"error": {"code": "internal", "message": "Something went wrong", "details": {}}}, status_code=500)
        return Response(status_code=204)

    return r
