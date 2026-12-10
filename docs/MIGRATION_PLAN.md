# Plan de Migrare, Checkpoint Git și Execuție Etapizată (`MIGRATION_PLAN.md`)

---

## 1. Starea Git și Planul de Checkpoint-uri Sigure (Pre-Migrare)

Conform verificării din Faza 2, nici `SmartHome`, nici `SmarHomeApp` nu au încă un commit inițial în Git, iar ambele conțin fișiere staged din inițializarea IDE-ului și fișiere untracked. **Nu executăm `git add .` automat și nu introducem secrete sau artefacte generate în Git.**

### 1.1 `HackAtlonACIEE` (READ ONLY)
- Branch `main` la `63f227e` (`origin/main`), doar `.idea/` untracked.
- **Acțiune:** Nicio modificare Git sau de fișiere.

### 1.2 Checkpoint propus pentru `SmartHome` (necesită aprobare înainte de commit)
- **Stare actuală:** `A .idea/.gitignore`, `A .idea/SmartHome.iml`, `AM .idea/modules.xml`, `A .idea/vcs.xml`, `A index.js`, `AM package.json`, `?? .idea/.name`, `?? raspberry-server/`, `?? docs/` (nou creat în Faza 2).
- **Acțiuni propuse pentru Checkpoint #0 (după aprobare):**
  1. Creare `.gitignore` la rădăcina `SmartHome` care exclude strict: `.idea/`, `data/`, `bin/`, `ai/`, `*.db`, `*.db-wal`, `*.db-shm`, `.env`, `*.env`, `!*.env.example`, `secret.h`, `mise.local.toml`, `.venv/`, `__pycache__/`, `.pytest_cache/`, `*.log`.
  2. Scoatere din staging (`git reset HEAD -- .idea/`) a fișierelor IDE `.idea/*` fără a le șterge de pe disc.
  3. Includere explicită în commit-ul inițial de checkpoint (`checkpoint: pre-migration baseline + Phase 2 docs`):
     - `.gitignore`
     - `index.js`, `package.json` (starea inițială conservată)
     - `raspberry-server/backend/` (doar cod sursă, teste, `README.md`, `requirements.txt`, `.env.example`, `.gitignore` — **excluzând** `.venv/`, `.pytest_cache/`, `__pycache__/`, `data/`)
     - `docs/*.md` (cele 6 documente din Faza 2)

### 1.3 Checkpoint propus pentru `SmarHomeApp` (necesită aprobare înainte de commit)
- **Stare actuală:** `A .idea/.gitignore`, `AD index.js` (șters din working tree), `AM package.json`, `?? .gitignore`, `?? .idea/*`, `?? README.md`, `?? backend/`, `?? mobile/`, `?? scripts/`.
- **Acțiuni propuse pentru Checkpoint #0 (după aprobare, înainte de Faza 7):**
  1. Adăugare `.idea/` în `SmarHomeApp/.gitignore` și scoatere din staging a `.idea/.gitignore` (`git reset HEAD -- .idea/.gitignore`) și a intrării stale `index.js` (care nu mai există pe disc).
  2. Includere explicită în commit-ul inițial de checkpoint (`checkpoint: pre-integration baseline`):
     - `.gitignore`, `README.md`, `package.json`
     - `scripts/pi-ssh-tunnel.sh`
     - `mobile/` (cod sursă, `app/`, `src/`, `assets/`, `tests/`, `package.json`, `package-lock.json`, `app.json`, `tsconfig*.json`, `AGENTS.md`, `LICENSE`, `.gitignore` — **excluzând** `node_modules/`, `.expo/`)
     - `backend/` (cod sursă legacy, teste, `docs/`, `requirements.txt`, `.env.example` — **excluzând** `.venv/`, `.pytest_cache/`, `__pycache__/`, `*.db*`)

---

## 2. Precondiții de Mediu (Înainte de Faza 3)

1. **Instalare toolchain Go `1.27.3` pe WSL** (sau `mise install`), necesar pentru:
   - `go test ./...`
   - `go vet ./...`
   - compilare locală și cross-compilare ARM64 (`CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build`).
2. Confirmarea versiunii de Go disponibilă și pe Raspberry Pi 4 (sau folosirea cross-compilării din WSL cu transfer controlat al binarului).

---

## 3. Plan Detaliat pe Faze (Fazele 3–9)

