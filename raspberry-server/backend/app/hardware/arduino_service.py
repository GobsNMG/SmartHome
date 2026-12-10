"""Arduino serial communication abstraction and strict mock/real worker."""

import asyncio
from datetime import datetime, timezone
import json
import logging
from typing import Any, Optional

from sqlalchemy.orm import Session, sessionmaker

from app.core.config import Settings
from app.database.models import Device, utc_now
from app.hardware.mock_generator import MockDataGenerator
from app.schemas.alert import AlertResponse
from app.schemas.sensor import DEFAULT_SENSOR_UNITS, SensorReadingInput, SensorResponse
from app.services.alert_service import AlertService
from app.services.sensor_service import SensorService
from app.websocket.manager import ConnectionManager

logger = logging.getLogger(__name__)

_COMPACT_KEY_MAP: dict[str, tuple[str, str, str]] = {
    "temperature": ("temp-01", "temperature", "°C"),
    "temp": ("temp-01", "temperature", "°C"),
    "humidity": ("hum-01", "humidity", "%"),
    "hum": ("hum-01", "humidity", "%"),
    "gas_raw": ("gas-01", "gas", "raw"),
    "gas": ("gas-01", "gas", "raw"),
    "motion": ("motion-01", "motion", "detected"),
}


def parse_arduino_message(raw_line: str) -> tuple[str, list[SensorReadingInput]]:
    """Validate and normalize an incoming JSON line from Arduino into sensor readings.

    Supports flexible JSON formats since the final Arduino protocol is decoupled:
      1. {"device_id": "arduino-main", "readings": [{"sensor_id": ..., "sensor_type": ..., "value": ...}]}
      2. {"device_id": "arduino-main", "sensors": {"temp-01": {"type": "temperature", "value": 22.5}}}
      3. {"temperature": 22.5, "humidity": 48.0, "gas_raw": 120, "motion": 0}
    """
    cleaned = raw_line.strip()
    if not cleaned:
        raise ValueError("Empty Arduino message.")

    try:
        payload = json.loads(cleaned)
    except json.JSONDecodeError as exc:
        raise ValueError(f"Invalid JSON from Arduino: {exc}") from exc

    if not isinstance(payload, dict):
        raise ValueError("Arduino JSON payload must be a JSON object.")

    device_id = str(payload.get("device_id") or "arduino-main")
    readings: list[SensorReadingInput] = []

    if "readings" in payload:
        raw_readings = payload["readings"]
        if not isinstance(raw_readings, list) or not raw_readings:
            raise ValueError("'readings' must be a non-empty list.")
        for item in raw_readings:
            if not isinstance(item, dict):
                raise ValueError("Each reading entry must be an object.")
            sensor_type = item.get("sensor_type") or item.get("type")
            sensor_id = item.get("sensor_id") or item.get("id")
            if not sensor_id or not sensor_type:
                raise ValueError("Reading entry missing sensor_id or sensor_type.")
            value = item.get("value")
            if isinstance(value, bool):
                value = 1.0 if value else 0.0
            unit = item.get("unit") or DEFAULT_SENSOR_UNITS.get(str(sensor_type))
            readings.append(
                SensorReadingInput(
                    sensor_id=str(sensor_id),
                    sensor_type=sensor_type,
                    value=value,
                    unit=unit,
                    device_id=str(item.get("device_id") or device_id),
                    quality=str(item.get("quality") or "ok"),
                    raw_payload=cleaned,
                )
            )
    elif "sensors" in payload:
        sensors_map = payload["sensors"]
        if not isinstance(sensors_map, dict) or not sensors_map:
            raise ValueError("'sensors' must be a non-empty object.")
        for sensor_id, entry in sensors_map.items():
            if not isinstance(entry, dict):
                raise ValueError(f"Sensor entry '{sensor_id}' must be an object.")
            sensor_type = entry.get("sensor_type") or entry.get("type")
            value = entry.get("value")
            if isinstance(value, bool):
                value = 1.0 if value else 0.0
            unit = entry.get("unit") or DEFAULT_SENSOR_UNITS.get(str(sensor_type))
            readings.append(
                SensorReadingInput(
                    sensor_id=str(sensor_id),
                    sensor_type=sensor_type,
                    value=value,
                    unit=unit,
                    device_id=device_id,
                    quality=str(entry.get("quality") or "ok"),
                    raw_payload=cleaned,
                )
            )
    else:
        for key, (default_id, sensor_type, default_unit) in _COMPACT_KEY_MAP.items():
            if key in payload:
                value = payload[key]
                if isinstance(value, bool):
                    value = 1.0 if value else 0.0
                readings.append(
                    SensorReadingInput(
                        sensor_id=default_id,
                        sensor_type=sensor_type,
                        value=value,
                        unit=default_unit,
                        device_id=device_id,
                        raw_payload=cleaned,
                    )
                )

    if not readings:
        raise ValueError("No valid sensor readings found in Arduino payload.")

    return device_id, readings


