# Contract API Unic (`API_CONTRACT.md`)

> **STARE CONTRACT:** Țintă arhitecturală (Faza 2). Endpoint-urile de mai jos **NU sunt încă implementate în `SmartHome` Go** — ele vor fi implementate și verificate prin teste automate în Fazele 3–6, apoi integrate în `SmarHomeApp/mobile` în Faza 7.

---

## 1. Convenții Generale

- **Transport:**
  - Producție (LAN / WireGuard VPN): **HTTPS** prin reverse proxy local pe Raspberry Pi 4 → backend Go pe `127.0.0.1:8080`.
  - Dezvoltare (Android Emulator): `http://10.0.2.2:8080` prin tunel SSH local (tot cu autentificare obligatorie!).
- **Format:** `application/json; charset=utf-8`, timestamp-uri **ISO-8601 UTC** (`RFC3339` / `2026-12-10T10:15:30Z`).
- **Dimensiune maximă request body:** `16 KiB` pe toate rutele JSON (răspuns `413 Payload Too Large` la depășire; câmpuri necunoscute respinse cu `400`).
- **Timeouts:**
  - Rute JSON standard: `ReadHeaderTimeout: 5s`, `ReadTimeout: 10s`, `WriteTimeout: 15s`, `IdleTimeout: 60s`.
  - Rute streaming (`GET /api/stream`, `GET /api/camera.mjpg`): fără `WriteTimeout` global (gestionate prin `http.ResponseController` + context cancellation + heartbeat periodic `15s`).
- **Security Headers obligatorii pe toate răspunsurile:**
  - `X-Content-Type-Options: nosniff`
  - `X-Frame-Options: DENY`
  - `Referrer-Policy: no-referrer`
  - `Cache-Control: no-store` (pe `/api/*`)
  - `Content-Security-Policy` strict pe interfața `web/`.

### 1.1 Format Standard de Eroare

Toate erorile `4xx`/`5xx` returnează același envelope JSON (fără stack trace-uri sau secrete interne):

```json
{
  "error": {
    "code": "unauthorized",
    "message": "Authentication required or token expired.",
    "details": null
  }
}
```

Coduri HTTP standardizate:
- `400 Bad Request` (`invalid_request`) — JSON invalid, câmpuri necunoscute, parametri query invalizi.
- `401 Unauthorized` (`unauthorized`, `token_expired`, `token_revoked`) — credențiale invalide sau lipsă token.
- `403 Forbidden` (`forbidden`) — rol insuficient sau lipsă header CSRF pentru sesiuni cookie.
- `404 Not Found` (`not_found`) — resursă inexistentă (alertă, snapshot).
- `409 Conflict` (`conflict`) — stare hardware/business incompatibilă (ex. operație blocată în lockdown).
- `413 Payload Too Large` (`payload_too_large`) — body peste limita admisă.
- `429 Too Many Requests` (`rate_limited`) — rată depășită (include header `Retry-After`).
- `503 Service Unavailable` (`service_unavailable`) — cameră indisponibilă / fără frame-uri, limită stream-uri atinsă.

---

## 2. Autentificare, Roluri și Permisiuni

### 2.1 Mecanisme de Autentificare
1. **Aplicația Mobilă & Clienți API (`Authorization: Bearer <access_token>`):**
   - `access_token`: JWT `HS256` (cheie 256-bit din env) cu `sub` (user ID), `usr` (username), `role`, `sid` (session ID), `jti`, `iat`, `exp` (**TTL: 15 minute**).
   - `refresh_token`: token opac 256-bit (stocat ca hash SHA-256 în SQLite `auth_sessions`, **TTL: 7 zile**), cu **rotație obligatorie** la fiecare `/api/auth/refresh` și revocare la reuse-detection sau `/api/auth/logout`.
2. **Interfața Locală Kiosk (Browser Chromium pe Raspberry Pi) — implementată (`internal/api/kiosk_session.go`, `scripts/kiosk.sh`):**
   - **NU** folosește loopback bypass și nu ține tokenul API.
   - Hub-ul scrie un secret de 256 biți în `/run/smarthome/kiosk.bootstrap` (`0640`, grup `smarthome-kiosk`), la pornire și din nou după fiecare folosire: fiecare secret merge o singură dată.
   - `kiosk.sh` deschide dashboard-ul cu secretul în fragmentul URL (`#kiosk-bootstrap=…`, printr-o pagină locală `0600`, deci nici în linia de comandă), pagina îl scoate din adresă și apelează `POST /api/auth/kiosk-session`, primind cookie-ul `smarthome_kiosk` (`HttpOnly; SameSite=Strict; Path=/api`).
   - Schimbul și cookie-ul sunt acceptate doar de pe Pi (loopback). E gardul al doilea: primul este fișierul secret, pe care nicio cerere din rețea nu îl poate citi.
   - Sesiunea se reînnoiește la fiecare cerere și la fiecare heartbeat SSE și expiră după 7 zile nefolosită. Rezistă la restartul hub-ului: pe disc stau doar hash-uri (`data/kiosk_sessions.json`, `0600`), cel mult 4 sesiuni.
   - Toate mutațiile prin cookie necesită în plus header-ul `X-Smarthome: 1` (protecție CSRF).
   - Până la RBAC (Faza 5), sesiunea kiosk are aceleași drepturi ca tokenul.
3. **Telefoane împerecheate prin cod QR — implementat (`internal/api/phones.go`):**
   - Fiecare telefon primește propriul token (256 de biți), pe care îl trimite ca `Authorization: Bearer <token>`, la fel ca `SMARTHOME_API_TOKEN` azi. Restul API-ului nu se schimbă.
   - Codul QR apare doar pe ecranul Pi-ului (Users → Phones → Add phone), după PIN-ul de admin. Codul din el merge o singură dată și cel mult 2 minute; un cod nou îl anulează pe cel de dinainte.
   - Hub-ul ține pe disc doar hash-ul SHA-256 al fiecărui token (`data/phones.json`, `0600`), cel mult 20 de telefoane. Un telefon scos din listă (cu PIN) primește `401` de la următoarea cerere.
   - Ce face un telefon apare în jurnal cu numele lui, de exemplu `System DISARMED by phone "Pixel 8" (192.168.0.50)`.
   - `SMARTHOME_API_TOKEN` rămâne valabil, ca aplicația de acum să meargă până trece pe împerechere.
   - Tokenurile nu expiră. Expirarea și rolurile rămân în planul JWT de la punctul 1 (Faza 5).
   - Un telefon care aduce propria cheie se împerechează în schimb pe canalul criptat (§2.3) și nu primește niciun token.