### Faza 3 — Migrarea Nucleului Backend Go în `SmartHome`
**Obiectiv:** Migrare fidelă și modulară a logicii reale din `HackAtlonACIEE` în `SmartHome`, păstrând 100% compatibilitatea cu Arduino MEGA (`sketch_dec9a.ino`) și camera RPi.
- Creare `go.mod` (`module smarthome` sau `github.com/.../SmartHome`, `go 1.27.3`, `golang.org/x/sys`), `mise.toml`.
- Migrare modulară:
  - `internal/config`: configurare env + flag-uri.
  - `internal/serial`: `protocol.go`, `link.go`, `sim.go` + adăugare validare intervale fizice `t ∈ [-40, 85]`, `h ∈ [0, 100]`, `gas ∈ [0, 4095]` + migrare `protocol_test.go`, `link_test.go`, `sim_test.go` + `testdata/arduino_frames.txt`.
  - `internal/camera`: `camera.go`, `person.go`, `person_model.go`, `nn.go`, `onnx.go` + adăugare `TouchViewer(ttl)` pe `Camera` pentru fix-ul AI la snapshot-uri + migrare `camera_test.go`, `person_test.go`, `person_model_test.go`, `nn_test.go` + `testdata/two_frames.mjpg`.
  - `internal/events`: `events.go` (jurnal evenimente + subscripții SSE).
  - `internal/hub`: `home.go`, `appliances.go` + migrare `home_test.go` (păstrând strict pragurile gaz `< 100`, incendiu `>= 40°C`, ușă niciodată deschisă la gaz/foc, RFID, lockdown, intrus).
  - `internal/monitor`: colectare diagnostic RPi 4 / Linux (CPU temp, RAM, disk, uptime, go runtime) cu degradare grațioasă pe WSL/non-Pi.
  - `internal/api` & `cmd/smarthome/main.go`: wiring inițial + `server_test.go`.
- **Criteriu de ieșire:** `go test ./...`, `go vet ./...` și `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build ./cmd/smarthome` trec 100%.

### Faza 4 — Integrarea Interfeței Locale Kiosk în `SmartHome`
**Obiectiv:** Integrarea și modernizarea `web/` în `SmartHome` (fără backend separat și fără framework JS suplimentar).
- Migrare `web/index.html`, `web/app.js`, `web/style.css` + `web/embed.go` (`//go:embed`).
- Extindere UI local pentru monitorul Raspberry Pi:
  - Tab/secțiune **Istoric** (grafice SVG lightweight din `GET /api/history` pentru `1h`/`24h`/`7d`/`30d`).
  - Secțiune **Diagnostic Sistem** (stare RPi 4, backend Go, SQLite, conexiune Arduino, FPS cameră & inferență AI).
  - Sincronizare **Alerte** (Mark Read / Resolve prin API + SSE `alert`).
  - Suport responsive atât pentru touchscreen `800x480`, cât și pentru monitor HDMI (`1280x720`+).
  - Adaptare `web/app.js` să folosească sesiunea dedicată `kiosk` (cookie `HttpOnly` + `X-Smarthome: 1`) fără loopback bypass.
- **Criteriu de ieșire:** Testare HTTP/SSE contra serverului cu `-sim` + verificare `webVersion` auto-reload și CSP strict.

### Faza 5 — Persistență SQLite și Autentificare Multi-User / RBAC
**Obiectiv:** Migrarea funcționalităților utile din `SmartHome/raspberry-server/backend` în Go nativ (`internal/storage` + `internal/auth`).
- Adăugare `modernc.org/sqlite` (pure-Go, WAL, `busy_timeout=5000`, `foreign_keys=ON`).
- Implementare `internal/storage`:
  - Migrări schema automate la pornire (idempotente).
  - `sensor_readings` cu eșantionare configurabilă (default `10s` + scriere imediată la praguri/schimbări semnificative) + query agregat pentru `1h`/`24h`/`7d`/`30d` + worker pruning conform `DATA_RETENTION_DAYS`.
  - `alerts` cu cooldown, deduplicare, `is_read`, `is_resolved`, `resolved_by`, sincronizate cu SSE `event: alert`.
  - `events` + `audit_logs` + `rfid_users` (cu import automat unic dintr-un `users.json` existent la migrare!).
  - `auth_users` + `auth_sessions`.
- Implementare `internal/auth`:
  - Hash parole & PIN cu **Argon2id** (sau `bcrypt` cost `>= 12`, testat ca durată pe ARM64).
  - `POST /api/auth/login`, `/refresh` (cu rotație & reuse detection), `/logout`, `GET /api/auth/me`, `POST /api/auth/media-ticket`, `POST /api/auth/kiosk-session`.
  - RBAC strict: `viewer` (monitorizare mobilă), `kiosk` (panou local Pi), `admin`.
  - Bootstrap idempotent utilizator inițial din variabile de mediu (fără parole hardcodate).
