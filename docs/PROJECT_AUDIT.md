# Smart Home — Audit Complet al Proiectelor (`PROJECT_AUDIT.md`)

**Data auditului:** 2026-12-10  
**Faza:** Faza 1 (Audit Read-Only) → consolidat în Faza 2 (Documentare și Arhitectură)  
**Rol:** Referință tehnică bazată exclusiv pe codul sursă, configurațiile și testele executate local (fără presupuneri despre hardware neconectat).

---

## 1. Prezentare Generală a Celor Trei Directoare

| Director | Rol în arhitectura finală | Stack actual identificat | Stare Git |
|---|---|---|---|
| `/home/stefan/projects/HackAtlonACIEE` | **Sursă READ ONLY** (nucleu hardware & Go de referință) | Go `1.27.3` (`golang.org/x/sys v0.51.0`), Arduino C++ (`sketch_dec9a.ino`), HTML/CSS/JS vanilla (`web/`), Bash, systemd | Branch `main` aliniat cu `origin/main` (`63f227e`); doar `.idea/` untracked |
| `/home/stefan/projects/SmartHome` | **PROIECT 1 — Server central RPi 4 + Interfață locală Kiosk** | Momentan: stub Node.js (`index.js`, `package.json`) + backend legacy Python `3.14` / FastAPI + SQLAlchemy + SQLite (`raspberry-server/backend`) | **Niciun commit încă** (`master`); fișiere `.idea/`, `index.js`, `package.json` staged/modificate; `raspberry-server/` untracked; **fără `.gitignore` la rădăcină** |
| `/home/stefan/projects/SmarHomeApp` | **PROIECT 2 — Aplicație mobilă Android/iOS (separată)** | Expo `~58.1.2` / React Native `0.88.1` / Expo Router `~58.0.35` / TypeScript `~6.0.3` (`mobile/`) + backend prototip legacy Python FastAPI + `aiosqlite` (`backend/`) + script tunel SSH (`scripts/pi-ssh-tunnel.sh`) | **Niciun commit încă** (`master`); `.idea/.gitignore`, `index.js` (șters local `AD`), `package.json` (`AM`) staged; `.gitignore`, `README.md`, `backend/`, `mobile/`, `scripts/` untracked |

---

## 2. Constrângeri de Mediu și Teste Verificate Local

### 2.1 Toolchain disponibil pe hostul WSL
- **Python:** `/usr/bin/python3` + medii virtuale Python `3.14` în `SmartHome/raspberry-server/backend/.venv` și `SmarHomeApp/backend/.venv`.
- **Node.js / npm:** instalate (folosite pentru `tsc` și testele mobile Node).
- **Go:** **NU este instalat** pe acest host WSL (`which go` și căutarea în `/usr`, `/opt`, `/home`, `/snap` au returnat gol). Instalarea Go `1.27.3` (direct sau prin `mise`) este o precondiție obligatorie pentru Faza 3.
- **Hardware fizic:** Raspberry Pi 4, Arduino MEGA 2560, DHT11, senzor MQ gaz, PIR, cititor RFID RC522, releu ușă și modul cameră CSI **nu sunt conectate** la mediul de audit. Testele hardware sunt marcate explicit `NEEDS_VERIFICATION`.

### 2.2 Verificări read-only executate
| Proiect | Comandă executată | Rezultat real | Observații |
|---|---|---|---|
| `HackAtlonACIEE` | `go test ./...` | **Neexecutat** | Lipsește binar `go` pe host; codul conține 9 fișiere `*_test.go` + `testdata/arduino_frames.txt` și `testdata/two_frames.mjpg`. |
| `SmartHome/raspberry-server/backend` | `.venv/bin/pytest -p no:cacheprovider -q tests` | **24 passed** (7.46s) | Validează doar backend-ul legacy Python (mock + PySerial mockat), nu protocolul real Arduino MEGA. |
| `SmarHomeApp/mobile` | `npx tsc --noEmit` | **Exit 0** (0 erori TS) | Tipurile compilează curat. |
| `SmarHomeApp/mobile` | `npx tsc -p tsconfig.test.json && node --test /tmp/smarthome-mobile-tests/tests/*.test.js` | **7/7 passed** (2.63s) | Validează `SensorDataParser`, `SSHConnectionManager` și `RealtimeSensorService` contra unui HTTP server mock în memorie. |
| `SmarHomeApp/backend` | `.venv/bin/pytest -p no:cacheprovider -q tests` | **8 passed** (0.34s) | Validează prototipul legacy Python neautentificat. |

