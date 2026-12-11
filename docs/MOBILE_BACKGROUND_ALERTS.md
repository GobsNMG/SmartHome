# Prompt pentru aplicația mobilă: alerte și cu aplicația în fundal

Textul de mai jos e scris ca să fie dat direct asistentului AI care lucrează în `SmarHomeApp/mobile`. A fost scris după codul din `main` (`3f65b18`). Hub-ul nu trebuie modificat: trimite deja tot ce e nevoie.

---

## Context

Aplicația anunță o alertă doar cât e deschisă pe ecran. Dovada, din 11 decembrie 2026: hub-ul a înregistrat `GAS EMERGENCY` la 04:35:59 și `FIRE in the building` la 04:37:05, iar telefonul, cu aplicația în „recente”, nu a arătat nicio notificare.

Cauzele, în codul de azi:

1. **Android oprește JavaScript-ul.** În React Native 0.88, `setTimeout` nu mai pornește după ce aplicația iese de pe ecran, dacă nu rulează o sarcină headless (`JavaTimerManager.onHostPause`). Reconectarea și watchdog-ul din `LiveHubSync` depind de el.
2. **Alertele pierdute nu se mai anunță.** La reconectare, `LiveHubSync.bootstrap()` cheamă `mergePolledEvents(initialEvents, false)`. Evenimentele apar în Activity, fără notificare.
3. **Sincronizarea trăiește în ecran.** `HubContext` creează `LiveHubSync` într-un `useEffect`. Când Android închide activitatea, dispare și legătura.

**Constrângere:** totul rămâne local, între telefon și Pi. Fără Firebase, fără Expo Push și fără alt server extern.

## Ce trebuie făcut în `mobile/`

1. **Serviciu Android în prim-plan.** Cât telefonul are o casă activă, rulează un foreground service cu o notificare fixă: „Casa e supravegheată”, plus numele casei și starea legăturii. Notificarea fixă stă pe un canal separat, cu importanță mică și fără sunet.
   - Tipul serviciului e `connectedDevice`. Android îl descrie pentru aparate externe legate inclusiv prin rețea, iar pagina lui nu dă o limită de timp. Nu folosi `dataSync`: de la Android 15 are cel mult 6 ore pe zi în fundal.
   - Permisiuni: `FOREGROUND_SERVICE`, `FOREGROUND_SERVICE_CONNECTED_DEVICE` și `CHANGE_NETWORK_STATE`. Ultima e una dintre condițiile cerute pentru acest tip.
   - Biblioteca trebuie să ruleze sarcina ca **headless task**, altfel cauza 1 rămâne. Propunere: `react-native-notify-kit`, continuarea întreținută a lui Notifee, cu `registerForegroundService` și plugin Expo (`android.foregroundService.types: ['connectedDevice']`). Alternativa e `react-native-background-actions`, pentru care trebuie scris un config plugin. Verifică întâi că merge împreună cu `expo-notifications` pe Expo 58.
   - Nu crea de mână folderul `android/`. Totul se configurează din `app.json` și config plugins.
2. **Scoate `LiveHubSync` din ecran.** O singură instanță, într-un modul din afara React, folosită și de serviciu, și de `HubContext`. Nu deschide două stream-uri către același hub.
   - Serviciul pornește după împerechere și la deschiderea aplicației. Pe Android 12+ nu poate fi pornit din fundal.
   - Se oprește la `phone_removed`, la ieșirea din casă sau dintr-un comutator din Settings.
3. **Anunță alertele pierdute, o singură dată.**
   - Păstrează pe telefon, pentru fiecare casă, `lastNotifiedEventId` (doar numărul, în AsyncStorage).
   - La reconectare, anunță evenimentele cu `level === 'alert'` și `id` mai mare, cu ora lor în text.
   - La prima împerechere pornește de la cel mai nou `id`, ca să nu anunțe istoricul.
   - Dacă cel mai nou `id` de pe hub e mai mic decât cel păstrat, hub-ul a fost reinstalat: reia de la el.
4. **Alarma din bloc, în fereastra mare.** `AlarmOverlayModal` pornește azi doar din `state.banner`, iar hub-ul nu pune banner pentru un vecin. Folosește și `state.building?.alarms` (`API_CONTRACT.md` §3.10): `[{ kind: 'fire' | 'gas', floor, since }]`.
   - Arată etajul și ce e de făcut. Pentru `floor === 0` scrie „parter”.
   - Butonul „Am înțeles” ascunde avertizarea doar pe telefon, până se schimbă lista. Nu chema `POST /api/security/ack`, care confirmă alarma casei.
   - Alarma proprie a casei are prioritate.
5. **Bateria.** La activare, explică de ce e nevoie și deschide setarea de optimizare a bateriei pentru aplicație. `connectedDevice` nu e scutit de Doze, iar Samsung oprește des serviciile din fundal. Pe telefonul de test (Galaxy A54): **Settings → Apps → Smart Home IoT → Battery → Unrestricted**.
6. **Ce nu ai voie.**
   - Să pui în notificări sau în loguri chei, PIN-uri, coduri ori tokenuri.
   - Să treci o casă criptată pe HTTP simplu sau pe token.
   - Să muți cheia secretă din SecureStore.

Pe iOS nu există un echivalent fără push. Acolo comportamentul rămâne cel de azi, iar Settings trebuie să o spună.

## Build

Biblioteca are cod nativ, deci **nu merge în Expo Go**. E nevoie de un APK nou: `eas build --platform android --profile preview` (profilul există în `eas.json`). Build-ul rulează în cloud-ul Expo. Local, pe un calculator cu Android SDK: `npx expo run:android`. Telefonul se împerechează din nou, pentru că APK-ul e altă aplicație decât Expo Go.

## Teste și verificare

- Teste `node --test`, cu un client simulat:
  - o alertă sosită cât legătura era căzută se anunță o dată, nu și la a doua reconectare;
  - prima împerechere nu anunță istoricul;
  - un hub reinstalat, cu `id`-uri mici, anunță din nou;
  - `building.alarms` deschide fereastra, „Am înțeles” o ascunde, iar o alarmă nouă o redeschide.
- `npm run mobile:test`, apoi în `mobile/`: `npx tsc --noEmit`, `npx expo lint` și `npx expo-doctor`.
- Pe telefonul real, cu APK-ul, în Wi-Fi-ul Pi-ului:

| Situație | Rezultat așteptat |
|---|---|
| Aplicația în „recente”, apoi foc la un vecin simulat | notificare cu sunet în câteva secunde |
| Ecranul stins 10 minute, telefonul pe baterie, apoi foc | notificare cu sunet |
| Wi-Fi oprit, alertă pe hub, Wi-Fi pornit | alerta pierdută se anunță o dată, cu ora ei |
| Aplicația închisă din „recente” | notează ce se întâmplă pe A54; dacă serviciul moare, spune asta în Settings |
| Telefonul scos de pe ecranul Pi-ului | serviciul se oprește și notificarea fixă dispare |

Focul la un vecin se pornește pe Pi cu `smarthome-demo fire "Ap. 4"` și se oprește cu `smarthome-demo clear "Ap. 4"`. Apartamentele simulate trebuie să fie legate la bloc.

## Surse

- [Tipurile de foreground service](https://developer.android.com/develop/background-work/services/fgs/service-types) și [limitele lor de timp](https://developer.android.com/develop/background-work/services/fgs/timeout)
- [react-native-notify-kit](https://github.com/marcocrupi/react-native-notify-kit), [react-native-background-actions](https://github.com/Rapsssito/react-native-background-actions)
- [Restricțiile pe mărci de telefoane](https://dontkillmyapp.com/)
