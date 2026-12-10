"""Camera status and metadata endpoint."""

from fastapi import APIRouter, Depends, Request

from app.core.security import get_current_user
from app.database.models import User
from app.hardware.camera_service import CameraService
from app.schemas.system import CameraStatusResponse

router = APIRouter(prefix="/api/camera", tags=["Camera"])


@router.get("/status", response_model=CameraStatusResponse)
async def get_camera_status(
    request: Request,
    _current_user: User = Depends(get_current_user),
) -> CameraStatusResponse:
    """Perform an availability check and return backend camera status/metadata."""
    camera_service: CameraService = request.app.state.camera_service
    return await camera_service.check_now()
