# Arhitectura Sistemului Smart Home (`ARCHITECTURE.md`)

**Scop:** Definirea arhitecturii țintă cu **exact două proiecte independente** (`SmartHome` și `SmarHomeApp`), păstrând `HackAtlonACIEE` exclusiv ca sursă `READ ONLY`.

---

## 1. Principiul Celor Două Proiecte

| Proiect | Locație | Responsabilitate exclusivă | Ce NU aparține aici |
|---|---|---|---|
| **Proiect 1: `SmartHome`** | `/home/stefan/projects/SmartHome` | Server autonom pe **Raspberry Pi 4**: backend Go (REST + SSE), comunicație USB Serial cu Arduino MEGA, cameră RPi + AI YOLOX-nano, SQLite WAL, autentificare/RBAC, **interfața locală Kiosk** (`web/` încorporată), configurări systemd/VPN/firewall/proxy/backup și documentație. | Cod Expo / React Native; backend-uri Python paralele în producție. |
| **Proiect 2: `SmarHomeApp`** | `/home/stefan/projects/SmarHomeApp` | Aplicația mobilă **Android/iOS** (Expo, React Native, Expo Router, TypeScript) orientată pe **monitorizare**: Dashboard, Senzori, Cameră, Alerte, Istoric, Setări & Conexiune. | Backend Go sau copie de backend server; comenzi de control ușă/electrocasnice/armare (fără cerință explicită). |
| **Referință: `HackAtlonACIEE`** | `/home/stefan/projects/HackAtlonACIEE` | **READ ONLY** — referință funcțională, sursă de migrare pentru nucleul Go, sketch Arduino (`sketch_dec9a.ino`) și capturi hardware de test. | Nicio modificare. |

---

## 2. Arhitectura de Comunicație (Autonomă pe Raspberry Pi 4)

Raspberry Pi 4 funcționează complet autonom, fără să depindă de calculatorul personal. API-ul nu este expus direct pe internet (fără port forwarding public pentru HTTP/HTTPS API sau SSH administrativ).

```text
┌─────────────────────────────────────┐
│   APLICAȚIE MOBILĂ (SmarHomeApp)    │
│   Expo / React Native / TypeScript  │
│   • expo-secure-store (tokenuri)    │
│   • REST + SSE cu Bearer Auth       │
└──────────────────┬──────────────────┘
                   │
     ┌─────────────┴──────────────────────────┐
     │  Acces extern: WireGuard VPN (wg0)     │
     │  Acces LAN: rețea locală + HTTPS       │
     │  Dev temporar: SSH local tunnel        │
     └─────────────┬──────────────────────────┘
                   │ HTTPS (TLS validat, fără skip-verify)
                   ▼
┌──────────────────────────────────────────────────────────────────────┐
│                         RASPBERRY PI 4 (ARM64)                       │
│                                                                      │
│  ┌──────────────────────────────┐   ┌─────────────────────────────┐  │
│  │ Reverse Proxy TLS local      │   │ Monitor local / Touchscreen │  │
│  │ (Caddy / Nginx pe LAN & wg0) │   │ Chromium Kiosk (kiosk.sh)   │  │
│  │ • TLS termination            │   │ • Sesiune dedicată Kiosk    │  │
│  │ • X-Forwarded-* controlat    │   │ • Cookie HttpOnly+Strict    │  │
│  └──────────────┬───────────────┘   └──────────────┬──────────────┘  │
│                 │ HTTP doar pe 127.0.0.1:8080      │                 │
│                 └────────────────┬─────────────────┘                 │
│                                  ▼                                   │
│  ┌────────────────────────────────────────────────────────────────┐  │
│  │              BACKEND GO UNIC (SmartHome / cmd/smarthome)       │  │
│  │                                                                │  │
│  │  • internal/api      REST + SSE (/api/stream) + embed web/     │  │
│  │  • internal/auth     Argon2id/bcrypt, JWT/sesiuni, RBAC, RL    │  │
│  │  • internal/hub      Logica locală: gaz, foc, PIR, RFID, ușă   │  │
│  │  • internal/events   Bus evenimente & motor alerte/cooldown    │  │
│  │  • internal/storage  SQLite WAL: istoric, alerte, users, audit │  │
│  │  • internal/monitor  Stare RPi 4 (CPU/RAM/temp/disk) & health  │  │
│  │  • internal/serial   USB Serial 115200 8N1 + protocol + sim    │  │
│  │  • internal/camera   rpicam-vid MJPEG + motion + YOLOX pur Go  │  │
│  └──────────────────────────┬───────────────────────┬─────────────┘  │
│                             │ USB Serial (ttyACM*)  │ CSI / libcamera│
└─────────────────────────────┼───────────────────────┼────────────────┘
                              ▼                       ▼
                  ┌──────────────────────┐   ┌──────────────────────┐
                  │  ARDUINO MEGA 2560   │   │  CAMERA RASPBERRY PI │
                  │  (sketch_dec9a.ino)  │   │  (rpicam-vid MJPEG)  │
                  └──────────┬───────────┘   └──────────────────────┘
                             │
         ┌───────────┬───────┼───────┬───────────┐
         ▼           ▼       ▼       ▼           ▼
       DHT11      MQ Gaz    PIR    RC522     Releu Ușă
      (t, h)     (<100!)   (A3)   (SPI)       (A1)
```

