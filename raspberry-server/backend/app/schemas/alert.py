"""Pydantic schemas for alerts and alert lifecycle actions."""

from datetime import datetime
from typing import Literal, Optional

from pydantic import BaseModel, ConfigDict

AlertSeverity = Literal["INFO", "WARNING", "CRITICAL", "SYSTEM"]


class AlertResponse(BaseModel):
    """Serialized alert returned by REST and WebSocket endpoints."""

    model_config = ConfigDict(from_attributes=True)

    id: str
    alert_key: str
    severity: AlertSeverity
    category: str
    title: str
    description: str
    sensor_id: Optional[str] = None
    timestamp: datetime
    is_read: bool
    read_at: Optional[datetime] = None
    is_resolved: bool
    resolved_at: Optional[datetime] = None
    resolved_by: Optional[str] = None


class AlertListResponse(BaseModel):
    """Paginated alert list response."""

    alerts: list[AlertResponse]
    total: int
    active_count: int
    unread_count: int


class AlertActionResponse(BaseModel):
    """Response returned after reading or resolving an alert."""

    status: str
    alert: AlertResponse