4. **Media / Imagini (fără Bearer token în URL):**
   - **Mobil (React Native):** `<Image source={{ uri, headers: { Authorization: "Bearer <access_token>" } }} />` → **zero tokenuri în URL**.
   - **Browser Kiosk:** cookie-ul `HttpOnly` de sesiune este trimis automat de Chromium pe același origin → **zero tokenuri în URL**.
   - **Fallback punctual (doar dacă un client media nu poate seta headere/cookie):** `POST /api/auth/media-ticket` emite un ticket opac de unică folosință / TTL `30s` cu scope strict `camera:read` (niciodată tokenul principal), mascat din toate logurile HTTP.

### 2.2 Matrice Roluri (RBAC)

| Rol | Destinatari | Permisiuni |
|---|---|---|
| `viewer` | **Aplicația mobilă (monitorizare)** | Citire `/api/state`, `/api/stream`, `/api/alerts`, `/api/events`, `/api/history`, `/api/camera.*`, `/api/snapshots/{name}`, `/api/auth/me`, plus acțiuni de monitorizare alerte (`read`, `resolve`, `read-all`). **Fără** acces la control ușă, lockdown, electrocasnice sau administrare utilizatori. |
| `kiosk` | **Dashboard local Raspberry Pi** | Toate permisiunile `viewer` + operațiile locale ale panoului fizic de perete (cu PIN suplimentar pentru disarm, eliberare lockdown și management tag-uri RFID). |
| `admin` | **Administrare sistem** | Toate permisiunile + management utilizatori API și configurații runtime permise. |

---

### 2.3 Canalul criptat telefon ↔ Pi — implementat (`internal/api/securechan.go`)

**Scop.** Nimeni din Wi-Fi-ul casei nu poate citi, schimba sau retrimite ce schimbă telefonul cu Pi-ul, iar telefonul știe că vorbește cu Pi-ul lui și nu cu un aparat care se dă drept el. Totul rămâne local: nu e nevoie de internet, certificate sau server extern. Cheile se fac pe Pi și pe telefon, iar cheia publică a Pi-ului ajunge la telefon doar prin codul QR de pe ecran. Fiecare apartament are Pi-ul lui, cu cheia lui. Un telefon împerecheat cu un apartament nu poate deschide altul.

**Primitive.** X25519, HKDF-SHA256, XChaCha20-Poly1305 (nonce aleator de 24 de octeți), base64url fără padding (`b64`). `‖` înseamnă octeți lipiți. `seal(k, text, aad) = nonce ‖ criptotext ‖ tag`. Etichetele (`smarthome/v1/…`) sunt octeții ASCII exacți. Clientul de referință, testat pe un hub real, e [`clients/secure-channel/secureChannel.ts`](../clients/secure-channel/secureChannel.ts), iar pașii pentru aplicație sunt în [MOBILE_ENCRYPTED_CHANNEL.md](./MOBILE_ENCRYPTED_CHANNEL.md).

**Chei.**
- Pi: `data/hub_key` (X25519, `0600`), făcută o singură dată. Dacă se pierde, telefoanele trebuie împerecheate din nou. Un fișier care există, dar nu poate fi citit, nu e înlocuit niciodată: hub-ul folosește atunci o cheie doar până la restart și scrie motivul în jurnal.
- Telefon: câte o pereche X25519 pentru fiecare casă, în SecureStore. Cheia secretă nu iese niciodată de pe telefon.
- Cheia comună telefon–Pi: `K = HKDF(sha256, X25519(secret, publicCelălalt), salt gol, "smarthome/v1/static" ‖ hubPub ‖ phonePub, 32)`.
- Codul QR primește câmpul `"key": b64(hubPub)`. Aplicațiile care nu îl folosesc îl ignoră.

**1. Împerechere: `POST /api/pair`**
- Cerere: `{"pub": b64(phonePub), "box": b64(seal(K, {"code","name"}, "smarthome/v1/pair" ‖ phonePub))}`.
- Răspuns `200`: `{"id", "box": b64(seal(K, {"id","name","home"}, "smarthome/v1/paired" ‖ phonePub))}`. Telefonul acceptă doar dacă `box` se deschide cu `K` și `id`-ul din interior e același.
- `401`: cod greșit, folosit sau expirat. Un `box` care nu se deschide nu consumă codul.
- `409`: casa are deja 20 de telefoane. O împerechere nouă cu aceeași cheie păstrează locul telefonului.

**2. Sesiune: `POST /api/s/hello`**
- Cerere: `{"id", "n": b64(32 octeți aleatori), "e": b64(ePhone), "box": b64(seal(K, "hello", "smarthome/v1/hello" ‖ id ‖ n ‖ e))}`. `ePhone` e o cheie X25519 de unică folosință.
- Răspuns `200`: `{"sid": b64(16 o.), "n": b64(nh), "e": b64(eHub), "box": b64(seal(K, "ok", "smarthome/v1/hello-ok" ‖ id ‖ n ‖ e ‖ sid ‖ nh ‖ eHub))}`. Telefonul verifică `box`, deci Pi-ul și-a dovedit cheia.
- Cheia sesiunii: `SK = HKDF(sha256, K ‖ X25519(ePhone, eHub), n ‖ nh, "smarthome/v1/session" ‖ sid ‖ e ‖ eHub, 32)`. Cheile de unică folosință fac ca traficul înregistrat azi să rămână sigilat și dacă o cheie se scurge mai târziu.
- `401`: telefonul nu (mai) e împerecheat. Aplicația scoate casa și cere o împerechere nouă.
- O sesiune expiră după 12 ore nefolosită și oricum după 24 de ore. Un telefon are cel mult 4 sesiuni, iar hub-ul cel mult 64.

