import pytest
from aiokafka.errors import KafkaConnectionError

import startup
from startup import wait_for


@pytest.fixture
def clock(monkeypatch):
    """A fake clock that asyncio.sleep advances, so backoff costs no time."""
    now = [0.0]

    async def sleep(seconds):
        now[0] += seconds

    monkeypatch.setattr(startup.time, "monotonic", lambda: now[0])
    monkeypatch.setattr(startup.asyncio, "sleep", sleep)
    return now


class Away:
    """Fails with `error` until `fail_for` fake seconds have passed."""

    def __init__(self, clock, fail_for, error=None):
        self.clock, self.fail_for, self.calls = clock, fail_for, 0
        self.error = error or KafkaConnectionError("unable to connect")

    async def __call__(self):
        self.calls += 1
        if self.clock[0] < self.fail_for:
            raise self.error


async def test_a_dependency_that_answers_late_is_retried_until_it_does(clock):
    call = Away(clock, fail_for=50)
    await wait_for("kafka", call, deadline=startup.START_SECONDS)
    assert call.calls > 1


async def test_a_required_dependency_gives_up_at_the_deadline(clock):
    call = Away(clock, fail_for=10_000)
    with pytest.raises(KafkaConnectionError):
        await wait_for("kafka", call, deadline=startup.START_SECONDS)
    assert startup.START_SECONDS - startup.START_PAUSE_MAX <= clock[0] <= startup.START_SECONDS


async def test_an_optional_dependency_is_skipped_at_the_deadline(clock):
    call = Away(clock, fail_for=10_000, error=OSError("no route to host"))
    await wait_for("valkey", call, deadline=startup.START_SECONDS, required=False)
    assert call.calls > 1


async def test_an_error_that_is_not_unreachability_is_not_retried(clock):
    calls = []

    async def call():
        calls.append(1)
        raise ValueError("bad config")

    with pytest.raises(ValueError):
        await wait_for("kafka", call, deadline=startup.START_SECONDS)
    assert calls == [1]


async def test_dependencies_sharing_a_deadline_spend_one_window_between_them(clock):
    deadline = 20.0
    first = Away(clock, fail_for=10_000)
    with pytest.raises(KafkaConnectionError):
        await wait_for("producer", first, deadline)
    spent = clock[0]
    second = Away(clock, fail_for=10_000)
    with pytest.raises(KafkaConnectionError):
        await wait_for("consumer", second, deadline)
    assert clock[0] <= deadline
    assert clock[0] - spent < deadline