- **Criteriu de ieșire:** Teste unitare și de integrare pe SQLite persistent across restart, auth lifecycle, RBAC (`viewer` primește `403` pe rute control/admin), retenție și eșantionare.

### Faza 6 — Securizare Backend Go
**Obiectiv:** Remedierea tuturor vulnerabilităților din [SECURITY_AUDIT.md](./SECURITY_AUDIT.md).
- Eliminare completă `isLoopback` bypass pe API.
- Eliminare fallback-uri implicite `PIN=1234` și `SMARTHOME_SIG_KEY` în `production` (fail-fast).
- Eliminare `?token=` cu Bearer token principal pe toate rutele.
- Hardening HTTP: `ReadHeaderTimeout`, `IdleTimeout`, `ResponseController` write deadlines separate pentru JSON vs SSE/MJPEG, `MaxBytesReader`, rate limiting per IP & cont, lockout brute-force login & PIN, limite concurență SSE (`20`) și MJPEG (`4`), CORS restrictiv, security headers, audit logging complet fără secrete.
- Activare `cam.TouchViewer(5s)` pe `/api/camera.jpg`.
- **Criteriu de ieșire:** Suită de teste de securitate Go (`401`/`403`/`413`/`429`/`503`, bypass loopback eșuat, path traversal snapshot blocat, senzor defect nu declanșează incendiu, token revocat respins).

### Faza 7 — Integrarea Aplicației Mobile (`SmarHomeApp/mobile`)
**Obiectiv:** Conectarea aplicației mobile la contractul API unic al backend-ului Go din `SmartHome`, păstrând UI-ul și cele 6 tab-uri, strict pentru **monitorizare**.
- Instalare `expo-secure-store` via `npx expo install expo-secure-store`.
- Consolidare configurație în `src/config/connectionConfig.ts` (profiluri: **Android Emulator**, **LAN Fizic**, **VPN WireGuard HTTPS**; fără IP-uri împrăștiate).
- Creare `src/services/authStorage.ts` (`expo-secure-store`), `src/services/apiClient.ts` (timeouts, Bearer, auto-refresh single-flight, error handling), `src/services/sseClient.ts` (o singură conexiune SSE cu `Authorization: Bearer`, heartbeat watchdog, reconectare cu backoff exponențial).
- Adăugare ecran/modal **Login & Sesiune** (curățare credențiale la logout sau expirare refresh token).
- Sincronizare tipuri TypeScript cu `API_CONTRACT.md`.
- Conectare ecrane existente la API-ul real:
  - `Dashboard` & `Sensors`: live prin SSE `/api/stream` + `/api/state`, grafice din `/api/history`.
  - `Camera`: autentificare prin header `Authorization` pe `<Image>` (fără `?token=` în URL), fix overlay AI în fullscreen.
  - `Alerts`: persistente de pe server (`/api/alerts`, `/read`, `/resolve`, `/read-all`), adăugare filtru `'raspberry_pi'`.
  - `History`: serii reale SQLite (`1h`/`24h`/`7d`/`30d`) din `/api/history`.
  - `Settings`: profil conexiune, login/logout, test conexiune (`/api/health`), unități/temă/notificări; eliminarea dualității `raspberry_pi_ssh`/`backend_api` și a afișării datelor `LocalMockDataService` ca date reale.
- **Criteriu de ieșire:** `npx tsc --noEmit`, `npx expo-doctor`, teste automate API client, SSE, auth/refresh/logout, offline/reconnect, parser și integrare live contra `SmartHome` Go cu `-sim`.

### Faza 8 — Pregătire Deployment și Securizare Raspberry Pi 4 (Gated pe Aprobare)
**Obiectiv:** Pregătirea tuturor artefactelor de producție în `SmartHome/deploy/` și `SmartHome/scripts/` — **fără aplicare automată pe Pi**.
- Creare scripturi și unități:
  - `deploy/systemd/smarthome.service` (user dedicat `smarthome`, `/opt/smarthome/bin/smarthome`, `/var/lib/smarthome`, hardening systemd).
  - `deploy/systemd/smarthome-time.service` + `scripts/settime.sh`.
  - `deploy/systemd/smarthome-kiosk.desktop` + `scripts/kiosk.sh` (cu flux bootstrap sesiune kiosk).
  - `deploy/reverse-proxy/Caddyfile.example` (TLS local pe LAN/wg0 → `127.0.0.1:8080`).
  - `deploy/wireguard/wg0.conf.example` + ghid setup VPN.
  - `deploy/firewall/ufw-rules.sh` (deny-by-default; conține verificare obligatorie cheie SSH înainte de activare).
  - `scripts/install.sh`, `scripts/backup.sh`, `scripts/healthcheck.sh`, `scripts/update-rollback.sh`, `scripts/setup-ai.sh`.
