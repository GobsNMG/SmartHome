"""Historical sensor readings endpoint."""

from datetime import datetime
from typing import Literal, Optional

from fastapi import APIRouter, Depends, HTTPException, Query, Request, status
from sqlalchemy.orm import Session

from app.core.security import get_current_user
from app.database.database import get_db
from app.database.models import User
from app.schemas.sensor import SensorHistoryResponse, SensorReadingResponse, SensorType
from app.services.history_service import HistoryService

router = APIRouter(prefix="/api/sensors", tags=["History"])


@router.get("/history", response_model=SensorHistoryResponse)
def get_sensor_history(
    request: Request,
    sensor_id: Optional[str] = Query(default=None, description="Filter by unique sensor ID"),
    sensor_type: Optional[SensorType] = Query(default=None, description="Filter by sensor type"),
    start_time: Optional[datetime] = Query(default=None, description="Inclusive UTC start timestamp"),
    end_time: Optional[datetime] = Query(default=None, description="Inclusive UTC end timestamp"),
    limit: int = Query(default=100, ge=1, le=1000),
    offset: int = Query(default=0, ge=0),
    order: Literal["asc", "desc"] = Query(default="desc"),
    db: Session = Depends(get_db),
    _current_user: User = Depends(get_current_user),
) -> SensorHistoryResponse:
    """Query historical sensor readings with optional filters and aggregate stats."""
    if start_time is not None and end_time is not None and start_time > end_time:
        raise HTTPException(
            status_code=422,
            detail="start_time must be less than or equal to end_time.",
        )

    history_service: HistoryService = request.app.state.history_service
    result = history_service.query_history(
        db,
        sensor_id=sensor_id,
        sensor_type=sensor_type,
        start_time=start_time,
        end_time=end_time,
        limit=limit,
        offset=offset,
        order=order,
    )
    return SensorHistoryResponse(
        items=[SensorReadingResponse.model_validate(item) for item in result["items"]],
        total=result["total"],
        limit=result["limit"],
        offset=result["offset"],
        stats=result["stats"],
    )
