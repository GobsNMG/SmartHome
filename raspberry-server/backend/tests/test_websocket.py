"""Tests for WebSocket authentication, event broadcasting, and connection cleanup."""

from fastapi.testclient import TestClient
from starlette.websockets import WebSocketDisconnect
import pytest


def test_websocket_rejects_unauthenticated_connection(client: TestClient):
    with pytest.raises(WebSocketDisconnect) as exc_info:
        with client.websocket_connect("/ws?token=invalid-token"):
            pass
    assert exc_info.value.code == 1008


def test_websocket_receives_events_and_cleans_up(
    client: TestClient, app_instance, admin_token: str, auth_headers: dict[str, str]
):
    ws_manager = app_instance.state.ws_manager

    with client.websocket_connect(f"/ws?token={admin_token}") as ws:
        hello = ws.receive_json()
        assert hello["event"] == "connection_established"
        assert hello["data"]["username"] == "test_admin"
        assert ws_manager.active_count == 1

        ws.send_text("ping")
        pong = ws.receive_json()
        assert pong["event"] == "pong"

        # Trigger a config update -> broadcasts system_status_changed
        cfg_resp = client.put(
            "/api/config",
            headers=auth_headers,
            json={"alert_cooldown_seconds": 30},
        )
        assert cfg_resp.status_code == 200
        cfg_event = ws.receive_json()
        assert cfg_event["event"] == "system_status_changed"
        assert "alert_cooldown_seconds" in cfg_event["data"]["updated_keys"]

    # After exiting context manager, connection must be cleaned up automatically
    assert ws_manager.active_count == 0


def test_websocket_receives_sensor_and_alert_broadcasts(
    app_instance,
):
    with TestClient(app_instance) as client:
        token = client.post(
            "/api/auth/login",
            json={"username": "test_admin", "password": "TestAdminPassword123!"},
        ).json()["access_token"]
        headers = {"Authorization": f"Bearer {token}"}

        # Configure critical_gas scenario before opening WebSocket
        cfg_resp = client.put(
            "/api/config",
            headers=headers,
            json={"mock_scenario": "critical_gas"},
        )
        assert cfg_resp.status_code == 200

        with client.websocket_connect(f"/ws?token={token}") as ws:
            hello = ws.receive_json()
            assert hello["event"] == "connection_established"

            client.portal.call(
                app_instance.state.arduino_service.process_single_mock_cycle
            )

            received_events = []
            # Collect device_status_changed + 4 sensor_update + 1 alert_created
            for _ in range(6):
                received_events.append(ws.receive_json())

            event_names = {msg["event"] for msg in received_events}
            assert "device_status_changed" in event_names
            assert "sensor_update" in event_names
            assert "alert_created" in event_names

            alert_msg = next(m for m in received_events if m["event"] == "alert_created")
            alert_id = alert_msg["data"]["id"]

            # Resolving alert broadcasts alert_updated
            res = client.post(f"/api/alerts/{alert_id}/resolve", headers=headers)
            assert res.status_code == 200
            upd_msg = ws.receive_json()
            assert upd_msg["event"] == "alert_updated"
            assert upd_msg["data"]["is_resolved"] is True