- **Migrarea sigură a `smarthome.service` existent pe Pi (când aprobi deployment-ul):**
  1. Verificare stare serviciu existent (`systemctl cat smarthome.service`, `ls -la /etc/smarthome.env`, `/home/admin/aciee/HackAtlonACIEE/data/`).
  2. Backup complet al `/etc/systemd/system/smarthome*.service`, `/etc/smarthome.env` și directorului `data/` într-o arhivă timestamped (`0600`).
  3. Migrare `data/users.json` și `data/events.jsonl` în `/var/lib/smarthome/` (importate automat în SQLite fără pierdere de rezidenți RFID).
  4. Instalare binar nou ARM64 în `/opt/smarthome/bin/smarthome`, pornire și verificare `healthcheck.sh`.
  5. Rollback imediat documentat la unitatea și binarul vechi din backup în caz de problemă.

### Faza 9 — Testare Finală și Validare Hardware
- **Teste automate (non-hardware, pe WSL / CI):**
  - Backend: `go test -race ./...` (unde suportat) / `go test ./...`, `go vet ./...`, cross-build ARM64.
  - Mobile: `npx tsc --noEmit`, `npx expo-doctor`, teste unitare & integrare.
  - End-to-end cu `-sim`: pornire `SmartHome -sim`, conectare kiosk + client mobil, simulare gaz/mișcare/deconectare/restart backend/token expirat.
- **Teste hardware reale pe Raspberry Pi 4 + Arduino MEGA (marcate explicit ca efectuate doar când sunt rulate pe hardware):**
  - Verificare port `/dev/ttyACM*`, semnături `fnv16`, `seq` continuu, DHT11, MQ gaz (`< 100`), PIR, RFID RC522, releu ușă, lockdown, `rpicam-vid` + `YOLOX-nano` inferență pe Cortex-A72, acces LAN + WireGuard VPN de pe telefon fizic.

---

## 4. Plan Separat de Arhivare a Prototipurilor Legacy (După Validare)

`SmartHome/raspberry-server/backend`, `SmartHome/index.js`, `SmartHome/package.json` și `SmarHomeApp/backend` **NU se șterg și nu se modifică** în Fazele 2–7. După ce toate testele din Fazele 3–7 și aprobarea utilizatorului sunt obținute, vom prezenta un plan dedicat de arhivare (ex. tag Git `legacy-python-archive` + mutare sau eliminare curată aprobată explicit).

---

## 5. Riscuri Rămase și Mitigări

| Risc | Impact | Mitigare planificată |
|---|---|---|
| Lipsă Go `1.27.3` pe hostul WSL actual | Blochează compilarea și `go test` la intrarea în Faza 3 | Instalare Go `1.27.3` (via `mise` sau tarball oficial) ca prim pas al Fazei 3. |
| Lipsă hardware RPi 4 / Arduino MEGA în WSL | Testele fizice serial/CSI/YOLOX nu pot fi confirmate local | Acoperire completă prin `testdata/` reale din `HackAtlonACIEE` + `-sim`, urmată de checklist hardware explicit în Faza 9. |
| Certificat TLS pe IP privat LAN / WireGuard în React Native | Android/iOS resping certificate self-signed neînregistrate fără CA privat instalat | Documentare clară în Faza 8: domeniu intern / CA privat instalat pe dispozitiv (fără a dezactiva vreodată validarea TLS în cod) sau opțiune analizată cu DNS-01 Let's Encrypt pe domeniu privat cu IP WireGuard. |
| Uzură card microSD pe Raspberry Pi 4 din scrieri SQLite | Degradare SD în timp | SQLite WAL + eșantionare `10s` (nu `250ms`) + `synchronous=NORMAL` + retenție automată 30 zile. |
| Blocare acces SSH la activare firewall / dezactivare parolă SSH | Pierdere acces remote la Pi | Nicio activare automată; verificare cheie SSH + sesiune de rezervă activă + aprobare explicită în Faza 8. |
