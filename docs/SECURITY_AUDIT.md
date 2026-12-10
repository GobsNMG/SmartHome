# Audit de Securitate și Plan de Remediere (`SECURITY_AUDIT.md`)

**Avertisment tehnic:** Acest document reprezintă auditul de securitate static (Fazele 1–2) și planul concret de remediere. **Sistemul nu poate fi considerat securizat complet până când toate controalele nu sunt implementate, testate automat (Fazele 5–7) și verificate pe Raspberry Pi 4 real (Fazele 8–9).**

---

## 1. Registrul Vulnerabilităților Identificate

| ID | Severitate | Componentă / Fișier | Vulnerabilitate identificată | Referință OWASP | Plan de remediere (Faza) |
|---|---|---|---|---|---|
| **SEC-01** | **CRITIC** | `HackAtlonACIEE/server.go` (`isLoopback`) + `SmarHomeApp/scripts/pi-ssh-tunnel.sh` | **Loopback Auth Bypass:** orice cerere cu `RemoteAddr` `127.0.0.1`/`::1` ocolește complet autentificarea; `pi-ssh-tunnel.sh` ascultă pe `0.0.0.0:8080`, expunând hub-ul fără autentificare în toată rețeaua LAN a PC-ului dev. De asemenea, orice reverse proxy local ar părea loopback. | OWASP A01 / API2:2023 / API5:2023 | Eliminare totală bypass loopback în `SmartHome`. Kiosk-ul primește sesiune dedicată (`kiosk` cookie `HttpOnly` via bootstrap token local `0600` pe Pi); API-ul mobil cere întotdeauna `Authorization: Bearer` valid, inclusiv prin tunel SSH (Faza 5–6). |
| **SEC-02** | **CRITIC** | `HackAtlonACIEE/server.go` (`data/api_token`) + `SmarHomeApp/mobile` | **Token static unic fără expirare/revocare + transmitere în URL (`?token=`):** un singur token pe termen nelimitat pentru toate operațiile; expus în URL-uri pentru `/api/camera.*`, `/api/snapshots/*`, `/api/stream` (risc de scurgere în loguri/istoric). | API2:2023 / A07:2021 / Mobile M3 | Utilizatori cu parole hash-uite Argon2id/bcrypt, JWT acces `15m` + refresh token rotativ `7d` revocabil în SQLite, RBAC (`viewer`/`kiosk`/`admin`), `Authorization: Bearer` pe mobil (inclusiv `<Image>` headers), cookie `HttpOnly` pe kiosk, ticket media efemer `30s` ca fallback unic (Fazele 5–7). |
| **SEC-03** | **CRITIC** | `HackAtlonACIEE/main.go` (`PIN="1234"`, `SMARTHOME_SIG_KEY` default) | **Valori implicite periculoase în runtime:** dacă variabilele de mediu lipsesc, serverul pornește cu PIN `1234` și cheia din `secret.h.example`. | A05:2021 / API8:2023 / IoT #1 | Validare strictă *fail-fast* la pornire în `ENVIRONMENT=production` (refuză pornirea dacă lipsesc sau au valori placeholder `JWT_SECRET`, `SMARTHOME_SIG_KEY`, `SMARTHOME_PIN`, cont inițial). Zero logare a secretelor (Faza 6). |
| **SEC-04** | **CRITIC** | `SmarHomeApp/backend/app/main.py` | **Prototip backend complet neautentificat:** toate rutele REST și `/ws` sunt deschise fără autentificare, cu `CORS_ORIGINS="*"` + `allow_credentials=True`. | API2:2023 / API8:2023 | Neutilizat în producție; aplicația mobilă se conectează exclusiv la backend-ul Go autentificat din `SmartHome` (Faza 7). |
| **SEC-05** | **RIDICAT** | `SmarHomeApp/mobile/src/context/SettingsContext.tsx` & `RaspberryPiConnection.ts` | **Stocare necriptată a tokenului în `AsyncStorage` și transport exclusiv `http://`:** lipsă `expo-secure-store`, fără suport HTTPS/TLS, fără curățare sesiune la logout/expirare. | Mobile M5 / M9 / M3 | Migrare tokenuri în `expo-secure-store`, suport HTTPS cu verificare TLS standard (niciodată dezactivată), flux login/refresh/logout complet (Faza 7). |
| **SEC-06** | **RIDICAT** | `HackAtlonACIEE/protocol.go` & `sketch_dec9a.ino` | **Semnătură serială `fnv16` necriptografică:** stare internă de 16 biți (recuperabilă dintr-un singur frame capturat; coliziuni `1/65536`). Nu trebuie tratată ca autentificare criptografică. | IoT #3 / A02:2021 | Păstrare compatibilitate imediată (fără modificare firmware neaprobată) + analiză tehnică documentată mai jos (§4) pentru migrare aprobată către HMAC-SHA256 real. |
| **SEC-07** | **RIDICAT** | `HackAtlonACIEE/server.go` (`http.Server`, `stream`, `mjpeg`) | **Consum necontrolat de resurse (DoS pe RPi 4):** fără rate limiting HTTP, fără limite pe conexiuni SSE/MJPEG simultane, fără `ReadTimeout`/`IdleTimeout`, `events.jsonl` crește nelimitat pe SD card. | API4:2023 | Rate limiting per IP/user, brute-force lockout login + PIN, max `20` SSE și max `4` MJPEG, `ReadHeaderTimeout`/`IdleTimeout` + `ResponseController` per rută, retenție SQLite automată (Faza 6). |
| **SEC-08** | **RIDICAT** | `HackAtlonACIEE/protocol.go` & `home.go` | **Lipsă validare intervale fizice senzori + praguri gaz inversate în prototipurile Python:** `ParseFrame` acceptă `t = 9999` (declanșând fals `HeatAlarm`), iar prototipurile Python au gaz `>= 600` / `>= 400` în loc de `< 100`. | IoT #4 / A04:2021 | Validare strictă în `internal/serial`: `t ∈ [-40, 85]`, `h ∈ [0, 100]`, `gas ∈ [0, 4095]`; separare erori senzor (`sensor_fault`) de alarme reale; păstrare strictă `< 100` (gaz) și `>= 40°C` (foc) (Fazele 3 & 6). |
| **SEC-09** | **MEDIU** | `HackAtlonACIEE/server.go` + `SmarHomeApp/mobile/app/(tabs)/camera.tsx` | **AI inactiv la vizualizare snapshot mobil + lipsă audit acces media:** `/api/camera.jpg` nu apelează `Watch()`; accesul la imagini nu este protejat cu RBAC/audit/rate-limit. | API4:2023 / API9:2023 | `cam.TouchViewer(5s)` pe `/api/camera.jpg` autentificat + limită rate/conexiuni + audit pe acces neautorizat și erori (Faza 6). |
| **SEC-10** | **MEDIU** | `HackAtlonACIEE/smarthome.service`, `SmartHome` | **Privilegii excesive și lipsă hardening rețea pe RPi 4:** serviciul rulează ca `User=admin` cu căi din `/home/admin/...`, fără firewall deny-by-default și fără VPN WireGuard. | A05:2021 / IoT #5 | User dedicat de sistem `smarthome` (`--system`, grupuri `dialout,video`), `/opt/smarthome` + `/var/lib/smarthome`, reverse proxy TLS, WireGuard VPN, firewall deny-by-default (Faza 8, aplicat doar cu aprobare). |
| **SEC-11** | **MEDIU** | `SmartHome/raspberry-server/backend` (`CORS_ORIGINS="*"` cu `allow_credentials=True`) | **CORS permisiv incompatibil cu credențiale** + lipsă rate limiting pe `/api/auth/login` și lipsă revocare token la schimbare parolă/logout. | A05:2021 / API8:2023 | În backend-ul Go: CORS implicit dezactivat (deny-by-default), activabil doar cu listă explicită de origini permise, niciodată `*` cu `Allow-Credentials: true` (Faza 6). |
| **SEC-12** | **MEDIU** | `HackAtlonACIEE/home.go` (`HashPIN`) | **Hash PIN cu SHA-256 rapid și salt static** (`"smarthome-pin:"`). | A02:2021 | Migrare verificare PIN și parole utilizatori la **Argon2id** (sau `bcrypt` cost `>= 12`, adaptat timpului de execuție pe Cortex-A72 ~150–250ms) cu salt aleatoriu per secret (Faza 5). |

