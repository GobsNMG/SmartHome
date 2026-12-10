"""Alert listing, acknowledgement, and resolution endpoints."""

from typing import Optional

from fastapi import APIRouter, Depends, HTTPException, Query, Request, status
from sqlalchemy.orm import Session

from app.core.security import get_current_user
from app.database.database import get_db
from app.database.models import User
from app.schemas.alert import (
    AlertActionResponse,
    AlertListResponse,
    AlertResponse,
    AlertSeverity,
)
from app.services.alert_service import AlertService
from app.websocket.manager import ConnectionManager

router = APIRouter(prefix="/api/alerts", tags=["Alerts"])


@router.get("", response_model=AlertListResponse)
def list_alerts(
    request: Request,
    severity: Optional[AlertSeverity] = Query(default=None),
    sensor_id: Optional[str] = Query(default=None),
    is_read: Optional[bool] = Query(default=None),
    is_resolved: Optional[bool] = Query(default=None),
    limit: int = Query(default=50, ge=1, le=500),
    offset: int = Query(default=0, ge=0),
    db: Session = Depends(get_db),
    _current_user: User = Depends(get_current_user),
) -> AlertListResponse:
    """List persisted alerts with optional filtering and summary counts."""
    alert_service: AlertService = request.app.state.alert_service
    items, total, active_count, unread_count = alert_service.list_alerts(
        db,
        severity=severity,
        sensor_id=sensor_id,
        is_read=is_read,
        is_resolved=is_resolved,
        limit=limit,
        offset=offset,
    )
    return AlertListResponse(
        alerts=[AlertResponse.model_validate(item) for item in items],
        total=total,
        active_count=active_count,
        unread_count=unread_count,
    )


@router.get("/active", response_model=AlertListResponse)
def list_active_alerts(
    request: Request,
    limit: int = Query(default=50, ge=1, le=500),
    offset: int = Query(default=0, ge=0),
    db: Session = Depends(get_db),
    _current_user: User = Depends(get_current_user),
) -> AlertListResponse:
    """List all currently unresolved alerts."""
    alert_service: AlertService = request.app.state.alert_service
    items, total, active_count, unread_count = alert_service.list_active_alerts(
        db, limit=limit, offset=offset
    )
    return AlertListResponse(
        alerts=[AlertResponse.model_validate(item) for item in items],
        total=total,
        active_count=active_count,
        unread_count=unread_count,
    )


@router.post("/{alert_id}/read", response_model=AlertActionResponse)
async def mark_alert_read(
    alert_id: str,
    request: Request,
    db: Session = Depends(get_db),
    _current_user: User = Depends(get_current_user),
) -> AlertActionResponse:
    """Acknowledge/mark an alert as read and notify WebSocket subscribers."""
    alert_service: AlertService = request.app.state.alert_service
    alert = alert_service.mark_read(db, alert_id)
    if alert is None:
        raise HTTPException(
            status_code=status.HTTP_404_NOT_FOUND,
            detail=f"Alert '{alert_id}' not found.",
        )
    db.commit()
    db.refresh(alert)

    serialized = AlertResponse.model_validate(alert)
    ws_manager: ConnectionManager = request.app.state.ws_manager
    await ws_manager.broadcast("alert_updated", serialized.model_dump(mode="json"))

    return AlertActionResponse(status="read", alert=serialized)


@router.post("/{alert_id}/resolve", response_model=AlertActionResponse)
async def resolve_alert(
    alert_id: str,
    request: Request,
    db: Session = Depends(get_db),
    current_user: User = Depends(get_current_user),
) -> AlertActionResponse:
    """Resolve an active alert and notify WebSocket subscribers."""
    alert_service: AlertService = request.app.state.alert_service
    alert = alert_service.resolve_alert(db, alert_id, resolved_by=current_user.username)
    if alert is None:
        raise HTTPException(
            status_code=status.HTTP_404_NOT_FOUND,
            detail=f"Alert '{alert_id}' not found.",
        )
    db.commit()
    db.refresh(alert)

    serialized = AlertResponse.model_validate(alert)
    ws_manager: ConnectionManager = request.app.state.ws_manager
    await ws_manager.broadcast("alert_updated", serialized.model_dump(mode="json"))

    return AlertActionResponse(status="resolved", alert=serialized)