---

## 3. Analiză Detaliată pe Proiect

### 3.1 `HackAtlonACIEE` (READ ONLY)
Reprezintă implementarea reală și funcțională testată pe hardware (Arduino MEGA + Raspberry Pi 4):
- **Intrare & wiring (`main.go`):** flag-uri CLI (`-addr`, `-serial`, `-baud`, `-sim`, `-data`, `-sig`, `-unlock-ms`, `-exit-delay`, `-gas-alarm-below`, `-temp-alarm-above`, `-rfid-authority`, `-camera`, `-cam-width`, `-cam-height`, `-cam-fps`, `-motion-threshold`, `-person-model`, `-person-threshold`, `-ai-threads`), env vars `SMARTHOME_SIG_KEY` și `SMARTHOME_PIN`, shutdown grațios pe `SIGINT`/`SIGTERM`, coalescere push-uri SSE (`160ms` / ~6 push/s).
- **Protocol serial (`protocol.go`, `sketch_dec9a.ino`):**
  - **Arduino → Pi:** JSON-lines la `115200 8N1`, la fiecare `250ms` și imediat la evenimente:
    `{"seq":142,"pir":1,"t":22.5,"h":46.0,"gas":155,"rfid":"NONE","relay":0,"trigger":"INIT","lockdown":0,"sig":"9f3a"}`
  - Semnătura `sig` (ultimul câmp obligatoriu) acoperă `seq|pir|t|h|gas|rfid|relay|trigger|lockdown` prin `fnv16` (16 biți, cu cheie `SHARED_SECRET`) sau `hmac` (primii 2 bytes din HMAC-SHA256, neactivat în sketch).
  - **Pi → Arduino:** comenzi semnate `UNLOCK`, `LOCK`, `LOCKDOWN` cu câmp de prospețime `"n"` (ultimul `seq` valid, fereastră 40 frame-uri, strict crescător).
- **Legătură serială (`link.go`):** POSIX termios raw (`golang.org/x/sys/unix`, `O_NONBLOCK`), auto-detecție `/dev/ttyACM*`/`/dev/ttyUSB*`, reconectare automată, coadă comenzi cu `CommandGap = 100ms` (pentru a preveni overflow-ul buffer-ului RX de 64 bytes al MEGA), prefix `\n` pentru delimitarea liniilor, `freshSeq` cu așteptare max `1s`.
- **Logica centrală (`home.go`):**
  - Anti-replay pe `seq` (permite reset la `seq <= 3` doar după pauză `> 800ms` sau redeschidere port).
  - **Gaz (`GAS_PIN=A0`, MQ analog inversat):** aer curat `~1017`, urgență la trigger `GAS_EMERGENCY` sau 3 citiri consecutive `< 100`. Taie și blochează încălzirea mock, pornește ventilația la max (viteza 3), **nu deschide niciodată ușa** și menține lockdown-ul.
  - **Incendiu (`temp >= 40°C`):** 3 citiri consecutive `>= TempAlarmAbove` (implicit `40°C`) → taie și blochează încălzirea, banner `HIGH TEMPERATURE`, nu atinge ușa. Se resetează după 20 citiri `< limit - 2°C` și minim `15s`.
  - **PIR & Intrus (`AWAY` mode):** după `ExitDelay` (`15s`), mișcare PIR sau persoană detectată în mișcare de AI → alarmă `INTRUDER`, snapshot cu bounding boxes, aprindere lumini mock, activare `LOCKDOWN`. Mișcarea din timpul `ExitDelay` este ignorată.
  - **RFID (`MFRC522`):** autoritate pe Pi (`users.json`), 3 tag-uri necunoscute într-un minut → `LOCKDOWN` automat + snapshot; re-armare cu `LOCK` la refuz pentru ca același tag să poată fi citit din nou.
  - **Retry comenzi:** `UNLOCK`/`LOCK` neconfirmate în `600ms` se retransmit o dată; expiră și se loghează după `3s`; `LOCKDOWN` se sincronizează până la 5 încercări la `2s`.
