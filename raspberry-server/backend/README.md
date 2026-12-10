# Smart Home Backend (Raspberry Pi 4)

Independent Python / FastAPI backend for the Smart Home mobile application, designed to run locally on **Raspberry Pi 4 (Raspberry Pi OS 64-bit)** without requiring an internet connection.

---

## 1. Architecture Overview

- **Hardware Abstraction (`app/hardware/`)**:
  - `ArduinoService`: Strictly isolated **MOCK MODE** (simulated data) or **REAL HARDWARE MODE** (PySerial JSON stream over USB/UART). Never mixes simulated and real sensor readings.
  - `CameraService`: Backend-only status, availability probing, and stream metadata abstraction (no frontend/UI and no fake video streams).
  - `MockDataGenerator`: Centralized configurable simulator supporting `normal`, `warning`, `critical_gas`, `motion`, `disconnect`, and `camera_offline` scenarios.
- **Core Services (`app/services/`)**:
  - `SensorService`: Bootstraps defaults, validates mode isolation, ingests readings, updates sensor states, syncs thresholds, and detects stale/offline sensors.
  - `AlertService`: Local alert engine supporting `INFO`, `WARNING`, `CRITICAL`, and `SYSTEM` severities, duplicate suppression, configurable cooldowns, acknowledgement (`/read`), and resolution (`/resolve`).
  - `HistoryService`: Time-series SQLite queries with filtering, pagination, SQL aggregate statistics, and retention pruning.
- **Persistence (`app/database/`)**:
  - SQLite with WAL journaling, foreign keys, UTC-aware timestamps, and composite indexes across `devices`, `sensors`, `sensor_readings`, `alerts`, `system_events`, `users`, and `configurations`.
- **API & Real-Time (`app/api/`, `app/websocket/`)**:
  - JWT-authenticated REST API with OpenAPI/Swagger docs (`/docs`, `/openapi.json`).
  - Real-time `/ws` WebSocket endpoint broadcasting sensor updates, alerts, device status changes, and system updates.

### Directory Layout

```text
raspberry-server/backend/
├── app/
│   ├── api/
│   │   ├── alerts.py
│   │   ├── auth.py
│   │   ├── camera.py
│   │   ├── history.py
│   │   ├── sensors.py
│   │   └── system.py
│   ├── core/
│   │   ├── config.py
│   │   └── security.py
│   ├── database/
│   │   ├── database.py
│   │   └── models.py
│   ├── hardware/
│   │   ├── arduino_service.py
│   │   ├── camera_service.py
│   │   └── mock_generator.py
│   ├── schemas/
│   │   ├── alert.py
│   │   ├── sensor.py
│   │   └── system.py
│   ├── services/
│   │   ├── alert_service.py
│   │   ├── history_service.py
│   │   └── sensor_service.py
│   ├── websocket/
│   │   └── manager.py
│   └── main.py
├── tests/
├── .env.example
├── .gitignore
├── README.md
└── requirements.txt
```

---

## 2. Dependencies & Installation (Raspberry Pi 4 / Linux)

Requires **Python 3.10+** (tested on Python 3.14 and compatible with Raspberry Pi OS 64-bit).

```bash
cd raspberry-server/backend
python3 -m venv .venv
source .venv/bin/activate
pip install --upgrade pip
pip install -r requirements.txt
```

*(If your OS lacks `ensurepip`, create the environment with `python3 -m venv --without-pip .venv` and install via `pip --python .venv/bin/python install -r requirements.txt`.)*

Configure environment variables:

```bash
cp .env.example .env
# Edit .env to set JWT_SECRET_KEY, ADMIN_USERNAME, and ADMIN_PASSWORD
```

> **Security Note:** Never leave default credentials or an empty `JWT_SECRET_KEY` in production. When `ENVIRONMENT=production`, startup fails fast if `JWT_SECRET_KEY` is missing or a known placeholder.

---

## 3. Environment Variables

