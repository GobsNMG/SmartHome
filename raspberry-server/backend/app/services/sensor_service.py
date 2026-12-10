"""Sensor registration, reading ingestion, threshold syncing, and bootstrap logic."""

from datetime import timedelta
import json
import logging
from typing import Any, Optional

from sqlalchemy.orm import Session

from app.core.config import Settings
from app.core.security import hash_password
from app.database.models import Configuration, Device, Sensor, SensorReading, User, utc_now
from app.schemas.sensor import DEFAULT_SENSOR_UNITS, SensorReadingInput
from app.services.alert_service import AlertService

logger = logging.getLogger(__name__)


DEFAULT_SENSORS: list[dict[str, Any]] = [
    {
        "id": "temp-01",
        "name": "Living Room Temperature",
        "sensor_type": "temperature",
        "device_id": "arduino-main",
        "unit": "°C",
    },
    {
        "id": "hum-01",
        "name": "Living Room Humidity",
        "sensor_type": "humidity",
        "device_id": "arduino-main",
        "unit": "%",
    },
    {
        "id": "gas-01",
        "name": "Gas Sensor (Raw)",
        "sensor_type": "gas",
        "device_id": "arduino-main",
        "unit": "raw",
    },
    {
        "id": "motion-01",
        "name": "Main Hallway Motion",
        "sensor_type": "motion",
        "device_id": "arduino-main",
        "unit": "detected",
    },
]


def settings_to_config_defaults(settings: Settings) -> list[tuple[str, Any, str, str]]:
    """Build initial configuration entries derived from environment settings."""
    return [
        ("mock_scenario", settings.MOCK_SCENARIO, "mock", "Active mock simulation scenario"),
        (
            "mock_update_interval_seconds",
            settings.MOCK_UPDATE_INTERVAL_SECONDS,
            "mock",
            "Interval between mock reading batches in seconds",
        ),
        (
            "alert_cooldown_seconds",
            settings.ALERT_COOLDOWN_SECONDS,
            "alerts",
            "Minimum seconds before re-triggering the same alert key",
        ),
        (
            "sensor_offline_timeout_seconds",
            settings.SENSOR_OFFLINE_TIMEOUT_SECONDS,
            "sensors",
            "Seconds without updates before a sensor is marked offline",
        ),
        (
            "data_retention_days",
            settings.DATA_RETENTION_DAYS,
            "history",
            "Number of days to retain historical readings",
        ),
        ("temp_warning_low", settings.TEMP_WARNING_LOW, "thresholds", "Low temperature warning (°C)"),
        ("temp_warning_high", settings.TEMP_WARNING_HIGH, "thresholds", "High temperature warning (°C)"),
        ("temp_critical_high", settings.TEMP_CRITICAL_HIGH, "thresholds", "Critical high temperature (°C)"),
        ("humidity_warning_low", settings.HUMIDITY_WARNING_LOW, "thresholds", "Low humidity warning (%)"),
        ("humidity_warning_high", settings.HUMIDITY_WARNING_HIGH, "thresholds", "High humidity warning (%)"),
        ("gas_warning_threshold", settings.GAS_WARNING_THRESHOLD, "thresholds", "Gas warning raw threshold"),
        ("gas_critical_threshold", settings.GAS_CRITICAL_THRESHOLD, "thresholds", "Gas critical raw threshold"),
        ("motion_alert_enabled", settings.MOTION_ALERT_ENABLED, "alerts", "Generate alerts on motion detection"),
        ("camera_enabled", settings.CAMERA_ENABLED, "camera", "Enable camera backend checks"),
        ("camera_stream_url", settings.CAMERA_STREAM_URL, "camera", "Configured camera stream URL"),
        ("camera_protocol", settings.CAMERA_PROTOCOL, "camera", "Configured camera stream protocol"),
        ("camera_mock_available", settings.CAMERA_MOCK_AVAILABLE, "camera", "Camera availability in mock mode"),
    ]


