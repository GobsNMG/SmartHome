"""Tests for historical reading queries and SQLite persistence across restarts."""

from datetime import timedelta
from pathlib import Path
from fastapi.testclient import TestClient

from app.core.config import Settings
from app.database.models import utc_now
from app.main import create_app
from app.schemas.sensor import SensorReadingInput


def test_history_endpoint_filters_pagination_and_stats(
    client: TestClient, app_instance, auth_headers: dict[str, str]
):
    sensor_service = app_instance.state.sensor_service
    base_time = utc_now() - timedelta(minutes=10)

    with app_instance.state.session_factory() as db:
        for idx, val in enumerate([20.0, 22.0, 24.0, 26.0]):
            sensor_service.ingest_reading(
                db,
                SensorReadingInput(
                    sensor_id="temp-01",
                    sensor_type="temperature",
                    value=val,
                    recorded_at=base_time + timedelta(minutes=idx),
                ),
                source_mode="mock",
                expected_mode="mock",
            )
        sensor_service.ingest_reading(
            db,
            SensorReadingInput(
                sensor_id="hum-01",
                sensor_type="humidity",
                value=55.0,
                recorded_at=base_time,
            ),
            source_mode="mock",
            expected_mode="mock",
        )
        db.commit()

    # Verify /api/sensors/history is not shadowed by /api/sensors/{sensor_id}
    resp = client.get(
        "/api/sensors/history",
        params={"sensor_id": "temp-01", "limit": 2, "offset": 0, "order": "asc"},
        headers=auth_headers,
    )
    assert resp.status_code == 200
    body = resp.json()
    assert body["total"] == 4
    assert len(body["items"]) == 2
    assert body["items"][0]["value"] == 20.0
    assert body["items"][1]["value"] == 22.0
    assert body["stats"]["count"] == 4
    assert body["stats"]["min_value"] == 20.0
    assert body["stats"]["max_value"] == 26.0
    assert body["stats"]["avg_value"] == 23.0


def test_sqlite_persistence_across_backend_restarts(tmp_path: Path):
    db_file = tmp_path / "persistent.db"
    settings = Settings(
        ENVIRONMENT="test",
        DATABASE_URL=f"sqlite:///{db_file}",
        JWT_SECRET_KEY="persistence-test-jwt-secret-key-1234567890",
        ADMIN_USERNAME="persist_admin",
        ADMIN_PASSWORD="PersistPassword123!",
        HARDWARE_MODE="mock",
        ENABLE_BACKGROUND_WORKERS=False,
    )

    # First run: ingest reading, create alert, update config
    app1 = create_app(settings)
    with TestClient(app1) as c1:
        login1 = c1.post(
            "/api/auth/login",
            json={"username": "persist_admin", "password": "PersistPassword123!"},
        )
        headers = {"Authorization": f"Bearer {login1.json()['access_token']}"}

        put_cfg = c1.put(
            "/api/config",
            headers=headers,
            json={"gas_warning_threshold": 250.0},
        )
        assert put_cfg.status_code == 200

        with app1.state.session_factory() as db:
            app1.state.sensor_service.ingest_reading(
                db,
                SensorReadingInput(sensor_id="gas-01", sensor_type="gas", value=280.0),
                source_mode="mock",
                expected_mode="mock",
                settings=settings,
            )
            db.commit()

    # Second run against same SQLite file: verify data survived restart
    app2 = create_app(settings)
    with TestClient(app2) as c2:
        login2 = c2.post(
            "/api/auth/login",
            json={"username": "persist_admin", "password": "PersistPassword123!"},
        )
        headers2 = {"Authorization": f"Bearer {login2.json()['access_token']}"}

        cfg_resp = c2.get("/api/config", headers=headers2)
        assert cfg_resp.status_code == 200
        assert cfg_resp.json()["gas_warning_threshold"] == 250.0

        hist_resp = c2.get(
            "/api/sensors/history", params={"sensor_id": "gas-01"}, headers=headers2
        )
        assert hist_resp.status_code == 200
        assert hist_resp.json()["total"] == 1
        assert hist_resp.json()["items"][0]["value"] == 280.0

        alerts_resp = c2.get("/api/alerts/active", headers=headers2)
        assert alerts_resp.status_code == 200
        assert alerts_resp.json()["active_count"] >= 1
