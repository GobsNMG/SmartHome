# Inventar Funcționalități (`FEATURE_INVENTORY.md`)

**Legendă stări (strict conform standardului de audit):**
- `EXISTING` — implementată și verificată prin execuție/teste.
- `PARTIAL` — implementată parțial sau cu limitări funcționale/de securitate.
- `BROKEN` — implementată, dar defectă sau incompatibilă cu hardware-ul/contractul real.
- `MISSING` — nu există.
- `NEEDS_VERIFICATION` — codul există, dar nu poate fi confirmat fără toolchain Go, Raspberry Pi 4 sau hardware Arduino real.

---

## 1. Inventar `HackAtlonACIEE` (Sursă READ ONLY)

| # | Funcționalitate | Fișiere sursă | Stare | Note de verificare | Destinație finală |
|---|---|---|---|---|---|
| H-01 | Server HTTP Go + shutdown grațios | `main.go`, `server.go` | `NEEDS_VERIFICATION` | Cod complet; necesită Go `1.27.3` pentru compilare și `go test`. | `SmartHome/cmd/smarthome`, `internal/api` |
| H-02 | Comunicație USB Serial Arduino MEGA (`115200 8N1`, auto `/dev/ttyACM*`/`ttyUSB*`, `CommandGap=100ms`, auto-reconnect) | `link.go`, `link_test.go` | `NEEDS_VERIFICATION` | Depinde de Go + hardware Arduino MEGA. | `SmartHome/internal/serial` |
| H-03 | Parser telemetrie & protocol comenzi semnate (`seq`, `n`, anti-replay, `fnv16`/`hmac`) | `protocol.go`, `protocol_test.go`, `sketch_dec9a.ino` | `PARTIAL` / `NEEDS_VERIFICATION` | Logica există + teste pe `testdata/arduino_frames.txt`; lipsesc limite fizice pentru `t`/`h`; `fnv16` nu este MAC criptografic. | `SmartHome/internal/serial` |
| H-04 | Citire senzori reali: DHT11 (`t`, `h`, `null`), MQ gaz (`< 100`), PIR (`A3`), RFID (`MFRC522`) | `home.go`, `sketch_dec9a.ino` | `NEEDS_VERIFICATION` | Semantica hardware corectă (`gas < 100`, `t >= 40°C`). | `SmartHome/internal/hub` |
| H-05 | Siguranță gaz & incendiu (taie încălzire, ventilație max, ușa nu se deschide automat, păstrează lockdown) | `home.go`, `appliances.go`, `home_test.go` | `NEEDS_VERIFICATION` | Logica critică de siguranță prezentă și acoperită în teste Go. | `SmartHome/internal/hub` |
| H-06 | Acces RFID + Lockdown (autoritate Pi, 3 tag-uri necunoscute/min → lockdown, PIN release) | `home.go`, `users.go` | `NEEDS_VERIFICATION` | Stocat în `data/users.json` (`0600`); PIN SHA-256 simplu. | `SmartHome/internal/hub`, `internal/storage` |
| H-07 | Detecție intrus (AWAY + exit delay + PIR + fuziune cameră/AI) | `home.go`, `home_test.go` | `NEEDS_VERIFICATION` | Ignoră PIR din `ExitDelay`; atașează snapshot cu boxe AI. | `SmartHome/internal/hub` |
| H-08 | Cameră Raspberry Pi (`rpicam-vid` MJPEG, splitter JPEG, grid luma `64x48`, snapshot max 200) | `camera.go`, `camera_test.go` | `NEEDS_VERIFICATION` | Necesită `rpicam-vid` pe RPi 4. `/api/camera.jpg` nu apelează `Watch()`. | `SmartHome/internal/camera` |
| H-09 | AI person detection on-device (`YOLOX-nano` ONNX, runner pur Go Cortex-A72) | `person.go`, `person_model.go`, `nn.go`, `onnx.go`, `setup-ai.sh` | `NEEDS_VERIFICATION` | Fără dependențe native/Python; necesită model descărcat SHA-256 + Go. | `SmartHome/internal/camera` |
| H-10 | API REST + SSE (`/api/state`, `/api/stream`, `/api/alerts`, `/api/events`, `/api/camera.*`, `/api/snapshots/{name}`, POST control) | `server.go`, `server_test.go` | `PARTIAL` | Funcțional ca bază; lipsesc `/api/history`, `/api/health`, `/api/auth/*`, `/api/alerts/{id}/read|resolve`. | `SmartHome/internal/api` |
| H-11 | Interfață web kiosk (`800x480` touch, auto-reload SSE `hello`, PIN pad, tastatură virtuală) | `web/index.html`, `web/app.js`, `web/style.css` | `PARTIAL` | Fără grafice istoric, fără panou diagnostic RPi/backend, bazată pe loopback bypass. | `SmartHome/web/` (modernizat în Faza 4) |
| H-12 | Simulator Arduino (`-sim`) & self-test replay/spoof | `sim.go`, `sim_test.go`, `home.go` | `NEEDS_VERIFICATION` | Util pentru testare integrată fără hardware. | `SmartHome/internal/serial` |
| H-13 | Jurnal evenimente & alerte (`events.jsonl`, ring 500) | `events.go` | `PARTIAL` | Fără rotație pe disc, fără stare `is_read`/`is_resolved`. | `SmartHome/internal/events`, `internal/storage` |
| H-14 | Securitate HTTP (loopback bypass, token static unic, `?token=`, CSRF `X-Smarthome: 1`) | `server.go`, `main.go` | `PARTIAL` / `BROKEN` (security) | Loopback bypass nesigur cu tunel SSH/proxy; token static fără expirare/revocare; defaults PIN/cheie periculoase. | Înlocuit în `SmartHome/internal/auth` + `internal/api` |
| H-15 | Servicii Linux & scripturi RPi (`smarthome.service`, `smarthome-time.service`, `kiosk.sh`, `settime.sh`) | `smarthome.service`, `kiosk.sh`, `settime.sh` | `PARTIAL` | Căi hardcodate `/home/admin/aciee/HackAtlonACIEE`, rulează ca `User=admin`. | `SmartHome/deploy/`, `SmartHome/scripts/` |
| H-16 | Persistență SQLite time-series senzori (`1h`/`24h`/`7d`/`30d`) | — | `MISSING` | Nu există în `HackAtlonACIEE`. | `SmartHome/internal/storage` |