**Stare SEC-02 (10 decembrie 2026): parțial.** Fiecare telefon își poate lua propriul token, dintr-un cod QR afișat pe ecranul Pi-ului după PIN-ul de admin, și poate fi scos separat, fără să-i afecteze pe ceilalți. Pe disc stau doar hash-uri, iar tokenurile nu apar în URL. Tokenul comun rămâne valabil până când aplicația mobilă trece pe împerechere, iar tokenurile nu expiră: expirarea și rolurile rămân în Faza 5. Detalii în [API_CONTRACT.md](./API_CONTRACT.md) §2.1 și §3.2.

**Stare SEC-05 (10 decembrie 2026): rezolvat în hub, aplicația trebuie să treacă pe el.** Hub-ul are un canal criptat local, fără internet și fără certificate. Cheia publică a Pi-ului ajunge la telefon prin codul QR de pe ecran, iar telefonul își face propria cheie. Tot ce trece prin Wi-Fi e sigilat cu XChaCha20-Poly1305: cererile, răspunsurile, stream-ul live și imaginile camerei. O cerere înregistrată nu poate fi retrimisă, iar un aparat care se dă drept Pi-ul nu poate răspunde. Fiecare sesiune are chei noi, așa că traficul înregistrat rămâne sigilat și dacă o cheie se scurge mai târziu. Pe Pi stau doar cheile publice ale telefoanelor. Cu `SMARTHOME_ENCRYPTED_ONLY=true`, din rețea nu mai merge nimic altceva. Testat cu un aparat care înregistrează tot traficul dintre telefon și Pi: nu a văzut nici PIN-ul, nici codul, nici numele sau rutele. Detalii în [API_CONTRACT.md](./API_CONTRACT.md) §2.3.