**3. Cereri: `POST /api/s`**
- Corp text: `b64(sid ‖ seq ‖ seal(SK, {"m":"GET"|"POST","p":"/api/…","b":<JSON opțional>}, "smarthome/v1/req" ‖ sid ‖ seq))`. `seq` are 8 octeți big-endian, începe de la 1 și crește. Fiecare valoare merge o singură dată, în orice ordine, în fereastra ultimelor 64.
- Răspuns `200`, corp text: `b64(seal(SK, lungime(4 o.) ‖ {"s": status, "t": content-type} ‖ corp, "smarthome/v1/res" ‖ sid ‖ seq))`. `status` și `corp` sunt exact ce ar fi răspuns ruta direct, inclusiv erorile ei (de exemplu `409` la PIN greșit).
- Erori din afara sigiliului, fără date: `401 session_expired` (hello nou, apoi aceeași cerere), `401 phone_removed`, `400 bad_envelope` (sigiliu greșit, `seq` folosit deja, cale invalidă), `413`.
- Ajunge la orice rută `/api/…` GET sau POST de mai jos, ca telefonul respectiv, fără token. Excepții, cu `403` în interior: `/api/pair`, `/api/auth/*`, `/api/kiosk/*`, `/api/phones/pairing`, `/api/s*`, `/api/stream` și `/api/camera.mjpg`. Camera se citește cadru cu cadru, prin `GET /api/camera.jpg`. O cerere are cel mult 64 KiB, un răspuns cel mult 8 MiB.

**4. Stream live: `POST /api/s/stream`**
- Corpul e un envelope ca la §3, cu `{"m":"GET","p":"/api/stream"}`. Răspunsul e `text/event-stream`.
- Fiecare mesaj SSE de la §3.4 (textul `event: …\ndata: …\n\n`) vine ca `data: b64(seal(SK, mesaj, "smarthome/v1/sse" ‖ sid ‖ seq ‖ n))`, unde `n` are 8 octeți: 1, 2, 3…
- Un cadru care nu se deschide înseamnă reconectare. Stream-ul se închide în clipa în care telefonul e scos.

**5. Modul „doar criptat”: `SMARTHOME_ENCRYPTED_ONLY=true` (sau `-encrypted-only`)**
- Din rețea, API-ul răspunde doar la `GET /api/health`, la `POST /api/pair` cu cheie și la `/api/s/*`. Restul primește `403 encrypted_only`.
- Tokenurile, inclusiv `SMARTHOME_API_TOKEN` și împerecherea cu token, merg doar de pe Pi.
- Se pornește după ce aplicația mobilă trece pe canalul criptat. Până atunci, telefoanele cu token apar în dashboard ca „Not encrypted”.

**Ce nu acoperă:** accesul fizic la Pi (cine citește `data/hub_key` ca root) sau la un telefon deblocat. Din rețea se vede doar că telefonul vorbește cu Pi-ul, cât și când, nu și ce.

## 3. Specificația Rutelor API

### 3.1 Sănătate Sistem

#### `GET /api/health`
- **Auth:** Public (răspuns minim, fără informații sensibile sau versiuni interne detaliate).
- **Rate limit:** 30 req/min per IP.
- **Răspuns `200 OK`** (sau `503 Service Unavailable` dacă SQLite e indisponibil):
```json
{
  "status": "ok",
  "database_ok": true,
  "timestamp": "2026-12-10T10:15:30Z"
}
```

---

### 3.2 Autentificare și Sesiune

#### Împerecherea unui telefon (implementat)

Pașii aplicației mobile, pentru o casă sau pentru mai multe (un hub pe locuință, într-un complex):

1. Scanează codul QR (de exemplu cu `expo-camera`). Conținutul e JSON:
   ```json
   {"type": "smarthome-pair", "v": 1, "home": "Apartament 12", "hubs": ["http://192.168.0.103:8080"], "code": "<22 de caractere>"}
   ```
   Orice alt `type` sau alt `v` înseamnă că nu e un cod Smart Home. `hubs` are una sau mai multe adrese (LAN, VPN), în ordinea în care merită încercate.
2. Trimite `POST {hub}/api/pair` cu `Content-Type: application/json`, `X-Smarthome: 1` și corpul `{"code": "…", "name": "<numele telefonului>"}`.
3. Păstrează răspunsul în `expo-secure-store`, niciodată în `AsyncStorage`: `{home, hubs, token, id}` pentru fiecare casă. Pentru mai multe case, aplicația ține o listă de astfel de intrări.
4. Folosește `token` ca `Authorization: Bearer` pentru toate cererile către acel hub. La `401`, tokenul nu mai e valabil (telefonul a fost scos): aplicația îl șterge și cere o nouă scanare.

#### `POST /api/pair` (implementat)
- **Auth:** codul din QR, în corp, plus `X-Smarthome: 1`. E singura rută pe care un telefon o apelează fără token.
- **Corp:** `{"code": "…", "name": "Pixel 8"}`. Numele are cel mult 40 de caractere; lipsă, devine `Phone`.
- **Răspuns `200 OK`:** `{"token": "…", "id": "ph_…", "name": "Pixel 8", "home": "Apartament 12"}`. Tokenul apare doar aici, o singură dată.
- **Erori:** `401` cod greșit, folosit sau expirat (eveniment de securitate, cel mult unul la 30 s), `409` sunt deja 20 de telefoane.

#### `POST /api/phones/pairing` (implementat, doar ecranul Pi-ului)
- **Auth:** sesiunea kiosk sau token, `X-Smarthome: 1` și PIN-ul de admin: `{"pin": "…"}`; doar de pe Pi (loopback), altfel `403`.
- **Răspuns `200 OK`:** `{"home", "hubs", "expires_at", "payload", "qr": {"size", "path"}}`. `payload` e textul din QR; `qr.path` e desenul lui ca date de cale SVG, pe care dashboard-ul îl desenează singur.
- **Erori:** `409` PIN greșit (cu blocarea obișnuită după 5 încercări) sau hub-ul ascultă doar pe `127.0.0.1`, deci niciun telefon nu l-ar putea găsi.

#### `POST /api/phones/{id}/remove` (implementat)
- **Auth:** token sau sesiunea kiosk, `X-Smarthome: 1` și PIN-ul de admin.
- **Efect:** tokenul telefonului nu mai e acceptat. `404` dacă nu există, `409` PIN greșit.

