"""Pydantic schemas for sensors, sensor readings, and history queries."""

from datetime import datetime
import math
from typing import Any, Literal, Optional

from pydantic import BaseModel, ConfigDict, Field, field_validator, model_validator

SensorType = Literal["temperature", "humidity", "gas", "motion"]
SensorStatus = Literal["online", "offline", "error", "unknown"]

DEFAULT_SENSOR_UNITS: dict[str, str] = {
    "temperature": "°C",
    "humidity": "%",
    "gas": "raw",
    "motion": "detected",
}


class SensorThresholds(BaseModel):
    """Configurable threshold boundaries for a sensor."""

    warning_min: Optional[float] = None
    warning_max: Optional[float] = None
    critical_min: Optional[float] = None
    critical_max: Optional[float] = None
    alerts_enabled: bool = True


class SensorResponse(BaseModel):
    """Public representation of a sensor and its current state."""

    model_config = ConfigDict(from_attributes=True)

    id: str
    name: str
    sensor_type: SensorType
    device_id: Optional[str] = None
    unit: str
    current_value: Optional[float] = None
    status: SensorStatus
    warning_min: Optional[float] = None
    warning_max: Optional[float] = None
    critical_min: Optional[float] = None
    critical_max: Optional[float] = None
    alerts_enabled: bool
    last_updated: Optional[datetime] = None


class SensorDetailResponse(SensorResponse):
    """Detailed representation of a single sensor including metadata."""

    raw_payload: Optional[str] = None
    created_at: datetime
    updated_at: datetime


class SensorListResponse(BaseModel):
    """Collection of sensors."""

    sensors: list[SensorResponse]
    count: int


class SensorReadingInput(BaseModel):
    """Validated incoming sensor reading from mock or real Arduino hardware."""

    sensor_id: str = Field(..., min_length=1, max_length=64)
    sensor_type: SensorType
    value: float
    unit: Optional[str] = Field(default=None, max_length=32)
    device_id: str = Field(default="arduino-main", min_length=1, max_length=64)
    quality: str = Field(default="ok", max_length=16)
    raw_payload: Optional[str] = None
    recorded_at: Optional[datetime] = None

    @field_validator("value")
    @classmethod
    def _validate_finite_value(cls, value: float) -> float:
        if math.isnan(value) or math.isinf(value):
            raise ValueError("Sensor reading value must be a finite number.")
        return float(value)

    @model_validator(mode="after")
    def _validate_domain_rules(self) -> "SensorReadingInput":
        if self.unit is None:
            self.unit = DEFAULT_SENSOR_UNITS[self.sensor_type]

        if self.sensor_type == "humidity" and not (0.0 <= self.value <= 100.0):
            raise ValueError("Humidity reading must be between 0 and 100%.")

        if self.sensor_type == "gas":
            if self.value < 0.0:
                raise ValueError("Gas raw reading cannot be negative.")
            if self.unit.strip().lower() == "ppm":
                raise ValueError(
                    "Calibrated ppm measurements are not supported without calibration; use raw units."
                )

        if self.sensor_type == "motion" and self.value not in (0.0, 1.0):
            raise ValueError("Motion reading must be 0 or 1.")

        return self


class SensorReadingResponse(BaseModel):
    """Historical sensor reading record."""

    model_config = ConfigDict(from_attributes=True)

    id: int
    sensor_id: str
    sensor_type: SensorType
    value: float
    unit: str
    source_mode: str
    quality: str
    recorded_at: datetime


class SensorHistoryStats(BaseModel):
    """Aggregate statistics for a sensor history query."""

    count: int
    min_value: Optional[float] = None
    max_value: Optional[float] = None
    avg_value: Optional[float] = None


class SensorHistoryResponse(BaseModel):
    """Paginated historical sensor readings with aggregate statistics."""

    items: list[SensorReadingResponse]
    total: int
    limit: int
    offset: int
    stats: SensorHistoryStats


class ArduinoReadingPayload(BaseModel):
    """Schema helper for structured Arduino JSON batch payloads."""

    device_id: str = Field(default="arduino-main", min_length=1, max_length=64)
    readings: list[dict[str, Any]]