---

## 2. Evaluare OWASP Sintetică

### 2.1 OWASP Top 10 (2021) & OWASP API Security Top 10 (2023)
- **A01 / API1 / API5 (Broken Access Control / BOLA / BFLA):** Protecție RBAC obligatorie pe fiecare rută (`viewer` nu poate apela rutele de control ușă/lockdown/electrocasnice/useri); verificare ownership sesiuni la logout/me; eliminare bypass loopback.
- **A02 (Cryptographic Failures):** TLS obligatoriu peste LAN/VPN prin reverse proxy, Argon2id/bcrypt pentru parole și PIN, HMAC-SHA256 (cheie 256-bit) pentru JWT, SHA-256 pe refresh tokens stocate în DB, analiza migrării Arduino de la `fnv16` la HMAC-SHA256.
- **A03 (Injection):** Interogări SQLite exclusiv parametrizate (`?`), `DisallowUnknownFields()` pe decode JSON, regex strict + verificare `filepath.Clean` pentru `/api/snapshots/{name}`, fără execuție shell cu input utilizator (`rpicam-vid` folosește exclusiv argumente din config validat).
- **API4 (Unrestricted Resource Consumption):** Limite `MaxBytesReader` (`16 KiB`), rate limiting per IP & utilizator, limite concurență SSE (`20`) și MJPEG (`4`), eșantionare SQLite + retenție automată.
- **A05 / API8 (Security Misconfiguration):** Fail-fast în producție pe secrete lipsă/implicite, CORS restrictiv, security headers (`CSP`, `X-Content-Type-Options`, `X-Frame-Options`, `Referrer-Policy`, `Cache-Control: no-store`), fără stack trace-uri în răspunsuri HTTP.
- **A09 (Security Logging & Monitoring Failures):** Tabel `audit_logs` în SQLite + loguri systemd (`journald`) pentru login reușit/eșuat, refresh reuse detection, logout, 401/403, alerte securitate, modificări configurare și stări hardware — **fără logarea tokenurilor, parolelor sau PIN-ului**.

### 2.2 OWASP Mobile Top 10 (2024)
- **M1/M3 (Insecure Auth/Authz):** Autentificare cu `access_token` scurt + `refresh_token` rotativ, gestionare `401` / expirare sesiune, curățare completă la logout.
- **M5 (Insecure Communication):** Suport HTTPS cu validare standard a certificatelor TLS; fără `cleartext` în producție (HTTP permis doar în profilul explicit de dev Android Emulator prin tunel SSH `10.0.2.2`).
- **M9 (Insecure Data Storage):** Eliminare `AsyncStorage` pentru tokenuri/secrete; utilizare exclusivă `expo-secure-store` (Android Keystore / iOS Keychain).
- **M10 (Insufficient Cryptography / Secret Leakage):** Zero secrete în cod sursă sau bundle JS, zero tokenuri în query string sau `console.log`.

### 2.3 OWASP IoT Security Guidance
- Eliminare parole/chei implicite (fail-fast).
- Servicii rețea minime (`127.0.0.1` loopback pentru Go API, zero port forwarding public, acces extern doar prin WireGuard VPN).
- Siguranță fizică conservată: scurgerea de gaz și incendiul nu deschid niciodată ușa și nu ridică lockdown-ul.
- Separare defecțiuni senzor (valori out-of-range / `null`) de alarme reale.