| Variable | Default | Description |
|---|---|---|
| `APP_NAME` | `Smart Home Backend` | Service display name |
| `ENVIRONMENT` | `development` | `development`, `staging`, `production`, or `test` |
| `HOST` | `0.0.0.0` | Bind address (`0.0.0.0` for LAN/VPN access) |
| `PORT` | `8000` | HTTP/WebSocket port |
| `DATABASE_URL` | `sqlite:///./data/smarthome.db` | SQLite connection URI |
| `JWT_SECRET_KEY` | `""` | Strong random secret (required in `production`) |
| `ACCESS_TOKEN_EXPIRE_MINUTES` | `60` | JWT expiration window |
| `ADMIN_USERNAME` | `None` | Initial admin username bootstrapped if absent |
| `ADMIN_PASSWORD` | `None` | Initial admin password hashed with bcrypt |
| `HARDWARE_MODE` | `mock` | Strictly `"mock"` or `"real"` |
| `ARDUINO_SERIAL_PORT` | `/dev/ttyACM0` | Serial device path in `real` mode |
| `ARDUINO_BAUD_RATE` | `115200` | Serial baud rate in `real` mode |
| `ARDUINO_READ_TIMEOUT_SECONDS` | `10.0` | Seconds before triggering Arduino disconnect alert |
| `ARDUINO_RECONNECT_INTERVAL_SECONDS` | `5.0` | Delay before serial reconnection attempts |
| `MOCK_UPDATE_INTERVAL_SECONDS` | `2.0` | Interval between simulated batches |
| `MOCK_SCENARIO` | `normal` | `normal`, `warning`, `critical_gas`, `motion`, `disconnect`, `camera_offline` |
| `CAMERA_ENABLED` | `true` | Enable/disable camera availability checks |
| `CAMERA_STREAM_URL` | `None` | Optional camera stream URL (`rtsp://`, `http://`, etc.) |
| `CAMERA_PROTOCOL` | `unconfigured` | Stream protocol metadata |
| `CAMERA_MOCK_AVAILABLE` | `true` | Simulated camera availability in `mock` mode |
| `ALERT_COOLDOWN_SECONDS` | `60` | Minimum seconds between repeat alerts for same key |
| `SENSOR_OFFLINE_TIMEOUT_SECONDS` | `30.0` | Stale threshold before marking online sensor offline |
| `DATA_RETENTION_DAYS` | `30` | Retention horizon for historical readings |
| `TEMP_WARNING_LOW` / `TEMP_WARNING_HIGH` / `TEMP_CRITICAL_HIGH` | `10.0` / `30.0` / `40.0` | Temperature thresholds (°C) |
| `HUMIDITY_WARNING_LOW` / `HUMIDITY_WARNING_HIGH` | `20.0` / `75.0` | Humidity thresholds (%) |
| `GAS_WARNING_THRESHOLD` / `GAS_CRITICAL_THRESHOLD` | `300.0` / `600.0` | Uncalibrated raw gas thresholds |
| `MOTION_ALERT_ENABLED` | `true` | Enable `INFO` alerts on motion detection |

---

## 4. Startup Commands

Development / Mock Mode:

```bash
cd raspberry-server/backend
.venv/bin/uvicorn app.main:app --host 0.0.0.0 --port 8000 --reload
```

Raspberry Pi 4 LAN / VPN Runtime:

```bash
cd raspberry-server/backend
.venv/bin/uvicorn app.main:app --host 0.0.0.0 --port 8000 --workers 1
```

> Use `--workers 1` so the single Arduino serial port and in-memory WebSocket connection pool are managed cleanly by one process.

Interactive API documentation:
- Swagger UI: `http://<raspberry-pi-ip>:8000/docs`
- ReDoc: `http://<raspberry-pi-ip>:8000/redoc`
- OpenAPI Schema: `http://<raspberry-pi-ip>:8000/openapi.json`

---

## 5. REST API Endpoints

All endpoints except `/api/health`, `/api/auth/login`, `/api/auth/token`, and docs require `Authorization: Bearer <jwt>`.

| Method | Path | Auth | Description |
|---|---|---|---|
| `GET` | `/api/health` | Public | Liveness & SQLite DB check |
| `POST` | `/api/auth/login` | Public | JSON login (`username`, `password`) -> JWT |
| `POST` | `/api/auth/token` | Public | OAuth2 form login for Swagger UI |
| `GET` | `/api/auth/me` | User | Current authenticated user profile |
| `POST` | `/api/auth/change-password` | User | Change current user password |
| `GET` | `/api/system/status` | User | Aggregated system, device, alert, and WS status |
| `GET` | `/api/sensors` | User | List all sensors and latest readings |
| `GET` | `/api/sensors/{sensor_id}` | User | Single sensor details and thresholds |
| `GET` | `/api/sensors/history` | User | Query historical readings (`sensor_id`, `sensor_type`, `start_time`, `end_time`, `limit`, `offset`, `order`) + SQL stats |
| `GET` | `/api/alerts` | User | List alerts with filters (`severity`, `sensor_id`, `is_read`, `is_resolved`) |
| `GET` | `/api/alerts/active` | User | List unresolved alerts |
| `POST` | `/api/alerts/{alert_id}/read` | User | Mark alert as read/acknowledged |
| `POST` | `/api/alerts/{alert_id}/resolve` | User | Resolve alert |
| `GET` | `/api/camera/status` | User | Check and return camera availability & stream metadata |
| `GET` | `/api/config` | User | Get persisted runtime configuration |
| `PUT` | `/api/config` | Admin | Update & persist thresholds, cooldown, mock scenario, or camera settings |

