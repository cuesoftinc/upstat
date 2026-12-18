"""Persisted per-monitor anomaly models (system-design.md §6.6, S-15).

Artifacts live in the object store under ``<storage_prefix>/models/``
(GCS ``upstat/stg`` in cloud, S3 locally) as one blob per monitor, so a cold
start loads the trained model instead of retraining from up to 14 days of
ClickHouse history. Training happens only on a store miss, from the history
the caller already read. Every store failure degrades to "no model": the
detector then answers neutrally, exactly as it did when /tmp held nothing.

Trust assumption (S-15): the models prefix is writable only by analytics'
identity; the blobs are pickled Python objects and must never be written by
a less-trusted principal.
"""

import asyncio
import logging
import pickle
import re

from ml.anomaly_model import AnomalyDetectionModel
from ml.feature_transformer import FeatureTransformer
from storage import ObjectMissing

logger = logging.getLogger(__name__)

_MONITOR_ID_RE = re.compile(r"[A-Za-z0-9_-]+")
MIN_TRAINING_CHECKS = 20


def model_key(prefix: str, monitor_id: str) -> str:
    """Validate ``monitor_id`` and return its store key.

    Monitor IDs originate from user-controlled request values, so they are
    restricted to ``[A-Za-z0-9_-]``; the key is built only from the
    validated id, so it cannot escape the models prefix.
    """
    if not isinstance(monitor_id, str) or not _MONITOR_ID_RE.fullmatch(monitor_id):
        raise ValueError(f"Invalid monitor_id: {monitor_id!r}")
    return f"{prefix.rstrip('/')}/models/{monitor_id}.pkl"


async def load_model(store, prefix: str, monitor_id: str) -> tuple[object, object] | None:
    """(model, transformer) from the store, or None on any miss or failure."""
    try:
        key = model_key(prefix, monitor_id)
    except ValueError as e:
        logger.error(f"Refusing to build model key for monitor: {e}")
        return None
    try:
        data = await store.get(key)
    except ObjectMissing:
        return None
    except Exception as e:
        logger.warning(f"Model store read failed for {monitor_id}: {type(e).__name__}")
        return None
    try:
        artifacts = await asyncio.to_thread(pickle.loads, data)
    except Exception as e:
        logger.error(f"Failed to load model for {monitor_id}: {e}")
        return None
    if not isinstance(artifacts, tuple) or len(artifacts) != 2:
        logger.warning(f"Malformed model artifact for {monitor_id}; treating as a store miss")
        return None
    return artifacts


async def train_and_persist(store, prefix: str, monitor_id: str, checks: list[dict]) -> tuple[object, object] | None:
    """Train from ``checks`` (legacy check-dict shape), persist one blob, and
    return the in-memory artifacts (no reload needed by the caller).

    Returns None without persisting when there is too little data to train.
    Training is CPU work, so it runs off the event loop; persistence failures
    are logged and the trained artifacts are still returned for this pass.
    """
    try:
        key = model_key(prefix, monitor_id)
    except ValueError as e:
        logger.error(f"Refusing to build model key for monitor: {e}")
        return None
    if len(checks) < MIN_TRAINING_CHECKS:
        logger.warning(
            f"Insufficient historical data for {monitor_id}: "
            f"got {len(checks)} checks, need at least {MIN_TRAINING_CHECKS}"
        )
        return None

    def train() -> tuple[AnomalyDetectionModel, FeatureTransformer]:
        transformer = FeatureTransformer()
        transformer.fit(checks)
        model = AnomalyDetectionModel(contamination=0.1)
        model.train(transformer.transform(checks))
        return model, transformer

    try:
        artifacts = await asyncio.to_thread(train)
    except Exception as e:
        logger.error(f"Failed to train model for {monitor_id}: {e}")
        return None
    try:
        await store.put(key, pickle.dumps(artifacts), "application/octet-stream")
    except Exception as e:
        logger.warning(f"Model persist failed for {monitor_id}: {type(e).__name__}")
    else:
        logger.info(f"Trained and persisted model for {monitor_id}")
    return artifacts
