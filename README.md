# Mita with Mihomo

The Go backend embeds [Mihomo v1.19.36](https://github.com/MetaCubeX/mihomo/tree/v1.19.36/listener/inbound)
and serves the admin panel and per-user subscriptions. All six protocols share the existing
account and device controls. When routing is enabled they use the authenticated awgm-box
SOCKS5 router at `127.0.0.1:1180`. The optional standalone `awgm-box` profile is independent.
Docker Compose uses host networking on Linux amd64 and arm64.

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
   bash scripts/start-compose.sh
   ```
   The first build compiles Mihomo and the backend and takes a few minutes.

5. **Check**
   ```sh
   docker compose ps                 # backend is "healthy"
   docker compose logs --tail 30 backend
   ```
   `backend` exits immediately if `MITA_ADMIN_PASSWORD` is missing or shorter than 24 characters.

6. **Open the firewall**: allow TCP `2022` (Mieru) and TCP `80`/`443` (reverse proxy). Do **not**
   expose TCP `8099`, `8098` or the loopback SOCKS ports (see [Ports](#ports)).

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

## Connection protocols

Open **Settings → Public connection → Edit connection**. Select at least one protocol,
check the ports and save. Mieru starts enabled on new installations. Upgrades keep
existing Mieru and Hysteria 2 settings. The four additional protocols start disabled.
Open only the ports you enable in the firewall. The Mieru field advertises the public
port to clients. Use `MITA_MIERU_LISTEN_PORTS` to change the actual Mieru bindings.
The panel shows those TCP ports separately when they differ from the public port.

The form highlights conflicts between enabled protocols. TCP and UDP can share a
number, and Sudoku v2 uses both. On save the backend checks port availability
before changing settings. If another service occupies a port, change it or free
it and retry. Existing Mihomo listeners can keep or exchange their ports.

Clients should refresh their existing link after a change. The profile includes only
enabled nodes in AUTO and in manual selection. Rule mode uses `MATCH,PROXY` and global
mode starts with PROXY. Both select AUTO first. Check that clients have a recent
Mihomo core before enabling newer protocols.

### Caddy and SNI

Use the server's DNS hostname. The read-only SNI always follows it, even if the
Hysteria 2 address points to a different host or IP. Old SNI overrides are ignored.

- Hysteria 2, NaiveProxy and AnyTLS use Caddy's certificate and key. If Caddy uses
  UDP 443 for HTTP/3, choose a different UDP port for Hysteria 2.
- VLESS uses XHTTP and REALITY. Caddy must serve HTTPS for this name on
  `127.0.0.1:443` or the local port set in `MITA_CADDY_HTTPS_PORT`.
- REALITY and Sudoku v2 have separate server keys. Keep the private `settings.json`
  with your data volume and backups. It contains the secret used to reproduce
  the new protocol keys and device credentials across restarts.

After Caddy has issued the certificate, run `bash scripts/start-compose.sh`. With
the [standard Caddy service](https://caddyserver.com/docs/running) the script looks
under `/var/lib/caddy/.local/share/caddy/certificates/*/<MITA_PUBLIC_HOST>/`.
If the deployment account cannot traverse that path, the hostname changed, or
Caddy uses a different location, set the exact domain directory in `.env` first.

```dotenv
CADDY_CERT_DIR=/path/to/caddy/certificates/issuer/vpn.example.com
```

The backend mounts just this directory read-only at `/certs`. It must contain
`vpn.example.com.crt` and `vpn.example.com.key` for the configured hostname.
The backend checks the pair, hostname and dates before applying it and every
15 seconds for renewals. A failed renewal leaves the running certificate in place.
NaiveProxy and AnyTLS renewals restart listeners, so active clients reconnect.

## Optional: route traffic through provider servers

All in the admin panel; changes apply without restarting the server unless the panel asks for it.

1. **Outbounds → + Add outbound**: paste a share link (`vless://` incl. REALITY/XHTTP, `hysteria2://`,
   `trojan://`, `ss://`, `tuic://`, `vmess://`, `socks5://`), awgm-box JSON, or **Import from
   subscription URL**. The **Status** column must show `OK · N ms`.
2. **Routing → + Add policy**: domains, CIDRs and categories (`geosite:youtube`, `geoip:ru`, …) →
   an outbound, Direct or Block. Set **Everything else** at the bottom. First match wins.
3. If a yellow **Restart Mihomo** bar appears, press it (needed after adding/removing outbounds).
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

PostgreSQL log rows in `mita_logs` expire after seven days by default. Set
`MITA_LOG_RETENTION_DAYS` in the Compose environment before upgrading to keep a longer history.
The hourly cleanup includes rows written before the upgrade.

Restore into a new, empty installation (before its first start):
```sh
echo 'MITA_POSTGRES_DSN=postgresql://user:password@host:5432/db' >> .env
docker compose build
docker compose run --rm --entrypoint /usr/local/bin/mita-helper backend restore-postgres latest
bash scripts/start-compose.sh
```
`latest` can be replaced with an `id` from `mita_backups`. Restore refuses a non-empty volume; set
`MITA_DATA_VOLUME=<new-name>` in `.env` to restore next to old data.

## Update

```sh
cd /opt/mita-ha
git pull --ff-only
bash scripts/start-compose.sh
```

Keep the same Compose project, `.env` and `MITA_DATA_VOLUME`. If Hysteria 2 is enabled,
check [Caddy and SNI](#caddy-and-sni) **before the first upgrade**. The preflight
requires a Caddy pair for the server hostname. The old `MITA_HY2_TLS_CERT` and
`MITA_HY2_TLS_KEY` paths are no longer used. A previous `HYSTERIA_CERT_DIR` works as
a fallback if it contains the Caddy filenames. The `hysteria2` profile is retired.
Manual upgrades build locally. Automated deployments use the image tested in CI.
Both paths check the old configuration and traffic files and take a final sample from a running Hysteria 2 stats API before
stopping the old listeners. Clients reconnect during the cutover. Changing the account list
also restarts the listeners. Refreshing an existing device does not.

The script saves a private tar.gz archive under `.git/mita-pre-mihomo.*` on the server.
It includes passwords and subscription tokens. Protect it like the data volume.
The backend reuses `users.json`, `settings.json`, `mita-state/metrics.pb` and
`hysteria2-traffic.json`. Subscription URLs, device credentials and routing settings
stay in place. The panel totals traffic across protocols by user and device. Traffic is saved
every 15 seconds and on graceful shutdown. Online clients are identified by open
TCP streams or UDP activity within the last minute.

If startup fails, check `docker compose logs backend` and retry the script after fixing
the error. The script removes the old server containers only after the backend is healthy.
To roll back, stop the backend and use the previous release with the same volume and
environment. Run `docker compose --profile hysteria2 up -d --build` there if Hysteria 2
was enabled, or `docker compose up -d --build` otherwise. Keep the current volume intact
when restoring a backup to a separate volume.

### Automatic deployment from GitHub Actions

The **Validate** workflow deploys pushes to `main` when `DEPLOY_ENABLED` is `true`.
The Linux amd64 runner builds and tests the backend image once. A separate job
publishes that image to `ghcr.io/lendysx16-new/mita-ha` with the commit SHA as its tag.
The server pulls by immutable digest, verifies the image revision against the tip of
`main`, tags the running backend as `<project>-backend:previous` and starts Compose
with `--no-build`. Frontend-only changes reuse the running image. If the server missed
a backend update, run **Validate** manually on `main` to publish a fresh image.

The publishing job needs `packages: write`. Only the deploy job's temporary
`packages: read` token is sent over SSH. Docker uses a temporary configuration
directory for the pull. The server needs outbound HTTPS access to GHCR.
The SSH command is `cd <DEPLOY_PATH> && bash scripts/deploy-compose.sh <SHA>`.
For a restricted deployment key, allow only that command for the fixed checkout
and a 40-character lowercase hex SHA. Execute the deployment script from the
verified tip of `main`, leaving stdin available for the digest, actor and token
or the single line `frontend-only`. When upgrading an unrestricted SSH checkout,
update the deployment script before the first automated deployment.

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
setup above. Keep the application's secrets in that server file.

## Reference

### Environment variables

| Variable | Required | Meaning |
|---|---|---|
| `MITA_ADMIN_PASSWORD` | yes | admin panel password, ≥ 24 characters |
| `MITA_ADMIN_USERNAME` | no | admin login name, default `admin` |
| `MITA_PUBLIC_HOST` | first start | server hostname shared by all protocols and TLS SNI |
| `MITA_PUBLIC_PORT` | first start | public TCP port of Mieru (default `2022`) |
| `MITA_MIERU_LISTEN_PORTS` | no | Comma-separated TCP ports to bind on the server (default `2022`) |
| `MITA_SUBSCRIPTION_BASE_URL` | first start | public HTTPS base of subscription links |
| `MITA_POSTGRES_DSN` | no | PostgreSQL connection for backups and logs |
| `MITA_HY2_HOST`, `MITA_HY2_PORT` | no | Hysteria defaults (editable in the panel) |
| `CADDY_CERT_DIR` | if auto-detection fails for TLS | Caddy directory for the server hostname, mounted read-only |
| `MITA_CADDY_HTTPS_PORT` | no | local Caddy HTTPS port for REALITY (default `443`) |
| `MITA_OUTBOUND_PROBE_URL` | no | URL used to test outbounds (default `https://www.gstatic.com/generate_204`) |
| `MITA_OUTBOUND_PROBE_FALLBACK_URL` | no | fallback URL used when the primary probe fails (default `https://cp.cloudflare.com/generate_204`) |
| `MITA_DATA_VOLUME` | no | name of the data volume (default `mita-linux-data`) |

### Ports

| Port | Who listens | Expose publicly? |
|---|---|---|
| TCP 2022 | Mieru | if enabled |
| UDP 443 | Hysteria 2 | if enabled |
| TCP 8443 | VLESS + XHTTP + REALITY | if enabled |
| TCP 8444 | NaiveProxy (HTTPS) | if enabled |
| TCP 8445 | AnyTLS | if enabled |
| TCP + UDP 8446 | Sudoku v2 | if enabled |
| TCP 8099 | subscription server | no, only `/sub/*` via the reverse proxy |
| TCP 8098 | admin panel (127.0.0.1) | no, use an SSH tunnel |
| TCP 1081+, 1179, 1180, 2081+ | awgm-box SOCKS and forwards (127.0.0.1) | no |

### Troubleshooting

| Symptom | Check / fix |
|---|---|
| `backend` keeps restarting | `docker compose logs backend`; usually `MITA_ADMIN_PASSWORD` missing or short |
| Mieru unavailable | Check `docker compose logs backend` and the configured TCP ports |
| subscription link 404 | the reverse proxy must forward `/sub/*` to `127.0.0.1:8099` |
| Hysteria error in the panel | `docker compose logs backend` (certificate path, UDP port busy) |
| outbound Status shows an error | **Test** in Outbounds; the error text comes from awgm-box |
| backup error in Settings | the status shows the database error; try **Connect via** an outbound |

## Development

```sh
(cd mita/helper && go test -race ./...)
node --test tests/*.mjs
```
CI exercises both protocols over TCP and UDP, checks the generated router config with awgm-box, and tests the Compose migration on a disposable volume.