---

## 2. Inventar `SmartHome` (Stare Curentă — Legacy Python & Node Stub)

| # | Funcționalitate | Fișiere sursă | Stare | Note de verificare | Decizie migrare |
|---|---|---|---|---|---|
| S-01 | Schelet Node.js (`DashBoard`) | `index.js`, `package.json` | `BROKEN` / nefolosit | Doar `console.log`; nu face parte din serverul RPi. | Păstrat până la planul de curățare/arhivare |
| S-02 | Persistență SQLite WAL (7 tabele: `devices`, `sensors`, `sensor_readings`, `alerts`, `system_events`, `users`, `configurations`) | `raspberry-server/backend/app/database/*` | `EXISTING` | Verificat cu `pytest` (24 passed). | Conceptul și schema optimizată se migrează în Go (`internal/storage`) |
| S-03 | Autentificare JWT + `bcrypt` + RBAC (`admin`/`viewer`) + fail-fast secret prod | `app/core/security.py`, `app/core/config.py`, `app/api/auth.py` | `PARTIAL` | Funcțional (`test_auth.py`), dar fără refresh/revocare token și fără rate limiting pe login. | Reimplementat complet și securizat în Go (`internal/auth`) |
| S-04 | Istoric time-series cu filtrare, paginare și agregări SQL (`min`/`max`/`avg`) | `app/services/history_service.py`, `app/api/history.py` | `PARTIAL` | Verificat prin teste; `prune_old_readings()` există dar nu este apelat periodic. | Reimplementat în Go (`GET /api/history` + retenție automată) |
| S-05 | Motor alerte (cooldown, deduplicare, `/read`, `/resolve`) | `app/services/alert_service.py`, `app/api/alerts.py` | `EXISTING` | Verificat prin `test_alerts.py`. | Reimplementat în Go, sincronizat cu alertele hardware reale |
| S-06 | Evaluare praguri gaz | `app/core/config.py`, `app/services/alert_service.py` | `BROKEN` (hardware) | Praguri inversate (`>= 300` warning, `>= 600` critical) față de senzorul MQ real (`< 100`). | **Nu se migrează**; se păstrează `< 100` din `HackAtlonACIEE` |
| S-07 | Comunicație Arduino PySerial JSON generic | `app/hardware/arduino_service.py` | `BROKEN` (hardware) | Nu suportă protocolul `sketch_dec9a.ino` (`seq`, `sig`, comenzi semnate, RFID, releu). | Înlocuit de `internal/serial` din Go |
| S-08 | Serviciu cameră (TCP probe) | `app/hardware/camera_service.py` | `PARTIAL` | Doar TCP reachability; zero video/snapshot/AI. | Înlocuit de `internal/camera` din Go (`rpicam-vid` + YOLOX) |
| S-09 | WebSocket `/ws` autentificat | `app/websocket/manager.py`, `app/main.py` | `EXISTING` | Verificat în `test_websocket.py`; nu este necesar alături de SSE. | Înlocuit de SSE `/api/stream` în Go |
| S-10 | Backend Go, Kiosk, Deploy RPi, VPN, Firewall, Backup, Docs | — | `MISSING` | De construit în Fazele 2–8. | Nucleul noului `SmartHome` |

---

## 3. Inventar `SmarHomeApp` (Aplicație Mobilă + Legacy Backend)

