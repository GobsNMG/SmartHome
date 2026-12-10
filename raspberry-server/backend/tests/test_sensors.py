"""Tests for sensor endpoints, reading validation, and Arduino payload parsing."""

from fastapi.testclient import TestClient
from pydantic import ValidationError
import pytest

from app.hardware.arduino_service import parse_arduino_message
from app.schemas.sensor import SensorReadingInput


def test_sensor_input_validation_rules():
    # Valid readings
    temp = SensorReadingInput(sensor_id="temp-01", sensor_type="temperature", value=23.5)
    assert temp.unit == "°C"

    gas = SensorReadingInput(sensor_id="gas-01", sensor_type="gas", value=210)
    assert gas.unit == "raw"

    # Reject NaN / Inf
    with pytest.raises(ValidationError):
        SensorReadingInput(sensor_id="temp-01", sensor_type="temperature", value=float("nan"))
    with pytest.raises(ValidationError):
        SensorReadingInput(sensor_id="temp-01", sensor_type="temperature", value=float("inf"))

    # Reject out-of-range humidity
    with pytest.raises(ValidationError):
        SensorReadingInput(sensor_id="hum-01", sensor_type="humidity", value=105.0)
    with pytest.raises(ValidationError):
        SensorReadingInput(sensor_id="hum-01", sensor_type="humidity", value=-1.0)

    # Reject negative gas or calibrated ppm claim
    with pytest.raises(ValidationError):
        SensorReadingInput(sensor_id="gas-01", sensor_type="gas", value=-5.0)
    with pytest.raises(ValidationError):
        SensorReadingInput(sensor_id="gas-01", sensor_type="gas", value=150.0, unit="ppm")

    # Reject invalid motion values
    with pytest.raises(ValidationError):
        SensorReadingInput(sensor_id="motion-01", sensor_type="motion", value=2.0)


def test_parse_arduino_message_supported_formats():
    # Format 1: readings list
    dev1, r1 = parse_arduino_message(
        '{"device_id": "arduino-1", "readings": [{"sensor_id": "temp-01", "sensor_type": "temperature", "value": 24.2}]}'
    )
    assert dev1 == "arduino-1"
    assert len(r1) == 1
    assert r1[0].value == 24.2

    # Format 2: sensors dict
    dev2, r2 = parse_arduino_message(
        '{"sensors": {"gas-01": {"type": "gas", "value": 180}}}'
    )
    assert dev2 == "arduino-main"
    assert r2[0].sensor_type == "gas"
    assert r2[0].unit == "raw"

    # Format 3: compact JSON
    _, r3 = parse_arduino_message(
        '{"temperature": 21.5, "humidity": 52.0, "gas_raw": 140, "motion": true}'
    )
    assert len(r3) == 4
    by_type = {item.sensor_type: item for item in r3}
    assert by_type["motion"].value == 1.0
    assert by_type["gas"].unit == "raw"

    # Invalid JSON / empty
    with pytest.raises(ValueError):
        parse_arduino_message("{bad json")
    with pytest.raises(ValueError):
        parse_arduino_message('{"unknown_key": 42}')


def test_list_and_get_sensors_endpoints(client: TestClient, auth_headers: dict[str, str]):
    resp = client.get("/api/sensors", headers=auth_headers)
    assert resp.status_code == 200
    data = resp.json()
    assert data["count"] == 4
    ids = {item["id"] for item in data["sensors"]}
    assert ids == {"temp-01", "hum-01", "gas-01", "motion-01"}

    detail = client.get("/api/sensors/gas-01", headers=auth_headers)
    assert detail.status_code == 200
    assert detail.json()["sensor_type"] == "gas"
    assert detail.json()["unit"] == "raw"

    missing = client.get("/api/sensors/does-not-exist", headers=auth_headers)
    assert missing.status_code == 404
    assert missing.json()["error"]["code"] == "http_404"