Lista telefoanelor vine în `GET /api/state` și în evenimentele SSE `state`: `"home": "Apartament 12"` și `"phones": [{"id", "name", "paired", "last_seen"}]`, fără tokenuri sau hash-uri. `last_seen` se actualizează cel mult o dată pe minut.

#### `POST /api/auth/login`
- **Auth:** Public.
- **Rate limit:** 5 încercări eșuate / 5 minute per IP + lockout cont `15 min` după 5 eșecuri consecutive.
- **Request:**
```json
{
  "username": "monitor",
  "password": "********",
  "device_name": "Pixel 8 Pro"
}
```
- **Răspuns `200 OK`:**
```json
{
  "access_token": "<jwt>",
  "refresh_token": "<opaque-token>",
  "token_type": "Bearer",
  "expires_in": 900,
  "user": {
    "id": "usr_01",
    "username": "monitor",
    "role": "viewer"
  }
}
```
- **Erori:** `400`, `401` (mesaj generic `"Invalid credentials"` fără enumerare de user), `429`.

#### `POST /api/auth/refresh`
- **Auth:** Public (necesită `refresh_token` valid în body).
- **Rate limit:** 20 req/min per IP.
- **Request:**
```json
{
  "refresh_token": "<opaque-token>"
}
```
- **Răspuns `200 OK`:** Identic cu `/api/auth/login` (noul `refresh_token` invalidează pe cel anterior; reutilizarea unui token rotit revocă întreaga sesiune și loghează alertă de audit).
- **Erori:** `400`, `401`, `429`.

#### `POST /api/auth/logout`
- **Auth:** Bearer sau Cookie (`viewer` / `kiosk` / `admin`).
- **Request (opțional):** `{"refresh_token": "<opaque-token>"}` (revocă sesiunea curentă din `sid` al tokenului + adaugă `jti` în lista de revocare până la expirare).
- **Răspuns `200 OK`:** `{"ok": true}`

#### `GET /api/auth/me`
- **Auth:** Bearer sau Cookie (`viewer` / `kiosk` / `admin`).
- **Răspuns `200 OK`:**
```json
{
  "id": "usr_01",
  "username": "monitor",
  "role": "viewer",
  "session_id": "ses_abc123",
  "last_login_at": "2026-12-10T10:00:00Z"
}
```

#### `POST /api/auth/media-ticket`
- **Auth:** Bearer (`viewer` / `kiosk` / `admin`).
- **Scop:** Emite un ticket efemer `30s` strict pentru media (`camera:read`) pentru clienți care nu pot trimite header `Authorization` pe fluxuri MJPEG/browser.
- **Răspuns `200 OK`:**
```json
{
  "ticket": "<short-lived-opaque-ticket>",
  "expires_in": 30,
  "scope": "camera:read"
}
```

#### `POST /api/auth/kiosk-session` (implementat)
- **Auth:** secretul de unică folosință din `/run/smarthome/kiosk.bootstrap`, în corp: `{"bootstrap": "<secret>"}`, plus `X-Smarthome: 1`; doar de pe Pi (loopback), altfel `403`.
- **Răspuns `200 OK`:** setează cookie-ul `smarthome_kiosk` (`HttpOnly; SameSite=Strict; Path=/api`) și returnează `{"ok": true}`; hub-ul scrie imediat un secret nou.
- **Erori:** `401` secret greșit sau deja folosit (eveniment de securitate, cel mult unul la 30 s), `404` când hub-ul pornește fără `-kiosk-bootstrap`.

#### `POST /api/kiosk/close` (implementat)
- **Auth:** token sau sesiunea kiosk, `X-Smarthome: 1` și PIN-ul de admin: `{"pin": "…"}`; doar de pe Pi (loopback), altfel `403`.
- **Efect:** hub-ul verifică PIN-ul (`409` dacă e greșit) și scrie evenimentul; dashboard-ul își închide apoi singur fereastra (`window.close()`). Hub-ul nu trimite semnale altor procese.

#### `POST /api/kiosk/unlock` (implementat)
- **Auth:** la fel ca `POST /api/kiosk/close`: doar de pe Pi (loopback), cu PIN-ul de admin `{"pin": "…"}`.
- **Efect:** hub-ul verifică PIN-ul (`409` dacă e greșit; după 5 greșeli, blocat un minut) și scrie evenimentul. Ușa nu se schimbă.
- **Blocarea atingerii** o face dashboard-ul, doar pe ecranul Pi-ului. Datele rămân vizibile și se actualizează, dar răspunde doar lacătul din dreapta sus. Se blochează la pornire, când ușa se încuie după o deschidere, la lockdown, după 2 minute fără atingeri cu ușa încuiată, sau din lacăt. Alarmele apar și se pot confirma și cu atingerea blocată. Hub-ul nu refuză cererile unui ecran blocat: blocarea oprește atingerile, nu un program care rulează pe Pi.
- `GET /api/state` are în plus `security.pin_set`. Fără PIN configurat, atingerea nu se blochează, pentru că nu ar mai putea fi deblocată.

---

### 3.3 Stare Live și Monitorizare

