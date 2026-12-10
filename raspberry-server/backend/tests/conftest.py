"""Shared pytest fixtures for isolated database and FastAPI test apps."""

from pathlib import Path
import pytest
from fastapi.testclient import TestClient

from app.core.config import Settings
from app.core.security import hash_password
from app.database.models import User
from app.main import create_app


@pytest.fixture()
def test_settings(tmp_path: Path) -> Settings:
    """Create isolated test settings backed by a temporary SQLite file."""
    db_file = tmp_path / "test_smarthome.db"
    return Settings(
        ENVIRONMENT="test",
        DATABASE_URL=f"sqlite:///{db_file}",
        JWT_SECRET_KEY="test-only-jwt-secret-key-with-sufficient-length",
        ACCESS_TOKEN_EXPIRE_MINUTES=30,
        ADMIN_USERNAME="test_admin",
        ADMIN_PASSWORD="TestAdminPassword123!",
        HARDWARE_MODE="mock",
        ENABLE_BACKGROUND_WORKERS=False,
        ALERT_COOLDOWN_SECONDS=60,
        MOCK_SCENARIO="normal",
    )


@pytest.fixture()
def app_instance(test_settings: Settings):
    """Create a fresh FastAPI app instance per test."""
    return create_app(test_settings)


@pytest.fixture()
def client(app_instance):
    """Return a TestClient with lifespan startup/shutdown executed."""
    with TestClient(app_instance) as test_client:
        yield test_client


@pytest.fixture()
def admin_token(client: TestClient) -> str:
    """Log in as the bootstrapped test admin and return a JWT token."""
    resp = client.post(
        "/api/auth/login",
        json={"username": "test_admin", "password": "TestAdminPassword123!"},
    )
    assert resp.status_code == 200
    return resp.json()["access_token"]


@pytest.fixture()
def auth_headers(admin_token: str) -> dict[str, str]:
    """Authorization headers for admin API calls."""
    return {"Authorization": f"Bearer {admin_token}"}


@pytest.fixture()
def viewer_headers(client: TestClient, app_instance) -> dict[str, str]:
    """Create a non-admin viewer user and return its Authorization headers."""
    with app_instance.state.session_factory() as db:
        viewer = User(
            username="viewer_user",
            password_hash=hash_password("ViewerPassword123!"),
            role="viewer",
            is_active=True,
        )
        db.add(viewer)
        db.commit()

    resp = client.post(
        "/api/auth/login",
        json={"username": "viewer_user", "password": "ViewerPassword123!"},
    )
    assert resp.status_code == 200
    return {"Authorization": f"Bearer {resp.json()['access_token']}"}
