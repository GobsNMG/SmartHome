"""Health, system status, and persisted configuration endpoints."""

from datetime import datetime, timezone
import json

from fastapi import APIRouter, Depends, HTTPException, Request, status
from sqlalchemy import text
from sqlalchemy.orm import Session

from app.core.config import Settings
from app.core.security import get_app_settings, get_current_user, require_admin
from app.database.database import get_db
from app.database.models import Alert, Configuration, Device, Sensor, SystemEvent, User
from app.hardware.arduino_service import ArduinoService
from app.hardware.camera_service import CameraService
from app.schemas.system import (
    ConfigResponse,
    ConfigUpdateRequest,
    DeviceStatusResponse,
    HealthResponse,
    SystemStatusResponse,
)
from app.services.sensor_service import SensorService
from app.websocket.manager import ConnectionManager

router = APIRouter(prefix="/api", tags=["System"])


@router.get("/health", response_model=HealthResponse)
def health_check(
    db: Session = Depends(get_db),
    settings: Settings = Depends(get_app_settings),
) -> HealthResponse:
    """Public liveness/readiness endpoint verifying database connectivity."""
    db_ok = True
    try:
        db.execute(text("SELECT 1"))
    except Exception:
        db_ok = False

    return HealthResponse(
        status="ok" if db_ok else "degraded",
        service=settings.APP_NAME,
        version=settings.APP_VERSION,
        environment=settings.ENVIRONMENT,
        hardware_mode=settings.HARDWARE_MODE,
        database_ok=db_ok,
        timestamp=datetime.now(timezone.utc),
    )


@router.get("/system/status", response_model=SystemStatusResponse)
def system_status(
    request: Request,
    db: Session = Depends(get_db),
    settings: Settings = Depends(get_app_settings),
    _current_user: User = Depends(get_current_user),
) -> SystemStatusResponse:
    """Return aggregated hardware, sensor, alert, and WebSocket status."""
    sensor_service: SensorService = request.app.state.sensor_service
    ws_manager: ConnectionManager = request.app.state.ws_manager
    arduino_service: ArduinoService = request.app.state.arduino_service
    camera_service: CameraService = request.app.state.camera_service

    started_at: datetime = request.app.state.started_at
    uptime = max(0.0, (datetime.now(timezone.utc) - started_at).total_seconds())

    sensors = db.query(Sensor).all()
    sensors_online = sum(1 for s in sensors if s.status == "online")
    active_alerts = db.query(Alert).filter(Alert.is_resolved.is_(False)).count()
    unread_alerts = db.query(Alert).filter(Alert.is_read.is_(False)).count()
    devices = db.query(Device).order_by(Device.id.asc()).all()
    config_map = sensor_service.get_config_map(db, settings)
    camera_snapshot = camera_service.get_cached_status()

    return SystemStatusResponse(
        status="ok",
        app_name=settings.APP_NAME,
        version=settings.APP_VERSION,
        hardware_mode=settings.HARDWARE_MODE,
        mock_scenario=(
            str(config_map["mock_scenario"])
            if settings.HARDWARE_MODE == "mock"
            else None
        ),
        uptime_seconds=round(uptime, 2),
        sensors_total=len(sensors),
        sensors_online=sensors_online,
        active_alerts=active_alerts,
        unread_alerts=unread_alerts,
        websocket_connections=ws_manager.active_count,
        arduino_connected=arduino_service.connected,
        camera_available=camera_snapshot.available,
        devices=[DeviceStatusResponse.model_validate(d) for d in devices],
        timestamp=datetime.now(timezone.utc),
    )


@router.get("/config", response_model=ConfigResponse)
def get_config(
    request: Request,
    db: Session = Depends(get_db),
    settings: Settings = Depends(get_app_settings),
    _current_user: User = Depends(get_current_user),
) -> ConfigResponse:
    """Return current persisted runtime configuration."""
    sensor_service: SensorService = request.app.state.sensor_service
    config_map = sensor_service.get_config_map(db, settings)
    return ConfigResponse(**config_map)


@router.put("/config", response_model=ConfigResponse)
async def update_config(
    payload: ConfigUpdateRequest,
    request: Request,
    db: Session = Depends(get_db),
    settings: Settings = Depends(get_app_settings),
    current_user: User = Depends(require_admin),
) -> ConfigResponse:
    """Validate and persist configuration updates (admin only)."""
    sensor_service: SensorService = request.app.state.sensor_service
    current_map = sensor_service.get_config_map(db, settings)
    updates = payload.model_dump(exclude_unset=True)

    merged = {**current_map, **updates}
    if merged["temp_warning_low"] >= merged["temp_warning_high"]:
        raise HTTPException(
            status_code=422,
            detail="temp_warning_low must be less than temp_warning_high.",
        )
    if merged["temp_warning_high"] >= merged["temp_critical_high"]:
        raise HTTPException(
            status_code=422,
            detail="temp_warning_high must be less than temp_critical_high.",
        )
    if merged["humidity_warning_low"] >= merged["humidity_warning_high"]:
        raise HTTPException(
            status_code=422,
            detail="humidity_warning_low must be less than humidity_warning_high.",
        )
    if merged["gas_warning_threshold"] >= merged["gas_critical_threshold"]:
        raise HTTPException(
            status_code=422,
            detail="gas_warning_threshold must be less than gas_critical_threshold.",
        )

    for key, value in updates.items():
        if key == "camera_stream_url" and value == "":
            value = None
            merged[key] = None
        row = db.query(Configuration).filter(Configuration.key == key).first()
        if row is None:
            row = Configuration(
                key=key,
                value=json.dumps(value),
                category="runtime",
                updated_by=current_user.username,
            )
            db.add(row)
        else:
            row.value = json.dumps(value)
            row.updated_by = current_user.username

    sensor_service.sync_thresholds_from_config(db, merged)
    db.add(
        SystemEvent(
            event_type="config_updated",
            severity="INFO",
            message=f"Configuration updated by '{current_user.username}'.",
            details=json.dumps(sorted(updates.keys())),
            actor=current_user.username,
        )
    )
    db.commit()

    # Propagate runtime updates to hardware services
    arduino_service: ArduinoService = request.app.state.arduino_service
    if (
        settings.HARDWARE_MODE == "mock"
        and arduino_service.mock_generator is not None
        and "mock_scenario" in updates
    ):
        arduino_service.mock_generator.set_scenario(str(merged["mock_scenario"]))

    camera_service: CameraService = request.app.state.camera_service
    if any(
        k in updates
        for k in (
            "camera_enabled",
            "camera_stream_url",
            "camera_protocol",
            "camera_mock_available",
            "mock_scenario",
        )
    ):
        await camera_service.check_now()

    ws_manager: ConnectionManager = request.app.state.ws_manager
    await ws_manager.broadcast(
        "system_status_changed",
        {
            "event": "config_updated",
            "updated_keys": sorted(updates.keys()),
            "updated_by": current_user.username,
            "hardware_mode": settings.HARDWARE_MODE,
        },
    )

    return ConfigResponse(**merged)