### Error Envelope

All HTTP and validation errors return a consistent JSON structure:

```json
{
  "error": {
    "code": "http_404",
    "message": "Sensor 'temp-99' not found.",
    "details": null
  }
}
```

---

## 6. WebSocket `/ws`

Connect with a valid JWT via query string or `Authorization: Bearer <jwt>` header:

```text
ws://<host>:8000/ws?token=<access_token>
```

Invalid or missing tokens close with WebSocket code `1008`. Sending `"ping"` receives a `pong` event.

All server messages share this UTC JSON envelope:

```json
{
  "event": "<event_name>",
  "timestamp": "2026-12-09T13:35:00.123456+00:00",
  "data": {}
}
```

Supported events:
- `connection_established`: Sent immediately on connect (`username`, `role`, `hardware_mode`).
- `sensor_update`: Latest `SensorResponse` payload whenever a sensor reading updates or status changes.
- `alert_created`: Newly triggered `AlertResponse` payload.
- `alert_updated`: Updated `AlertResponse` payload after `/read` or `/resolve`.
- `device_status_changed`: `arduino-main` or `camera-main` status/error transition.
- `system_status_changed`: Triggered when runtime configuration changes via `PUT /api/config`.
- `pong`: Heartbeat response to client `ping`.

---

## 7. MOCK MODE vs. REAL HARDWARE MODE

### MOCK MODE (`HARDWARE_MODE=mock`)

- Runs completely without Arduino or camera hardware; never opens serial ports.
- Gas sensor readings use `unit="raw"` (no uncalibrated `ppm` claims).
- Switch scenarios at runtime via `PUT /api/config` (`{"mock_scenario": "critical_gas"}`) or `.env`:
  - `normal`: Safe temperature, humidity, raw gas, no motion.
  - `warning`: Exceeds warning thresholds for temperature, humidity, and gas.
  - `critical_gas`: Triggers `CRITICAL` gas threshold alert.
  - `motion`: Triggers `INFO` motion detection alert.
  - `disconnect`: Simulates Arduino link loss, marks sensors offline, emits `SYSTEM` alert.
  - `camera_offline`: Simulates camera unavailability and emits `SYSTEM` alert.

### REAL HARDWARE MODE (`HARDWARE_MODE=real`)

- Never generates mock sensor readings.
- Reads newline-delimited JSON from `ARDUINO_SERIAL_PORT` at `ARDUINO_BAUD_RATE`.
- Handles malformed lines, validation errors, timeouts (`ARDUINO_READ_TIMEOUT_SECONDS`), and automatic serial reconnection (`ARDUINO_RECONNECT_INTERVAL_SECONDS`).

#### Future Arduino Integration (Supported JSON Formats)

`parse_arduino_message()` accepts any of these newline-delimited JSON formats over serial:

1. **Readings list**:
   ```json
   {"device_id":"arduino-main","readings":[{"sensor_id":"temp-01","sensor_type":"temperature","value":23.4,"unit":"°C"},{"sensor_id":"gas-01","sensor_type":"gas","value":180,"unit":"raw"}]}
   ```
2. **Sensor map**:
   ```json
   {"device_id":"arduino-main","sensors":{"temp-01":{"type":"temperature","value":23.4},"motion-01":{"type":"motion","value":1}}}
   ```
3. **Compact object**:
   ```json
   {"temperature":23.4,"humidity":48.2,"gas_raw":180,"motion":0}
   ```

> Note: Gas sensors must report raw ADC/uncalibrated values (`unit="raw"`). Calibrated `ppm` units are rejected unless calibration support is explicitly added.

---

## 8. Running Automated Tests

```bash
cd raspberry-server/backend
.venv/bin/pytest -v
```