---

## 3. Remedierea Bypass-ului Loopback și Sesiunea Kiosk

**Problema:** În `HackAtlonACIEE/server.go`, `isLoopback(r)` acordă acces neautentificat oricărei cereri venite de pe `127.0.0.1` / `::1`. Dacă se folosește un reverse proxy pe RPi sau un tunel SSH (`ssh -L`), toate cererile externe apar ca `127.0.0.1`.

**Soluția arhitecturală pentru `SmartHome`:**
1. **Middleware-ul HTTP nu mai are nicio excepție `isLoopback(r)`** pe rutele `/api/*`.
2. **Accesul Kiosk local:**
   - La pornire, serviciul Go (`User=smarthome`) generează un bootstrap secret aleatoriu de 256 biți în `/run/smarthome/kiosk.bootstrap` cu permisiuni `0640` (owner `smarthome`, grup `smarthome-kiosk` din care face parte doar utilizatorul desktop al monitorului local).
   - Scriptul local `kiosk.sh` (rulat pe RPi) efectuează un apel local de inițializare sau deschide un bootstrap flow care apelează `POST /api/auth/kiosk-session` (consumând secretul bootstrap sau validându-l) și setează cookie-ul `smarthome_kiosk` (`HttpOnly; SameSite=Strict; Path=/`), cu durata sesiunii kiosk reînnoită automat cât timp procesul e activ.
   - Orice cerere externă (tunel SSH, LAN, VPN, reverse proxy) **nu are acces** la `/run/smarthome/kiosk.bootstrap`, deci nu poate obține sesiune `kiosk` și este obligată să se autentifice prin `/api/auth/login` cu user și parolă!
3. **Protecție CSRF pentru sesiuni cookie:** orice cerere non-`GET`/`HEAD` autentificată prin cookie necesită obligatoriu header-ul `X-Smarthome: 1`.

---

**Stare (10 decembrie 2026): implementat.** Secretul de unică folosință, scris din nou după fiecare folosire; cookie-ul `Path=/api` acceptat doar de pe Pi; închiderea aplicației de pe ecran cu PIN, fără semnale către alte procese. Detalii în [API_CONTRACT.md](./API_CONTRACT.md) §2.1 și §3, teste în `internal/api/kiosk_test.go`. Tokenul API rămâne cheia aplicației mobile, neschimbată.

---

## 4. Analiza Protocolului Serial Arduino și Planul Viitor HMAC-SHA256

### 4.1 Protocolul Actual Documentat (`sketch_dec9a.ino` — NU se modifică fără aprobare)
- **Link:** USB Serial `115200 8N1`, frame-uri JSON delimitate de `\n`, interval `250ms` + imediat pe evenimente.
- **Buffer RX hardware Arduino MEGA:** 64 bytes (`HardwareSerial`). Comenzile semnate `UNLOCK` au ~67–72 bytes, motiv pentru care `sketch_dec9a.ino` apelează `pumpSerial()` în `writeLine()` și `pollFor()`, iar Go impune `CommandGap = 100ms`.
- **Integritate actuală:** `fnv16` (16 biți, `0x0101` cu `SHARED_SECRET`). Oferă detecție accidentală a liniilor trunchiate/corupte, dar **NU oferă autenticitate criptografică** împotriva unui atacator cu acces fizic la magistrala serială.

### 4.2 Analiză de Fezabilitate pentru Migrare Ulterioară la HMAC-SHA256 (Arduino MEGA 2560)
- **Resurse ATmega2560:** 256 KB Flash, 8 KB SRAM, 16 MHz.
- **Impact estimat (ex. biblioteca `rweather/Crypto` — `SHA256` HMAC):**
  - Flash: ~4–6 KB (~2% din 256 KB).
  - SRAM: ~300–500 bytes context HMAC + buffer (fezabil din 8 KB SRAM).
  - Timp execuție: ~1.5–2.5 ms per frame (fezabil la interval `250ms`, dar trebuie apelat `pumpSerial()` imediat înainte/după).
  - **Impact critic asupra buffer-ului RX de 64 bytes:** un MAC de 64 biți (16 caractere hex) adaugă `+12 bytes` la fiecare comandă (`UNLOCK` ajunge la ~80–84 bytes), iar un MAC de 128 biți (32 hex) adaugă `+28 bytes` (~96–100 bytes). Deși `LineBuffer.text` este `128 bytes`, recepția a >64 bytes necesită drenare continuă (`pumpSerial()`) fără întârzieri >4 ms (inclusiv în timpul `dht.readTemperature()` / `PICC_HaltA()`).