---

## 3. Structura Modulară a Proiectului `SmartHome`

Structura păstrează coeziunea codului din `HackAtlonACIEE` fără supra-fragmentare în micro-pachete artificiale:

```text
SmartHome/
├── cmd/
│   └── smarthome/
│       └── main.go               # Entrypoint, wiring dependințe, lifecycle & graceful shutdown
├── internal/
│   ├── config/
│   │   ├── config.go             # Config env/flag, validare fail-fast în production
│   │   └── config_test.go
│   ├── auth/
│   │   ├── auth.go               # Password hashing (bcrypt/Argon2id), tokenuri cu TTL, refresh/revocare
│   │   ├── rbac.go               # Roluri (viewer, kiosk, admin) și permisiuni per operație
│   │   ├── ratelimit.go          # Rate limiter per IP/cont + protecție brute-force login & PIN
│   │   └── auth_test.go
│   ├── serial/
│   │   ├── protocol.go           # ParseFrame (cu limite fizice!), VerifyCommand, fnv16/hmac
│   │   ├── link.go               # POSIX raw 115200 8N1, auto-reconnect, CommandGap 100ms, freshSeq
│   │   ├── sim.go                # SimArduino (doar cu flag explicit -sim în dev/test)
│   │   └── *_test.go
│   ├── camera/
│   │   ├── camera.go             # rpicam-vid MJPEG, splitJPEG, motion 64x48, Watch() + Viewer lease, snapshots
│   │   ├── person.go             # PersonWatch + pre/post-procesare YOLOX
│   │   ├── person_model.go       # Loader YOLOX-nano 416x320
│   │   ├── nn.go                 # Runner neural pur Go (compatibil Cortex-A72 ARM64)
│   │   ├── onnx.go               # Parser protobuf ONNX minimal
│   │   └── *_test.go
│   ├── storage/
│   │   ├── sqlite.go             # Deschidere SQLite WAL, migrări schema, PRAGMA-uri siguranță
│   │   ├── history.go            # Inserare eșantionată sensor_readings, query 1h/24h/7d/30d, pruning retenție
│   │   ├── alerts.go             # Persistență alerte, cooldown, deduplicare, read/resolve/read-all
│   │   ├── users.go              # Persistență utilizatori API + sesiuni/revocări + audit_logs
│   │   ├── rfid_users.go         # Rezidenți RFID (compatibil cu migrarea din data/users.json)
│   │   └── *_test.go
│   ├── events/
│   │   ├── events.go             # EventLog (compatibil JSONL opțional + SQLite) și pub/sub către SSE
│   │   └── events_test.go
│   ├── hub/
│   │   ├── home.go               # Decizii locale: gaz (<100), incendiu (>=40°C), PIR/AI intrus, RFID, lockdown
│   │   ├── appliances.go         # Electrocasnice simulate (inhibare gaz/incendiu)
│   │   └── home_test.go
│   ├── monitor/
│   │   ├── system.go             # Colectare metrici RPi 4 (/proc/meminfo, /sys/class/thermal, disk, uptime, go runtime)
│   │   └── system_test.go
│   └── api/
│       ├── server.go             # Router Go 1.22+ ServeMux, timeouts diferențiate JSON vs streaming
│       ├── middleware.go         # Auth Bearer/Cookie, RBAC, CORS restrictiv, CSP/headers, MaxBytes, AuditLog
│       ├── handlers_auth.go      # /api/auth/login, /refresh, /logout, /me, /kiosk-session, /media-ticket
│       ├── handlers_monitor.go   # /api/health, /api/state, /api/alerts*, /api/events, /api/history
│       ├── handlers_camera.go    # /api/camera.jpg, /api/camera.mjpg, /api/snapshots/{name} (limite conexiuni)
│       ├── handlers_control.go   # Rute locale kiosk/admin (/api/door/*, /api/security/*, /api/appliances/*, /api/users/*)
│       ├── sse.go                # Hub SSE (/api/stream) cu limită clienți, coalescere și heartbeat
│       └── server_test.go
├── web/                          # Interfața locală Kiosk încorporată (go:embed)
│   ├── embed.go                  # //go:embed index.html app.js style.css
│   ├── index.html
│   ├── app.js
│   └── style.css
├── deploy/
│   ├── smarthome.env.example
│   ├── systemd/
│   │   ├── smarthome.service
│   │   ├── smarthome-time.service
│   │   └── smarthome-kiosk.desktop
│   ├── reverse-proxy/
│   │   └── Caddyfile.example
│   ├── wireguard/
│   │   └── wg0.conf.example
│   └── firewall/
│       └── ufw-rules.sh
├── scripts/
│   ├── install.sh
│   ├── backup.sh
│   ├── healthcheck.sh
│   ├── update-rollback.sh
│   ├── kiosk.sh
│   ├── settime.sh
│   └── setup-ai.sh
├── testdata/
│   ├── arduino_frames.txt
│   └── two_frames.mjpg
├── docs/
│   ├── PROJECT_AUDIT.md
│   ├── FEATURE_INVENTORY.md
│   ├── ARCHITECTURE.md
│   ├── API_CONTRACT.md
│   ├── SECURITY_AUDIT.md
│   └── MIGRATION_PLAN.md
├── go.mod
├── go.sum
├── mise.toml
└── README.md
```

