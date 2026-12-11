# Alarmele blocului

Fiecare apartament are hub-ul lui, cu Pi-ul și cheia lui. Blocul are o centrală
de alarmă care rulează același program, pornit în modul bloc. Când un
apartament detectează foc sau gaz, celelalte apartamente primesc o avertizare
pe tot ecranul, cu sirenă, iar telefoanele cu aplicația deschisă primesc o alertă. Avertizarea
spune etajul, dar nu și apartamentul.

```
 apartament (Pi)                bloc (-mode=building)               apartament (Pi)
 hub_key, PIN       ── leagă ─► codul de pe ecranul blocului
 foc/gaz ─ raport criptat ────► îl notează, ecranul sună  ─ avertizare criptată ─► ecran + telefoane
```

Totul rulează în rețeaua locală, fără internet și fără cloud. Blocul poate
rula pe un Pi, pe un calculator din subsol sau într-un container
([deploy/building](../deploy/building/README.md)).

## Cine e cine

- **Apartamentul** se identifică prin cheia X25519 a hub-ului (`hub_key`),
  aceeași pe care o folosește pentru telefoane. Nu are cont, parolă sau UUID
  ales de cineva.
- **Numele și etajul** le stabilește administratorul blocului când face codul
  ("Ap. 4", etajul 2). Numele trimis de apartament e ignorat.
- **Vecinii** află doar tipul alarmei și etajul. Numele apartamentului apare
  doar pe ecranul blocului.
- **Blocul** e, pentru apartamente, un fel de telefon: folosește aceeași
  împerechere și același canal criptat ([API_CONTRACT.md](./API_CONTRACT.md)
  §2.3). Ține cel mult 200 de apartamente în `apartments.json`.

## Legarea

Codul are forma `XXXX-XXXX-XXXX-XXXX`, în alfabetul Crockford base32. La
tastare, `O` se citește ca `0`, iar `I` și `L` ca `1`.

| Partea | Ce e |
|---|---|
| Primele 8 caractere | Secret de unică folosință (40 de biți). E valabil 10 minute. Pot exista cel mult 10 coduri active, iar fiecare cere PIN-ul blocului. |
| Ultimele 8 caractere | Amprenta cheii blocului: `sha256("smarthome/v1/building-print" ‖ cheie)[:5]` |

Pașii:

1. Administratorul alege **Add apartment** pe ecranul blocului, introduce
   numele, etajul și PIN-ul. Ecranul arată adresa și codul.
2. Pe ecranul Pi-ului din apartament, cineva alege
   **Security → Building → Connect to building**, scrie adresa și codul, apoi
   PIN-ul apartamentului.
3. Apartamentul cere `GET /api/building/key`. Dacă amprenta nu se potrivește
   cu codul, refuză și nu trimite nimic. Un calculator care se dă drept bloc
   nu primește legătura.
4. Apartamentul trimite `POST /api/pair` cu cheia lui publică și cu secretul.
   Blocul îl adaugă și răspunde cu numele și etajul.
5. Apartamentul salvează legătura în `data/building.json` (0600) și deschide
   canalul criptat. Dacă pierde conexiunea, se reconectează singur, cu pauze
   între 1 și 30 de secunde.

Legarea și dezlegarea merg doar de pe ecranul Pi-ului, cu PIN. Telefoanele nu
le pot face.

## Ce circulă

Toate mesajele trec sigilate prin canalul criptat.

| Sens | Ce | Când |
|---|---|---|
| apartament → bloc | `POST /api/apt/report {gas, fire, sim}` | la 30 de secunde și la fiecare schimbare |
| bloc → apartament | evenimentul `warning` pe `/api/s/stream`: `{building, alarms: [{kind, floor, since}], test}` | la fiecare schimbare |

Apartamentul nu trimite temperaturi, persoane, imagini sau numele locatarilor.
Blocul îi exclude fiecărui apartament propria alarmă și pune laolaltă alarmele
de același tip de pe același etaj. Un apartament care nu raportează 75 de
secunde apare ca offline. Testul de alarmă se oprește singur după 2 minute.

Pe apartament, avertizarea apare pe tot ecranul tabletei, cu sirenă, și
rămâne în jurnal ca alertă:

> FIRE in the building, on floor 2: leave by the stairs, do not take the lift

Telefoanele o primesc pe aceeași cale ca orice altă alertă a casei: doar cât
aplicația e deschisă pe ecran. Ce îi trebuie ca să le anunțe și din fundal e în
[MOBILE_BACKGROUND_ALERTS.md](./MOBILE_BACKGROUND_ALERTS.md). Butonul
**I understand** ascunde avertizarea până când se schimbă alarmele.

## Ecranul blocului

- Se deschide cu PIN-ul blocului. După 5 PIN-uri greșite, ecranul se blochează
  un minut. Sesiunea e un cookie `HttpOnly`, valabil doar local.
- Ecranul arată etajele de sus în jos. Un apartament cu alarmă devine roșu,
  iar ecranul sună până când cineva apasă **Acknowledge**.
- Tot de aici se fac codurile, se scot apartamentele (cu PIN) și se pornește
  testul de alarmă.
- În Docker, portul ecranului e publicat doar pe `127.0.0.1`. Ecranul are
  ascultătorul lui (`SMARTHOME_SCREEN_ADDR`), iar cererile care vin prin el
  sunt tratate ca locale.

Din rețea, blocul răspunde doar la `GET /api/health`, `GET /api/building/key`,
`POST /api/pair`, `POST /api/s/hello`, `POST /api/s` și `GET /api/s/stream`.
Restul cererilor primesc `403 encrypted_only`, iar fișierele paginii primesc
`404`.

## Configurare

| Variabilă | Flag | Ce face |
|---|---|---|
| `SMARTHOME_MODE=building` | `-mode` | Pornește programul ca bloc. Implicit e `home`. |
| `SMARTHOME_PIN` | | PIN-ul blocului. E obligatoriu, are cel puțin 6 caractere și nu poate fi unul implicit. |
| `SMARTHOME_HOME_NAME` | | Numele blocului ("Bloc A"). |
| `SMARTHOME_BUILDING_URL` | `-building-url` | Adresa la care îl găsesc apartamentele. Apare lângă fiecare cod. |
| `SMARTHOME_SCREEN_ADDR` | `-screen-addr` | Adresa ecranului. E opțională și există doar în modul bloc. |

## Limite cunoscute

- Amprenta are 40 de biți. Ca să se dea drept bloc, un atacator ar trebui să
  vadă codul și să găsească, în cele 10 minute cât e valabil, o cheie cu
  aceeași amprentă, adică în jur de 2^40 încercări.
- Secretul codului nu intră în schimbul de chei (nu e PAKE). Amprenta oprește
  un bloc fals, iar secretul de unică folosință oprește un apartament fals.
- Un bloc ține evidența în memorie și în `apartments.json`. Nu are o bază de
  date și nici o legătură cu alte blocuri.

## Teste

```bash
go test ./internal/api -run 'Building|LinkCode|Apartments' -count=1
```

Testele pornesc un bloc și două apartamente simulate. Ele verifică
următoarele:

- avertizările ajung la celălalt apartament, dar nu și la cel cu alarma;
- din rețea, blocul răspunde doar prin canalul criptat;
- un cod merge o singură dată;
- o amprentă greșită e refuzată.

Pentru demonstrație, apartamentele simulate de pe Pi sunt în
[deploy/sims](../deploy/sims/README.md).
