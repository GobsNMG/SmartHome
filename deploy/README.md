# Instalarea pe Raspberry Pi

Hub-ul rulează ca serviciul `smarthome-hub.service`, sub utilizatorul de sistem `smarthome`. Acesta nu se poate autentifica și are acces doar la portul serial (`dialout`), la cameră (`video`) și la secretul kiosk-ului (`smarthome-kiosk`). Planul vine din [SECURITY_AUDIT.md](../docs/SECURITY_AUDIT.md) §3 și §5.

| Ce | Unde | Drepturi |
|---|---|---|
| Programul și scripturile | `/opt/smarthome/bin` | root, 0755: serviciul doar le citește |
| Secretele | `/etc/smarthome/smarthome.env` | root, 0600: le citește systemd, nu serviciul |
| Datele (rezidenți, jurnal, capturi) | `/var/lib/smarthome` | `smarthome`, 0700 |
| Secretul de unică folosință al ecranului | `/run/smarthome/kiosk.bootstrap` | `smarthome:smarthome-kiosk`, 0640; e nou la fiecare pornire și după fiecare folosire |
| Pornirea ecranului | `~/.config/autostart/smarthome-kiosk.desktop` → `/opt/smarthome/bin/kiosk.sh` | utilizatorul desktop |

## Cum se conectează fiecare

- **Ecranul Pi-ului** nu ține token-ul. `kiosk.sh` citește secretul de unică folosință și îl dă paginii. Pagina îl schimbă pe un cookie `HttpOnly`, valabil doar de pe Pi (`internal/api/kiosk_session.go`).
- **Aplicația de pe telefon** și orice alt browser folosesc token-ul `SMARTHOME_API_TOKEN`, ca până acum. Aplicația de pe telefon nu se schimbă.

## Pași

Comenzile cu `sudo` le rulează omul de la Pi, după ce le citește.

1. **Construiește:**
   ```bash
   cd ~/SmartHome/SmartHome/web && npm ci && npm run build && cd .. && go build -o bin/smarthome ./cmd/smarthome
   ```
2. **Instalează.** Scriptul doar copiază fișiere, nu pornește și nu oprește nimic. Ce înlocuiește salvează mai întâi în `/var/backups/smarthome/`. `--data-from` copiază rezidenții, jurnalul și capturile din instalarea actuală.
   ```bash
   sudo scripts/install.sh --data-from ~/SmartHome/SmartHome/data
   ```
3. **Completează secretele**, fără să le afișezi. Comanda copiază cheia Arduino și token-ul din configurația actuală și pune cele două adrese: `127.0.0.1` pentru ecran și adresa din LAN pentru telefon. Se poate rula de mai multe ori, rămâne câte o singură copie:
   ```bash
   sudo sh -c 'f=/etc/smarthome/smarthome.env; sed -i -e "/^SMARTHOME_\(SIG_KEY\|API_TOKEN\)=/d" -e "s|^SMARTHOME_ADDR=.*|SMARTHOME_ADDR=127.0.0.1:8080,192.168.0.103:8080|" $f; grep -E "^SMARTHOME_(SIG_KEY|API_TOKEN)=" /home/admin/.config/smarthome-new.env >> $f'
   ```
   În producție, PIN-ul de admin are cel puțin 6 caractere. Pe ecran se tastează doar cifre și se confirmă cu ✓. Scrie-l în linia `SMARTHOME_PIN=`:
   ```bash
   sudoedit /etc/smarthome/smarthome.env
   ```
   Verifică fișierul. Pentru secrete apare doar lungimea:
   ```bash
   sudo awk -F= '/^SMARTHOME_(PIN|SIG_KEY|API_TOKEN)=/ { print $1 ": " length($0) - length($1) - 1 " caractere"; next } /^SMARTHOME_/' /etc/smarthome/smarthome.env
   ```
4. **Comută** de pe serviciul provizoriu pe cel nou:
   ```bash
   sudo systemctl disable --now smarthome-new.service && sudo systemctl enable --now smarthome-hub.service
   ```
5. **Verifică:**
   ```bash
   /opt/smarthome/bin/healthcheck.sh && journalctl -u smarthome-hub -n 30 --no-pager
   ```
6. **Repornește Pi-ul.** Utilizatorul desktop intră abia acum în grupul `smarthome-kiosk`, iar ecranul se conectează singur. Repornirea verifică și pornirea de la boot.

## Revenire

Până la prima repornire, serviciul provizoriu încă are programul în `/tmp`:

```bash
sudo systemctl disable --now smarthome-hub.service && sudo systemctl enable --now smarthome-new.service
```

Copia fișierelor înlocuite este în `/var/backups/smarthome/before-install-<data>.tar.gz`. Vechiul `smarthome.service` (HackAtlonACIEE) nu este atins.

## AI-ul (opțional)

Modelul YOLOX nano se instalează cu `--model`. Apoi pune `SMARTHOME_PERSON_MODEL=/opt/smarthome/ai/yolox_nano.onnx` în fișierul cu secrete. Cu linia goală, AI-ul rămâne oprit.

```bash
sudo scripts/install.sh --model /cale/catre/yolox_nano.onnx
```

## Telefoanele (cod QR)

Fiecare telefon primește propria cheie, scanând un cod QR de pe ecranul Pi-ului:

1. Opțional, numele casei, pe care telefonul îl arată (util când simulezi mai multe locuințe): `sudoedit /etc/smarthome/smarthome.env`, linia `SMARTHOME_HOME_NAME=Apartament 12`, apoi `sudo systemctl restart smarthome-hub`. Fără ea, numele e `Smart Home`.
2. Pe ecran: **Users → Phones → Add phone**, PIN-ul de admin. Codul merge pentru un singur telefon, 2 minute.
3. Telefonul scanează codul din aplicație. Dialogul se închide singur, iar telefonul apare în listă.
4. Un telefon pierdut se scoate cu **Remove** și PIN-ul. Cheia lui nu mai merge de la următoarea cerere.

Butonul **Add phone** apare doar pe ecranul Pi-ului. Hub-ul trebuie să asculte și pe adresa LAN sau VPN din `SMARTHOME_ADDR`, fiindcă aceea intră în cod. Cheia comună `SMARTHOME_API_TOKEN` merge în continuare, până când aplicația mobilă trece pe împerechere (pașii pentru aplicație sunt în `docs/API_CONTRACT.md` §3.2).

## Accesul din rețea

Acum telefonul vorbește HTTP cu `192.168.0.103:8080`, cu token-ul. Expunerea e aceeași ca înainte, dar token-ul circulă necriptat prin Wi-Fi.

Pasul următor, fără nicio schimbare în aplicație, e un VPN WireGuard:
- pe Pi, interfața `wg0`;
- pe telefon, aplicația oficială WireGuard;
- în `SMARTHOME_ADDR`, adresa din LAN se înlocuiește cu cea din VPN (de exemplu `127.0.0.1:8080,10.8.0.1:8080`);
- un firewall `ufw` cu deny implicit, care lasă deschise doar SSH din LAN și `51820/udp`.

HTTPS prin Caddy (§5 din audit) cere ca telefonul să aibă încredere în certificatul local. Pe Android, aplicațiile nu au încredere implicit în certificatele instalate de utilizator, deci trebuie schimbată aplicația. Asta ține de Faza 7.
