"""Application configuration loaded from environment variables."""

from functools import lru_cache
import logging
import secrets
from typing import Literal, Optional

from pydantic import Field, field_validator
from pydantic_settings import BaseSettings, SettingsConfigDict

logger = logging.getLogger(__name__)

_EPHEMERAL_DEV_SECRET: Optional[str] = None
_DISALLOWED_SECRETS = {
    "",
    "change-me",
    "change-me-in-production",
    "secret",
    "default-secret",
}


class Settings(BaseSettings):
    """Typed backend configuration sourced from environment variables or .env."""

    model_config = SettingsConfigDict(
        env_file=".env",
        env_file_encoding="utf-8",
        extra="ignore",
        case_sensitive=False,
    )

    # Application
    APP_NAME: str = "Smart Home Backend"
    APP_VERSION: str = "1.0.0"
    ENVIRONMENT: Literal["development", "staging", "production", "test"] = "development"
    HOST: str = "0.0.0.0"
    PORT: int = Field(default=8000, ge=1, le=65535)
    LOG_LEVEL: str = "INFO"
    CORS_ORIGINS: str = "*"

    # Database
    DATABASE_URL: str = "sqlite:///./data/smarthome.db"

    # Security & Authentication
    JWT_SECRET_KEY: str = ""
    JWT_ALGORITHM: str = "HS256"
    ACCESS_TOKEN_EXPIRE_MINUTES: int = Field(default=60, ge=1, le=43200)
    ADMIN_USERNAME: Optional[str] = None
    ADMIN_PASSWORD: Optional[str] = None

    # Hardware Mode (strictly isolated: mock vs real)
    HARDWARE_MODE: Literal["mock", "real"] = "mock"
    ENABLE_BACKGROUND_WORKERS: bool = True

    # Arduino Serial Configuration (used only in REAL mode)
    ARDUINO_SERIAL_PORT: str = "/dev/ttyACM0"
    ARDUINO_BAUD_RATE: int = Field(default=115200, ge=1200, le=2000000)
    ARDUINO_SERIAL_TIMEOUT: float = Field(default=2.0, gt=0.1, le=60.0)
    ARDUINO_READ_TIMEOUT_SECONDS: float = Field(default=10.0, gt=0.5, le=300.0)
    ARDUINO_RECONNECT_INTERVAL_SECONDS: float = Field(default=5.0, gt=0.1, le=300.0)

    # Mock Mode Configuration (used only in MOCK mode)
    MOCK_UPDATE_INTERVAL_SECONDS: float = Field(default=2.0, gt=0.05, le=3600.0)
    MOCK_SCENARIO: Literal[
        "normal",
        "warning",
        "critical_gas",
        "motion",
        "disconnect",
        "camera_offline",
    ] = "normal"

    # Camera Backend Abstraction
    CAMERA_ENABLED: bool = True
    CAMERA_STREAM_URL: Optional[str] = None
    CAMERA_PROTOCOL: str = "unconfigured"
    CAMERA_CHECK_TIMEOUT_SECONDS: float = Field(default=3.0, gt=0.1, le=30.0)
    CAMERA_CHECK_INTERVAL_SECONDS: float = Field(default=15.0, gt=0.5, le=3600.0)
    CAMERA_MOCK_AVAILABLE: bool = True

    # Alert Engine & Retention
    ALERT_COOLDOWN_SECONDS: int = Field(default=60, ge=0, le=86400)
    SENSOR_OFFLINE_TIMEOUT_SECONDS: float = Field(default=30.0, gt=1.0, le=3600.0)
    DATA_RETENTION_DAYS: int = Field(default=30, ge=1, le=3650)

    # Default Sensor Thresholds
    TEMP_WARNING_LOW: float = 10.0
    TEMP_WARNING_HIGH: float = 30.0
    TEMP_CRITICAL_HIGH: float = 40.0
    HUMIDITY_WARNING_LOW: float = 20.0
    HUMIDITY_WARNING_HIGH: float = 75.0
    GAS_WARNING_THRESHOLD: float = Field(default=300.0, ge=0.0)
    GAS_CRITICAL_THRESHOLD: float = Field(default=600.0, ge=0.0)
    MOTION_ALERT_ENABLED: bool = True

    @field_validator("CAMERA_STREAM_URL", "ADMIN_USERNAME", "ADMIN_PASSWORD", mode="before")
    @classmethod
    def _empty_string_to_none(cls, value: Optional[str]) -> Optional[str]:
        if isinstance(value, str) and not value.strip():
            return None
        return value

    def cors_origins_list(self) -> list[str]:
        """Parse comma-separated CORS origins."""
        raw = self.CORS_ORIGINS.strip()
        if raw == "*":
            return ["*"]
        return [item.strip() for item in raw.split(",") if item.strip()]

    def resolve_jwt_secret(self) -> str:
        """Return configured JWT secret or an ephemeral dev/test secret.

        Raises ValueError in production if JWT_SECRET_KEY is missing or insecure.
        """
        global _EPHEMERAL_DEV_SECRET
        candidate = self.JWT_SECRET_KEY.strip()
        if candidate and candidate.lower() not in _DISALLOWED_SECRETS:
            return candidate

        if self.ENVIRONMENT == "production":
            raise ValueError(
                "JWT_SECRET_KEY must be set to a strong secret in production."
            )

        if _EPHEMERAL_DEV_SECRET is None:
            _EPHEMERAL_DEV_SECRET = secrets.token_hex(32)
            logger.warning(
                "JWT_SECRET_KEY is not set; generated an ephemeral secret for %s mode.",
                self.ENVIRONMENT,
            )
        return _EPHEMERAL_DEV_SECRET


@lru_cache(maxsize=1)
def get_settings() -> Settings:
    """Return cached application settings."""
    return Settings()