#### `GET /api/state`
- **Auth:** Bearer sau Cookie (`viewer` / `kiosk` / `admin`).
- **Rate limit:** 60 req/min per sesiune.
- **Compatibilitate:** Păstrează structura `PiHubState` din `HackAtlonACIEE` (deja parsată de `SmarHomeApp/mobile`) și adaugă secțiunea `system` (diagnostic RPi 4 & backend) și `alert_counts`.
- **Notă de securitate:** Pentru rolul `viewer` (mobil), câmpurile sensibile de administrare (`users` rezidenți RFID, `enroll`, `link.last_raw` dacă conține tag) sunt omise sau mascate strict (`••••1234`).
- **Răspuns `200 OK`:**
```json
{
  "now": "2026-12-10T10:15:30Z",
  "link": {
    "connected": true,
    "online": true,
    "age_ms": 140,
    "seq": 4821,
    "sig_mode": "fnv16",
    "stats": {
      "frames": 4821,
      "bad_sig": 0,
      "replays": 0,
      "malformed": 0,
      "gaps": 0,
      "reboots": 0
    }
  },
  "sensors": {
    "t": 22.6,
    "h": 46.0,
    "gas": 1015,
    "gas_level": "ok",
    "gas_alarm_below": 100,
    "pir": 0,
    "rfid": "NONE",
    "temp_level": "ok",
    "temp_alarm_above": 40.0
  },
  "door": {
    "known": true,
    "relay": 0,
    "trigger": "INIT",
    "lockdown": 0,
    "want_lockdown": false,
    "pending": null,
    "last_scan": null
  },
  "security": {
    "mode": "HOME",
    "armed": false,
    "arm_in_s": 0,
    "intruder": null,
    "pir_ago_ms": 18400,
    "cam_ago_ms": -1,
    "person_ago_ms": -1,
    "gas_emergency": false,
    "heat_alarm": false
  },
  "banner": null,
  "camera": {
    "enabled": true,
    "ok": true,
    "score": 0.008,
    "motion": false,
    "fps": 10.0
  },
  "ai": {
    "enabled": true,
    "ready": true,
    "active": false,
    "ok": false,
    "model": "yolox_nano 416x320",
    "infer_ms": 285,
    "persons": [],
    "age_ms": -1
  },
  "alert_counts": {
    "total": 4,
    "active": 1,
    "unread": 1,
    "critical": 0
  },
  "system": {
    "backend_version": "1.0.0",
    "uptime_seconds": 86412,
    "database_ok": true,
    "sse_clients": 2,
    "camera_streams": 1,
    "cpu_temp_c": 48.2,
    "memory_used_pct": 24.5,
    "disk_used_pct": 18.1,
    "sim": false
  },
  "sim": false
}
```

---

### 3.4 Flux Real-Time (Server-Sent Events)

#### `GET /api/stream`
- **Auth:** Bearer (`Authorization: Bearer <access_token>`) sau Cookie (`viewer` / `kiosk` / `admin`).
- **Limite:** Max `20` conexiuni SSE simultane global și max `4` per sesiune/utilizator (`503` la depășire).
- **Headers răspuns:** `Content-Type: text/event-stream`, `Cache-Control: no-store`, `X-Accel-Buffering: no`.
- **Evenimente SSE garantate:**
  1. `hello` (trimis imediat la conectare):
     ```text
     retry: 2000
     event: hello
     data: {"web":"a1b2c3d4e5f6","server_time":"2026-12-10T10:15:30Z","role":"viewer"}
     ```
  2. `state` (imediat la conectare, apoi coalesced max ~4–6 push/s la modificări):
     ```text
     event: state
     data: { ... PiHubState JSON ... }
     ```
  3. `event` (la fiecare eveniment nou de audit/sistem permis rolului):
     ```text
     event: event
     data: {"id":125,"time":"2026-12-10T10:15:31Z","level":"info","kind":"link","msg":"Arduino telemetry online"}
     ```
  4. `alert` (la crearea sau actualizarea `read`/`resolve` a unei alerte):
     ```text
     event: alert
     data: {"action":"created","alert":{ ... AlertRecord ... }}
     ```
  5. `heartbeat` (la fiecare `15s` pentru menținerea conexiunii și detectarea deconectărilor pe mobil):
     ```text
     event: heartbeat
     data: {"ts":"2026-12-10T10:15:45Z"}
     ```
- **Expirare token în timpul SSE:** serverul verifică periodic validitatea sesiunii/TTL-ului; la revocare sau expirare trimite `event: auth_expired` (`data: {"reason":"token_expired"}`) și închide fluxul controlat pentru a declanșa refresh-ul clientului.

---

### 3.5 Alerte Persistente

#### `GET /api/alerts`
- **Auth:** Bearer sau Cookie (`viewer` / `kiosk` / `admin`).
- **Query params:**
  - `category`: `CRITICAL` | `WARNING` | `MOTION` | `SYSTEM` (opțional)
  - `severity`: `critical` | `warning` | `info` (opțional)
  - `sensor`: `temperature` | `humidity` | `gas` | `motion` | `security` | `door` | `arduino` | `camera` | `raspberry_pi` (opțional)
  - `resolved`: `true` | `false` (opțional)
  - `unread_only`: `true` | `false` (opțional)
  - `since_id`: integer/timestamp (opțional, suport poll incremental)
  - `limit`: `1..500` (implicit `100`), `offset`: `>= 0` (implicit `0`)
- **Răspuns `200 OK`:**
```json
{
  "alerts": [
    {
      "id": "alt_0193f1a2",
      "alert_key": "gas:critical",
      "type": "gas_emergency",
      "category": "CRITICAL",
      "severity": "critical",
      "title": "Gas Emergency Detected",
      "description": "Raw ADC reading dropped to 72 (alarm threshold < 100).",
      "source_sensor": "gas",
      "snapshot": null,
      "timestamp": "2026-12-10T10:12:00Z",
      "is_read": false,
      "read_at": null,
      "is_resolved": false,
      "resolved_at": null,
      "resolved_by": null,
      "source_mode": "hardware"
    }
  ],
  "total": 1,
  "unread_count": 1,
  "unresolved_count": 1,
  "active_critical_count": 1
}
```

#### `POST /api/alerts/{id}/read`
- **Auth:** Bearer sau Cookie (`viewer` / `kiosk` / `admin`).
- **Răspuns `200 OK`:** `{"ok": true, "alert": { ...AlertRecord... }}` + broadcast SSE `event: alert` (`action: "updated"`).
- **Erori:** `404 Not Found`.

#### `POST /api/alerts/{id}/resolve`
- **Auth:** Bearer sau Cookie (`viewer` / `kiosk` / `admin`).
- **Răspuns `200 OK`:** `{"ok": true, "alert": { ...AlertRecord... }}` (marchează și `is_read = true`, `resolved_by = current_user.username`) + broadcast SSE `event: alert` (`action: "updated"`).
- **Erori:** `404 Not Found`.

#### `POST /api/alerts/read-all`
- **Auth:** Bearer sau Cookie (`viewer` / `kiosk` / `admin`).
- **Răspuns `200 OK`:** `{"ok": true, "updated": 5}` + broadcast SSE `event: alert` (`action: "read_all"`).

---

### 3.6 Evenimente (Audit & Sistem)

