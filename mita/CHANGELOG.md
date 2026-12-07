## Unreleased

- Outbounds accept an AmneziaWG `.conf` as exported by AmneziaVPN or amneziawg-tools, including AWG 3.1 keys (`HeaderProtectionKey`, `ContentPaddingAddition`, rekey and keepalive timers, `RandomTrailers`, `DisableCookies`, ranged `PersistentKeepalive`). The config is converted to an awgm-box `awg` endpoint, and new AWG outbounds are checked for a valid header protection key with S1–S4 of at least 12, `Jmin` ≤ `Jmax` and a full endpoint for every peer.
- The backend is rewritten in Go: `mita-helper serve-backend` (`mita/helper`) serves the admin panel, subscriptions, Hysteria authentication, outbounds, routing, Geo lists, notifications, traffic accounting and PostgreSQL backups and log forwarding; `mita-helper serve-mieru` supervises Mita. The image has no Python, and `--restore-postgres` becomes `mita-helper restore-postgres latest|ID`. State files keep their format, and processes share them through an `flock` on the data directory instead of an in-process lock.
  - Notifications: Telegram and SMTP settings validation and delivery. Error messages and the Telegram outbound route are unchanged. SMTP tries the offered CRAM-MD5, PLAIN and LOGIN mechanisms in turn as before, non-ASCII subjects are folded into short encoded lines, and messages now carry a `Date` header.
  - Geo lists: rule-set files keep the same content hash, so existing snapshots stay valid after the update. Downloads of one `.dat` kind are serialized with a file lock.
  - Share links and Clash YAML subscriptions are parsed as leniently as before: stray `%` in names, `;` in query values, duplicate YAML keys and timestamps are accepted; YAML aliases are still rejected.
  - JSON state files keep their existing key order when rewritten; new keys are appended and new list items follow the order of their neighbours.
  - awgm-box reads its configuration from stdin, so outbound credentials no longer stay in a `/tmp` file after a crash.
  - Hysteria configuration sync errors are logged once with their reason instead of every two seconds.
