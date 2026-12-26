"""Typed environment config (CueLABS standard: fail fast on missing settings).

Variable names follow system-design.md §10.3. Nothing else in the service
reads os.environ.
"""

from functools import lru_cache
from typing import Literal

from pydantic import Field, field_validator, model_validator
from pydantic_settings import BaseSettings, SettingsConfigDict


class Settings(BaseSettings):
    model_config = SettingsConfigDict(env_file=".env", extra="ignore")

    port: int = 8082
    log_level: str = "INFO"

    # kafka: the shared Aiven/self-hosted lanes (compose, Helm, self-host). pubsub: Google Pub/Sub, hosted on GCP.
    bus_driver: Literal["kafka", "pubsub"] = "kafka"

    # Required when bus_driver is kafka; neither this block nor WAKE_COMMON_URL is read in pubsub mode.
    kafka_brokers: str = ""
    kafka_username: str = ""
    kafka_password: str = ""
    kafka_ssl_ca: str = ""
    kafka_group: str = "upstat-analytics"

    storage_driver: Literal["gcs", "s3"] = "gcs"
    storage_bucket: str = Field(min_length=1)
    storage_prefix: str = Field(min_length=1, description="e.g. upstat/stg")
    storage_endpoint: str = ""
    storage_access_key: str = ""
    storage_secret_key: str = ""
    storage_use_ssl: bool = True

    # Evaluator working state (§5.1): rebuildable, so losing it is survivable.
    redis_host: str = ""
    redis_port: int = 6379
    redis_username: str = ""
    redis_password: str = ""
    redis_tls: bool = False
    redis_db: int = 0
    redis_key_prefix: str = "upstat:"

    # api/query's internal surface: rule, SLO and insight history reads.
    query_url: str = ""
    internal_token: str = ""
    # POST /internal/settle on Cloud Run: a Google ID token for this audience
    # from one of these service accounts (comma separated), as api/query.
    internal_audience: str = ""
    internal_invokers: str = ""

    # api/common, woken after each result sent for it (scale to zero).
    wake_common_url: str = ""

    # Pub/Sub (bus_driver=pubsub). The project falls back to GOOGLE_CLOUD_PROJECT; the runtime service account is the identity.
    pubsub_project: str = ""
    pubsub_topic_requests: str = "upstat-requests"  # replaces the lane cuelabs.requests
    pubsub_topic_results: str = "upstat-results"  # replaces the lane cuelabs.results
    # POST /internal/pubsub: the OIDC audience (this service's URL) and the push service account's verified email.
    # Unset fails closed.
    pubsub_push_audience: str = ""
    pubsub_push_invoker_email: str = ""

    # Notifications (U-4, X-7: Brevo REST, no SMTP).
    brevo_api_key: str = ""
    brevo_from_email: str = ""
    brevo_from_name: str = "Upstat"
    web_url: str = "http://localhost:3000"
    # Cloud never delivers webhooks to private addresses; self-host may.
    allow_private_webhooks: bool = False

    # Insights narrative (X-4): Vertex AI via ADC in cloud; a BYO Groq or
    # Gemini key for self-host; none = a plain template.
    google_cloud_project: str = ""
    vertex_location: str = "us-central1"
    vertex_model: str = "gemini-2.5-flash"
    groq_api_key: str = ""
    gemini_api_key: str = ""

    # POST /internal/jobs/{name} (Cloud Scheduler OIDC, as api/common).
    scheduler_audience: str = ""
    scheduler_invoker_email: str = ""
    # Local runs tick the evaluator in process; Cloud Scheduler does in cloud.
    worker_enabled: bool = True

    contract_dir: str = "contract"

    @field_validator("redis_key_prefix")
    @classmethod
    def _prefix_ends_with_colon(cls, value: str) -> str:
        """A non-empty Valkey key prefix ends with a colon; an empty one stays empty."""
        return value if value == "" or value.endswith(":") else value + ":"

    @model_validator(mode="after")
    def _bus_settings_are_present(self) -> "Settings":
        if self.bus_driver == "kafka" and not self.kafka_brokers.strip():
            raise ValueError("KAFKA_BROKERS is required when BUS_DRIVER=kafka")
        if self.bus_driver == "pubsub" and not self.pubsub_project_id:
            raise ValueError("PUBSUB_PROJECT (or GOOGLE_CLOUD_PROJECT) is required when BUS_DRIVER=pubsub")
        return self

    @property
    def pubsub_project_id(self) -> str:
        return self.pubsub_project or self.google_cloud_project

    @property
    def internal_invoker_list(self) -> list[str]:
        return [i.strip() for i in self.internal_invokers.split(",") if i.strip()]

    @property
    def kafka_broker_list(self) -> list[str]:
        return [b.strip() for b in self.kafka_brokers.split(",") if b.strip()]


@lru_cache
def get_settings() -> Settings:
    return Settings()  # type: ignore[call-arg]  # values come from the environment
