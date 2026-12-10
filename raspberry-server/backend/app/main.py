"""FastAPI application entry point, lifespan wiring, error handlers, and WebSocket endpoint."""

from contextlib import asynccontextmanager
from datetime import datetime, timezone
import logging
from typing import Optional

from fastapi import FastAPI, HTTPException, Request, WebSocket, WebSocketDisconnect, status
from fastapi.encoders import jsonable_encoder
from fastapi.exceptions import RequestValidationError
from fastapi.middleware.cors import CORSMiddleware
from fastapi.responses import JSONResponse

from app.api import alerts, auth, camera, history, sensors, system
from app.core.config import Settings, get_settings
from app.core.security import authenticate_websocket_token
from app.database.database import create_db_engine, create_session_factory, init_db
from app.database.models import SystemEvent
from app.hardware.arduino_service import ArduinoService
from app.hardware.camera_service import CameraService
from app.hardware.mock_generator import MockDataGenerator
from app.services.alert_service import AlertService
from app.services.history_service import HistoryService
from app.services.sensor_service import SensorService
from app.websocket.manager import ConnectionManager


def _configure_logging(level: str) -> None:
    logging.basicConfig(
        level=getattr(logging, level.upper(), logging.INFO),
        format="%(asctime)s | %(levelname)s | %(name)s | %(message)s",
    )


def create_app(custom_settings: Optional[Settings] = None) -> FastAPI:
    """Application factory supporting isolated test instances and production startup."""
    settings = custom_settings or get_settings()
    _configure_logging(settings.LOG_LEVEL)
    # Fail fast in production if JWT_SECRET_KEY is not configured.
    settings.resolve_jwt_secret()

    engine = create_db_engine(settings.DATABASE_URL)
    session_factory = create_session_factory(engine)

    ws_manager = ConnectionManager()
    alert_service = AlertService(default_cooldown_seconds=settings.ALERT_COOLDOWN_SECONDS)
    sensor_service = SensorService(alert_service=alert_service)
    history_service = HistoryService()
    mock_generator = (
        MockDataGenerator(scenario=settings.MOCK_SCENARIO)
        if settings.HARDWARE_MODE == "mock"
        else None
    )
    arduino_service = ArduinoService(
        settings=settings,
        session_factory=session_factory,
        ws_manager=ws_manager,
        sensor_service=sensor_service,
        alert_service=alert_service,
        mock_generator=mock_generator,
    )
    camera_service = CameraService(
        settings=settings,
        session_factory=session_factory,
        ws_manager=ws_manager,
        sensor_service=sensor_service,
        alert_service=alert_service,
        mock_generator=mock_generator,
    )

    @asynccontextmanager
    async def lifespan(app_instance: FastAPI):
        init_db(engine)
        with session_factory() as db:
            sensor_service.bootstrap_defaults(db, settings)
            db.add(
                SystemEvent(
                    event_type="backend_startup",
                    severity="INFO",
                    message=f"Backend started in '{settings.HARDWARE_MODE}' mode.",
                    actor="system",
                )
            )
            db.commit()

        if settings.ENABLE_BACKGROUND_WORKERS:
            await arduino_service.start()
            await camera_service.start()

        try:
            yield
        finally:
            if settings.ENABLE_BACKGROUND_WORKERS:
                await arduino_service.stop()
                await camera_service.stop()
            await ws_manager.close_all()
            with session_factory() as db:
                db.add(
                    SystemEvent(
                        event_type="backend_shutdown",
                        severity="INFO",
                        message="Backend shutting down.",
                        actor="system",
                    )
                )
                db.commit()
            engine.dispose()

    application = FastAPI(
        title=settings.APP_NAME,
        version=settings.APP_VERSION,
        description=(
            "Smart Home Mobile Application Backend API running on Raspberry Pi 4. "
            "Provides sensor state, historical readings, alert lifecycle, camera status, "
            "configuration management, and real-time WebSocket updates."
        ),
        docs_url="/docs",
        redoc_url="/redoc",
        openapi_url="/openapi.json",
        lifespan=lifespan,
    )

    application.state.settings = settings
    application.state.engine = engine
    application.state.session_factory = session_factory
    application.state.ws_manager = ws_manager
    application.state.alert_service = alert_service
    application.state.sensor_service = sensor_service
    application.state.history_service = history_service
    application.state.mock_generator = mock_generator
    application.state.arduino_service = arduino_service
    application.state.camera_service = camera_service
    application.state.started_at = datetime.now(timezone.utc)

    application.add_middleware(
        CORSMiddleware,
        allow_origins=settings.cors_origins_list(),
        allow_credentials=True,
        allow_methods=["*"],
        allow_headers=["*"],
    )

    @application.exception_handler(HTTPException)
    async def http_exception_handler(
        _request: Request, exc: HTTPException
    ) -> JSONResponse:
        return JSONResponse(
            status_code=exc.status_code,
            content={
                "error": {
                    "code": f"http_{exc.status_code}",
                    "message": str(exc.detail),
                    "details": None,
                }
            },
            headers=exc.headers,
        )

    @application.exception_handler(RequestValidationError)
    async def validation_exception_handler(
        _request: Request, exc: RequestValidationError
    ) -> JSONResponse:
        return JSONResponse(
            status_code=422,
            content={
                "error": {
                    "code": "validation_error",
                    "message": "Request validation failed.",
                    "details": jsonable_encoder(exc.errors()),
                }
            },
        )

    @application.exception_handler(Exception)
    async def unhandled_exception_handler(
        _request: Request, exc: Exception
    ) -> JSONResponse:
        logging.getLogger(__name__).exception("Unhandled server exception: %s", exc)
        return JSONResponse(
            status_code=status.HTTP_500_INTERNAL_SERVER_ERROR,
            content={
                "error": {
                    "code": "internal_server_error",
                    "message": "An unexpected internal error occurred.",
                    "details": None,
                }
            },
        )

    # Register history.router BEFORE sensors.router so /api/sensors/history
    # is never shadowed by /api/sensors/{sensor_id}.
    application.include_router(system.router)
    application.include_router(auth.router)
    application.include_router(history.router)
    application.include_router(sensors.router)
    application.include_router(alerts.router)
    application.include_router(camera.router)

    @application.websocket("/ws")
    async def websocket_endpoint(websocket: WebSocket) -> None:
        token = websocket.query_params.get("token")
        if not token:
            auth_header = websocket.headers.get("authorization", "")
            if auth_header.lower().startswith("bearer "):
                token = auth_header[7:].strip()

        with session_factory() as db:
            user = authenticate_websocket_token(token, db, settings)

        if user is None:
            await websocket.close(code=status.WS_1008_POLICY_VIOLATION)
            return

        await ws_manager.connect(websocket, user.username)
        await ws_manager.send_personal(
            websocket,
            "connection_established",
            {
                "username": user.username,
                "role": user.role,
                "hardware_mode": settings.HARDWARE_MODE,
            },
        )

        try:
            while True:
                raw_text = await websocket.receive_text()
                if raw_text.strip().lower() == "ping" or '"ping"' in raw_text.lower():
                    await ws_manager.send_personal(websocket, "pong", {})
        except WebSocketDisconnect:
            await ws_manager.disconnect(websocket)
        except Exception:
            await ws_manager.disconnect(websocket)

    return application


app = create_app()
