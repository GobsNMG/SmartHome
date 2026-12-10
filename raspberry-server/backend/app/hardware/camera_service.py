"""Camera backend availability and stream metadata service (no UI, no fake video)."""

import asyncio
from datetime import datetime
import json
import logging
from typing import Optional
from urllib.parse import urlparse

from sqlalchemy.orm import Session, sessionmaker

from app.core.config import Settings
from app.database.models import Device, utc_now
from app.hardware.mock_generator import MockDataGenerator
from app.schemas.alert import AlertResponse
from app.schemas.system import CameraStatusResponse
from app.services.alert_service import AlertService
from app.services.sensor_service import SensorService
from app.websocket.manager import ConnectionManager

logger = logging.getLogger(__name__)

_DEFAULT_PORTS: dict[str, int] = {
    "rtsp": 554,
    "rtsps": 322,
    "http": 80,
    "https": 443,
}


class CameraService:
    """Backend-only camera status, reachability check, and metadata abstraction."""

    def __init__(
        self,
        settings: Settings,
        session_factory: sessionmaker[Session],
        ws_manager: ConnectionManager,
        sensor_service: SensorService,
        alert_service: AlertService,
        mock_generator: Optional[MockDataGenerator] = None,
    ) -> None:
        self.settings = settings
        self.session_factory = session_factory
        self.ws_manager = ws_manager
        self.sensor_service = sensor_service
        self.alert_service = alert_service
        self.mock_generator = mock_generator
        self.device_id = "camera-main"
        self._running = False
        self._task: Optional[asyncio.Task] = None
        self._last_status = CameraStatusResponse(
            device_id=self.device_id,
            status="unknown",
            available=False,
            enabled=settings.CAMERA_ENABLED,
            mode=settings.HARDWARE_MODE,
            stream_url=settings.CAMERA_STREAM_URL,
            protocol=settings.CAMERA_PROTOCOL,
            metadata={},
            last_checked_at=None,
            last_error=None,
        )

    async def start(self) -> None:
        """Start periodic camera availability checks."""
        if self._running:
            return
        self._running = True
        await self.check_now()
        self._task = asyncio.create_task(self._run_loop(), name="camera-check-loop")

    async def stop(self) -> None:
        """Stop periodic camera availability checks."""
        self._running = False
        if self._task is not None:
            self._task.cancel()
            try:
                await self._task
            except asyncio.CancelledError:
                pass
            self._task = None

    async def _run_loop(self) -> None:
        while self._running:
            await asyncio.sleep(self.settings.CAMERA_CHECK_INTERVAL_SECONDS)
            try:
                await self.check_now()
            except asyncio.CancelledError:
                raise
            except Exception as exc:
                logger.exception("Camera availability check failed: %s", exc)

    async def _probe_stream_endpoint(self, stream_url: str) -> tuple[bool, Optional[str]]:
        """Attempt a lightweight TCP reachability probe for a configured camera URL."""
        parsed = urlparse(stream_url)
        host = parsed.hostname
        if not host:
            return False, "Invalid camera stream URL: missing hostname."
        port = parsed.port or _DEFAULT_PORTS.get(parsed.scheme.lower())
        if port is None:
            return False, "Invalid camera stream URL: missing port."

        try:
            _, writer = await asyncio.wait_for(
                asyncio.open_connection(host, port),
                timeout=self.settings.CAMERA_CHECK_TIMEOUT_SECONDS,
            )
            writer.close()
            try:
                await writer.wait_closed()
            except Exception:
                pass
            return True, None
        except asyncio.TimeoutError:
            return False, f"Connection to {host}:{port} timed out."
        except OSError as exc:
            return False, f"Unable to reach {host}:{port}: {exc}"

    async def check_now(self) -> CameraStatusResponse:
        """Evaluate camera availability, persist device state, and emit alerts/WS events."""
        with self.session_factory() as db:
            config_map = self.sensor_service.get_config_map(db, self.settings)

        enabled = bool(config_map.get("camera_enabled", self.settings.CAMERA_ENABLED))
        stream_url = config_map.get("camera_stream_url") or None
        protocol = str(config_map.get("camera_protocol") or self.settings.CAMERA_PROTOCOL)
        mock_avail = bool(config_map.get("camera_mock_available", True))
        mock_scenario = str(config_map.get("mock_scenario", self.settings.MOCK_SCENARIO))

        available = False
        status = "disabled"
        last_error: Optional[str] = None

        if not enabled:
            status = "disabled"
            available = False
        elif self.settings.HARDWARE_MODE == "mock":
            if self.mock_generator is not None:
                self.mock_generator.set_scenario(mock_scenario)
                available = self.mock_generator.is_camera_available(mock_avail)
            else:
                available = mock_avail and mock_scenario != "camera_offline"
            if available:
                status = "available"
            else:
                status = "unavailable"
                last_error = "Camera simulated as unavailable."
        else:
            if not stream_url:
                status = "unconfigured"
                available = False
                last_error = "Camera stream URL is not configured."
            else:
                reachable, err = await self._probe_stream_endpoint(stream_url)
                available = reachable
                status = "available" if reachable else "unavailable"
                last_error = err

        now = utc_now()
        metadata = {
            "hardware_mode": self.settings.HARDWARE_MODE,
            "stream_configured": bool(stream_url),
            "note": "Video streaming protocol and model integration pending hardware specification.",
        }

        alert_payload = None
        device_event = None

        with self.session_factory() as db:
            device = db.query(Device).filter(Device.id == self.device_id).first()
            if device is None:
                device = Device(
                    id=self.device_id,
                    name="Primary Security Camera",
                    device_type="camera",
                    status=status,
                    mode=self.settings.HARDWARE_MODE,
                )
                db.add(device)
                db.flush()

            prev_status = device.status
            device.status = status
            device.mode = self.settings.HARDWARE_MODE
            device.last_error = last_error
            device.connection_info = json.dumps(
                {
                    "stream_url": stream_url,
                    "protocol": protocol,
                    "enabled": enabled,
                }
            )
            if available:
                device.last_seen = now

            if prev_status != status:
                device_event = {
                    "device_id": device.id,
                    "device_type": device.device_type,
                    "status": status,
                    "mode": self.settings.HARDWARE_MODE,
                    "last_error": last_error,
                }

            if enabled and not available:
                alert = self.alert_service.trigger_camera_unavailable(
                    db,
                    self.device_id,
                    last_error or "Camera check failed.",
                )
                if alert is not None:
                    alert_payload = AlertResponse.model_validate(alert).model_dump(
                        mode="json"
                    )

            db.commit()

        snapshot = CameraStatusResponse(
            device_id=self.device_id,
            status=status,
            available=available,
            enabled=enabled,
            mode=self.settings.HARDWARE_MODE,
            stream_url=stream_url,
            protocol=protocol,
            metadata=metadata,
            last_checked_at=now,
            last_error=last_error,
        )
        self._last_status = snapshot

        if device_event is not None:
            await self.ws_manager.broadcast("device_status_changed", device_event)
        if alert_payload is not None:
            await self.ws_manager.broadcast("alert_created", alert_payload)

        return snapshot

    def get_cached_status(self) -> CameraStatusResponse:
        """Return the latest evaluated camera status snapshot."""
        return self._last_status