class ArduinoService:
    """Manages sensor ingestion in strictly isolated MOCK or REAL PySerial mode."""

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
        self.mock_generator = (
            mock_generator
            if settings.HARDWARE_MODE == "mock"
            else None
        )
        if settings.HARDWARE_MODE == "mock" and self.mock_generator is None:
            self.mock_generator = MockDataGenerator(scenario=settings.MOCK_SCENARIO)

        self.device_id = "arduino-main"
        self.connected = False
        self.last_message_at: Optional[datetime] = None
        self.last_error: Optional[str] = None
        self.reconnect_attempts = 0
        self._running = False
        self._task: Optional[asyncio.Task] = None
        self._serial_conn: Any = None

    async def start(self) -> None:
        """Start the background acquisition loop for the configured hardware mode."""
        if self._running:
            return
        self._running = True
        if self.settings.HARDWARE_MODE == "mock":
            self._task = asyncio.create_task(self._run_mock_loop(), name="arduino-mock-loop")
        else:
            self._task = asyncio.create_task(self._run_real_loop(), name="arduino-real-loop")
        logger.info("ArduinoService started in '%s' mode.", self.settings.HARDWARE_MODE)

    async def stop(self) -> None:
        """Stop the background loop and close any open serial port."""
        self._running = False
        if self._task is not None:
            self._task.cancel()
            try:
                await self._task
            except asyncio.CancelledError:
                pass
            self._task = None
        await self._close_serial()
        logger.info("ArduinoService stopped.")

    async def _close_serial(self) -> None:
        if self._serial_conn is not None:
            conn = self._serial_conn
            self._serial_conn = None
            try:
                await asyncio.to_thread(conn.close)
            except Exception:
                pass

    def _update_device_status(
        self,
        db: Session,
        *,
        status: str,
        last_error: Optional[str] = None,
        last_seen: Optional[datetime] = None,
    ) -> tuple[Device, bool]:
        device = db.query(Device).filter(Device.id == self.device_id).first()
        if device is None:
            device = Device(
                id=self.device_id,
                name="Arduino Sensor Controller",
                device_type="arduino",
                status=status,
                mode=self.settings.HARDWARE_MODE,
                last_error=last_error,
                last_seen=last_seen,
            )
            db.add(device)
            db.flush()
            return device, True

        changed = device.status != status or device.last_error != last_error
        device.status = status
        device.mode = self.settings.HARDWARE_MODE
        device.last_error = last_error
        if last_seen is not None:
            device.last_seen = last_seen
        db.flush()
        return device, changed

    async def _ingest_and_broadcast(
        self,
        readings: list[SensorReadingInput],
        *,
        source_mode: str,
    ) -> None:
        now = utc_now()
        sensor_payloads: list[dict[str, Any]] = []
        alert_payloads: list[dict[str, Any]] = []
        device_event: Optional[dict[str, Any]] = None

        with self.session_factory() as db:
            device, dev_changed = self._update_device_status(
                db, status="online", last_error=None, last_seen=now
            )
            if dev_changed:
                device_event = {
                    "device_id": device.id,
                    "device_type": device.device_type,
                    "status": device.status,
                    "mode": device.mode,
                    "last_error": None,
                }

            for reading in readings:
                sensor, _, alerts = self.sensor_service.ingest_reading(
                    db,
                    reading,
                    source_mode=source_mode,
                    expected_mode=self.settings.HARDWARE_MODE,
                    settings=self.settings,
                )
                sensor_payloads.append(
                    SensorResponse.model_validate(sensor).model_dump(mode="json")
                )
                for alert in alerts:
                    alert_payloads.append(
                        AlertResponse.model_validate(alert).model_dump(mode="json")
                    )

            # In mock mode, if specific sensors were flagged disconnected, mark them offline
            if (
                source_mode == "mock"
                and self.mock_generator is not None
                and self.mock_generator.disconnected_sensors
            ):
                changed_sensors, offline_alerts = self.sensor_service.mark_sensors_offline(
                    db,
                    sensor_ids=list(self.mock_generator.disconnected_sensors),
                )
                for sensor in changed_sensors:
                    sensor_payloads.append(
                        SensorResponse.model_validate(sensor).model_dump(mode="json")
                    )
                for alert in offline_alerts:
                    alert_payloads.append(
                        AlertResponse.model_validate(alert).model_dump(mode="json")
                    )

            # Check stale sensors against configured timeout
            config_map = self.sensor_service.get_config_map(db, self.settings)
            stale_timeout = float(config_map["sensor_offline_timeout_seconds"])
            stale_sensors, stale_alerts = self.sensor_service.check_stale_sensors(
                db, stale_timeout
            )
            for sensor in stale_sensors:
                sensor_payloads.append(
                    SensorResponse.model_validate(sensor).model_dump(mode="json")
                )
            for alert in stale_alerts:
                alert_payloads.append(
                    AlertResponse.model_validate(alert).model_dump(mode="json")
                )

            db.commit()

        self.connected = True
        self.last_message_at = now
        self.last_error = None

        if device_event is not None:
            await self.ws_manager.broadcast("device_status_changed", device_event)
        for s_data in sensor_payloads:
            await self.ws_manager.broadcast("sensor_update", s_data)
        for a_data in alert_payloads:
            await self.ws_manager.broadcast("alert_created", a_data)

    async def handle_arduino_disconnect(self, reason: str) -> None:
        """Mark Arduino and its sensors offline and emit alert/WS updates."""
        self.connected = False
        self.last_error = reason
        sensor_payloads: list[dict[str, Any]] = []
        alert_payloads: list[dict[str, Any]] = []
        device_event: Optional[dict[str, Any]] = None

        with self.session_factory() as db:
            device, dev_changed = self._update_device_status(
                db, status="offline", last_error=reason
            )
            if dev_changed:
                device_event = {
                    "device_id": device.id,
                    "device_type": device.device_type,
                    "status": device.status,
                    "mode": device.mode,
                    "last_error": reason,
                }
            changed_sensors, offline_alerts = self.sensor_service.mark_sensors_offline(
                db, device_id=self.device_id, trigger_alerts=False
            )
            for sensor in changed_sensors:
                sensor_payloads.append(
                    SensorResponse.model_validate(sensor).model_dump(mode="json")
                )
            for alert in offline_alerts:
                alert_payloads.append(
                    AlertResponse.model_validate(alert).model_dump(mode="json")
                )

            disc_alert = self.alert_service.trigger_arduino_disconnected(
                db, self.device_id, reason
            )
            if disc_alert is not None:
                alert_payloads.append(
                    AlertResponse.model_validate(disc_alert).model_dump(mode="json")
                )
            db.commit()

        if device_event is not None:
            await self.ws_manager.broadcast("device_status_changed", device_event)
        for s_data in sensor_payloads:
            await self.ws_manager.broadcast("sensor_update", s_data)
        for a_data in alert_payloads:
            await self.ws_manager.broadcast("alert_created", a_data)

    async def process_single_mock_cycle(self) -> None:
        """Execute one mock simulation cycle (strictly rejected in real mode)."""
        if self.settings.HARDWARE_MODE != "mock" or self.mock_generator is None:
            raise RuntimeError("Mock cycle cannot run when HARDWARE_MODE is not 'mock'.")

        with self.session_factory() as db:
            config_map = self.sensor_service.get_config_map(db, self.settings)
        self.mock_generator.set_scenario(str(config_map["mock_scenario"]))

        batch = self.mock_generator.generate_batch()
        if batch is None:
            await self.handle_arduino_disconnect("Simulated hardware disconnection.")
            return

        await self._ingest_and_broadcast(batch, source_mode="mock")

    async def process_serial_line(self, raw_line: str) -> list[SensorReadingInput]:
        """Parse and ingest a single serial JSON line (strictly rejected in mock mode)."""
        if self.settings.HARDWARE_MODE != "real":
            raise RuntimeError("Real serial processing cannot run in 'mock' mode.")

        _, readings = parse_arduino_message(raw_line)
        await self._ingest_and_broadcast(readings, source_mode="real")
        return readings

    async def _run_mock_loop(self) -> None:
        while self._running:
            try:
                await self.process_single_mock_cycle()
            except asyncio.CancelledError:
                raise
            except Exception as exc:
                logger.exception("Error in mock acquisition loop: %s", exc)

            with self.session_factory() as db:
                config_map = self.sensor_service.get_config_map(db, self.settings)
            interval = float(config_map.get("mock_update_interval_seconds", 2.0))
            await asyncio.sleep(max(0.05, interval))

    async def _open_serial(self):
        import serial  # Imported only in real hardware mode

        return serial.Serial(
            port=self.settings.ARDUINO_SERIAL_PORT,
            baudrate=self.settings.ARDUINO_BAUD_RATE,
            timeout=self.settings.ARDUINO_SERIAL_TIMEOUT,
        )

    async def _run_real_loop(self) -> None:
        while self._running:
            if self._serial_conn is None:
                try:
                    self._serial_conn = await asyncio.to_thread(self._open_serial_sync)
                    self.reconnect_attempts = 0
                    self.last_message_at = utc_now()
                    logger.info(
                        "Connected to Arduino on %s @ %d baud.",
                        self.settings.ARDUINO_SERIAL_PORT,
                        self.settings.ARDUINO_BAUD_RATE,
                    )
                except asyncio.CancelledError:
                    raise
                except Exception as exc:
                    self.reconnect_attempts += 1
                    await self.handle_arduino_disconnect(
                        f"Serial open failed ({self.settings.ARDUINO_SERIAL_PORT}): {exc}"
                    )
                    await asyncio.sleep(self.settings.ARDUINO_RECONNECT_INTERVAL_SECONDS)
                    continue

            try:
                raw_bytes = await asyncio.to_thread(self._serial_conn.readline)
            except asyncio.CancelledError:
                raise
            except Exception as exc:
                await self._close_serial()
                await self.handle_arduino_disconnect(f"Serial read error: {exc}")
                await asyncio.sleep(self.settings.ARDUINO_RECONNECT_INTERVAL_SECONDS)
                continue

            if not raw_bytes:
                # Check communication timeout
                if self.last_message_at is not None:
                    elapsed = (
                        datetime.now(timezone.utc) - self.last_message_at
                    ).total_seconds()
                    if elapsed >= self.settings.ARDUINO_READ_TIMEOUT_SECONDS:
                        await self.handle_arduino_disconnect(
                            f"No data received within {self.settings.ARDUINO_READ_TIMEOUT_SECONDS}s."
                        )
                        await self._close_serial()
                        await asyncio.sleep(self.settings.ARDUINO_RECONNECT_INTERVAL_SECONDS)
                continue

            try:
                raw_line = raw_bytes.decode("utf-8", errors="replace").strip()
                if raw_line:
                    await self.process_serial_line(raw_line)
            except ValueError as exc:
                logger.warning("Invalid Arduino data ignored: %s", exc)
                self.last_error = str(exc)
            except Exception as exc:
                logger.exception("Unexpected error processing Arduino line: %s", exc)

    def _open_serial_sync(self):
        import serial

        return serial.Serial(
            port=self.settings.ARDUINO_SERIAL_PORT,
            baudrate=self.settings.ARDUINO_BAUD_RATE,
            timeout=self.settings.ARDUINO_SERIAL_TIMEOUT,
        )