class SensorService:
    """Manages sensor metadata, ingestion, thresholds, and offline detection."""

    def __init__(self, alert_service: AlertService) -> None:
        self.alert_service = alert_service

    def bootstrap_defaults(self, db: Session, settings: Settings) -> None:
        """Idempotently initialize default config, devices, sensors, and admin account."""
        # 1. Configuration defaults (preserve user-edited values across restarts)
        for key, value, category, description in settings_to_config_defaults(settings):
            existing = db.query(Configuration).filter(Configuration.key == key).first()
            if existing is None:
                db.add(
                    Configuration(
                        key=key,
                        value=json.dumps(value),
                        category=category,
                        description=description,
                    )
                )
        db.flush()

        # 2. Default hardware devices
        arduino = db.query(Device).filter(Device.id == "arduino-main").first()
        if arduino is None:
            arduino = Device(
                id="arduino-main",
                name="Arduino Sensor Controller",
                device_type="arduino",
                status="unknown",
                mode=settings.HARDWARE_MODE,
                connection_info=json.dumps(
                    {
                        "port": settings.ARDUINO_SERIAL_PORT
                        if settings.HARDWARE_MODE == "real"
                        else "mock",
                        "baud_rate": settings.ARDUINO_BAUD_RATE
                        if settings.HARDWARE_MODE == "real"
                        else None,
                    }
                ),
            )
            db.add(arduino)
        else:
            arduino.mode = settings.HARDWARE_MODE

        camera = db.query(Device).filter(Device.id == "camera-main").first()
        if camera is None:
            camera = Device(
                id="camera-main",
                name="Primary Security Camera",
                device_type="camera",
                status="unknown",
                mode=settings.HARDWARE_MODE,
            )
            db.add(camera)
        else:
            camera.mode = settings.HARDWARE_MODE

        db.flush()

        # 3. Default sensors
        config_map = self.get_config_map(db, settings)
        for spec in DEFAULT_SENSORS:
            sensor = db.query(Sensor).filter(Sensor.id == spec["id"]).first()
            if sensor is None:
                sensor = Sensor(
                    id=spec["id"],
                    name=spec["name"],
                    sensor_type=spec["sensor_type"],
                    device_id=spec["device_id"],
                    unit=spec["unit"],
                    status="unknown",
                )
                self._apply_thresholds_to_sensor(sensor, config_map)
                db.add(sensor)
        db.flush()

        # 4. Admin account from environment variables (never hardcoded)
        if settings.ADMIN_USERNAME and settings.ADMIN_PASSWORD:
            existing_admin = (
                db.query(User).filter(User.username == settings.ADMIN_USERNAME).first()
            )
            if existing_admin is None:
                db.add(
                    User(
                        username=settings.ADMIN_USERNAME,
                        password_hash=hash_password(settings.ADMIN_PASSWORD),
                        role="admin",
                        is_active=True,
                    )
                )
                logger.info("Bootstrapped admin account '%s'.", settings.ADMIN_USERNAME)
        else:
            admin_exists = db.query(User).filter(User.role == "admin").first()
            if admin_exists is None:
                logger.warning(
                    "No ADMIN_USERNAME/ADMIN_PASSWORD configured and no admin user exists in database."
                )

        db.commit()

    def get_config_map(self, db: Session, settings: Settings) -> dict[str, Any]:
        """Load persisted configuration merged over settings defaults."""
        result: dict[str, Any] = {
            key: value for key, value, _, _ in settings_to_config_defaults(settings)
        }
        rows = db.query(Configuration).all()
        for row in rows:
            try:
                result[row.key] = json.loads(row.value)
            except (json.JSONDecodeError, TypeError):
                pass
        result["hardware_mode"] = settings.HARDWARE_MODE
        return result

    def _apply_thresholds_to_sensor(
        self, sensor: Sensor, config_map: dict[str, Any]
    ) -> None:
        if sensor.sensor_type == "temperature":
            sensor.warning_min = float(config_map["temp_warning_low"])
            sensor.warning_max = float(config_map["temp_warning_high"])
            sensor.critical_max = float(config_map["temp_critical_high"])
        elif sensor.sensor_type == "humidity":
            sensor.warning_min = float(config_map["humidity_warning_low"])
            sensor.warning_max = float(config_map["humidity_warning_high"])
        elif sensor.sensor_type == "gas":
            sensor.warning_max = float(config_map["gas_warning_threshold"])
            sensor.critical_max = float(config_map["gas_critical_threshold"])
        elif sensor.sensor_type == "motion":
            sensor.alerts_enabled = bool(config_map.get("motion_alert_enabled", True))

    def sync_thresholds_from_config(
        self, db: Session, config_map: dict[str, Any]
    ) -> None:
        """Apply updated configuration thresholds to all registered sensors."""
        sensors = db.query(Sensor).all()
        for sensor in sensors:
            self._apply_thresholds_to_sensor(sensor, config_map)
        db.flush()

    def ingest_reading(
        self,
        db: Session,
        reading: SensorReadingInput,
        *,
        source_mode: str,
        expected_mode: str,
        settings: Optional[Settings] = None,
    ) -> tuple[Sensor, SensorReading, list]:
        """Validate mode isolation, persist reading, update sensor, and evaluate alerts."""
        if source_mode != expected_mode:
            raise ValueError(
                f"Mode isolation violation: cannot ingest '{source_mode}' reading while HARDWARE_MODE='{expected_mode}'."
            )

        now = reading.recorded_at or utc_now()
        device = db.query(Device).filter(Device.id == reading.device_id).first()
        if device is None:
            device = Device(
                id=reading.device_id,
                name=reading.device_id,
                device_type="arduino",
                status="online",
                mode=expected_mode,
                last_seen=now,
            )
            db.add(device)
            db.flush()

        sensor = db.query(Sensor).filter(Sensor.id == reading.sensor_id).first()
        if sensor is None:
            unit = reading.unit or DEFAULT_SENSOR_UNITS[reading.sensor_type]
            sensor = Sensor(
                id=reading.sensor_id,
                name=reading.sensor_id.replace("-", " ").title(),
                sensor_type=reading.sensor_type,
                device_id=reading.device_id,
                unit=unit,
                status="online",
            )
            if settings is not None:
                self._apply_thresholds_to_sensor(
                    sensor, self.get_config_map(db, settings)
                )
            db.add(sensor)
            db.flush()

        sensor.current_value = reading.value
        sensor.unit = reading.unit or sensor.unit
        sensor.status = "online"
        sensor.raw_payload = reading.raw_payload
        sensor.last_updated = now
        if sensor.device_id is None:
            sensor.device_id = reading.device_id

        history_row = SensorReading(
            sensor_id=sensor.id,
            sensor_type=sensor.sensor_type,
            value=reading.value,
            unit=sensor.unit,
            source_mode=source_mode,
            quality=reading.quality,
            recorded_at=now,
        )
        db.add(history_row)
        db.flush()

        alerts = self.alert_service.evaluate_sensor_reading(db, sensor, reading.value)
        return sensor, history_row, alerts

    def mark_sensors_offline(
        self,
        db: Session,
        *,
        device_id: Optional[str] = None,
        sensor_ids: Optional[list[str]] = None,
        trigger_alerts: bool = True,
    ) -> tuple[list[Sensor], list]:
        """Mark targeted sensors offline and optionally generate offline alerts."""
        query = db.query(Sensor)
        if device_id is not None:
            query = query.filter(Sensor.device_id == device_id)
        if sensor_ids is not None:
            query = query.filter(Sensor.id.in_(sensor_ids))

        sensors = query.all()
        changed: list[Sensor] = []
        alerts: list = []

        for sensor in sensors:
            if sensor.status != "offline":
                sensor.status = "offline"
                changed.append(sensor)
            if trigger_alerts:
                alert = self.alert_service.trigger_sensor_offline(db, sensor)
                if alert is not None:
                    alerts.append(alert)

        db.flush()
        return changed, alerts

    def check_stale_sensors(
        self, db: Session, timeout_seconds: float
    ) -> tuple[list[Sensor], list]:
        """Mark online sensors offline if no reading arrived within timeout_seconds."""
        cutoff = utc_now() - timedelta(seconds=timeout_seconds)
        stale = (
            db.query(Sensor)
            .filter(
                Sensor.status == "online",
                Sensor.last_updated.is_not(None),
                Sensor.last_updated < cutoff,
            )
            .all()
        )
        changed: list[Sensor] = []
        alerts: list = []
        for sensor in stale:
            sensor.status = "offline"
            changed.append(sensor)
            alert = self.alert_service.trigger_sensor_offline(db, sensor)
            if alert is not None:
                alerts.append(alert)
        db.flush()
        return changed, alerts

    def get_all_sensors(self, db: Session) -> list[Sensor]:
        """Return all registered sensors ordered by ID."""
        return db.query(Sensor).order_by(Sensor.id.asc()).all()

    def get_sensor(self, db: Session, sensor_id: str) -> Optional[Sensor]:
        """Fetch a single sensor by unique ID."""
        return db.query(Sensor).filter(Sensor.id == sensor_id).first()