#### `GET /api/events`
- **Auth:** Bearer sau Cookie (`viewer` / `kiosk` / `admin`).
- **Query params:** `since` (int64 event ID, implicit `0`), `limit` (`1..500`, implicit `100`), `kind` (opțional: `door`, `access`, `security`, `gas`, `fire`, `link`, `system`, `camera`, `auth`).
- **Răspuns `200 OK`:**
```json
{
  "events": [
    {
      "id": 125,
      "time": "2026-12-10T10:15:31Z",
      "level": "info",
      "kind": "link",
      "msg": "Arduino telemetry online (signature + sequence verified)",
      "snapshot": ""
    }
  ],
  "total": 1
}
```

---

### 3.7 Istoric Persistent Senzori (SQLite)

#### `GET /api/history`
- **Auth:** Bearer sau Cookie (`viewer` / `kiosk` / `admin`).
- **Query params:**
  - `range`: `1h` | `24h` | `7d` | `30d` (implicit `24h`)
  - `sensor`: `temperature` | `humidity` | `gas` | `motion` (opțional; omis returnează toate seriile)
  - `max_points`: `10..500` (implicit `120`, agregare pe bucket pentru intervale lungi)
- **Izolare date:** returnează exclusiv `source_mode = 'hardware'` în modul normal (și exclusiv `'sim'` când serverul rulează cu `-sim`, marcat explicit în `"mode"`).
- **Răspuns `200 OK`:**
```json
{
  "range": "24h",
  "mode": "hardware",
  "stats": {
    "temperature": { "count": 288, "min": 20.4, "max": 24.8, "avg": 22.3 },
    "humidity": { "count": 288, "min": 41.0, "max": 53.5, "avg": 46.8 },
    "gas": { "count": 288, "min": 1008, "max": 1020, "avg": 1015.4 }
  },
  "temperature": [
    { "timestamp": "2026-12-10T09:00:00Z", "value": 22.4, "raw_value": 22.4, "detected": null, "status": "normal" }
  ],
  "humidity": [
    { "timestamp": "2026-12-10T09:00:00Z", "value": 46.0, "raw_value": 46.0, "detected": null, "status": "normal" }
  ],
  "gas": [
    { "timestamp": "2026-12-10T09:00:00Z", "value": 1015, "raw_value": 1015, "detected": false, "status": "normal" }
  ],
  "motion_events": [
    { "timestamp": "2026-12-10T09:14:22Z", "value": 1, "raw_value": 1, "detected": true, "status": "warning" }
  ],
  "system_events": [
    { "id": "evt-125", "event_type": "link", "source": "arduino", "status": "online", "message": "Arduino telemetry online", "source_mode": "hardware", "timestamp": "2026-12-10T08:00:00Z" }
  ],
  "alerts": []
}
```

---

### 3.8 Cameră și Snapshot-uri

#### `GET /api/camera.jpg`
- **Auth:** Bearer sau Cookie (`viewer` / `kiosk` / `admin`) — opțional ticket efemer `X-Media-Ticket` / fallback documentat.
- **Comportament:** Apelează `cam.TouchViewer(5 * time.Second)` pentru a menține detecția AI activă cât timp un client autorizat cere snapshot-uri live; returnează `image/jpeg` cu `Cache-Control: no-store`.
- **Rate limit:** 5 req/sec per sesiune.
- **Erori:** `401`, `429`, `503` (cameră dezactivată sau fără frame-uri).

#### `GET /api/camera.mjpg`
- **Auth:** Bearer sau Cookie (sau ticket efemer `camera:read` la inițierea stream-ului).
- **Limite:** Max `4` stream-uri MJPEG simultane pe Raspberry Pi (`503` la depășire), pentru a preveni saturarea CPU/lățimii de bandă.
- **Comportament:** Apelează `defer cam.Watch()()`; servește `multipart/x-mixed-replace; boundary=frame`.

#### `GET /api/snapshots/{name}`
- **Auth:** Bearer sau Cookie (`viewer` / `kiosk` / `admin`).
- **Validare strictă nume fișier:** Regex `^[0-9]{8}-[0-9]{6}\.[0-9]{3}-[a-z-]+\.jpg$` + verificare că rezolvarea `filepath.Join(snapDir, name)` rămâne strict în `snapDir` (anti path-traversal).
- **Răspuns:** `200 OK` (`image/jpeg`), `404 Not Found` pentru nume invalid sau inexistent.

---

### 3.9 Rute Locale de Control (Exclusiv Kiosk / Admin — NU în Aplicația Mobilă)

Aceste rute sunt migrate din `HackAtlonACIEE` exclusiv pentru funcționarea panoului fizic local de pe Raspberry Pi (rol `kiosk` / `admin`) și **nu** sunt apelate sau expuse în UI-ul mobil de monitorizare:
- `POST /api/door/unlock`, `POST /api/door/lock` (`kiosk`, `admin`)
- `POST /api/security/arm`, `POST /api/security/disarm` (PIN), `POST /api/security/lockdown` (PIN la release), `POST /api/security/ack`, `POST /api/security/test` (`kiosk`, `admin`)
- `POST /api/appliances/{id}` (`kiosk`, `admin`)
- `POST /api/users/enroll`, `POST /api/users/enroll/cancel`, `POST /api/users/{id}/delete` (PIN), `POST /api/users/{id}/enable` (PIN) (`kiosk`, `admin`)
- `POST /api/sim/{kind}` (disponibil **doar** când serverul rulează cu `-sim` în mediu non-producție, rol `admin`/`kiosk`). `kind` poate fi: `motion`, `rfid`, `gas` (`{on}`) sau `heat` (`{on}`, 47 °C simulat, care declanșează regula reală de incendiu).

### 3.10 Alarmele blocului (implementat)

Proiectarea e în [BUILDING.md](./BUILDING.md).

**Pe hub-ul apartamentului**

- `GET /api/state` are în plus câmpul `building`, care lipsește dacă blocul nu e configurat: `{linked, building, name, floor, url, online, error?, removed?, alarms: [{kind: "fire"|"gas", floor, since}], test}`. Aplicația mobilă îl poate afișa ca atare. Avertizarea ajunge oricum la aplicația deschisă, ca alertă obișnuită, pe `GET /api/stream`.
- `POST /api/building/link {url, code, pin}` → `{ok, building, name, floor}`. Merge doar de pe ecranul Pi-ului, cu PIN-ul casei.
- `POST /api/building/unlink {pin}`. Merge doar de pe ecranul Pi-ului.