- **Cameră & AI (`camera.go`, `person.go`, `person_model.go`, `nn.go`, `onnx.go`):**
  - Proces `rpicam-vid` MJPEG (`640x480 @ 10 fps`), splitter JPEG `FF D8 .. FF D9`.
  - Detecție mișcare pe grid luma `64x48` (background adaptiv, filtru salt iluminare `>= 60%`, 2 frame-uri consecutive).
  - Motor neural pur Go (`nn.go` + `onnx.go`) pentru **YOLOX-nano** (`ai/yolox_nano.onnx`, SHA-256 verificat în `setup-ai.sh`, inferență `416x320` pe 2 thread-uri, fără ONNX Runtime care eșuează pe Cortex-A72).
  - Snapshot-uri salvate în `data/snapshots/` (`0600`), păstrate maxim 200 fișiere.
- **API & Interfață locală (`server.go`, `web/`):**
  - Interfață web kiosk `800x480` încorporată (`//go:embed web`), fără framework JS, auto-reload via hash `webVersion` în SSE `hello`.
  - Rute `GET`: `/api/state`, `/api/stream` (SSE), `/api/events`, `/api/alerts`, `/api/camera.jpg`, `/api/camera.mjpg`, `/api/snapshots/{name}`.
  - Rute `POST`: control ușă, securitate, electrocasnice mock, enrollment/ștergere/activare utilizatori RFID, injecție simulator (`-sim`).
- **Persistență & servicii:** `data/events.jsonl` (ring 500 + append nelimitat), `data/users.json` (atomic rename), `data/api_token` (`0600`), `smarthome.service`, `smarthome-time.service`, `smarthome-kiosk.desktop`, `kiosk.sh`, `settime.sh`.

### 3.2 `SmartHome` (Stare Curentă — Pre-Migrare)
- Rădăcina conține doar `index.js` și `package.json` (`"name": "DashBoard"`), artefacte de inițializare nefolosite.
- `raspberry-server/backend/` este un server **Python FastAPI** independent cu:
  - SQLite WAL (`devices`, `sensors`, `sensor_readings`, `alerts`, `system_events`, `users`, `configurations`).
  - Autentificare JWT (`HS256`, `bcrypt`, `admin`/`viewer`, fail-fast în `production` dacă lipsește `JWT_SECRET_KEY`).
  - Istoric SQLite (`/api/sensors/history`) cu agregări SQL (`count`, `min`, `max`, `avg`) și metodă neapelată `prune_old_readings`.
  - Motor alerte cu cooldown, deduplicare și acțiuni `/read`, `/resolve`.
  - WebSocket `/ws` autentificat cu JWT.
- **Probleme majore pentru producție:**
  - Zero cod Go și zero integrare cu protocolul real Arduino MEGA (`sketch_dec9a.ino`).
  - Praguri de gaz **inversate** (`GAS_WARNING_THRESHOLD=300`, `GAS_CRITICAL_THRESHOLD=600`, alarmă la `>=`), incompatibile cu senzorul real MQ (`< 100`).
  - `CameraService` nu capturează imagini și nu servește video (face doar TCP connect probe).
  - Contract API complet diferit de `SmarHomeApp/mobile`.

### 3.3 `SmarHomeApp` (Aplicație Mobilă + Prototip Backend)
- **`mobile/`:** Aplicație Expo/React Native/TypeScript bine structurată vizual (6 tab-uri: Dashboard, Sensors, Camera, Alerts, History, Settings + `/kiosk`), temă dark/light, componente reutilizabile (`CircularGauge`, `SensorCard`, `SensorLineChart`, `AlertCard`, `ConnectionBanner`, `StatusBadge`).
  - Are două stive de rețea paralele:
    1. `raspberry_pi_ssh` (implicit în `connectionConfig.ts`): comunică cu Go Hub din `HackAtlonACIEE` prin **polling HTTP la 1.5s** (`GET /api/state`, `/api/alerts`, `/api/events`), știe semantica reală gaz `< 100`, fire alarm `>= 40°C`, AI boxes și snapshot-uri.
    2. `backend_api`: comunică fără autentificare cu prototipul `SmarHomeApp/backend` (REST + WebSocket `/ws`) + `LocalMockDataService` ca fallback offline.
