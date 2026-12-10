import pytest

from app.config import Settings


@pytest.fixture(autouse=True)
def required_settings(monkeypatch):
    monkeypatch.setenv("KAFKA_BROKERS", "localhost:9092")
    monkeypatch.setenv("STORAGE_BUCKET", "b")
    monkeypatch.setenv("STORAGE_PREFIX", "upstat/test")
    monkeypatch.delenv("REDIS_KEY_PREFIX", raising=False)


@pytest.mark.parametrize(
    "given, expected",
    [("stg", "stg:"), ("stg:", "stg:"), ("a:b", "a:b:"), ("", "")],
)
def test_key_prefix_ends_with_a_colon_unless_empty(monkeypatch, given, expected):
    monkeypatch.setenv("REDIS_KEY_PREFIX", given)
    assert Settings(_env_file=None).redis_key_prefix == expected


def test_default_key_prefix_is_unchanged():
    assert Settings(_env_file=None).redis_key_prefix == "upstat:"
