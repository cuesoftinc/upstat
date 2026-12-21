"""The Pub/Sub driver (BUS_DRIVER=pubsub): settings, the publisher, the push route and a startup without Kafka.
The emulator round trip runs only when PUBSUB_EMULATOR_HOST is set."""

import asyncio
import base64
import json
import os
import uuid
from concurrent.futures import Future

import pytest
from fastapi import FastAPI
from fastapi.testclient import TestClient
from pydantic import ValidationError

import app.main as main_module
import bus
import bus.pubsub as pubsub
from app.config import Settings, get_settings
from bus import envelope
from bus.kafka import Dispatcher
from bus.pubsub import Publisher, lane_topic, router
from state import MemoryState
from storage import MemoryStore
from tests.conftest import CONTRACT_DIR, example

AUDIENCE = "https://analytics.example.run.app"
INVOKER = "push@p.iam.gserviceaccount.com"
REQUESTS_SUB = "projects/p/subscriptions/upstat-analytics-requests"
RESULTS_SUB = "projects/p/subscriptions/upstat-analytics-results"
BASE = {"storage_bucket": "b", "storage_prefix": "upstat/test", "_env_file": None}


def settings(**kwargs) -> Settings:
    return Settings(**{**BASE, "bus_driver": "pubsub", "pubsub_project": "p", **kwargs})


# --- settings ---------------------------------------------------------------------------------------------------------


def test_the_driver_defaults_to_kafka_and_needs_brokers():
    with pytest.raises(ValidationError, match="KAFKA_BROKERS"):
        Settings(**BASE)
    assert Settings(**BASE, kafka_brokers="k:9092").bus_driver == "kafka"


def test_an_unknown_driver_fails_startup():
    with pytest.raises(ValidationError):
        Settings(**BASE, bus_driver="rabbit", kafka_brokers="k:9092")


def test_pubsub_needs_a_project_but_no_kafka_settings():
    s = settings()
    assert s.pubsub_project_id == "p" and s.kafka_brokers == "" and s.wake_common_url == ""
    assert (s.pubsub_topic_requests, s.pubsub_topic_results) == ("upstat-requests", "upstat-results")
    with pytest.raises(ValidationError, match="PUBSUB_PROJECT"):
        settings(pubsub_project="")
    assert settings(pubsub_project="", google_cloud_project="gcp").pubsub_project_id == "gcp"


# --- the push route ---------------------------------------------------------------------------------------------------


class Pushed:
    def __init__(self, contract, **kwargs):
        self.store, self.state, self.calls = MemoryStore(), MemoryState(), []

        async def on_config(data, request_id):
            self.calls.append(("config", data["kind"]))

        async def on_transition(data, request_id):
            self.calls.append(("transition", data["monitor_id"]))

        handlers = {bus.CONFIG_CHANGED: on_config, bus.TRANSITION: on_transition}
        self.dispatcher = kwargs.pop("dispatcher", None) or Dispatcher(handlers, contract, self.store, self.state, attempts=2, backoff=0)
        self.contract = contract
        app = FastAPI()
        app.include_router(router(self.dispatcher, **{"audience": AUDIENCE, "invoker": INVOKER, "verify": self.verify, **kwargs}))
        self.client = TestClient(app)

    @staticmethod
    def verify(token, audience):
        if token != "good" or audience != AUDIENCE:
            raise ValueError("bad token")
        return {"email_verified": True, "email": INVOKER}

    async def envelope(self, event, name):
        return await envelope.wrap(event, example(name)["data"], self.contract, self.store, "upstat/test")

    def push(self, message, subscription=REQUESTS_SUB, token="good"):
        data = base64.b64encode(json.dumps(message).encode()).decode()
        body = {"message": {"data": data, "attributes": {}, "messageId": "1"}, "subscription": subscription}
        return self.client.post("/internal/pubsub", json=body, headers={"Authorization": f"Bearer {token}"} if token else {})


@pytest.fixture
def pushed(contract):
    return Pushed(contract)


