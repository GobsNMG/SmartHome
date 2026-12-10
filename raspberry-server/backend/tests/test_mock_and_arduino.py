"""Tests for mock generator scenarios, strict mode isolation, and PySerial Arduino service."""

from pathlib import Path
from unittest.mock import MagicMock, patch
import pytest

from fastapi.testclient import TestClient

from app.core.config import Settings
from app.hardware.mock_generator import MockDataGenerator
from app.main import create_app
from app.schemas.sensor import SensorReadingInput


def test_mock_generator_scenarios():
    gen = MockDataGenerator(scenario="normal", seed=42)
    normal_batch = gen.generate_batch()
    assert normal_batch is not None
    assert len(normal_batch) == 4
    by_type = {r.sensor_type: r for r in normal_batch}
    assert by_type["gas"].unit == "raw"
    assert by_type["motion"].value == 0.0

    gen.set_scenario("warning")
    warn_by_type = {r.sensor_type: r for r in gen.generate_batch()}
    assert warn_by_type["temperature"].value >= 30.0
    assert warn_by_type["humidity"].value >= 75.0
    assert warn_by_type["gas"].value >= 300.0

    gen.set_scenario("critical_gas")
    crit_by_type = {r.sensor_type: r for r in gen.generate_batch()}
    assert crit_by_type["gas"].value >= 600.0

    gen.set_scenario("motion")
    motion_by_type = {r.sensor_type: r for r in gen.generate_batch()}
    assert motion_by_type["motion"].value == 1.0

    gen.set_scenario("disconnect")
    assert gen.generate_batch() is None

    gen.set_scenario("camera_offline")
    assert gen.is_camera_available(True) is False


@pytest.mark.asyncio
async def test_strict_mode_isolation_and_mock_cycle(app_instance):
    with TestClient(app_instance):
        arduino = app_instance.state.arduino_service
        sensor_service = app_instance.state.sensor_service

        # Mock mode rejects real serial line processing
        with pytest.raises(RuntimeError, match="mock"):
            await arduino.process_serial_line('{"temperature": 22.0}')

        # Ingesting real reading in mock mode fails isolation guard
        with app_instance.state.session_factory() as db:
            with pytest.raises(ValueError, match="Mode isolation violation"):
                sensor_service.ingest_reading(
                    db,
                    SensorReadingInput(sensor_id="temp-01", sensor_type="temperature", value=22.0),
                    source_mode="real",
                    expected_mode="mock",
                )

        # Mock disconnect scenario marks sensors offline & emits SYSTEM alert
        with app_instance.state.session_factory() as db:
            from app.database.models import Configuration

            cfg = db.query(Configuration).filter(Configuration.key == "mock_scenario").first()
            cfg.value = '"disconnect"'
            db.commit()

        await arduino.process_single_mock_cycle()
        assert arduino.connected is False

        with app_instance.state.session_factory() as db:
            from app.database.models import Alert, Sensor

            temp = db.query(Sensor).filter(Sensor.id == "temp-01").first()
            assert temp.status == "offline"
            disc_alert = (
                db.query(Alert)
                .filter(Alert.alert_key == "arduino_disconnected:arduino-main")
                .first()
            )
            assert disc_alert is not None
            assert disc_alert.severity == "SYSTEM"


@pytest.mark.asyncio
async def test_real_arduino_mode_with_mocked_pyserial(tmp_path: Path):
    settings = Settings(
        ENVIRONMENT="test",
        DATABASE_URL=f"sqlite:///{tmp_path / 'real_arduino.db'}",
        JWT_SECRET_KEY="real-arduino-test-jwt-secret-key-12345",
        ADMIN_USERNAME="real_admin",
        ADMIN_PASSWORD="RealPassword123!",
        HARDWARE_MODE="real",
        ENABLE_BACKGROUND_WORKERS=False,
        ARDUINO_SERIAL_PORT="/dev/ttyACM0",
        ARDUINO_BAUD_RATE=115200,
    )
    app = create_app(settings)
    with TestClient(app):
        arduino = app.state.arduino_service
        assert arduino.mock_generator is None

        # Real mode rejects mock cycles
        with pytest.raises(RuntimeError, match="not 'mock'"):
            await arduino.process_single_mock_cycle()

        # Mock serial.Serial open & test valid line ingestion
        fake_serial = MagicMock()
        with patch("serial.Serial", return_value=fake_serial) as mock_serial_cls:
            opened = arduino._open_serial_sync()
            assert opened is fake_serial
            mock_serial_cls.assert_called_once_with(
                port="/dev/ttyACM0",
                baudrate=115200,
                timeout=settings.ARDUINO_SERIAL_TIMEOUT,
            )

        readings = await arduino.process_serial_line(
            '{"temperature": 23.4, "humidity": 46.5, "gas_raw": 145, "motion": 0}'
        )
        assert len(readings) == 4
        assert arduino.connected is True

        # Invalid JSON raises ValueError cleanly
        with pytest.raises(ValueError):
            await arduino.process_serial_line("CORRUPT_FRAME")

        # Simulate timeout / disconnect
        await arduino.handle_arduino_disconnect("Read timeout")
        assert arduino.connected is False