- **`backend/`:** Al treilea backend Python FastAPI + `aiosqlite`, complet neautentificat, prag gaz inversat (`>= 400`), baudrate implicit greșit (`9600`), fără integrare Arduino MEGA/cameră.
- **`scripts/pi-ssh-tunnel.sh`:** Tunel SSH local dev `0.0.0.0:8080 -> 127.0.0.1:8080` pe `admin@192.168.0.103`.

---

## 4. Incompatibilități Critice Identificate

1. **Trei contracte API diferite:** `HackAtlonACIEE` (Go REST + SSE), `SmartHome/raspberry-server/backend` (FastAPI + JWT + `/ws` cu `{event, data}`), `SmarHomeApp/backend` (FastAPI fără auth + `/ws` cu `{type}`).
2. **Aplicația mobilă nu poate vorbi cu `SmartHome/raspberry-server/backend`:** rute diferite (`/api/settings` vs `/api/config`, `/api/history` vs `/api/sensors/history`), scheme JSON diferite (`sensors` map vs array), lipsă login JWT în mobil.
3. **Praguri gaz contradictorii:** `HackAtlonACIEE` (`< 100`) vs `SmartHome` Python (`>= 600`) vs `SmarHomeApp/backend` (`>= 400`).
4. **Polling mobil vs SSE:** `SmarHomeApp/mobile` ignoră `GET /api/stream` și face 3 cereri HTTP la fiecare `1.5s`.
5. **AI inactiv la vizualizare mobilă:** `camera.tsx` cere `GET /api/camera.jpg` la `1s`, dar `HackAtlonACIEE/server.go` apelează `cam.Watch()` doar pe `/api/camera.mjpg` → AI-ul nu pornește în modul `HOME` când te uiți din telefon.
6. **Istoric și alerte efemere în modul Pi:** `HackAtlonACIEE` nu are istoric SQLite și nici persistare `is_read`/`is_resolved`, deci mobilul pierde graficele și starea alertelor la închidere.

---

## 5. Fișiere de Configurare și Șabloane de Secrete (Fără Valori Expuse)

Niciun secret real (`.env`, `secret.h`, `data/api_token`, `data/users.json`) nu a fost găsit pe disc sau în Git în cele trei proiecte. Șabloanele identificate sunt:
- `/home/stefan/projects/HackAtlonACIEE/smarthome.env.example` — definește `SMARTHOME_PIN`, `SMARTHOME_SIG_KEY`, `SMARTHOME_ADDR`.
- `/home/stefan/projects/HackAtlonACIEE/secret.h.example` — definește constanta C `SHARED_SECRET` pentru sketch-ul Arduino.
- `/home/stefan/projects/SmartHome/raspberry-server/backend/.env.example` — definește `JWT_SECRET_KEY`, `ADMIN_USERNAME`, `ADMIN_PASSWORD` și parametri DB/serial/praguri.
- `/home/stefan/projects/SmarHomeApp/backend/.env.example` — definește parametri legacy backend prototip.

---

## 6. Starea Git Detaliată (Pre-Checkpoint)

| Proiect | Staged | Modificat (Unstaged) | Untracked | Risc fără `.gitignore` corect |
|---|---|---|---|---|
| `HackAtlonACIEE` | *(nimic)* | *(nimic)* | `.idea/` | Read-only; nu se modifică. |
| `SmartHome` | `.idea/.gitignore`, `.idea/SmartHome.iml`, `.idea/modules.xml`, `.idea/vcs.xml`, `index.js`, `package.json` | `.idea/modules.xml`, `package.json` | `.idea/.name`, `raspberry-server/` (conține `.venv/`, `.pytest_cache/` ignorate doar prin `.gitignore` intern) | Lipsa `.gitignore` la rădăcină riscă introducerea `.idea/`, `data/`, `bin/`, `ai/`, `.env`, `*.db*`. |
| `SmarHomeApp` | `.idea/.gitignore`, `index.js` (`AD` șters local), `package.json` (`AM`) | `index.js`, `package.json` | `.gitignore`, `.idea/*`, `README.md`, `backend/`, `mobile/`, `scripts/` | `.gitignore` din rădăcină nu exclude `.idea/` (inclusiv `.idea/caches/`). |

Planul exact de checkpoint sigur este documentat în [MIGRATION_PLAN.md](./MIGRATION_PLAN.md).