async def test_a_handled_message_is_acked_on_either_lane(pushed):
    assert pushed.push(await pushed.envelope(bus.CONFIG_CHANGED, "config.changed")).status_code == 204
    assert pushed.push(await pushed.envelope(bus.TRANSITION, "monitor.transition"), RESULTS_SUB).status_code == 204
    assert [c[0] for c in pushed.calls] == ["config", "transition"]


async def test_a_redelivered_message_is_acked_and_handled_once(pushed):
    env = await pushed.envelope(bus.CONFIG_CHANGED, "config.changed")
    assert pushed.push(env).status_code == 204 and pushed.push(env).status_code == 204
    assert len(pushed.calls) == 1


async def test_a_contract_violation_is_acked_and_recorded(pushed):
    env = await pushed.envelope(bus.CONFIG_CHANGED, "config.changed")
    assert pushed.push({**env, "version": "2.0"}).status_code == 204
    # A transition on the requests lane does not belong there.
    assert pushed.push(await pushed.envelope(bus.TRANSITION, "monitor.transition"), REQUESTS_SUB).status_code == 204
    assert pushed.calls == [] and len(await pushed.state.keys("failed:")) == 2


async def test_another_products_type_is_acked_and_ignored(pushed):
    assert pushed.push({"type": "acme.import.ready", "id": "x"}).status_code == 204
    assert pushed.calls == [] and await pushed.state.keys("failed:") == []


async def test_a_failing_handler_is_parked_and_acked(contract):
    async def broken(data, request_id):
        raise RuntimeError("downstream is away")

    p = Pushed(contract, dispatcher=Dispatcher({bus.CONFIG_CHANGED: broken}, contract, MemoryStore(), MemoryState(), attempts=2, backoff=0))
    env = await envelope.wrap(bus.CONFIG_CHANGED, example("config.changed")["data"], contract, p.dispatcher._store, "upstat/test")
    assert p.push(env).status_code == 204
    assert len(await p.dispatcher._state.keys("dead:")) == 1


def test_a_malformed_body_is_acked(pushed):
    post = pushed.client.post
    auth = {"Authorization": "Bearer good"}
    assert post("/internal/pubsub", content=b"not json", headers=auth).status_code == 204
    assert post("/internal/pubsub", json={"subscription": REQUESTS_SUB}, headers=auth).status_code == 204
    assert post("/internal/pubsub", json={"message": {"data": "***"}, "subscription": REQUESTS_SUB}, headers=auth).status_code == 204
    not_json = base64.b64encode(b"\xff\xfe").decode()
    assert post("/internal/pubsub", json={"message": {"data": not_json}, "subscription": REQUESTS_SUB}, headers=auth).status_code == 204
    assert pushed.calls == []


@pytest.mark.parametrize("token,status", [(None, 401), ("bad", 401)])
async def test_an_unauthenticated_push_is_refused(pushed, token, status):
    response = pushed.push(await pushed.envelope(bus.CONFIG_CHANGED, "config.changed"), token=token)
    assert response.status_code == status and pushed.calls == []


async def test_another_service_account_is_refused(contract):
    p = Pushed(contract, invoker="someone-else@p.iam.gserviceaccount.com")
    assert p.push(await p.envelope(bus.CONFIG_CHANGED, "config.changed")).status_code == 403 and p.calls == []


@pytest.mark.parametrize("config", [{"audience": ""}, {"invoker": ""}])
async def test_a_push_route_without_its_auth_config_fails_closed(contract, config):
    p = Pushed(contract, **config)
    assert p.push(await p.envelope(bus.CONFIG_CHANGED, "config.changed")).status_code == 503 and p.calls == []


class Stub:
    def __init__(self, error):
        self.error = error

    async def handle(self, topic, value):
        raise self.error


@pytest.mark.parametrize("error,status", [(asyncio.CancelledError(), 503), (RuntimeError("valkey is away"), 500)])
async def test_a_message_the_dispatcher_did_not_finish_is_not_acked(contract, error, status):
    p = Pushed(contract, dispatcher=Stub(error))
    assert p.push(await p.envelope(bus.CONFIG_CHANGED, "config.changed")).status_code == status