**Pe bloc (`SMARTHOME_MODE=building`), din rețea, doar prin canalul criptat**

- `GET /api/health` → `{"status":"ok","mode":"building",...}`. Hub-ul unui apartament răspunde cu `"mode":"home"`.
- `GET /api/building/key` → `{name, key}`. Apartamentul verifică amprenta cheii cu ultimele 8 caractere ale codului.
- `POST /api/pair`, `POST /api/s/hello`, `POST /api/s`, `GET /api/s/stream` funcționează ca la telefoane (§2.3).
- În tunel:
  - `POST /api/apt/report {gas, fire, sim}`;
  - `GET /api/stream` primește evenimentele `warning` `{building, alarms, test}`, fără alarma proprie a apartamentului.
- Orice altă cerere din rețea primește `403 encrypted_only`.

**Pe bloc, doar de pe ecranul lui** (local, cu cookie-ul primit după PIN)

| Rută | Ce face |
|---|---|
| `POST /api/auth/pin-session {pin}` | Deschide sesiunea ecranului. După 5 PIN-uri greșite, ecranul se blochează un minut. |
| `GET /api/state` | Întoarce `{mode: "building", name, now, url, apartments: [{id, name, floor, linked, last_seen, online, sim, gas, fire}], test, unacked}`. |
| `GET /api/stream`, `GET /api/events`, `GET /api/alerts` | La fel ca pe hub-ul unui apartament. |
| `POST /api/building/apartments/code {name, floor, pin}` | Întoarce `{code, name, floor, url, expires_at}`. |
| `POST /api/building/apartments/{id}/remove {pin}` | Scoate apartamentul din bloc. |
| `POST /api/building/ack` | Confirmă alarma pe ecranul blocului. |
| `POST /api/building/test {on}` | Pornește sau oprește testul de alarmă. |

---

### 3.11 Energie (implementat, `internal/energy`)

#### `GET /api/energy?range=today|7d|30d`
- **Auth:** token, sesiunea kiosk sau canalul criptat. Fără `range` înseamnă `today`. Un `range` necunoscut primește `400`.
- **Răspuns `200 OK`:**
```json
{
  "range": "today",
  "at": "2026-12-11T12:40:00+02:00",
  "now": {"solar_w": 1850, "house_w": 420, "price": 1.31},
  "points": [
    {"t": "2026-12-11T11:00:00+02:00", "produced": {"kwh": 2.02, "ron": 2.64}, "used": {"kwh": 0.38, "ron": 0.5}, "price": 1.31},
    {"t": "2026-12-11T12:00:00+02:00", "produced": {"kwh": 1.3, "ron": 1.7}, "used": {"kwh": 0.27, "ron": 0.35}, "price": 1.31, "partial": true},
    {"t": "2026-12-11T13:00:00+02:00", "price": 1.28}
  ],
  "total": {"produced": {"kwh": 6.6, "ron": 8.7}, "used": {"kwh": 4.4, "ron": 5.6}, "balance": {"kwh": 2.2, "ron": 3.1}, "price": 1.42},
  "previous": {"produced": {}, "used": {}, "balance": {}, "price": 1.45},
  "price_source": "market",
  "rate_date": "2026-12-10",
  "panels_kwp": 5,
  "simulated": true
}
```
- **`points`:** pentru `today`, cele 24 de ore ale zilei. Orele care urmează au doar prețul, iar ora curentă are `partial`. Pentru `7d` și `30d`, zile întregi, până ieri inclusiv.
- **`balance`:** produs minus consumat. Negativ înseamnă luat din rețea. În RON, fiecare oră e socotită la prețul ei.
- **`previous`:** ieri până la aceeași oră, respectiv cele 7 sau 30 de zile de dinainte.

**Ce e real și ce e simulat**

| Dată | Sursă |
|---|---|
| Prețul orar | piața pentru ziua următoare (PZU) din România, de la `api.energy-charts.info`, la cursul BNR. Fără transport, distribuție, taxe și TVA, deci mai mic decât pe factură. |
| Panourile (5 kW) | simulate: poziția reală a soarelui la Galați și un cer inventat, același pentru o zi dată |
| Aparatele din dashboard | puterea lor (ele însele simulate) adunată la 5 s și păstrată pe ore în `data/energy.json` |
| Restul casei și orele în care hub-ul nu măsura | simulate |

`price_source` e `market`, `simulated` (fără internet sau cu `SMARTHOME_ENERGY_PRICES=false`) sau `mixed`. Prețurile se păstrează în `data/prices.json`, deci merg și fără internet cât timp ziua e deja descărcată. Hub-ul cere doar țara și zilele; nu trimite nimic despre casă. Datele de piață sunt oferite de energy-charts.info doar pentru uz privat și intern.

### 3.12 Vremea (implementat, `internal/weather`)

