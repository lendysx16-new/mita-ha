# Mita + Hysteria 2 server

Docker Compose deployment of a [mieru](https://github.com/enfein/mieru) proxy server (Mita) with an
admin panel, per-user subscription links, optional Hysteria 2, and routing through provider servers
(awgm-box, a sing-box fork). Linux amd64/arm64.

Services in `compose.yaml` (all use host networking):

| Service | What it runs | Started by |
|---|---|---|
| `backend` | admin panel, subscription server, awgm-box router | `docker compose up -d` |
| `mita` | the Mieru server | `docker compose up -d` |
| `hysteria2` | Hysteria 2 server | `docker compose --profile hysteria2 up -d` (optional) |

## Deploy

Run every step on the server as root, in order. Replace `vpn.example.com` with the real domain.

1. **Install Docker** Engine with the Compose plugin (`docker compose version` must work).

2. **Get the code**
   ```sh
   git clone https://github.com/lendysx16-new/mita-ha.git /opt/mita-ha
   cd /opt/mita-ha
   ```

3. **Create `.env`** in `/opt/mita-ha` (keep it private, it holds secrets):
   ```sh
   cat > .env <<EOF
   MITA_ADMIN_PASSWORD=$(openssl rand -hex 24)
   MITA_PUBLIC_HOST=vpn.example.com
   MITA_PUBLIC_PORT=2022
   MITA_SUBSCRIPTION_BASE_URL=https://vpn.example.com
   EOF
   ```
   `MITA_PUBLIC_*` are only defaults for the first start; later they are edited in the panel.
   Optional variables are listed in [Environment variables](#environment-variables).

4. **Start**
   ```sh
   docker compose up -d --build
   ```
   The first build compiles Mita and takes a few minutes.

5. **Check**
   ```sh
   docker compose ps                 # backend is "healthy", mita is "running"
   docker compose logs --tail 30 backend mita
   ```
   `backend` exits immediately if `MITA_ADMIN_PASSWORD` is missing or shorter than 24 characters.

6. **Open the firewall**: allow TCP `2022` (Mieru) and TCP `80`/`443` (reverse proxy). Do **not**
   expose TCP `8099`, `8098`, `8097`, `9090` or the loopback SOCKS ports (see [Ports](#ports)).

7. **Publish subscriptions** through an HTTPS reverse proxy. Only `/sub/*` may be public. Caddy:
   ```caddy
   vpn.example.com {
     handle /sub/* {
       reverse_proxy http://127.0.0.1:8099
     }
   }
   ```

8. **Open the admin panel** from your computer through an SSH tunnel, then browse to
   http://127.0.0.1:8098 and sign in with username `admin` (or `MITA_ADMIN_USERNAME`) and `MITA_ADMIN_PASSWORD`:
   ```sh
   ssh -L 8098:127.0.0.1:8098 root@vpn.example.com
   ```

9. **Create users** in **Users → + Add user**. The first start creates a user `change-me` with a
   random password; delete it. Each user's subscription link (`https://vpn.example.com/sub/<token>`)
   is on the user's page; clients import it, a browser shows a setup page.

## Optional: Hysteria 2

1. **TLS certificate** for the Hysteria hostname. Either put `fullchain.pem` and `privkey.pem` into
   `/opt/mita-ha/hysteria/certs/`, or reuse Certbot/Let's Encrypt certificates by adding to `.env`:
   ```dotenv
   HYSTERIA_CERT_DIR=/etc/letsencrypt
   MITA_HY2_TLS_CERT=/certs/live/vpn.example.com/fullchain.pem
   MITA_HY2_TLS_KEY=/certs/live/vpn.example.com/privkey.pem
   ```
   `HYSTERIA_CERT_DIR` is mounted at `/certs` inside the container; the two paths are container
   paths. Renewed certificates are picked up without a restart.
2. **Pick the UDP port.** If Caddy runs on the same IP, it uses UDP 443 for HTTP/3: either use another
   port (e.g. `8443`) or disable HTTP/3 in the Caddyfile global options:
   ```caddy
   {
     servers :443 {
       protocols h1 h2
     }
   }
   ```
3. **Apply** `.env` changes and start Hysteria:
   ```sh
   docker compose up -d
   docker compose --profile hysteria2 up -d
   ```
4. **Enable it in the panel**: **Settings → Public connection → Add Hysteria 2 to subscriptions**, set
   hostname (must match the certificate), UDP port, optional SNI, **Save connection**.
5. **Check**: the panel shows "Hysteria 2 is running" under the checkbox. If it shows an error, read
   `docker compose logs --tail 50 hysteria2`.
6. **Open the UDP port** in the firewall. Users refresh their subscription and get a second node.

## Optional: route traffic through provider servers

All in the admin panel; changes apply without restarting the server unless the panel asks for it.

1. **Outbounds → + Add outbound**: paste a share link (`vless://` incl. REALITY/XHTTP, `hysteria2://`,
   `trojan://`, `ss://`, `tuic://`, `vmess://`, `socks5://`), awgm-box JSON, or **Import from
   subscription URL**. The **Status** column must show `OK · N ms`.
2. **Routing → + Add policy**: domains, CIDRs and categories (`geosite:youtube`, `geoip:ru`, …) →
   an outbound, Direct or Block. Set **Everything else** at the bottom. First match wins.
3. If a yellow **Restart Mita** bar appears, press it (needed after adding/removing outbounds).
4. Optional per user: **Users → user → Outbound for PROXY**.

## Optional: outbound health alerts

In **Notifications → Telegram**, enter a bot token from [@BotFather](https://t.me/BotFather)
and one or more chat IDs (one per line, including public channels' `@username`). Start the bot in each private
chat or grant it permission to post in the target chat. Enable the alerts, save, then use
**Send test to saved chat** to verify delivery. The backend needs HTTPS access to
`api.telegram.org`. If direct access is unavailable, select a saved outbound in
**Connect via**. Telegram uses that outbound for both alerts and test messages.

In **Notifications → Email (SMTP)**, set the SMTP host, port, TLS mode, sender and
recipient. Supply a username and password if the server requires authentication.
Save, then use **Send test email** to verify the saved settings.

The outbound probe runs every five minutes while healthy, using Google and, only if that
fails, a Cloudflare fallback through the same SOCKS5 outbound. A new outage requires
two more failed probes five seconds apart. Confirmed outages are checked every 30
seconds until recovery. Each enabled channel sends an outage alert with the last probe
error and a recovery alert. Probe failures are also logged. Failed deliveries retry on
the next check independently for each channel. Each channel holds up to 256 pending
alerts in memory. An ongoing outage can be reported again after a backend restart.

Compose can supply defaults through `MITA_TELEGRAM_ENABLED=true`,
`MITA_TELEGRAM_BOT_TOKEN`, and `MITA_TELEGRAM_CHAT_IDS` (comma-separated) in `.env`.
The original `MITA_TELEGRAM_CHAT_ID` and saved single-ID configurations still work. Settings saved in
the admin panel take precedence. Telegram and SMTP settings apply without a restart
and are stored in the backend data volume outside the PostgreSQL backup.

## Optional: PostgreSQL backups

Set the connection in **Settings → Server settings** (or `MITA_POSTGRES_DSN` in `.env` before the
first start). Snapshots are written on start and every 24 h (newest 30 kept) to table
`mita_backups`. If the direct path to the database is unreliable, choose an outbound in
**Connect via**.

Restore into a new, empty installation (before its first start):
```sh
echo 'MITA_POSTGRES_DSN=postgresql://user:password@host:5432/db' >> .env
docker compose build
docker compose run --rm --entrypoint /usr/local/bin/mita-helper backend restore-postgres latest
docker compose up -d
```
`latest` can be replaced with an `id` from `mita_backups`. Restore refuses a non-empty volume; set
`MITA_DATA_VOLUME=<new-name>` in `.env` to restore next to old data.

## Update

```sh
cd /opt/mita-ha
git pull
docker compose up -d --build
docker compose --profile hysteria2 up -d   # only if Hysteria is used
```
Data, users and subscription links are kept in the `mita-data` volume.

### Automatic deployment from GitHub Actions

The **Validate** workflow deploys pushes to `main` after CI passes. You can also run it
manually on `main`. The runner connects to the existing server over SSH and updates
its Compose checkout to the exact commit CI tested. The deploy job stays disabled
until the `DEPLOY_ENABLED` repository variable is set to `true`.

In **Settings → Secrets and variables → Actions** add these repository variables:

| Variable | Value |
|---|---|
| `DEPLOY_HOST` | Reachable SSH hostname or IP of the server |
| `DEPLOY_USER` | SSH account with write access to the checkout and permission to run Docker Compose |
| `DEPLOY_PORT` | Optional SSH port, defaults to `22` |
| `DEPLOY_PATH` | Optional absolute checkout path, defaults to `/opt/mita-ha` |
| `DEPLOY_ENABLED` | Set to `true` after adding the SSH secrets |

Add two repository secrets:

| Secret | Value |
|---|---|
| `DEPLOY_SSH_KEY` | Private key without a passphrase for this workflow. Install its public key in the deploy user's `authorized_keys`. |
| `DEPLOY_KNOWN_HOSTS` | Verified server SSH host key line. Use `host ssh-ed25519 …` for port 22 or `[host]:port ssh-ed25519 …` for another port. Get the host public key from the server's console or another trusted connection. |

The Actions runner must be able to reach SSH. The server needs a clean checkout on
`main` with `origin` pointing to this repository and a readable `.env` from the
setup above. Keep the application's secrets in that server file. If the server uses
Hysteria 2, add `COMPOSE_PROFILES=hysteria2` there so deployment updates it too.

## Reference

### Environment variables

| Variable | Required | Meaning |
|---|---|---|
| `MITA_ADMIN_PASSWORD` | yes | admin panel password, ≥ 24 characters |
| `MITA_ADMIN_USERNAME` | no | admin login name, default `admin` |
| `MITA_PUBLIC_HOST` | first start | public host of the Mieru server |
| `MITA_PUBLIC_PORT` | first start | public TCP port of Mieru (default `2022`) |
| `MITA_MIERU_LISTEN_PORTS` | no | Comma-separated TCP ports to bind on the server (default `2022`) |
| `MITA_SUBSCRIPTION_BASE_URL` | first start | public HTTPS base of subscription links |
| `MITA_POSTGRES_DSN` | no | PostgreSQL connection for backups and logs |
| `MITA_DOMAIN_STATS` | no | Set `true` to collect Mieru and Hysteria2 domain totals in PostgreSQL (48-hour maximum while cleanup runs) |
| `MITA_HY2_HOST`, `MITA_HY2_PORT` | no | Hysteria defaults (editable in the panel) |
| `HYSTERIA_CERT_DIR` | no | host directory mounted at `/certs` for Hysteria (default `./hysteria/certs`) |
| `MITA_HY2_TLS_CERT`, `MITA_HY2_TLS_KEY` | no | certificate/key paths inside `/certs` |
| `MITA_OUTBOUND_PROBE_URL` | no | URL used to test outbounds (default `https://www.gstatic.com/generate_204`) |
| `MITA_OUTBOUND_PROBE_FALLBACK_URL` | no | fallback URL used when the primary probe fails (default `https://cp.cloudflare.com/generate_204`) |
| `MITA_DATA_VOLUME` | no | name of the data volume (default `mita-linux-data`) |

### Ports

| Port | Who listens | Expose publicly? |
|---|---|---|
| TCP 2022 | Mieru | yes |
| UDP 443 (or chosen) | Hysteria 2 | yes, if Hysteria is used |
| TCP 8099 | subscription server | no, only `/sub/*` via the reverse proxy |
| TCP 8098 | admin panel (127.0.0.1) | no, use an SSH tunnel |
| TCP 8097, 9090 | Hysteria auth / stats (127.0.0.1) | no |
| TCP 1081+, 1179, 1180, 2081+ | awgm-box SOCKS and forwards (127.0.0.1) | no |

### Troubleshooting

| Symptom | Check / fix |
|---|---|
| `backend` keeps restarting | `docker compose logs backend`; usually `MITA_ADMIN_PASSWORD` missing or short |
| `mita` not starting | it waits for `backend` to be healthy; `docker compose logs mita` |
| subscription link 404 | the reverse proxy must forward `/sub/*` to `127.0.0.1:8099` |
| Hysteria error in the panel | `docker compose --profile hysteria2 up -d`; `docker compose logs hysteria2` (certificate path, UDP port busy) |
| outbound Status shows an error | **Test** in Outbounds; the error text comes from awgm-box |
| backup error in Settings | the status shows the database error; try **Connect via** an outbound |

## Development

```sh
(cd mita/helper && go test -race ./...)
node --test tests/*.mjs
```
CI also builds the images and checks generated awgm-box and Hysteria configs with the real binaries.

### Domain traffic

Set `MITA_DOMAIN_STATS=true` in `.env`, configure PostgreSQL and rebuild/recreate the backend, Mieru and Hysteria2 (if enabled) containers. Open a user or device in Traffic for domain upload/download totals. Collection is opt-in and admin-only. Mieru TCP and Hysteria2 TCP/UDP count explicit hostnames; IP-only destinations and UDP replies with IP-only addresses are not attributed to a domain. Mieru UDP is not yet included. No reverse DNS, HTTP paths or payload contents are collected. The Hysteria2 image builds the pinned v2.14.0 source with the accounting patch and shares only a dedicated collector socket volume, not backend data. Counters are buffered in memory and written once per minute in one aggregate upsert, using a persistent database connection. Schema/index initialization occurs on connection establishment. Cleanup runs hourly with a 47-hour cutoff, so retention varies between 47 and 48 hours during normal operation. Queries always exclude data older than 48 hours. During database/backend downtime, physical deletion cannot run; use database-side scheduled deletion and matching backup retention for independent enforcement. Samples may be dropped if the collector or database is unavailable.