> **Notă despre prototipurile Python legacy:** `SmartHome/raspberry-server/backend` (și `index.js`/`package.json`) rămân nemodificate și neactivate în arhitectura de producție până când Fazele 3–7 sunt complet migrate, testate și aprobate, moment în care se execută un plan separat de arhivare.

---

## 4. Decizii Arhitecturale Cheie

### 4.1 Alegerea Driver-ului SQLite pentru Raspberry Pi 4 (ARM64)

| Criteriu | `modernc.org/sqlite` (Pure Go — **RECOMANDAT**) | `github.com/mattn/go-sqlite3` (CGO) |
|---|---|---|
| Compilare cross WSL (amd64) → RPi 4 (`GOOS=linux GOARCH=arm64`) | **Zero dependențe C (`CGO_ENABLED=0`)**; un singur `go build` produce binarul ARM64. | Necesită toolchain C cross (`aarch64-linux-gnu-gcc`) + glibc compatibilă cu Debian/RPi OS. |
| Compatibilitate Cortex-A72 (ARM64) | Completă (fără instrucțiuni ARMv8.2 problematice). | Depinde de flag-urile C compilerului și versiunea glibc. |
| Dimensiune binar | Creștere estimată ~8–12 MB (total binar ~20–25 MB — neglijabil pe RPi 4). | Creștere ~3–5 MB, dar legat dinamic de `libc`. |
| Suport SQLite WAL, foreign keys, indexuri compuse | Complet (`PRAGMA journal_mode=WAL; busy_timeout=5000; synchronous=NORMAL; foreign_keys=ON`). | Complet. |
| Performanță pentru workload SmartHome | ~1 scriere la 10s (eșantionată) + interogări istoric ocazionale → latență sub 2ms. | Marginal mai rapid la mii de scrieri/sec, irelevant pentru acest workload. |

**Decizie:** Utilizăm `modernc.org/sqlite` cu `CGO_ENABLED=0`, `MaxOpenConns(1)` pe conexiunea de scriere (sau pool WAL sigur cu `busy_timeout=5000`) pentru eliminarea erorilor `SQLITE_BUSY` și build determinist pentru Raspberry Pi 4.

