# Centrala de alarmă a blocului, în Docker

Un bloc înseamnă un container cu același program SmartHome, pornit în modul bloc
(`-mode=building`, [docs/BUILDING.md](../../docs/BUILDING.md)). Hub-ul fiecărui
apartament se leagă la el prin canalul criptat. Când un apartament are foc sau
gaz, toate celelalte primesc avertizarea. Pe ecranele lor apare etajul, dar
niciodată apartamentul.

```
apartamente (hub-uri Raspberry Pi)          calculatorul blocului (Docker)
  hub ── canal criptat ───────────────────► LAN_IP:8091     doar apartamentele
  hub ── canal criptat ───────────────────►                   (encrypted_only)
                                            127.0.0.1:8090  ecranul, cu PIN
```

Totul rămâne în rețeaua locală. Programul nu folosește internetul și nici un
serviciu din cloud, iar imaginea se construiește offline.

## Ce are voie containerul

| Setare | Efect |
|---|---|
| `FROM scratch` | Imaginea conține doar programul și un `/data` gol: nu are shell, manager de pachete sau libc. `docker exec … sh` nu are ce porni. |
| `user: 10001` | Programul nu rulează ca root, nici măcar în container. |
| `read_only: true` | Programul nu-și poate schimba propriile fișiere. Scrie doar în volumul `/data`: cheia lui, cheile publice ale apartamentelor și jurnalul alarmelor. |
| `cap_drop: [ALL]`, `no-new-privileges` | Programul nu are niciun privilegiu Linux și nu poate obține altele. |
| `mem_limit`, `pids_limit`, `cpus` | Un bloc atacat nu le poate sufoca pe celelalte de pe același calculator. |
| `127.0.0.1:8090` | Ecranul se deschide doar pe acest calculator. |
| `LAN_IP:8091` | Apartamentele ajung la bloc doar prin rețeaua demo. Orice cerere care nu vine prin canalul criptat primește `403 encrypted_only`. |
| O rețea doar a lui | Niciun alt container nu ajunge la el. |

Docker publică porturile prin propriile reguli de firewall, care trec înaintea
celor din ufw și firewalld. De aceea fiecare port e legat de o singură adresă
și niciunul nu e publicat pe toate interfețele.

## 1. Pachetul (pe Pi sau pe orice calculator cu Go)

```bash
deploy/building/build.sh
```

Scriptul face un program static Linux/amd64, cu dashboard-ul inclus, și arhiva
`deploy/building/smarthome-building.tar.gz`. Copiază arhiva pe laptop, cu un
stick USB sau cu `scp`.

## 2. Docker pe laptop (Arch Linux)

```bash
sudo pacman -S --needed docker docker-compose docker-buildx
```

```bash
sudo systemctl start docker.service
```

Rulează comenzile cu `sudo docker …`. Dacă îți adaugi utilizatorul în grupul
`docker`, el primește drept de root pe laptop fără parolă.

## 3. Configurare

În router, rezervă o adresă pentru laptop (de exemplu `192.168.0.50`). Apoi:

```bash
tar xzf smarthome-building.tar.gz && cd smarthome-building
```

```bash
cp building.env.example building.env && chmod 600 building.env
```

```bash
cp .env.example .env
```

- În `building.env` completează `SMARTHOME_PIN` (cel puțin 6 cifre, nu unul
  banal) și `SMARTHOME_BUILDING_URL=http://<adresa laptopului>:8091`.
- În `.env` completează `LAN_IP=<adresa laptopului>`.

## 4. Pornire

```bash
sudo docker compose up -d --build
```

```bash
sudo docker compose logs -f
```

Deschide <http://127.0.0.1:8090> pe laptop și intră cu PIN-ul blocului. Sirena
ecranului pornește abia după ce ai apăsat o tastă în pagină, de exemplu când
scrii PIN-ul.

## 5. Legarea apartamentelor

**Apartamentul real (ecranul Pi-ului)**

1. Pe ecranul blocului, alege **Add apartment**, introdu numele și etajul, apoi PIN-ul blocului.
2. Pe Pi, mergi la **Security → Building → Connect to building**.
3. Scrie adresa și codul, apoi PIN-ul apartamentului.

**Apartamentele simulate de pe Pi** ([deploy/sims/README.md](../sims/README.md))

Fă toate codurile dintr-o dată, pe laptop:

```bash
./demo-codes.sh "Ap. 2:1" "Ap. 3:1" "Ap. 4:2" "Ap. 5:2" "Ap. 6:2" > codes.txt
```

```bash
scp codes.txt admin@<adresa Pi-ului>: && rm codes.txt
```

Apoi leagă-le pe Pi:

```bash
smarthome-demo link ~/codes.txt && rm ~/codes.txt
```

Un cod merge o singură dată și doar 10 minute. Apartamentul verifică cheia
blocului cu ultimele 8 caractere ale codului. Un calculator care se dă drept
bloc nu primește astfel legătura.

## 6. Arată că e închis

```bash
sudo docker compose exec bloc-a sh
```

Comanda eșuează, pentru că imaginea nu are shell.

```bash
sudo docker inspect smarthome-buildings-bloc-a-1 --format 'user={{.Config.User}} readonly={{.HostConfig.ReadonlyRootfs}} caps={{.HostConfig.CapDrop}} memory={{.HostConfig.Memory}} pids={{.HostConfig.PidsLimit}}'
```

```bash
sudo docker stats --no-stream
```

De pe alt calculator din rețea, `curl http://<laptop>:8091/api/state`
primește `403 encrypted_only`, iar portul 8090 nu răspunde deloc.

## Un complex rezidențial

Fiecare bloc primește în `compose.yml` o copie a lui `bloc-a`, cu:

- alt nume;
- volumul lui, deci cheile lui;
- rețeaua lui;
- următoarele două porturi.

Containerul unui bloc nu ajunge la altul și nu-i poate citi cheile.

## Oprire și resetare

```bash
sudo docker compose down
```

Comanda oprește blocul. Volumul păstrează cheia blocului și apartamentele
legate.

`sudo docker compose down -v` șterge și volumul. Blocul primește atunci o
cheie nouă și fiecare apartament trebuie legat din nou.