#### `GET /api/weather`
- **Auth:** token, sesiunea kiosk sau canalul criptat.
- **Răspuns `200 OK`:**
```json
{
  "place": "Galați",
  "now": {"t": "2026-12-11T12:00:00+02:00", "temp": 1.4, "code": 3, "day": true, "humidity": 87, "wind": 12.5},
  "today": {"min": -0.5, "max": 5.1},
  "fetched": "2026-12-11T12:20:00+02:00"
}
```
- **`code`:** codul WMO al vremii (0 senin, 3 înnorat, 45 ceață, 61 ploaie, 71 ninsoare, 95 furtună). **`humidity`:** umiditatea de afară, în %. **`wind`:** vântul, în km/h. **`today`:** minima și maxima zilei, în °C.
- Fără `now`, hub-ul nu are prognoză pentru ora asta: nu a avut încă internet sau `SMARTHOME_WEATHER=false`.
- Sursa e [Open-Meteo](https://open-meteo.com/) (CC BY 4.0, gratuit pentru uz necomercial). Hub-ul cere prognoza cel mult o dată pe oră, doar cât se uită cineva sau cât ține o vacanță (§3.13), și trimite doar coordonatele orașului. O păstrează 7 zile în `data/weather.json`, deci merge și fără internet.

### 3.13 „Pregătește casa” și vacanța (implementat, `internal/hub/presets.go`, `vacation.go`)

Familia își face butoanele (`scenes`) și modurile de vacanță. Hub-ul le ține în `data/presets.json` (`0600`), împreună cu programările și cu vacanța care rulează, deci o pană de curent nu schimbă nimic. Telefonul poate fi plecat: hub-ul pornește singur ce e programat.

`GET /api/state` (și `state` din `GET /api/stream`) are în plus:
```json
{
  "scenes": [
    {
      "id": "warm-home", "name": "Warm home", "icon": "flame", "pinned": true, "lead_min": 45,
      "actions": [
        {"id": "heater-bedroom", "on": true, "target": 22},
        {"id": "light-living", "on": true, "level": 60}
      ],
      "planned": {"arrive_at": "2026-12-14T16:30:00Z", "start_at": "2026-12-14T15:45:00Z"}
    }
  ],
  "vacation": {
    "modes": [{"id": "winter", "name": "Winter", "icon": "snowflake", "min_temp": 13, "max_temp": null, "arm": true}],
    "active": {
      "mode": "winter", "name": "Winter", "since": "2026-12-11T07:11:40Z", "doing": "holding",
      "msg": "The heating starts below 13 °C: 22.5 °C inside, -2 °C outside", "outside": -2
    }
  }
}
```
`planned` și `active` sunt `null` când nu e nimic programat sau pornit. Un hub fără aceste funcții are `null` la `scenes` și `vacation`.

| Rută (toate `POST`, fără PIN) | Corp | Ce face |
|---|---|---|
| `/api/scenes`, `/api/scenes/{id}` | `{name, icon, pinned, lead_min, actions}` | Face un buton nou, respectiv îl schimbă pe cel cu `id`. Întoarce `{ok, id}`. |
| `/api/scenes/{id}/run` | `{}` sau `{"in_min": 90}` | Pornește acum, sau la timp pentru sosirea de peste 90 de minute (cel mult 180 de zile). |
| `/api/scenes/{id}/cancel` | `{}` | Anulează programarea. |
| `/api/scenes/{id}/delete` | `{}` | Șterge butonul. |
| `/api/vacation/modes`, `/api/vacation/modes/{id}` | `{name, icon, min_temp, max_temp, arm}` | Mod nou, respectiv schimbat, chiar și cel activ. Întoarce `{ok, id}`. |
| `/api/vacation/modes/{id}/delete` | `{}` | Șterge modul. Cel activ nu se poate șterge. |
| `/api/vacation/start` | `{"mode": "winter"}`, opțional cu `"scene"` și `"back_in_min"` | Pornește vacanța sau îi schimbă modul. Cu `scene` și `back_in_min`, butonul pregătește casa pentru întoarcere. |
| `/api/vacation/end` | `{}` | Încheie vacanța. |

- **Auth:** token, sesiunea kiosk sau canalul criptat. Ce refuză hub-ul vine ca `409 conflict`, cu un mesaj de arătat omului.
- **Limite:** nume de 1–24 de caractere pe un rând; `icon` un nume scurt (`a-z0-9-`); `lead_min` 0–180; cel mult 12 butoane și 8 moduri; `min_temp` 5–25 °C, `max_temp` 18–31 °C, cu cel puțin 3 °C între ele. Reglajele aparatelor sunt cele de la `POST /api/appliances/{id}`; încălzirea acceptă acum 5–30 °C.
- **`in_min` e o durată, nu o oră**, ca un telefon și un Pi cu ceasuri diferite să se înțeleagă.
- **Programări:** butonul pornește cu `lead_min` minute înainte de sosire. După o pană de curent pornește și cu întârziere, dar nu mai târziu de 3 ore după ora sosirii.
- **Vacanța, iarna:** încălzirea ține `min_temp`. La −7 °C afară sau mai frig ține cu 2 °C mai mult. Fără citire de la senzor, încălzirea merge pe termostatul ei.
- **Vacanța, vara:** peste `max_temp`, hub-ul ventilează dacă afară e cu cel puțin 2 °C mai răcoare decât în casă; altfel pornește aerul condiționat. Temperatura de afară vine din prognoză (§3.12).
- **La pornire** stinge luminile, anulează programările vechi și, cu `arm`, armează alarma. **Cât ține**, refuză comenzile manuale pentru încălzire, aer condiționat și ventilație. **La sfârșit** le pune la loc cum erau, dar nu dezarmează.
- **Un buton pornit în timpul vacanței o încheie:** familia se întoarce.
- **Gazul și incendiul au prioritate:** butoanele așteaptă sau sunt refuzate, vacanța stă pe pauză și nu se poate porni sau încheia. La incendiu, oprește și aerul pe care îl pornise ea. După alarmă, încălzirea revine singură.
- Butoanele și vacanța nu deschid ușa, nu dezarmează și nu sună.

Aparatele sunt simulate, ca peste tot în hub; temperatura din casă (DHT11) și cea de afară sunt reale.

Valorile de pornire: 13 °C iarna e pragul de 55 °F recomandat de obicei pentru o casă goală; −7 °C (20 °F) e temperatura de afară la care, în măsurătorile Universității din Illinois, au început să înghețe țevile neizolate din spații neîncălzite.

## 4. Aliniere Tipuri TypeScript (`SmarHomeApp/mobile`)

Tipurile din `SmarHomeApp/mobile/src/types/` vor fi sincronizate în Faza 7 cu acest contract:
- `AuthTokens`, `AuthUser`, `LoginRequest`, `LoginResponse`
- `PiHubState` (extins cu `system?: SystemDiagnostics` și `alert_counts`)
- `AlertRecord` și `AlertsListResponse` (aliniate 1:1 cu `GET /api/alerts`)
- `HistoryResponse` (aliniat 1:1 cu `GET /api/history`, eliminând necesitatea stocării efemere în RAM)
- `SseEvent` union (`hello` | `state` | `event` | `alert` | `heartbeat` | `auth_expired`)
- Eliminarea tipurilor legacy specifice `SmarHomeApp/backend` (ex. `WebSocketIncomingMessage`, `MockScenario`, `HardwareConfig` serial/mqtt).