### 4.2 Schema SQLite și Strategia de Eșantionare / Retenție

Arduino MEGA emite telemetrie la fiecare `250ms` (4 frame-uri/sec = ~345.600 frame-uri/zi). Scrierea fiecărui frame pe cardul microSD al Raspberry Pi 4 ar uza cardul și ar umfla inutil baza de date.

**Strategie de eșantionare (`internal/storage/history.go`):**
- **Interval normal configurabil (`SMARTHOME_HISTORY_SAMPLE_INTERVAL`, implicit `10s`):** scrie câte o înregistrare validă pentru `temperature`, `humidity`, `gas` dacă valoarea este validă (nu `null` și în limite fizice).
- **Scriere imediată pe schimbare semnificativă / eveniment:**
  - `gas`: imediat dacă scade sub `gas_alarm_below` (`100`) sau variație `>= 25` raw ADC.
  - `temperature`: imediat dacă `>= temp_alarm_above` (`40°C`) sau variație `>= 0.5°C`.
  - `humidity`: imediat la variație `>= 2.0%`.
  - `motion`: se scrie exclusiv pe tranziție (front crescător `0 → 1` PIR sau detecție mișcare cameră/AI cu cooldown minim `5s`), **nu** 4 rânduri/sec cât senzorul stă pe `0`.
- **Volum estimat:** ~8.640 eșantioane/senzor/zi (~26.000 rânduri/zi ≈ 2–3 MB/zi; sub 100 MB pe 30 de zile).
- **Retenție automată (`SMARTHOME_DATA_RETENTION_DAYS`, implicit `30`):** worker periodic (la pornire + o dată la 6 ore) șterge `sensor_readings` și `audit_logs` expirate și rulează `PRAGMA wal_checkpoint(TRUNCATE)`.
- **Agregare / downsampling pentru grafice:** pentru intervale `7d` și `30d`, backend-ul face bucketing SQL (max ~120 puncte returnate per serie) astfel încât aplicația mobilă și kiosk-ul să randeze graficele instantaneu, fără să transfere zeci de mii de rânduri JSON.

**Tabele principale SQLite:**
1. `sensor_readings` (`id`, `sensor`, `value`, `raw_value`, `detected`, `unit`, `status`, `source_mode`, `recorded_at`) + index `(source_mode, sensor, recorded_at)`.
2. `alerts` (`id`, `alert_key`, `category`, `severity`, `title`, `description`, `source_sensor`, `snapshot`, `source_mode`, `created_at`, `is_read`, `read_at`, `is_resolved`, `resolved_at`, `resolved_by`) + index `(is_resolved, created_at)` și `(alert_key, created_at)`.
3. `events` (`id` autoincrement compatibil cu `?since=`, `created_at`, `level`, `kind`, `msg`, `data_json`, `snapshot`) + index `(kind, id)`.
4. `auth_users` (`id`, `username`, `password_hash`, `role`, `is_active`, `failed_logins`, `locked_until`, `created_at`, `last_login_at`).
5. `auth_sessions` (`id`, `user_id`, `refresh_hash`, `device_name`, `role`, `created_at`, `expires_at`, `revoked_at`, `last_used_at`).
6. `audit_logs` (`id`, `created_at`, `actor`, `role`, `ip`, `action`, `resource`, `outcome`, `details_json`).
7. `rfid_users` (`id`, `name`, `tag`, `enabled`, `created_at`, `last_seen`) — cu import automat unic din `data/users.json` dacă există la migrare.
8. `app_config` (`key`, `value_json`, `updated_at`, `updated_by`) — pentru setări runtime ne-critice (ex. `alert_cooldown_seconds`, praguri de notificare informativă; **pragurile hardware de siguranță gaz `< 100` și foc `>= 40°C` nu pot fi dezactivate accidental din mobil**).

### 4.3 Interfața Locală Raspberry Pi (Kiosk)

