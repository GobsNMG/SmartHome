"""Pydantic schemas for auth, camera, configuration, health, and system status."""

from datetime import datetime
from typing import Any, Literal, Optional
from urllib.parse import urlparse

from pydantic import BaseModel, ConfigDict, Field, field_validator

MockScenario = Literal[
    "normal",
    "warning",
    "critical_gas",
    "motion",
    "disconnect",
    "camera_offline",
]


class ErrorDetail(BaseModel):
    """Standardized error payload body."""

    code: str
    message: str
    details: Optional[Any] = None


class ErrorResponse(BaseModel):
    """Consistent API error envelope."""

    error: ErrorDetail


class LoginRequest(BaseModel):
    """JSON login credentials."""

    username: str = Field(..., min_length=1, max_length=64)
    password: str = Field(..., min_length=1, max_length=128)


class TokenResponse(BaseModel):
    """JWT access token response."""

    access_token: str
    token_type: str = "bearer"
    expires_in_minutes: int
    username: str
    role: str


class UserResponse(BaseModel):
    """Authenticated user profile."""

    model_config = ConfigDict(from_attributes=True)

    id: int
    username: str
    role: str
    is_active: bool
    created_at: datetime
    last_login_at: Optional[datetime] = None


class ChangePasswordRequest(BaseModel):
    """Password rotation request for an authenticated user."""

    current_password: str = Field(..., min_length=1, max_length=128)
    new_password: str = Field(..., min_length=8, max_length=128)


class CameraStatusResponse(BaseModel):
    """Backend camera availability and stream metadata."""

    device_id: str
    status: str
    available: bool
    enabled: bool
    mode: str
    stream_url: Optional[str] = None
    protocol: str
    metadata: dict[str, Any] = Field(default_factory=dict)
    last_checked_at: Optional[datetime] = None
    last_error: Optional[str] = None


class DeviceStatusResponse(BaseModel):
    """Status summary for a registered device."""

    model_config = ConfigDict(from_attributes=True)

    id: str
    name: str
    device_type: str
    status: str
    mode: str
    last_seen: Optional[datetime] = None
    last_error: Optional[str] = None
    updated_at: datetime


class HealthResponse(BaseModel):
    """Public health check response."""

    status: str
    service: str
    version: str
    environment: str
    hardware_mode: str
    database_ok: bool
    timestamp: datetime


class SystemStatusResponse(BaseModel):
    """Protected operational status overview for mobile clients."""

    status: str
    app_name: str
    version: str
    hardware_mode: str
    mock_scenario: Optional[str] = None
    uptime_seconds: float
    sensors_total: int
    sensors_online: int
    active_alerts: int
    unread_alerts: int
    websocket_connections: int
    arduino_connected: bool
    camera_available: bool
    devices: list[DeviceStatusResponse]
    timestamp: datetime


class ConfigResponse(BaseModel):
    """Active persisted runtime configuration."""

    hardware_mode: str
    mock_scenario: MockScenario
    mock_update_interval_seconds: float
    alert_cooldown_seconds: int
    sensor_offline_timeout_seconds: float
    data_retention_days: int
    temp_warning_low: float
    temp_warning_high: float
    temp_critical_high: float
    humidity_warning_low: float
    humidity_warning_high: float
    gas_warning_threshold: float
    gas_critical_threshold: float
    motion_alert_enabled: bool
    camera_enabled: bool
    camera_stream_url: Optional[str] = None
    camera_protocol: str
    camera_mock_available: bool


class ConfigUpdateRequest(BaseModel):
    """Validated partial update for runtime configuration."""

    mock_scenario: Optional[MockScenario] = None
    mock_update_interval_seconds: Optional[float] = Field(default=None, gt=0.05, le=3600.0)
    alert_cooldown_seconds: Optional[int] = Field(default=None, ge=0, le=86400)
    sensor_offline_timeout_seconds: Optional[float] = Field(default=None, gt=1.0, le=3600.0)
    data_retention_days: Optional[int] = Field(default=None, ge=1, le=3650)
    temp_warning_low: Optional[float] = Field(default=None, ge=-50.0, le=100.0)
    temp_warning_high: Optional[float] = Field(default=None, ge=-50.0, le=150.0)
    temp_critical_high: Optional[float] = Field(default=None, ge=-50.0, le=200.0)
    humidity_warning_low: Optional[float] = Field(default=None, ge=0.0, le=100.0)
    humidity_warning_high: Optional[float] = Field(default=None, ge=0.0, le=100.0)
    gas_warning_threshold: Optional[float] = Field(default=None, ge=0.0, le=100000.0)
    gas_critical_threshold: Optional[float] = Field(default=None, ge=0.0, le=100000.0)
    motion_alert_enabled: Optional[bool] = None
    camera_enabled: Optional[bool] = None
    camera_stream_url: Optional[str] = Field(default=None, max_length=512)
    camera_protocol: Optional[str] = Field(default=None, min_length=1, max_length=32)
    camera_mock_available: Optional[bool] = None

    @field_validator("camera_stream_url")
    @classmethod
    def _validate_stream_url(cls, value: Optional[str]) -> Optional[str]:
        if value is None:
            return None
        cleaned = value.strip()
        if not cleaned:
            return ""
        parsed = urlparse(cleaned)
        if parsed.scheme.lower() not in {"rtsp", "rtsps", "http", "https", "tcp"} or not parsed.netloc:
            raise ValueError(
                "camera_stream_url must use rtsp, rtsps, http, https, or tcp scheme with a host."
            )
        return cleaned
