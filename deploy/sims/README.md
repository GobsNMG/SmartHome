# Apartamentele simulate de pe Pi

Sunt pentru demonstrația blocului ([docs/BUILDING.md](../../docs/BUILDING.md)).
Pe lângă hub-ul real, Pi-ul rulează încă 5 apartamente. Fiecare e același
program SmartHome, pornit cu `-sim`:

- are senzori simulați, fără Arduino și fără cameră;
- are cheia, token-ul, PIN-ul și datele lui;
- folosește aceleași reguli de alarmă ca hub-ul real;
- se leagă la bloc prin canalul criptat, la fel ca tableta reală.

| Ce | Unde |
|---|---|
| Serviciile | `smarthome-sim@1` … `smarthome-sim@5`, pe `127.0.0.1:8101` … `8105`, accesibile doar de pe Pi |
| Token-ul și PIN-ul fiecăruia | `/etc/smarthome/sim-N.env` (root, 0600) și `~/.config/smarthome-demo/sims` (utilizatorul desktop, 0600) |
| Datele | `/var/lib/smarthome-sim-N`. Le deține un utilizator pe care systemd îl creează la fiecare pornire (`DynamicUser`). |
| Comanda de scenă | `/usr/local/bin/smarthome-demo` |

Fiecare apartament are voie la cel mult 96 MB și 25% dintr-un nucleu. Folosește
în jur de 14 MB.

Sandbox-ul systemd îi impune următoarele:

- nu are privilegii;
- nu are acces la `/home` sau la dispozitive;
- vede sistemul de fișiere doar pentru citire;
- poate face doar apelurile de sistem ale unui serviciu obișnuit.

## Instalare

O rulează omul de la Pi, după ce citește scriptul:

```bash
sudo deploy/sims/install.sh
```

## Pe scenă

```bash
smarthome-demo status
```

```bash
smarthome-demo fire "Ap. 4"
```

```bash
smarthome-demo clear all
```

- `link FILE` leagă apartamentele la bloc, câte un cod pe linie, așa cum le
  scrie `demo-codes.sh` pe laptop.
- `fire APT` pornește un incendiu, iar `gas APT` o scurgere de gaz. `APT` e
  numărul apartamentului pe Pi (1–5) sau numele lui în bloc.
- `clear APT|all` oprește focul și gazul. Alarma se termină după aproximativ
  15 s de citiri normale, ca la senzorii reali.
- `unlink APT|all` le dezleagă de bloc.

Comenzile merg și de pe laptop, prin SSH:

```bash
ssh admin@<adresa Pi-ului> smarthome-demo fire 3
```

## Oprire

```bash
sudo systemctl disable --now smarthome-sim@{1..5}
```
