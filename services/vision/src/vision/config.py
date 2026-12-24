"""Typed environment configuration for the vision service."""

from enum import StrEnum

from pydantic import Field, HttpUrl, field_validator
from pydantic_settings import BaseSettings, SettingsConfigDict


class Environment(StrEnum):
    """Runtime operational mode matching shared/env."""

    DEVELOPMENT = "development"
    PRODUCTION = "production"
    TEST = "test"


class Settings(BaseSettings):
    """Validated runtime configuration loaded from environment variables."""

    model_config = SettingsConfigDict(
        frozen=True,
        allow_inf_nan=False,
        str_strip_whitespace=True,
        env_ignore_empty=True,
    )

    # Runtime & messaging
    env: Environment = Environment.DEVELOPMENT
    nats_url: str = Field(default="nats://localhost:4222", min_length=1)

    # Catalog HTTP API
    catalog_url: HttpUrl = Field(default=HttpUrl("http://localhost:8080"))
    catalog_timeout_seconds: float = Field(default=10.0, gt=0)

    # Valkey image result cache
    valkey_addr: str = Field(default="localhost:6379", min_length=1)
    cache_ttl_seconds: int = Field(default=86_400, gt=0)

    # 2-stage vision models & thresholds
    detector_model: str = Field(default="ustc-community/dfine-nano-coco", min_length=1)
    classifier_model: str = Field(default="hieradet_d_small_dino-v2-inat21", min_length=1)
    detector_confidence: float = Field(default=0.40, gt=0.0, le=1.0)
    classifier_confidence: float = Field(default=0.65, gt=0.0, le=1.0)

    # Image fetching & pre-filtering limits
    min_image_dim: int = Field(default=100, gt=0)
    max_image_bytes: int = Field(default=10 * 1024 * 1024, gt=0)
    http_timeout_seconds: float = Field(default=15.0, gt=0)
    max_concurrent_downloads: int = Field(default=8, gt=0)

    @field_validator("env", mode="before")
    @classmethod
    def _normalize_env(cls, value: object) -> object:
        """Normalize ENV strings to lowercase and treat blank strings as development."""
        if isinstance(value, str):
            return value.strip().lower() or Environment.DEVELOPMENT
        return value
