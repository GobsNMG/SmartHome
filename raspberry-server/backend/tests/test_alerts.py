"""Tests for alert engine thresholds, duplicate prevention, cooldown, and API actions."""

from datetime import timedelta
from fastapi.testclient import TestClient

from app.database.models import Alert, Sensor, utc_now
from app.schemas.sensor import SensorReadingInput
from app.services.alert_service import AlertService
from app.services.sensor_service import SensorService


def test_threshold_and_motion_alerts_generated(client: TestClient, app_instance):
    sensor_service: SensorService = app_instance.state.sensor_service

    with app_instance.state.session_factory() as db:
        # Gas warning
        _, _, alerts_gas_warn = sensor_service.ingest_reading(
            db,
            SensorReadingInput(sensor_id="gas-01", sensor_type="gas", value=350.0),
            source_mode="mock",
            expected_mode="mock",
        )
        assert len(alerts_gas_warn) == 1
        assert alerts_gas_warn[0].severity == "WARNING"

        # Gas critical
        _, _, alerts_gas_crit = sensor_service.ingest_reading(
            db,
            SensorReadingInput(sensor_id="gas-01", sensor_type="gas", value=700.0),
            source_mode="mock",
            expected_mode="mock",
        )
        assert len(alerts_gas_crit) == 1
        assert alerts_gas_crit[0].severity == "CRITICAL"

        # Temperature critical high & low warning
        _, _, alerts_temp = sensor_service.ingest_reading(
            db,
            SensorReadingInput(sensor_id="temp-01", sensor_type="temperature", value=42.0),
            source_mode="mock",
            expected_mode="mock",
        )
        assert len(alerts_temp) == 1
        assert alerts_temp[0].severity == "CRITICAL"

        # Humidity high warning
        _, _, alerts_hum = sensor_service.ingest_reading(
            db,
            SensorReadingInput(sensor_id="hum-01", sensor_type="humidity", value=82.0),
            source_mode="mock",
            expected_mode="mock",
        )
        assert len(alerts_hum) == 1
        assert alerts_hum[0].severity == "WARNING"

        # Motion detected
        _, _, alerts_motion = sensor_service.ingest_reading(
            db,
            SensorReadingInput(sensor_id="motion-01", sensor_type="motion", value=1.0),
            source_mode="mock",
            expected_mode="mock",
        )
        assert len(alerts_motion) == 1
        assert alerts_motion[0].severity == "INFO"

        db.commit()


def test_duplicate_prevention_and_cooldown(client: TestClient, app_instance):
    alert_service: AlertService = app_instance.state.alert_service

    with app_instance.state.session_factory() as db:
        first = alert_service.create_alert_if_allowed(
            db,
            alert_key="gas_warning_high:gas-01",
            severity="WARNING",
            category="gas",
            title="High Gas Warning",
            description="First trigger",
            sensor_id="gas-01",
            cooldown_seconds=60,
        )
        assert first is not None

        # Duplicate while unresolved must be suppressed
        duplicate = alert_service.create_alert_if_allowed(
            db,
            alert_key="gas_warning_high:gas-01",
            severity="WARNING",
            category="gas",
            title="High Gas Warning",
            description="Duplicate trigger",
            sensor_id="gas-01",
            cooldown_seconds=60,
        )
        assert duplicate is None

        # Resolve first alert, still within cooldown window -> suppressed
        alert_service.resolve_alert(db, first.id, resolved_by="test_admin")
        within_cooldown = alert_service.create_alert_if_allowed(
            db,
            alert_key="gas_warning_high:gas-01",
            severity="WARNING",
            category="gas",
            title="High Gas Warning",
            description="Within cooldown",
            sensor_id="gas-01",
            cooldown_seconds=60,
        )
        assert within_cooldown is None

        # Backdate timestamp past cooldown -> new alert allowed
        first.timestamp = utc_now() - timedelta(seconds=120)
        db.flush()

        after_cooldown = alert_service.create_alert_if_allowed(
            db,
            alert_key="gas_warning_high:gas-01",
            severity="WARNING",
            category="gas",
            title="High Gas Warning",
            description="After cooldown",
            sensor_id="gas-01",
            cooldown_seconds=60,
        )
        assert after_cooldown is not None
        db.commit()


def test_hardware_alerts_and_rest_lifecycle(
    client: TestClient, app_instance, auth_headers: dict[str, str]
):
    alert_service: AlertService = app_instance.state.alert_service

    with app_instance.state.session_factory() as db:
        sensor = db.query(Sensor).filter(Sensor.id == "temp-01").first()
        a1 = alert_service.trigger_arduino_disconnected(db, "arduino-main", "USB unplugged")
        a2 = alert_service.trigger_sensor_offline(db, sensor)
        a3 = alert_service.trigger_camera_unavailable(db, "camera-main", "Stream timeout")
        assert a1 is not None and a2 is not None and a3 is not None
        db.commit()
        alert_id = a1.id

    all_resp = client.get("/api/alerts", headers=auth_headers)
    assert all_resp.status_code == 200
    assert all_resp.json()["total"] == 3
    assert all_resp.json()["active_count"] == 3
    assert all_resp.json()["unread_count"] == 3

    active_resp = client.get("/api/alerts/active", headers=auth_headers)
    assert active_resp.status_code == 200
    assert len(active_resp.json()["alerts"]) == 3

    read_resp = client.post(f"/api/alerts/{alert_id}/read", headers=auth_headers)
    assert read_resp.status_code == 200
    assert read_resp.json()["alert"]["is_read"] is True
    assert read_resp.json()["alert"]["read_at"] is not None

    resolve_resp = client.post(f"/api/alerts/{alert_id}/resolve", headers=auth_headers)
    assert resolve_resp.status_code == 200
    assert resolve_resp.json()["alert"]["is_resolved"] is True
    assert resolve_resp.json()["alert"]["resolved_by"] == "test_admin"

    active_after = client.get("/api/alerts/active", headers=auth_headers)
    assert len(active_after.json()["alerts"]) == 2
    assert active_after.json()["unread_count"] == 2

    missing_resolve = client.post("/api/alerts/nonexistent-id/resolve", headers=auth_headers)
    assert missing_resolve.status_code == 404