- **Concluzie:** Nu modificăm `sketch_dec9a.ino` în Fazele 2–7. În Faza 3–6 păstrăm suportul `fnv16` (cu avertisment documentat că e doar checksum cu cheie pentru compatibilitate hardware) + pregătim suportul `hmac-sha256` (minim 64/128 biți configurabil) în `internal/serial/protocol.go`, urmând ca actualizarea sincronizată a firmware-ului Arduino să se facă separat, doar după aprobarea ta explicită și testare pe placa MEGA reală.

### 4.3 Validarea Limitelor Fizice în Backend Go (Faza 3 & Faza 6)
- `t` (DHT11): dacă este non-`null`, trebuie să fie finit și în `[-40.0, 85.0]` °C (pentru DHT11 fizic `0..50°C`, dar intervalul `[-40, 85]` prinde citiri aberante/corupte fără a respinge eventual DHT22). Valori în afara intervalului → respinse ca `sensor_fault`, incrementând contor de defecțiune, **nu** declanșează `HeatAlarm`.
- `h` (DHT11): dacă este non-`null`, trebuie să fie finit și în `[0.0, 100.0]` %.
- `gas` (ADC 10-bit MEGA / 12-bit): `[0, 4095]`; dacă e invalid, respins fără a declanșa `GasEmergency`.
- `pir`, `relay`, `lockdown`: strict `{0, 1}`.

---

## 5. Hardening Raspberry Pi 4 & Acces Extern (Plan Faza 8 — Doar cu Aprobare)

> **REGULĂ STRICTĂ:** Nicio regulă de firewall, configurație SSH, VPN sau serviciu systemd nu se aplică automat pe Raspberry Pi fără backup prealabil, confirmare cheie SSH activă și aprobare explicită.

1. **Acces extern prin WireGuard VPN (`wg0`):**
   - Port forwarding router **doar** pentru portul UDP WireGuard (ex. `51820/UDP`), niciodată pentru API HTTP/HTTPS sau SSH.
   - Clienții mobili primesc chei WireGuard dedicate și accesează Raspberry Pi pe IP-ul privat de VPN (`10.x.y.1`) peste HTTPS.
2. **Firewall deny-by-default (`ufw`):**
   - Politică implicită: `deny incoming`, `allow outgoing`.
   - Permis explicit doar: SSH din LAN/VPN (după verificarea accesului prin cheie SSH și existența accesului fizic local ca recuperare), WireGuard UDP (`51820/udp`), HTTPS (`443/tcp`) doar pe interfața LAN și `wg0`.
   - Portul Go (`8080`) rămâne legat strict pe `127.0.0.1:8080`, inaccesibil din exterior.
3. **Izolare serviciu Linux (`systemd`):**
   - Utilizator de sistem dedicat `smarthome` (fără shell de login), grupuri minime `dialout`, `video`.
   - Permisiuni fișiere: `/etc/smarthome/smarthome.env` (`0600` `root:smarthome` sau `0640`), `/var/lib/smarthome/` (`0700` `smarthome:smarthome`), binare read-only în `/opt/smarthome/bin/`.
   - Hardening `systemd`: `NoNewPrivileges=yes`, `ProtectSystem=strict`, `ProtectHome=yes`, `PrivateTmp=yes`, `ProtectKernelTunables=yes`, `ProtectControlGroups=yes`, `RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6`, `ReadWritePaths=/var/lib/smarthome /run/smarthome`.
   - **Stare (10 decembrie 2026):** aplicat pe Pi și verificat după o repornire: hub-ul rulează ca `smarthome` în `production`, ecranul se conectează singur, token-ul aplicației mobile e acceptat. `deploy/systemd/smarthome-hub.service`, `scripts/install.sh`, `scripts/kiosk.sh`, `scripts/healthcheck.sh` și pașii din [deploy/README.md](../deploy/README.md). Fișierul cu secrete este `0600 root`, pentru că îl citește systemd, nu serviciul. Hub-ul poate asculta pe mai multe adrese (`127.0.0.1` pentru ecran, plus adresa LAN sau VPN pentru telefon) și așteaptă la boot adresa care nu există încă. Firewall-ul și WireGuard rămân de aprobat.
4. **Backup și recuperare:**
   - Backup zilnic atomic SQLite (`sqlite3 .backup` / `VACUUM INTO`) + `users.json`/config (fără secrete în locații nesecurizate), retenție locală rotită + procedură documentată de restore și rollback binar.
