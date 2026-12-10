"""Tests for camera backend service, health/system status, config, and Swagger docs."""

from pathlib import Path
from fastapi.testclient import TestClient

from app.core.config import Settings
from app.main import create_app


def test_health_and_swagger_docs(client: TestClient):
    health = client.get("/api/health")
    assert health.status_code == 200
    assert health.json()["status"] == "ok"
    assert health.json()["database_ok"] is True

    openapi = client.get("/openapi.json")
    assert openapi.status_code == 200
    assert "/api/sensors" in openapi.json()["paths"]

    docs = client.get("/docs")
    assert docs.status_code == 200


def test_system_status_and_config_updates(client: TestClient, auth_headers: dict[str, str]):
    sys_resp = client.get("/api/system/status", headers=auth_headers)
    assert sys_resp.status_code == 200
    body = sys_resp.json()
    assert body["hardware_mode"] == "mock"
    assert body["sensors_total"] == 4
    assert len(body["devices"]) == 2

    # Invalid threshold order rejected
    bad_cfg = client.put(
        "/api/config",
        headers=auth_headers,
        json={"gas_warning_threshold": 800.0, "gas_critical_threshold": 500.0},
    )
    assert bad_cfg.status_code == 422
    assert bad_cfg.json()["error"]["code"] == "http_422"

    # Invalid camera URL rejected
    bad_url = client.put(
        "/api/config",
        headers=auth_headers,
        json={"camera_stream_url": "ftp://invalid-scheme"},
    )
    assert bad_url.status_code == 422

    # Valid update persisted
    ok_cfg = client.put(
        "/api/config",
        headers=auth_headers,
        json={
            "alert_cooldown_seconds": 45,
            "camera_stream_url": "rtsp://192.168.1.50:554/stream1",
            "camera_protocol": "rtsp",
        },
    )
    assert ok_cfg.status_code == 200
    assert ok_cfg.json()["alert_cooldown_seconds"] == 45
    assert ok_cfg.json()["camera_protocol"] == "rtsp"


def test_camera_status_mock_available_and_unavailable(
    client: TestClient, auth_headers: dict[str, str]
):
    avail_resp = client.get("/api/camera/status", headers=auth_headers)
    assert avail_resp.status_code == 200
    assert avail_resp.json()["available"] is True
    assert avail_resp.json()["status"] == "available"

    # Toggle camera_mock_available to False -> unavailable + SYSTEM alert
    client.put(
        "/api/config",
        headers=auth_headers,
        json={"camera_mock_available": False},
    )
    unavail_resp = client.get("/api/camera/status", headers=auth_headers)
    assert unavail_resp.status_code == 200
    assert unavail_resp.json()["available"] is False
    assert unavail_resp.json()["status"] == "unavailable"

    alerts = client.get("/api/alerts/active", headers=auth_headers).json()["alerts"]
    assert any(a["category"] == "camera" and a["severity"] == "SYSTEM" for a in alerts)


def test_camera_status_real_mode_unconfigured_and_unreachable(tmp_path: Path):
    settings = Settings(
        ENVIRONMENT="test",
        DATABASE_URL=f"sqlite:///{tmp_path / 'cam_real.db'}",
        JWT_SECRET_KEY="camera-real-test-jwt-secret-key-123456",
        ADMIN_USERNAME="cam_admin",
        ADMIN_PASSWORD="CamPassword123!",
        HARDWARE_MODE="real",
        ENABLE_BACKGROUND_WORKERS=False,
        CAMERA_ENABLED=True,
        CAMERA_STREAM_URL=None,
        CAMERA_CHECK_TIMEOUT_SECONDS=0.5,
    )
    app = create_app(settings)
    with TestClient(app) as c:
        token = c.post(
            "/api/auth/login",
            json={"username": "cam_admin", "password": "CamPassword123!"},
        ).json()["access_token"]
        headers = {"Authorization": f"Bearer {token}"}

        unconf = c.get("/api/camera/status", headers=headers)
        assert unconf.status_code == 200
        assert unconf.json()["status"] == "unconfigured"
        assert unconf.json()["available"] is False

        # Point to closed local port -> unreachable
        c.put(
            "/api/config",
            headers=headers,
            json={"camera_stream_url": "rtsp://127.0.0.1:59999/live", "camera_protocol": "rtsp"},
        )
        unreach = c.get("/api/camera/status", headers=headers)
        assert unreach.status_code == 200
        assert unreach.json()["status"] == "unavailable"
        assert unreach.json()["available"] is False
        assert unreach.json()["last_error"] is not None