def test_the_lane_comes_from_the_subscription_then_the_type():
    assert lane_topic(REQUESTS_SUB, {}) == bus.TOPIC_REQUESTS
    assert lane_topic(RESULTS_SUB, {}) == bus.TOPIC_RESULTS
    assert lane_topic("projects/requests/subscriptions/other", {"type": bus.TRANSITION}) == bus.TOPIC_RESULTS
    assert lane_topic(None, {"type": "acme.x"}) is None


# --- the publisher ----------------------------------------------------------------------------------------------------


class PublishFuture(Future):
    """As the client's own futures: a publish in flight cannot be cancelled."""

    def cancel(self):
        return False


class FakeClient:
    """publish() returns a Future the test settles. `outcomes` is one entry per attempt (an error, or None for success; the last
    repeats); `hold` leaves the futures pending."""

    def __init__(self, outcomes=(None,), paused=True, hold=False):
        self.published, self.resumed, self.outcomes, self.paused, self.hold, self.futures, self.log = [], [], list(outcomes), paused, hold, [], []

    def topic_path(self, project, topic):
        return f"projects/{project}/topics/{topic}"

    def publish(self, path, body, ordering_key="", retry="unset", timeout=None, **attributes):
        self.published.append((path, json.loads(body), ordering_key, attributes, retry, timeout))
        self.log.append("publish")
        future = PublishFuture()
        self.futures.append(future)
        outcome = self.outcomes[min(len(self.futures), len(self.outcomes)) - 1]
        if not self.hold:
            future.set_exception(outcome) if outcome else future.set_result("1")
        return future

    def resume_publish(self, path, key):
        self.resumed.append((path, key))
        self.log.append("resume")
        if not self.paused:
            raise RuntimeError("Ordering key is not paused.")


async def resumed(client, count=1):
    """The resume runs on its own thread; wait for it."""
    for _ in range(200):
        if len(client.resumed) >= count:
            break
        await asyncio.sleep(0.01)
    return client.resumed


async def test_a_publish_carries_the_attributes_the_ordering_key_and_waits_for_the_result(contract):
    client = FakeClient()
    pub = Publisher(settings(), contract, MemoryStore(), client)
    data = example("monitor.transition")["data"]
    await pub.send(bus.TRANSITION, data["monitor_id"], data, "req-1")
    [(path, message, key, attributes, _, _)] = client.published
    assert path == "projects/p/topics/upstat-results" and key == data["monitor_id"]
    assert attributes == {"type": bus.TRANSITION, "schema_version": "1.0", "request_id": "req-1"}
    assert message["type"] == bus.TRANSITION and message["request_id"] == "req-1" and "data_ref" in message
    await pub.send(bus.CONFIG_CHANGED, "monitors", example("config.changed")["data"])
    assert client.published[1][0] == "projects/p/topics/upstat-requests" and "request_id" not in client.published[1][3]
    assert client.resumed == []


@pytest.fixture
def quick(monkeypatch):
    monkeypatch.setattr(pubsub, "PUBLISH_BACKOFF_SECONDS", 0.0)
    monkeypatch.setattr(pubsub, "PUBLISH_RPC_TIMEOUT_SECONDS", 0.02)
    monkeypatch.setattr(pubsub, "PUBLISH_SETTLE_GRACE_SECONDS", 0.03)


async def test_a_publish_asks_the_client_for_no_retry_of_its_own(contract):
    """With ordering on the client replaces any retry it is given by one lasting ~136 years; only None keeps the RPC timeout."""
    client = FakeClient()
    await Publisher(settings(), contract, MemoryStore(), client).send(bus.CONFIG_CHANGED, "monitors", example("config.changed")["data"])
    [(*_, retry, timeout)] = client.published
    assert retry is None and timeout == pubsub.PUBLISH_RPC_TIMEOUT_SECONDS


