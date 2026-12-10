"""Sensor state query endpoints."""

from fastapi import APIRouter, Depends, HTTPException, Request, status
from sqlalchemy.orm import Session

from app.core.security import get_current_user
from app.database.database import get_db
from app.database.models import User
from app.schemas.sensor import SensorDetailResponse, SensorListResponse, SensorResponse
from app.services.sensor_service import SensorService

router = APIRouter(prefix="/api/sensors", tags=["Sensors"])


@router.get("", response_model=SensorListResponse)
def list_sensors(
    request: Request,
    db: Session = Depends(get_db),
    _current_user: User = Depends(get_current_user),
) -> SensorListResponse:
    """Return all registered sensors and their latest readings."""
    sensor_service: SensorService = request.app.state.sensor_service
    sensors = sensor_service.get_all_sensors(db)
    serialized = [SensorResponse.model_validate(sensor) for sensor in sensors]
    return SensorListResponse(sensors=serialized, count=len(serialized))


@router.get("/{sensor_id}", response_model=SensorDetailResponse)
def get_sensor(
    sensor_id: str,
    request: Request,
    db: Session = Depends(get_db),
    _current_user: User = Depends(get_current_user),
) -> SensorDetailResponse:
    """Return detailed status and thresholds for a single sensor."""
    sensor_service: SensorService = request.app.state.sensor_service
    sensor = sensor_service.get_sensor(db, sensor_id)
    if sensor is None:
        raise HTTPException(
            status_code=status.HTTP_404_NOT_FOUND,
            detail=f"Sensor '{sensor_id}' not found.",
        )
    return SensorDetailResponse.model_validate(sensor)
