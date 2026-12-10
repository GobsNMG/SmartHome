"""Centralized alert engine with duplicate prevention, cooldown, and persistence."""

from datetime import timedelta
import json
import logging
from typing import Optional

from sqlalchemy import desc
from sqlalchemy.orm import Session

from app.database.models import Alert, Configuration, Sensor, utc_now

logger = logging.getLogger(__name__)


def _read_config_value(db: Session, key: str, default):
    row = db.query(Configuration).filter(Configuration.key == key).first()
    if row is None:
        return default
    try:
        return json.loads(row.value)
    except (json.JSONDecodeError, TypeError):
        return default


class AlertService:
    """Evaluates conditions and manages alert lifecycle in SQLite."""

    def __init__(self, default_cooldown_seconds: int = 60) -> None:
        self.default_cooldown_seconds = default_cooldown_seconds

    def get_cooldown_seconds(self, db: Session) -> int:
        """Read active alert cooldown seconds from Configuration or fallback."""
        value = _read_config_value(
            db, "alert_cooldown_seconds", self.default_cooldown_seconds
        )
        try:
            return max(0, int(value))
        except (TypeError, ValueError):
            return self.default_cooldown_seconds

    def is_motion_alert_enabled(self, db: Session) -> bool:
        """Read whether motion detection alerts are enabled."""
        return bool(_read_config_value(db, "motion_alert_enabled", True))

    def create_alert_if_allowed(
        self,
        db: Session,
        *,
        alert_key: str,
        severity: str,
        category: str,
        title: str,
        description: str,
        sensor_id: Optional[str] = None,
        cooldown_seconds: Optional[int] = None,
    ) -> Optional[Alert]:
        """Persist a new alert unless an unresolved duplicate or active cooldown exists."""
        existing_active = (
            db.query(Alert)
            .filter(Alert.alert_key == alert_key, Alert.is_resolved.is_(False))
            .first()
        )
        if existing_active is not None:
            return None

        cooldown = (
            self.get_cooldown_seconds(db)
            if cooldown_seconds is None
            else max(0, cooldown_seconds)
        )
        if cooldown > 0:
            latest = (
                db.query(Alert)
                .filter(Alert.alert_key == alert_key)
                .order_by(desc(Alert.timestamp))
                .first()
            )
            if latest is not None:
                cutoff = utc_now() - timedelta(seconds=cooldown)
                if latest.timestamp >= cutoff:
                    return None

        alert = Alert(
            alert_key=alert_key,
            severity=severity,
            category=category,
            title=title,
            description=description,
            sensor_id=sensor_id,
            timestamp=utc_now(),
        )
        db.add(alert)
        db.flush()
        logger.info(
            "Alert created: id=%s severity=%s key=%s sensor=%s",
            alert.id,
            alert.severity,
            alert.alert_key,
            alert.sensor_id,
        )
        return alert

    def evaluate_sensor_reading(
        self, db: Session, sensor: Sensor, value: float
    ) -> list[Alert]:
        """Evaluate thresholds and motion rules for a single sensor reading."""
        if not sensor.alerts_enabled:
            return []

        created: list[Alert] = []
        stype = sensor.sensor_type

        if stype == "motion":
            if value >= 1.0 and self.is_motion_alert_enabled(db):
                alert = self.create_alert_if_allowed(
                    db,
                    alert_key=f"motion_detected:{sensor.id}",
                    severity="INFO",
                    category="motion",
                    title="Motion Detected",
                    description=f"Motion detected by sensor {sensor.name} ({sensor.id}).",
                    sensor_id=sensor.id,
                )
                if alert is not None:
                    created.append(alert)
            return created

        # Threshold checks for temperature, humidity, and raw gas readings
        if sensor.critical_max is not None and value >= sensor.critical_max:
            alert = self.create_alert_if_allowed(
                db,
                alert_key=f"{stype}_critical_high:{sensor.id}",
                severity="CRITICAL",
                category=stype,
                title=f"Critical {stype.capitalize()} Level",
                description=(
                    f"{sensor.name} ({sensor.id}) reading {value} {sensor.unit} "
                    f"reached critical threshold ({sensor.critical_max} {sensor.unit})."
                ),
                sensor_id=sensor.id,
            )
            if alert is not None:
                created.append(alert)
        elif sensor.warning_max is not None and value >= sensor.warning_max:
            alert = self.create_alert_if_allowed(
                db,
                alert_key=f"{stype}_warning_high:{sensor.id}",
                severity="WARNING",
                category=stype,
                title=f"High {stype.capitalize()} Warning",
                description=(
                    f"{sensor.name} ({sensor.id}) reading {value} {sensor.unit} "
                    f"exceeded warning threshold ({sensor.warning_max} {sensor.unit})."
                ),
                sensor_id=sensor.id,
            )
            if alert is not None:
                created.append(alert)

        if sensor.critical_min is not None and value <= sensor.critical_min:
            alert = self.create_alert_if_allowed(
                db,
                alert_key=f"{stype}_critical_low:{sensor.id}",
                severity="CRITICAL",
                category=stype,
                title=f"Critical Low {stype.capitalize()}",
                description=(
                    f"{sensor.name} ({sensor.id}) reading {value} {sensor.unit} "
                    f"fell below critical threshold ({sensor.critical_min} {sensor.unit})."
                ),
                sensor_id=sensor.id,
            )
            if alert is not None:
                created.append(alert)
        elif sensor.warning_min is not None and value <= sensor.warning_min:
            alert = self.create_alert_if_allowed(
                db,
                alert_key=f"{stype}_warning_low:{sensor.id}",
                severity="WARNING",
                category=stype,
                title=f"Low {stype.capitalize()} Warning",
                description=(
                    f"{sensor.name} ({sensor.id}) reading {value} {sensor.unit} "
                    f"fell below warning threshold ({sensor.warning_min} {sensor.unit})."
                ),
                sensor_id=sensor.id,
            )
            if alert is not None:
                created.append(alert)

        return created

    def trigger_arduino_disconnected(
        self, db: Session, device_id: str, reason: str
    ) -> Optional[Alert]:
        """Generate a SYSTEM alert when the Arduino connection drops."""
        return self.create_alert_if_allowed(
            db,
            alert_key=f"arduino_disconnected:{device_id}",
            severity="SYSTEM",
            category="hardware",
            title="Arduino Disconnected",
            description=f"Controller {device_id} is disconnected: {reason}",
            sensor_id=None,
        )

    def trigger_sensor_offline(self, db: Session, sensor: Sensor) -> Optional[Alert]:
        """Generate a SYSTEM alert when a sensor goes offline."""
        return self.create_alert_if_allowed(
            db,
            alert_key=f"sensor_offline:{sensor.id}",
            severity="SYSTEM",
            category="sensor_health",
            title="Sensor Offline",
            description=f"Sensor {sensor.name} ({sensor.id}) is offline.",
            sensor_id=sensor.id,
        )

    def trigger_camera_unavailable(
        self, db: Session, device_id: str, reason: str
    ) -> Optional[Alert]:
        """Generate a SYSTEM alert when the camera backend reports unavailable."""
        return self.create_alert_if_allowed(
            db,
            alert_key=f"camera_unavailable:{device_id}",
            severity="SYSTEM",
            category="camera",
            title="Camera Unavailable",
            description=f"Camera {device_id} is unavailable: {reason}",
            sensor_id=None,
        )

    def list_alerts(
        self,
        db: Session,
        *,
        severity: Optional[str] = None,
        sensor_id: Optional[str] = None,
        is_read: Optional[bool] = None,
        is_resolved: Optional[bool] = None,
        limit: int = 50,
        offset: int = 0,
    ) -> tuple[list[Alert], int, int, int]:
        """Query alerts with filters, returning items and summary counts."""
        query = db.query(Alert)
        if severity is not None:
            query = query.filter(Alert.severity == severity)
        if sensor_id is not None:
            query = query.filter(Alert.sensor_id == sensor_id)
        if is_read is not None:
            query = query.filter(Alert.is_read.is_(is_read))
        if is_resolved is not None:
            query = query.filter(Alert.is_resolved.is_(is_resolved))

        total = query.count()
        items = (
            query.order_by(desc(Alert.timestamp)).offset(offset).limit(limit).all()
        )
        active_count = db.query(Alert).filter(Alert.is_resolved.is_(False)).count()
        unread_count = db.query(Alert).filter(Alert.is_read.is_(False)).count()
        return items, total, active_count, unread_count

    def list_active_alerts(
        self, db: Session, *, limit: int = 50, offset: int = 0
    ) -> tuple[list[Alert], int, int, int]:
        """Return unresolved alerts ordered newest first."""
        return self.list_alerts(
            db, is_resolved=False, limit=limit, offset=offset
        )

    def get_alert(self, db: Session, alert_id: str) -> Optional[Alert]:
        """Fetch a single alert by ID."""
        return db.query(Alert).filter(Alert.id == alert_id).first()

    def mark_read(self, db: Session, alert_id: str) -> Optional[Alert]:
        """Mark an alert as read/acknowledged."""
        alert = self.get_alert(db, alert_id)
        if alert is None:
            return None
        if not alert.is_read:
            alert.is_read = True
            alert.read_at = utc_now()
            db.flush()
        return alert

    def resolve_alert(
        self, db: Session, alert_id: str, resolved_by: str
    ) -> Optional[Alert]:
        """Mark an alert as resolved."""
        alert = self.get_alert(db, alert_id)
        if alert is None:
            return None
        if not alert.is_resolved:
            alert.is_resolved = True
            alert.resolved_at = utc_now()
            alert.resolved_by = resolved_by
            db.flush()
        return alert