async def test_a_publish_that_has_not_settled_is_not_published_again(contract, quick):
    """It may still land: a second publish would duplicate it, and send() must raise rather than ack on a late success."""
    client = FakeClient(hold=True)
    with pytest.raises(TimeoutError):
        await Publisher(settings(), contract, MemoryStore(), client).send(bus.CONFIG_CHANGED, "monitors", example("config.changed")["data"])
    assert len(client.published) == 1


async def test_an_attempt_is_awaited_past_its_rpc_timeout_until_it_settles(contract, quick):
    from google.api_core import exceptions as gax

    client = FakeClient(hold=True)
    task = asyncio.create_task(Publisher(settings(), contract, MemoryStore(), client).send(bus.CONFIG_CHANGED, "monitors", example("config.changed")["data"]))
    await asyncio.sleep(pubsub.PUBLISH_RPC_TIMEOUT_SECONDS + 0.005)  # past the RPC timeout, inside the grace
    assert not task.done()
    client.futures[0].set_exception(gax.DeadlineExceeded("rpc timed out"))  # it settles as a failure: now it is retried
    await asyncio.sleep(0.01)
    assert len(client.published) == 2
    client.futures[1].set_result("1")
    await task


async def test_each_attempts_rpc_timeout_is_cut_to_the_budget_left(contract, quick, monkeypatch):
    from google.api_core import exceptions as gax

    monkeypatch.setattr(pubsub, "PUBLISH_RPC_TIMEOUT_SECONDS", 10.0)
    monkeypatch.setattr(pubsub, "PUBLISH_BUDGET_SECONDS", 0.5)
    client = FakeClient(outcomes=[gax.ServiceUnavailable("down")])
    with pytest.raises(gax.ServiceUnavailable):
        await Publisher(settings(), contract, MemoryStore(), client).send(bus.CONFIG_CHANGED, "monitors", example("config.changed")["data"])
    timeouts = [p[5] for p in client.published]
    assert all(t <= 0.5 for t in timeouts) and timeouts == sorted(timeouts, reverse=True)


async def test_a_retryable_failure_resumes_the_key_then_publishes_again(contract, quick):
    from google.api_core import exceptions as gax

    client = FakeClient(outcomes=[gax.ServiceUnavailable("down"), gax.ServiceUnavailable("down"), None])
    await Publisher(settings(), contract, MemoryStore(), client).send(bus.CONFIG_CHANGED, "monitors", example("config.changed")["data"])
    assert len(client.published) == 3
    # Each retry is preceded by a resume (the done-callback's own resume may add more, on its thread).
    first, second = [i for i, e in enumerate(client.log) if e == "publish"][1:]
    assert "resume" in client.log[:first] and "resume" in client.log[first:second]


async def test_a_failure_that_cannot_succeed_is_not_retried(contract, quick):
    from google.api_core import exceptions as gax

    client = FakeClient(outcomes=[gax.InvalidArgument("bad")])
    with pytest.raises(gax.InvalidArgument):
        await Publisher(settings(), contract, MemoryStore(), client).send(bus.CONFIG_CHANGED, "monitors", example("config.changed")["data"])
    assert len(client.published) == 1
    assert await resumed(client) == [("projects/p/topics/upstat-requests", "monitors")]


@pytest.mark.parametrize("paused", [True, False])
async def test_a_failed_ordered_publish_resumes_its_key_and_raises(contract, paused):
    client = FakeClient(outcomes=[ConnectionError("unavailable")], paused=paused)
    with pytest.raises(ConnectionError):
        await Publisher(settings(), contract, MemoryStore(), client).send(bus.CONFIG_CHANGED, "monitors", example("config.changed")["data"])
    assert await resumed(client) == [("projects/p/topics/upstat-requests", "monitors")]