| # | Funcționalitate | Fișiere sursă | Stare | Note de verificare | Acțiune în Faza 7 |
|---|---|---|---|---|---|
| M-01 | Navigație Expo Router (6 tab-uri + `/kiosk`) & Teme Dark/Light | `mobile/app/_layout.tsx`, `app/(tabs)/_layout.tsx`, `src/theme/theme.ts` | `EXISTING` | `tsc --noEmit` trece; structură completă. | Păstrat integral |
| M-02 | Ecran Dashboard (gauge-uri, carduri senzori, status RPi/Arduino, banner critic, sumar securitate read-only) | `mobile/app/(tabs)/index.tsx` | `EXISTING` | Afișează și `piTelemetry` read-only. | Conectat la clientul unic REST + SSE |
| M-03 | Ecran Senzori (Temp, Umiditate, Gaz raw `< 100`, Mișcare PIR/CAM/AI, grafice 24h) | `mobile/app/(tabs)/sensors.tsx` | `PARTIAL` | Graficele 24h și pragurile sunt locale în modul Pi; panou Mock apare în modul `backend_api`. | Conectat la `/api/history` real; izolare/eliminare mock în producție |
| M-04 | Ecran Cameră (preview, fullscreen, AI overlay, scor mișcare, snapshot intrus) | `mobile/app/(tabs)/camera.tsx`, `src/hooks/useCamera.ts` | `PARTIAL` | Pollează `camera.jpg` la 1s cu `?token=`; overlay AI lipsă în fullscreen; nu activează AI `Watch()` pe Pi. | Header `Authorization` / ticket sigur; fix fullscreen AI overlay; aliniere `Watch()` |
| M-05 | Ecran Alerte (KPI, filtre, Mark Read / Resolve / Mark All Read, notificări locale Expo) | `mobile/app/(tabs)/alerts.tsx`, `src/services/notificationService.ts` | `PARTIAL` | Read/resolve doar în RAM în modul Pi; lipsește `'raspberry_pi'` din `SENSOR_FILTERS`. | Persistare pe server via `/api/alerts/{id}/read|resolve` + `/read-all`; adăugare filtru |
| M-06 | Ecran Istoric (`1H`/`24H`/`7D`/`30D`, grafice + loguri Motion/System/Alerts) | `mobile/app/(tabs)/history.tsx` | `PARTIAL` | Doar max 500 puncte în RAM în modul Pi. | Conectat la `GET /api/history` (SQLite pe Pi) |
| M-07 | Ecran Setări & Conexiune | `mobile/app/(tabs)/settings.tsx`, `src/context/SettingsContext.tsx` | `PARTIAL` | Dual provider confuz (`raspberry_pi_ssh` vs `backend_api`), `http://` hardcodat, token salvat în `AsyncStorage`, toggle `offlineFallbackEnabled` (mock). | Profiluri clare Emulator / LAN / VPN (HTTPS), ecran Login/Sesiune, `expo-secure-store`, fără mock ascuns |
| M-08 | Parser & client Raspberry Pi Go Hub | `src/services/raspberry/*`, `tests/raspberryPiIntegration.test.ts` | `PARTIAL` | 7/7 teste trec; dar folosește polling la 1.5s în loc de SSE și `?token=` pe imagini. | Consolidat într-un singur `apiClient` + `sseClient` |
| M-09 | Client `backend_api` (`api.ts`, `websocket.ts`, `BackendApiProvider.ts`) | `src/services/api.ts`, `websocket.ts`, `providers/BackendApiProvider.ts` | `BROKEN` (față de `SmartHome`) | Fără JWT; scheme/rute incompatibile cu `SmartHome`; `BackendApiProvider` este dead code. | Înlocuit de clientul unic Go API + SSE |
| M-10 | Stocare securizată tokenuri (`expo-secure-store`), flux login/refresh/logout, SSE real-time, suport HTTPS | — | `MISSING` | `expo-secure-store` nu este instalat; lipsește fluxul de autentificare și SSE. | Implementat în Faza 7 |
| M-11 | `SmarHomeApp/backend` (FastAPI + `aiosqlite` neautentificat) | `backend/app/*`, `backend/tests/test_api.py` | `EXISTING` (legacy, nesecurizat) | 8/8 teste trec; **zero autentificare**, gaz `>= 400`, baud `9600`. | Legacy — neutilizat în producție; păstrat până la arhivare aprobată |
| M-12 | Script tunel SSH dev (`scripts/pi-ssh-tunnel.sh`) | `scripts/pi-ssh-tunnel.sh` | `PARTIAL` | Funcțional ca utilitar dev, dar `LOCAL_BIND=0.0.0.0` expune tunelul în LAN-ul PC-ului. | Păstrat pentru dev cu implicit recomandat `127.0.0.1` + auth obligatorie pe server |
