# Prompt pentru aplicația mobilă: canalul criptat

Textul de mai jos e scris ca să fie dat direct asistentului AI care lucrează în `SmarHomeApp/mobile`. Protocolul complet e în [API_CONTRACT.md](./API_CONTRACT.md) §2.3.

---

## Context

Hub-ul Go de pe Raspberry Pi (repo `SmartHome`) are un canal criptat local între telefon și Pi. Funcționează fără internet, fără certificate și fără server extern. Fiecare apartament are Pi-ul lui, cu cheia lui.

- Codul QR de împerechere are acum câmpul `key`, cheia publică a Pi-ului (base64url, 43 de caractere). Restul câmpurilor sunt la fel: `type`, `v`, `home`, `hubs`, `code`.
- Telefonul își face propria pereche de chei pentru fiecare casă. Cu ele, cererile, răspunsurile, stream-ul live, PIN-urile și imaginile camerei circulă sigilate prin Wi-Fi. Nimeni din rețea nu le poate citi, schimba sau retrimite, iar un aparat care se dă drept Pi-ul nu poate răspunde.
- Clientul de referință e scris și testat pe un hub real: `clients/secure-channel/secureChannel.ts` din repo-ul `SmartHome`. Testele au avut un aparat care înregistra tot traficul dintre telefon și Pi și nu a văzut PIN-ul, codul, numele sau rutele.
- În curând hub-ul va rula cu `SMARTHOME_ENCRYPTED_ONLY=true`. Atunci, din Wi-Fi, tokenurile Bearer nu mai merg deloc, așa că aplicația trebuie să treacă pe canalul criptat.

## Ce trebuie făcut în `mobile/`

1. **Dependențe.** Rulează `npx expo install react-native-get-random-values` și `npm install @noble/curves@2 @noble/ciphers@2 @noble/hashes@2`. Toate sunt JavaScript pur și merg în Expo Go. Pune `import 'react-native-get-random-values';` ca primă linie în `app/_layout.tsx`.
2. **Clientul.** Copiază `secureChannel.ts` neschimbat în `mobile/src/services/smarthome/secureChannel.ts`. Nu-l rescrie: etichetele și ordinea octeților trebuie să fie exact cele din hub.
3. **QR-ul.** `parsePairingPayload` acceptă `key` opțional. Dacă există, trebuie să fie base64url de exact 43 de caractere, altfel e `invalid_qr`. Funcția îl întoarce mai departe.
4. **Împerecherea.** Dacă QR-ul are `key`:
   - `const keys = newPhoneKeys()`, apoi `pairSecurely({ hubs, hubKey: key, code, name, keys })`.
   - Salvează `secretOf(keys)` în SecureStore, sub cheia `smarthome_phonekey_<phoneId>`.
   - În `HomesStore` (AsyncStorage) salvezi doar ce e public. `HomeAuthKind` primește valoarea `'encrypted'`, iar `StoredHome` primește `hubKey?: string`. Salvezi `{ phoneId, home, hubs, activeHub: rezultat.hub, hubKey: key, authKind: 'encrypted', ... }`.
   - Erori: `pair_refused` înseamnă „Codul a expirat sau a fost folosit. Cere un cod nou pe ecranul Pi-ului.” `bad_reply` înseamnă „Răspunsul nu vine de la hub-ul din cod.” `network` înseamnă hub de negăsit.
   - Fără `key` în QR, rămâne fluxul de acum, cu token.
5. **Cererile.** Pentru o casă cu `authKind: 'encrypted'`, folosește `new SecureHubClient({ hub: activeHub, hubKey, phoneId, keys: keysFromSecret(secret) })` în loc de `SmartHomeHubClient`. Fă un adaptor cu aceleași metode ca acum, în care fiecare metodă cheamă `client.json(method, path, body)`. Rutele și corpurile JSON sunt cele de acum. Fără `Authorization` și fără token pentru casele criptate.
6. **Stream-ul live** (`LiveHubSync`, pentru casele criptate):
   - `const s = await client.openStream()`.
   - XHR `POST s.url` cu `s.headers`, apoi `send(s.body)`.
   - În `onprogress`, trimite doar textul nou: `s.decoder.push(xhr.responseText.slice(last))`. Mesajele `{ event, data }` merg în același handler ca acum (`hello`, `state`, `event`, `heartbeat`).
   - Dacă `push` aruncă o eroare, oprești XHR-ul și reconectezi cu un `openStream()` nou.
7. **Camera.** Pentru casele criptate nu mai folosi `<Image source={{ uri, headers }}>` și nici MJPEG. Cere `client.request('GET', '/api/camera.jpg')` de 2–4 ori pe secundă cât ecranul camerei e deschis, apoi `<Image source={{ uri: imageDataURI(r) }} />`. Snapshot-urile merg la fel, cu `/api/snapshots/<name>`. Un `r.status` de 503 înseamnă cameră oprită.
8. **Erorile canalului.**
   - `phone_removed`: tratează ca pe 401-ul de azi. Scoate doar casa aceea și șterge-i cheia din SecureStore.
   - `bad_reply`: afișează „Răspunsul nu vine de la hub-ul tău” și nu reîncerca în buclă.
   - `network`: offline.
   - `http`: eroarea rutei, cu `status` și `apiCode`, de exemplu 409 la PIN greșit.
   - Sesiunile expirate le reînnoiește clientul singur.
9. **Ce nu ai voie.**
   - Să loghezi chei, coduri sau PIN-uri.
   - Să pui cheia secretă în AsyncStorage.
   - Să treci o casă criptată pe HTTP simplu sau pe token dacă un apel criptat eșuează.

## Teste și verificare

- Teste `node --test` (în `tests/`, ca până acum):
  - `parsePairingPayload` cu și fără `key`, plus un `key` invalid;
  - adaptorul pe un `fetch` simulat, inclusiv `phone_removed`, care scoate doar casa aceea.
- Rulează `npm run mobile:test`, apoi în `mobile/`: `npx tsc --noEmit` și `npx expo lint`.
- Pe un telefon real, cu Expo Go, în același Wi-Fi cu Pi-ul:
  1. Pe ecranul Pi-ului: **Users → Phones → Add phone**, PIN-ul de admin, apoi scanezi codul. În listă, telefonul apare cu „Encrypted”.
  2. Din aplicație: armare, apoi dezarmare cu PIN; ușa; camera; stream-ul live (o schimbare pe Pi apare imediat în aplicație).
  3. Pe Pi: **Remove** la telefon. Aplicația scoate casa și cere o împerechere nouă.
- După ce toate merg, pe Pi se pune `SMARTHOME_ENCRYPTED_ONLY=true` (vezi `deploy/README.md`). Telefoanele care apar „Not encrypted” trebuie împerecheate din nou cu aplicația nouă.