**Analiza codului existent (`HackAtlonACIEE/web/`):**
- `index.html` (183 linii), `app.js` (519 linii), `style.css` (196 linii): HTML/CSS/JS pur, zero dependențe externe, zero build step Node, încorporat direct în binarul Go via `//go:embed`, CSP strict (`default-src 'self'`), auto-reload când versiunea fișierelor se schimbă (`webVersion` în SSE `hello`).
- **Decizie:** Reutilizăm și modernizăm `web/` fără a introduce React/Vue/bundler pe Raspberry Pi.
- **Îmbunătățiri planificate în Faza 4:**
  1. **Sesiune Kiosk autentificată** (eliminarea bypass-ului loopback `isLoopback`): `kiosk.sh` schimbă un fișier bootstrap local `0600` (lizibil doar de contul de kiosk pe Pi, inaccesibil prin tunel SSH) într-un cookie `HttpOnly; SameSite=Strict` dedicat rolului `kiosk`, pe ruta `POST /api/auth/kiosk-session`.
  2. **Tab/Secțiune Istoric:** grafice inline SVG ușoare consumând `GET /api/history?range=1h|24h|7d|30d`.
  3. **Panou Diagnostic Sistem:** stare Raspberry Pi 4 (temperatură CPU, RAM, disk, uptime), stare backend Go (SQLite OK, SSE clienți, camere active), stare Arduino (port serial, `seq`, frame-uri acceptate/respinse, mod semnătură).
  4. **Sincronizare Alerte:** afișare alerte persistente cu acțiuni Mark Read / Resolve sincronizate în timp real prin SSE cu aplicația mobilă.
  5. **Layout adaptiv:** păstrează ergonomia `800x480` pentru touchscreen 7" și se extinde curat pe monitoare HDMI (`1280x720` / `1920x1080`).

### 4.4 SSE (`/api/stream`) vs WebSocket

**Decizie:** Păstrăm și extindem **Server-Sent Events (`GET /api/stream`)**; **nu** adăugăm WebSocket.
- Monitorizarea (stare senzori, evenimente, alerte, heartbeat) este strict **server → client**; acțiunile discrete (`login`, `alerts/{id}/read`, `resolve`) sunt cereri REST idempotente.
- SSE funcționează nativ prin reverse proxy HTTP/HTTPS standard (Caddy/Nginx) fără upgrade-uri speciale și cu consum minim de RAM/goroutines pe RPi 4.
- În aplicația mobilă React Native / Expo, un client SSE dedicat bazat pe `XMLHttpRequest` incremental (`onprogress`, standard în React Native fără dependențe native C++) suportă **direct header-ul `Authorization: Bearer <token>`**, reconectare cu backoff exponențial, detecție heartbeat timeout și reautentificare la `401` — fără niciun token în URL.

### 4.5 Arhitectura Clientului Mobil (`SmarHomeApp/mobile`)

În Faza 7, aplicația mobilă va fi consolidată în jurul unei singure stive curate (păstrând cele 6 tab-uri, tema și componentele UI):
- **`src/config/connectionConfig.ts`:** un singur modul central cu profiluri explicite:
  1. `emulator` (Android Emulator → `http://10.0.2.2:8080` prin tunel SSH dev),
  2. `lan` (Telefon fizic în rețeaua locală → `https://<pi-lan-ip>`),
  3. `vpn` (Acces de la distanță prin WireGuard → `https://<pi-wg-ip>`).
- **`src/services/authStorage.ts`:** stocare securizată pentru `accessToken` și `refreshToken` folosind `expo-secure-store` (Keystore/Keychain pe Android/iOS); curățare completă la logout sau revocare sesiune.
- **`src/services/apiClient.ts`:** un singur client REST cu timeout-uri, `Authorization: Bearer`, refresh automat la `401` (cu single-flight lock pentru a evita furtuni de refresh), validare răspunsuri și mapare erori.
- **`src/services/sseClient.ts`:** o singură conexiune SSE la nivel de `SmartHomeProvider` (niciodată per-tab sau per-rerender), cu heartbeat watchdog și backoff controlat.
- **Cameră securizată:** pe nativ Android/iOS, `<Image source={{ uri, headers: { Authorization: 'Bearer ...' } }} />` folosește header-ul `Authorization` fără `?token=` în URL; pentru preview live sau fallback web, se folosește `POST /api/auth/media-ticket` cu expirare scurtă (`30s`).
- **Izolare strictă date mock:** eliminăm afișarea datelor `LocalMockDataService` ca date reale și eliminăm dependența de `SmarHomeApp/backend`.
