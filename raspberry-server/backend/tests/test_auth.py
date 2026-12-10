"""Tests for authentication, JWT validation, RBAC, and secret enforcement."""

from pathlib import Path
import pytest
from fastapi.testclient import TestClient

from app.core.config import Settings


def test_login_json_and_oauth2_form(client: TestClient):
    resp = client.post(
        "/api/auth/login",
        json={"username": "test_admin", "password": "TestAdminPassword123!"},
    )
    assert resp.status_code == 200
    body = resp.json()
    assert body["token_type"] == "bearer"
    assert body["username"] == "test_admin"
    assert body["role"] == "admin"
    assert body["access_token"]

    form_resp = client.post(
        "/api/auth/token",
        data={"username": "test_admin", "password": "TestAdminPassword123!"},
    )
    assert form_resp.status_code == 200
    assert form_resp.json()["access_token"]


def test_login_invalid_credentials(client: TestClient):
    resp = client.post(
        "/api/auth/login",
        json={"username": "test_admin", "password": "WrongPassword!"},
    )
    assert resp.status_code == 401
    assert "error" in resp.json()


def test_protected_endpoints_require_authentication(client: TestClient):
    protected_gets = [
        "/api/auth/me",
        "/api/system/status",
        "/api/sensors",
        "/api/sensors/temp-01",
        "/api/sensors/history",
        "/api/alerts",
        "/api/alerts/active",
        "/api/camera/status",
        "/api/config",
    ]
    for path in protected_gets:
        resp = client.get(path)
        assert resp.status_code == 401, f"Expected 401 for {path}, got {resp.status_code}"

    invalid = client.get("/api/sensors", headers={"Authorization": "Bearer not-a-jwt"})
    assert invalid.status_code == 401


def test_auth_me_and_change_password(client: TestClient, auth_headers: dict[str, str]):
    me_resp = client.get("/api/auth/me", headers=auth_headers)
    assert me_resp.status_code == 200
    assert me_resp.json()["username"] == "test_admin"
    assert me_resp.json()["role"] == "admin"

    bad_change = client.post(
        "/api/auth/change-password",
        headers=auth_headers,
        json={"current_password": "wrong", "new_password": "NewPassword123!"},
    )
    assert bad_change.status_code == 400

    ok_change = client.post(
        "/api/auth/change-password",
        headers=auth_headers,
        json={
            "current_password": "TestAdminPassword123!",
            "new_password": "NewPassword123!",
        },
    )
    assert ok_change.status_code == 200

    old_login = client.post(
        "/api/auth/login",
        json={"username": "test_admin", "password": "TestAdminPassword123!"},
    )
    assert old_login.status_code == 401

    new_login = client.post(
        "/api/auth/login",
        json={"username": "test_admin", "password": "NewPassword123!"},
    )
    assert new_login.status_code == 200


def test_viewer_forbidden_on_admin_config_update(
    client: TestClient, viewer_headers: dict[str, str]
):
    get_resp = client.get("/api/config", headers=viewer_headers)
    assert get_resp.status_code == 200

    put_resp = client.put(
        "/api/config",
        headers=viewer_headers,
        json={"alert_cooldown_seconds": 30},
    )
    assert put_resp.status_code == 403


def test_production_requires_jwt_secret(tmp_path: Path):
    prod_settings = Settings(
        ENVIRONMENT="production",
        DATABASE_URL=f"sqlite:///{tmp_path / 'prod.db'}",
        JWT_SECRET_KEY="",
    )
    with pytest.raises(ValueError, match="JWT_SECRET_KEY"):
        prod_settings.resolve_jwt_secret()