- The subscription page lists only the apps available for the selected device, because native Safari pickers still show hidden or disabled options (the intent of the closed PR #11, ported to the Preact page).
- Subscription node names are trimmed and cleaned of control characters, and emoji joiners are allowed, so nodes such as `NL ` or `🏴‍☠️ Pirate` can be saved instead of failing with "subscription server name must be printable".
- Outbound health alerts now require two confirmation probes, each five seconds apart, before reporting a new outage. A second Cloudflare probe protects against a single blocked test URL, down outbounds are rechecked every 30 seconds, and notification messages and logs include probe failure details.
- Device badges in Traffic show a green dot when the device was active in the last two minutes.
- The daily traffic dialog groups days in the browser's time zone: the backend now returns Mieru and Hysteria history buckets (`mita get users history`, hourly for 8 days, then UTC days) instead of UTC day totals. The dialog keeps one size while loading, fits 30 days without scrolling and closes on a backdrop click.
- The admin Users, user detail, Traffic, Notifications and Settings views are Preact web components (`<mita-users>`, `<mita-user-detail>`, `<mita-traffic>`, `<mita-notifications>`, `<mita-settings>` in `mita/web/assets/`) rendered into the light DOM with the panel's tokens. Form edits are local drafts that polling reloads no longer overwrite. Clicking a user in Traffic opens account-wide daily traffic (`GET /api/users/<name>/traffic`) with a per-device switcher. Component tests run in Node on a small DOM shim, with no new dependencies.
- The admin frontend moved to `mita/web/` and Compose bind-mounts it read-only into the backend, so the page and modules come from the checkout. Deployments and CI skip the image build when only `mita/web/`, Node tests or docs changed (`scripts/frontend-only.sh`); the first deployment after this change still rebuilds.
- Update the bundled awgm-box from release 42 to 48 for amd64 and arm64, with pinned SHA-256 checksums.
- Split the Mieru server and Python backend into separate Docker Compose containers using the existing shared data volume and a local Unix control socket. The backend still manages the outbound-only awgm-box process.
- Add optional Hysteria 2.14 inbound in its own container, configured from the admin panel and published alongside Mieru in the same Mihomo subscription.
- Reuse legacy/HWID device credentials through local HTTP authentication. Hysteria ACL forwards through the existing awgm-box router and retains per-account outbound overrides, LAN access, and loopback blocking.
- Hysteria traffic counters are aggregated by hour into the current traffic view and PostgreSQL backups; disabled/rotated devices are disconnected via the Hysteria stats API.

## 3.40.0.2

- Linux only: the project now runs as a Docker Compose service. The Home Assistant add-on packaging (add-on manifest, repository file, translations, base image, Ingress access) is removed; existing add-on installs no longer receive updates. Move them with a PostgreSQL backup and `--restore-postgres`.
- The admin panel always listens on `127.0.0.1:8098`, requires `MITA_ADMIN_PASSWORD` (Basic auth as `admin`) and is reached through an SSH tunnel. Mita users can never reach the host's loopback addresses, so the per-user loopback toggle is gone.
- Fresh installs take their public host, port, subscription URL and PostgreSQL connection from `.env`.
- The image is a single Debian-based build with the patched Mita core compiled from source and sing-box 1.14.4.
- Outbounds: add provider servers from share links (Hysteria2, VLESS incl. REALITY, VMess, Trojan, Shadowsocks, TUIC, SOCKS5, HTTP) or sing-box JSON, each running in the bundled sing-box, with a health check (Status column, Test button, every five minutes).
- Routing: sing-box decides where traffic goes. Ordered policies send domains, CIDRs and GeoSite / GeoIP categories (`geosite:<name>`, `geoip:<name>`, MetaCubeX or a `geosite.dat` / `geoip.dat` source) to an outbound, direct or block, with **Everything else** for the rest. Policy changes apply without restarting Mita; a **Restart Mita** button applies outbound changes.
- Per-account outbounds: a user's chosen outbound replaces every outbound target of the policies for that account and its devices.

## 3.40.0.1

- Updated the bundled Mita core to 3.40.0 for amd64 and aarch64. The release fixes private IP checks on outbound traffic and a race in per-user metrics.

## 3.39.0.3

- Subscription page: added **SlothClash** (desktop) and **ClashFest** (Android), which send `x-hwid` by default, plus **Clash Party** (formerly Mihomo Party) and **Clash Meta for Android** without HWID. Every download pattern was checked against the clients' latest GitHub releases.
- Client catalog moved to `mita/clients.json`, shared by the backend download allowlist, the subscription page and `install-linux.sh`. Fixed catalog drift: Karing's Linux AppImage/RPM links (not published upstream) are gone, Clash Verge's Linux DEB pattern now matches the real file name, and Verge's macOS/Linux plus Clash Mi/Karing ARMv7 builds are now offered.
- Users without legacy access only see HWID-capable clients on the subscription page, instead of being recommended apps whose import would fail with 404.
- Subscription page script refactored (one clipboard helper that reports failures, no import link without a valid platform, manual-import hint kept visible on short screens) and served with a hash-pinned Content-Security-Policy, `frame-ancestors 'none'`, nosniff and no-referrer.
- `install-linux.sh` reads the shared catalog and picks a format the client actually publishes for the CPU architecture, with a clear list of alternatives when none fits.
- Refactored the admin panel: consolidated stylesheet with a single button system, auto-escaping HTML templates, a small API client and delegated event handling.
- Added deep-linkable views (`#/users/<name>`, `#/devices`, `#/traffic`, `#/settings`) with browser back/forward support.
- Replaced browser alerts and confirms with toasts and a confirmation dialog; buttons show a busy state and block double submits.
- Added device search, most-recent-first ordering and a "Last refresh" column for users.
- Disabled actions the backend would reject (deleting the last user, removing the last device while legacy access is off) and added native form validation.
- Admin users can now change LAN/loopback access after creation and reset a legacy password (`PATCH /api/users/<name>`, `POST /api/users/<name>/password`).
- Admin API only accepts requests from the Home Assistant Ingress proxy and loopback, requires `Content-Type: application/json` on mutations (CSRF protection) and sends CSP, nosniff and no-referrer headers with the panel.
- Request fields are type-checked: `"false"` strings no longer enable permissions, `null` values no longer crash requests or become the password `"None"`; every error returns a JSON response.
- A corrupt `users.json` or `settings.json` is reported (503) instead of being treated as empty and overwritten by the next change; config rebuild and disk errors roll back cleanly.
- Fresh installs no longer activate the public placeholder password `change-this-password`: it is replaced with a random one (the fallback `change-me` user too). Existing users still on it keep working but are flagged in the admin UI with a one-click reset and logged as a warning at startup; the API refuses to set it again.
- Admin API routes moved to a single route table; HTTP servers use a larger connection backlog.
- Polling now runs only for the visible view and pauses while the tab is hidden; clipboard copy falls back when the Ingress iframe blocks the async clipboard.

## 3.39.0.2

- Recommend Clash Verge first on Windows and Clash - Rule Based Proxy from the App Store on macOS.
- Keep platform-specific defaults when switching devices and provide manual subscription import for the App Store client.

## 3.39.0.1

- Updated the bundled Mita core from 3.38.0 to 3.39.0 for amd64 and aarch64.
- Upstream adds active shutdown of idle TCP connections and optimizes outbound traffic memory allocation.

## 3.38.0.33

- Redesigned the admin dashboard as a compact directory of users. Access, HWID counts and per-user navigation stay visible; full subscription URLs and destructive actions are no longer rendered in the overview table.
- Added a dedicated user details view with subscription copy/rotation, deletion, HWID settings and registered device controls.
- Replaced the large Devices tab with a concise device directory linking to its owner.
- Moved public connection settings to Settings, folded user creation into an on-demand form, and shortened the server statistics header.
- Added responsive mobile layout and Node regression tests covering navigation and subscription token privacy.

## 3.38.0.32

- Added a configurable optional contact email in the admin's Public connection settings. Public subscription pages show a safe mailto link only when the field is set.
- Added PostgreSQL backups when a log-database DSN is configured: snapshot immediately after starting the backend and every 24 hours, retrying failed writes automatically.
- Each snapshot includes users, settings, generated Mita config and persistent Mita traffic metrics. Logs and sockets are excluded.
- Backup archives are gzip-compressed, SHA-256 checked for export, and retained as the latest 30 snapshots in PostgreSQL. Admin UI shows status and last successful backup.

## 3.38.0.31

- Fixed oversized second setup step when expanding the Linux terminal install command or alternative downloads on mobile.
- Use independent step row heights for expanded installation details, while preserving viewport-height layout when collapsed and compact behavior on short screens.

## 3.38.0.30

- Added a collapsed "Install via terminal" option on the Linux subscription setup page, with a copyable command for the selected HWID-capable client.
- Added a standalone Linux Bash installer that detects package manager and CPU architecture, resolves the latest official GitHub Release, and installs DEB/RPM or a user-local AppImage.
- Terminal command downloads a public repository script and never contains the private subscription token; the user can inspect the script before execution.
- Extended Node UI tests and CI with offline Bash installation-target checks.

## 3.38.0.29

- Added subtle system-theme-aware pink gradients to the entire subscription page background.
- Made step entrance animations more noticeable: opacity fade with 26px right-to-left slide, staggered timing and reduced-motion support.
- Increased iPhone typography for the pixel-style heading, step titles, inputs, labels and action buttons.
- Let the two bordered setup steps grow to use available vertical space on taller iPhones, avoiding the compressed half-screen layout.
- Retained compact spacing on shorter screens, scroll fallback, system theme, animations and reduced-motion support.
- Fixed platform auto-detection for Firefox iOS/iPad desktop-mode User-Agents in Python and in-browser, with regression tests.

## 3.38.0.28

- Restrict the public app selector to HWID-capable clients only (Clash Mi, Karing, FlClashX, Koala Clash), retaining old download endpoints for compatibility.
- Distinguish the two setup steps with separate compact rectangular borders and pink accent markers/buttons in light and dark modes.
- Add Cyrillic-capable Press Start 2P pixel titles with Manrope body text and monospace fallback.
- Make the unselected "Платформа" placeholder disabled and hidden from the selection list.

- Condensed the public onboarding page for iPhone: two steps and device/client selectors fit in the first screen on typical Safari viewport sizes, with advanced copy and token controls collapsed.
- Show device-compatible clients first and hide unsupported apps on the selected platform, while allowing manual device switching.
- Added verified HWID-capable Mihomo clients: FlClashX (Android/Windows/macOS/Linux) and Koala Clash (Windows/macOS/Linux).
- Added deep links for `flclashx://install-config` and `koala-clash://install-config`, preserving automatic native HWID headers.
- Extended protected GitHub Release downloads and UI/backend regression coverage for both clients.

## 3.38.0.27

- Rebuilt the public subscription landing page as a simple two-step setup: install the selected client, then open the personalized profile.
- Preserved existing client download URLs and xhwid-aware deep links, with manual copy for clients without import links.
- Removed Vue/CDN dependency from the public subscription page and added browser-behavior regression tests.
- Added Manrope typography (with local font fallback), automatic system dark/light colors, and staggered CSS entrance animations with reduced-motion support.
- Simplified the subscription design with flat, shadow-free sections, 5px controls, thin dividers and unobtrusive step numbers.

- Serialize user, token, device and settings mutations to prevent lost updates under concurrent API requests.
- Roll back persistent state and retry the previous configuration when Mita rejects a reload; report HTTP 503 rather than false success.
- Avoid logging subscription tokens in HTTP access logs.
- Validate JSON request bodies and Content-Length before processing API mutations.
- Keep newly generated user passwords visible until explicitly dismissed in the admin UI.
- Extract Mita config generation into a pure function and reject malformed public subscription base URLs.
- Add regression tests for API operations, device registration, concurrency, and rollback behavior.

## 3.38.0.26

- Redesigned Home Assistant Ingress admin panel with shadcn-inspired colors, layout, cards, forms, badges, and responsive navigation.
- Added account filtering and overview counters for users, HWID devices, and legacy credentials.
- Kept all existing management APIs and browser interactions without adding CDN or JavaScript dependencies.
- Extracted the admin page to `admin.html` for easier future UI updates.

## 3.38.0.25

- Subscription configs now use global proxy mode for every client.
- Removed per-domain/IP routing rule providers and routing rules from generated configs.

# Changelog

## 3.38.0.21

- Fixed broken mobile table layout in Users and Devices by hiding desktop headers and rendering rows as full-width stacked cards.
- Added distinct card surfaces across the admin UI so sections stand out from the page background.
- Added dedicated mobile backgrounds for Traffic parent and device cards while keeping the desktop table layout unchanged.

## 3.38.0.20

- Legacy credentials can now be disabled before any HWID device has registered; an HWID-capable client can create its device credential on the first subscription refresh.
- New users can be created with legacy credentials disabled from the start.
- Reworked the admin UI for mobile-first use with larger tap targets, stacked forms, and responsive user/device tables.
- Rebuilt the Traffic view as compact mobile cards while preserving the desktop table layout and expandable per-device counters.

## 3.38.0.19

- Removed the temporary `/sub/rules/ru-blocked-domain.list` endpoint; the Home Assistant server no longer proxies or transforms domain rules.
- Switched `ru-blocked-domain` to the ready-made Mihomo `geosite-ru-blocked.mrs` from `igorkass/mihomo-rule-sets`.
- Switched `ru-blocked-ip` to the matching `geoip-ru-blocked.mrs` from the same repository.
- Those MRS files are generated from Runet Freedom's `russia-v2ray-rules-dat` ru-blocked rule sets and updated automatically.

## 3.38.0.18

- Switched routing from `GEOSITE` / `GEOIP` rules to explicit Mihomo `RULE-SET` providers so Clash Mi no longer rewrites `ru-blocked` to missing MetaCubeX files.
- `ru-blocked-domain` is generated from Runet Freedom's current `ru-blocked.txt` geosite category and served as Mihomo text-domain rules.
- `ru-blocked-ip` uses Runet Freedom's native `mrs/ru-blocked.mrs` provider.
- Gemini/Google DeepMind and Anthropic/Claude use existing MetaCubeX MRS providers.
- All provider rules update every 6 hours; unmatched traffic remains `DIRECT`.

## 3.38.0.17

- Added explicit `GEOSITE,google-deepmind` routing for Gemini, AI Studio, and the Google Generative Language API.
- Added explicit `GEOSITE,anthropic` routing for Claude and Anthropic domains.
- These rules are evaluated before the general `ru-blocked` rules so related API/CDN domains also use Mieru.

## 3.38.0.16

- Added a first-pass Rule-mode routing test using Runet Freedom `geosite.dat` and `geoip.dat`.
- `GEOSITE,ru-blocked` and `GEOIP,ru-blocked` now route through Mieru; unmatched traffic goes `DIRECT`.
- Enabled Mihomo geodata auto-update every 6 hours with the memory-conservative loader.
- Removed `DIRECT` from the selectable PROXY group so the Mieru route cannot be accidentally changed there.

## 3.38.0.15

- Fixed legacy compatibility with Clash Mi: `x-hwid-not-supported` is now returned only when legacy access is disabled and HWID is actually required.
- Manual subscription imports keep working while **Legacy credential enabled** is on.
- HWID-capable deep links still register separate devices normally.

## 3.38.0.14

- Refined the public subscription page using the emerald palette #092328 / #12544F / #2A835F / #8BBB92.
- Increased emerald gradient transitions while removing heavy shadows and glow.
- Simplified card radius and hierarchy to keep the client UI minimal.

## 3.38.0.13

- Switched the add-on revision format from `3.38.0-N` to `3.38.0.N` so Home Assistant's AwesomeVersion comparison recognizes new revisions as updates.
- Keeps the bundled Mita upstream version at 3.38.0 while using the fourth numeric component as the add-on revision.

## 3.38.0-12

- Added a dark emerald gradient theme to the public subscription landing page.
- Added subtle glass/blur, emerald accents, and stronger mobile visual hierarchy.

## 3.38.0-11

- Detect the subscription-page visitor OS from the browser User-Agent.
- Show download links for the detected platform first.
- Move installers for other operating systems under an expandable Other platforms section.
- Keep architecture-specific choices visible when the browser cannot reliably identify CPU architecture.

## 3.38.0-10

- Added direct latest GitHub Release downloads for Clash Mi, Karing, FlClash, and Clash Verge Rev where App Store links are not available.
- Added release-asset resolution on the subscription server, with a short cache and redirect to the matching GitHub asset.
- Activity timestamps now default to localized relative time via `Intl.RelativeTimeFormat`.
- Clicking an activity timestamp toggles between relative and exact localized date/time.

## 3.38.0-9

- Switched traffic timestamps to `Intl.DateTimeFormat` using the browser locale.
- Collapsed per-device traffic under expandable user rows.
- Added clearer spacing between traffic user groups.

## 3.38.0-8

- Reworked the subscription landing page as a mobile-first layout.
- Added a client selector for Clash Mi, Karing, FlClash, Clash Verge Rev, and generic Clash/Mihomo clients.
- Download links now change with the selected client and platform support.
- Added verified app deep links for Clash Mi, Karing, and FlClash.
- HWID is enabled automatically only for clients that support it.

## 3.38.0-7

- Hardened HTML/YAML negotiation: browser landing pages are detected using Fetch Metadata instead of Accept alone.
- Added `?web=1` to explicitly force the landing page and kept `?raw=1` for raw YAML.
- Clash/Mihomo deep links now use the raw subscription URL explicitly.

## 3.38.0-6

- Added a browser-friendly subscription landing page at the existing `/sub/<token>` URL.
- Added Open in Clash Mi and Open in Clash deep links with X-HWID enabled automatically.
- Added Copy link and Clash Mi download links for macOS, Windows, iOS, and Android.
- Kept subscription clients backward-compatible through Accept-based HTML/YAML content negotiation.
- Added `?raw=1` to force raw YAML in a browser.
- Bundled the frontend as one SSR HTML file using Vue 3 from jsDelivr.

## 3.38.0-5

- Format Last active timestamps using the browser locale instead of showing raw ISO strings.

## 3.38.0-4

- Added HWID-aware device registration behind the existing per-user subscription URL.
- Added a Devices tab with per-user device limits, device metadata, and device removal.
- Added backward-compatible legacy credentials so existing imported profiles continue working during migration.
- Added the option to disable legacy access after at least one HWID device has registered.
- Added separate Mieru credentials per device and grouped device traffic under the parent user.
- Added Remnawave-compatible HWID response headers for unsupported clients and reached device limits.

## 3.38.0-3

- Added a separate Traffic tab to the Home Assistant Ingress UI.
- Added per-user 24-hour, 7-day, and 30-day download/upload counters from `mita get users`.
- Added automatic traffic refresh every 30 seconds while the Traffic tab is open.
- Persisted Mita metrics under `/data/mita-state`.

## 3.38.0-2

- Added Home Assistant Ingress admin UI.
- Added user creation/deletion without app restart.
- Added per-user private/LAN and loopback permissions.
- Added per-user subscription tokens.
- Added ClashMi YAML subscription server on TCP 8099.
- Added editable public Mieru endpoint and subscription base URL.

## 3.38.0-1

- Initial Home Assistant packaging.
- Mita 3.38.0.