async def test_a_key_is_resumed_even_when_the_caller_was_cancelled_before_the_publish_failed(contract):
    client = FakeClient(hold=True)
    pub = Publisher(settings(), contract, MemoryStore(), client)
    task = asyncio.create_task(pub.send(bus.CONFIG_CHANGED, "monitors", example("config.changed")["data"]))
    while not client.futures:
        await asyncio.sleep(0.01)
    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await task
    assert client.resumed == []
    client.futures[0].set_exception(ConnectionError("unavailable"))  # the publish fails after nobody is waiting
    assert await resumed(client) == [("projects/p/topics/upstat-requests", "monitors")]


@pytest.mark.skipif(not os.environ.get("PUBSUB_EMULATOR_HOST"), reason="needs the Pub/Sub emulator (PUBSUB_EMULATOR_HOST)")
async def test_a_message_round_trips_through_the_emulator(contract):
    from google.cloud import pubsub_v1

    suffix = uuid.uuid4().hex[:8]
    s = settings(pubsub_project="emu-project", pubsub_topic_requests=f"requests-{suffix}")
    admin, subscriber = pubsub_v1.PublisherClient(), pubsub_v1.SubscriberClient()
    topic = admin.topic_path("emu-project", s.pubsub_topic_requests)
    sub = subscriber.subscription_path("emu-project", f"sub-{suffix}")
    admin.create_topic(request={"name": topic})
    subscriber.create_subscription(request={"name": sub, "topic": topic, "enable_message_ordering": True})
    store = MemoryStore()
    pub = Publisher(s, contract, store)
    await pub.start()
    try:
        data = example("config.changed")["data"]
        await pub.send(bus.CONFIG_CHANGED, "monitors", data, "req-9")
        received = await asyncio.to_thread(subscriber.pull, request={"subscription": sub, "max_messages": 5}, timeout=20)
    finally:
        await pub.stop()
        subscriber.close()
    [item] = received.received_messages
    message = item.message
    assert message.ordering_key == "monitors"
    assert dict(message.attributes) == {"type": bus.CONFIG_CHANGED, "schema_version": "1.0", "request_id": "req-9"}
    # What a push would hand the route: the Dispatcher accepts it.
    seen = []

    async def on_config(payload, request_id):
        seen.append((payload, request_id))

    await Dispatcher({bus.CONFIG_CHANGED: on_config}, contract, store, MemoryState()).handle(bus.TOPIC_REQUESTS, json.loads(message.data))
    assert seen == [(data, "req-9")]


# --- startup ----------------------------------------------------------------------------------------------------------


def test_the_service_starts_in_pubsub_mode_without_a_kafka_client(monkeypatch):
    for name, value in {"BUS_DRIVER": "pubsub", "PUBSUB_PROJECT": "p", "STORAGE_BUCKET": "b", "STORAGE_PREFIX": "upstat/test",
                        "WORKER_ENABLED": "false", "PUBSUB_PUSH_AUDIENCE": AUDIENCE, "PUBSUB_PUSH_INVOKER_EMAIL": INVOKER,
                        "PUBSUB_EMULATOR_HOST": "localhost:1", "SCHEDULER_AUDIENCE": AUDIENCE, "SCHEDULER_INVOKER_EMAIL": INVOKER}.items():
        monkeypatch.setenv(name, value)
    monkeypatch.setenv("CONTRACT_DIR", str(CONTRACT_DIR))
    monkeypatch.delenv("KAFKA_BROKERS", raising=False)
    monkeypatch.setattr(main_module, "from_settings", lambda s: MemoryStore())

    def no_kafka(*args, **kwargs):
        raise AssertionError("a Kafka client was built")

    monkeypatch.setattr(main_module, "Consumer", no_kafka)
    monkeypatch.setattr(main_module, "Producer", no_kafka)
    monkeypatch.setattr(main_module, "Waker", no_kafka)
    get_settings.cache_clear()
    try:
        with TestClient(main_module.app) as client:
            assert client.get("/ready").status_code == 200
            assert client.post("/internal/pubsub").status_code == 401
            assert client.post("/internal/settle").status_code == 503  # still there, no auth configured here
    finally:
        get_settings.cache_clear()
