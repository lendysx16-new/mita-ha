"""Egress rules and the awgm-box router: its config, process and Mita restarts."""
import hashlib
import ipaddress
import json
import os
import re
import secrets
import socket
import subprocess
import tempfile
import time
from pathlib import Path

from . import geo, mita_server, outbounds, postgres, storage


def normalize_egress_domain(value, wildcard=False):
    if not isinstance(value, str):
        raise ValueError("domain or proxy host must be a string")
    if wildcard and value == "*":
        return value
    value = value.lower().removesuffix(".")
    labels = value.split(".")
    if len(value) > 253 or any(
        not re.fullmatch(r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?", label)
        for label in labels
    ):
        raise ValueError("invalid domain or proxy host (use ASCII or punycode)")
    return value


# Per-rule limit for admin-defined domain lists (each rule holds one list).
EGRESS_RULE_DESTINATION_LIMIT = 4096
EGRESS_RULE_NAME_MAX = 64


def strip_domain_wildcard(value):
    if isinstance(value, str):
        value = value.strip()
        if value.startswith("*."):
            return value[2:]
        if value.startswith(".") and len(value) > 1:
            return value[1:]
    return value


def normalize_egress(value, *, destination_limit=EGRESS_RULE_DESTINATION_LIMIT, extra_proxy_names=()):
    """Validate the supported subset of Mita's native egress schema.

    Rules may carry an optional admin-facing "name"; build_mita_config strips it.
    extra_proxy_names are outbounds defined elsewhere (the built-in sing-box) that
    rules may reference.
    """
    def object_fields(item, allowed, label):
        if not isinstance(item, dict) or set(item) - allowed:
            raise ValueError(f"{label}: invalid object or unknown field")

    def items(item, key, limit):
        values = item.get(key, [])
        if not isinstance(values, list) or len(values) > limit:
            raise ValueError(f"{key} must be an array with at most {limit} entries")
        return values

    object_fields(value, {"proxies", "rules"}, "Outbound")
    proxies = []
    names = set()
    for proxy in items(value, "proxies", 32):
        object_fields(proxy, {"name", "protocol", "host", "port", "socks5Authentication"}, "Proxy")
        name = proxy.get("name")
        if not outbounds.valid_outbound_name(name) or name in names:
            raise ValueError("proxy names must be valid and unique")
        names.add(name)
        protocol = "SOCKS5_PROXY_PROTOCOL"
        if proxy.get("protocol", protocol) != protocol:
            raise ValueError("Mita outbound supports only SOCKS5")
        port = proxy.get("port")
        if type(port) is not int or not 1 <= port <= 65535:
            raise ValueError("proxy port must be an integer between 1 and 65535")
        host = proxy.get("host")
        if not isinstance(host, str):
            raise ValueError("proxy host must be a string")
        try:
            host = str(ipaddress.ip_address(host))
        except ValueError:
            host = normalize_egress_domain(host)
        entry = {"name": name, "protocol": protocol, "host": host, "port": port}
        if "socks5Authentication" in proxy:
            auth = proxy["socks5Authentication"]
            object_fields(auth, {"user", "password"}, "SOCKS5 authentication")
            for key in ("user", "password"):
                field = auth.get(key)
                if not isinstance(field, str) or not field or len(field.encode("utf-8", errors="replace")) > 255 or any(
                    ord(char) < 32 or ord(char) == 127 or 0xD800 <= ord(char) <= 0xDFFF for char in field
                ):
                    raise ValueError("SOCKS5 credentials must be 1 to 255 UTF-8 bytes without control characters")
            entry["socks5Authentication"] = auth.copy()
        proxies.append(entry)

    rules = []
    for rule in items(value, "rules", 128):
        object_fields(rule, {"name", "domainNames", "ipRanges", "geoUrls", "action", "proxyNames"}, "Rule")
        rule_name = rule.get("name", "")
        if not isinstance(rule_name, str) or len(rule_name.strip()) > EGRESS_RULE_NAME_MAX or any(
            ord(char) < 32 or ord(char) == 127 for char in rule_name
        ):
            raise ValueError(f"list names must be at most {EGRESS_RULE_NAME_MAX} characters without control characters")
        rule_name = rule_name.strip()
        # A domain already covers its subdomains, so "*.ru" and ".ru" mean the same as "ru".
        domains = list(dict.fromkeys(
            normalize_egress_domain(strip_domain_wildcard(v), wildcard=True)
            for v in items(rule, "domainNames", destination_limit)))
        ranges = []
        for value in items(rule, "ipRanges", destination_limit):
            if not isinstance(value, str) or (value != "*" and "/" not in value):
                raise ValueError("IP ranges must be CIDR strings or *")
            ranges.append("*" if value == "*" else str(ipaddress.ip_network(value, strict=False)))
        geo_urls = geo.normalize_geo_urls(rule["geoUrls"]) if "geoUrls" in rule else []
        if not domains and not ranges and not geo_urls:
            raise ValueError("each rule needs a domain, an IP range or a GitHub list")
        action = rule.get("action")
        if action not in ("PROXY", "DIRECT", "REJECT"):
            raise ValueError("rule action must be PROXY, DIRECT, or REJECT")
        references = items(rule, "proxyNames", 32)
        if action == "PROXY":
            if not references:
                raise ValueError("PROXY rule must reference defined proxies")
            for ref in references:
                if not isinstance(ref, str) or (ref not in names and ref not in extra_proxy_names):
                    label = f" {rule_name!r}" if rule_name else ""
                    raise ValueError(f"rule{label} uses outbound {ref!r}, which is not defined")
        elif references:
            raise ValueError("only PROXY rules may reference proxies")
        entry = {"domainNames": domains, "ipRanges": ranges, "action": action, "proxyNames": references}
        if geo_urls:
            entry["geoUrls"] = geo_urls
        if rule_name:
            entry = {"name": rule_name, **entry}
        rules.append(entry)
    return {"proxies": proxies, "rules": rules}


# ---------- sing-box routing ----------
# Mita sends all traffic to sing-box's "router" inbound; sing-box applies the routing
# policies (domains, CIDRs, GeoSite/GeoIP rule sets) and picks an outbound, direct or
# block. Each outbound also gets a "via" inbound, where every outbound target is
# replaced by that outbound (an account's outbound override), and a "probe" inbound
# that always uses it (health checks).
ROUTER_NAME = "router"
ROUTER_PORT = 1180
FINAL_TARGETS = ("direct", "block")


def egress_extra_proxy_names(settings):
    """Outbound names routing policies may use."""
    return tuple(entry["name"] for entry in outbounds.outbound_entries(settings))


def routing_policies(settings):
    """Validated routing policies (stored as egress rules for compatibility)."""
    egress = settings.get("egress") or {}
    if egress.get("proxies"):
        raise ValueError("SOCKS5 proxies are added in the Outbounds tab now (socks5:// link)")
    rules = normalize_egress({"rules": egress.get("rules", [])},
                             extra_proxy_names=egress_extra_proxy_names(settings))["rules"]
    for rule in rules:
        label = f" {rule['name']!r}" if rule.get("name") else ""
        if "*" in rule["domainNames"] or "*" in rule["ipRanges"]:
            raise ValueError(f"policy{label}: use 'Everything else' instead of *")
        if rule["action"] == "PROXY" and len(rule["proxyNames"]) != 1:
            raise ValueError(f"policy{label} must use exactly one outbound")
    return rules


def normalize_routing_final(value, settings):
    if value is None or value == "":
        value = "direct"
    if not isinstance(value, str) or (value not in FINAL_TARGETS and value not in egress_extra_proxy_names(settings)):
        raise ValueError("'Everything else' must be direct, block or a saved outbound")
    return value


def routing_final(settings):
    value = settings.get("routing_final") or "direct"
    if value not in FINAL_TARGETS and value not in egress_extra_proxy_names(settings):
        raise ValueError(f"'Everything else' uses outbound {value!r}, which is not defined")
    return value


def routing_enabled(settings):
    return bool(
        outbounds.outbound_entries(settings) or (settings.get("egress") or {}).get("rules")
        or (settings.get("routing_final") or "direct") != "direct")


def routing_active(settings):
    """Whether the Mita config built from these settings routes through sing-box."""
    return routing_enabled(settings) and outbounds.sing_box_available()


APPLIED_ROUTER = False  # the running Mita sends its traffic to the sing-box router


def sing_box_needed(settings):
    """sing-box must run while the settings route through it *or* the running Mita still
    does; otherwise turning routing off would cut traffic until Mita restarts."""
    if os.environ.get("MITA_CONTROL_SOCKET"):
        load_applied_proxy_outbounds()
    return outbounds.sing_box_available() and (routing_enabled(settings) or APPLIED_ROUTER)


def router_password(settings):
    if settings.get("router_password"):
        return settings["router_password"]
    # Fallback until initialize() stores a random one: derived from outbound secrets.
    seed = json.dumps(sorted(entry["password"] for entry in outbounds.outbound_entries(settings)))
    return hashlib.sha256(b"mita-router:" + seed.encode()).hexdigest()[:32]


def ensure_router_password(settings):
    settings.setdefault("router_password", secrets.token_urlsafe(24))


def validate_postgres_outbound(settings):
    via = settings.get("postgres_outbound") or ""
    if not via or not (settings.get("postgres_dsn") or "").strip():
        return  # without a connection string the choice has no effect
    if via not in egress_extra_proxy_names(settings):
        raise ValueError(f"the PostgreSQL connection uses outbound {via!r}, which is not defined")
    postgres.pg_forward_target(settings.get("postgres_dsn") or "")


def managed_egress(settings):
    """The egress config Mita runs: everything goes to the sing-box router."""
    routing_policies(settings)
    routing_final(settings)
    validate_postgres_outbound(settings)
    proxies = [{"name": ROUTER_NAME, "protocol": "SOCKS5_PROXY_PROTOCOL", "host": "127.0.0.1", "port": ROUTER_PORT,
                "socks5Authentication": {"user": "mita", "password": router_password(settings)}}]
    return {"proxies": proxies, "rules": [
        {"domainNames": ["*"], "ipRanges": ["*"], "action": "PROXY", "proxyNames": [ROUTER_NAME]}]}


def loopback_socks(tag, port, password):
    return {"type": "socks", "tag": tag, "listen": "127.0.0.1", "listen_port": port,
            "users": [{"username": "mita", "password": password}]}


def sing_box_config(settings):
    entries = outbounds.outbound_entries(settings)
    policies = routing_policies(settings)
    final = routing_final(settings)
    snapshots = settings.get("geo_snapshots", {})
    index = {entry["name"]: i for i, entry in enumerate(entries)}

    inbounds = [loopback_socks("router", ROUTER_PORT, router_password(settings))]
    router_outbounds, endpoints, rules, rule_sets = [], [], [], {}
    for i, entry in enumerate(entries):
        outbounds.validate_sing_box_outbound(entry["outbound"])
        inbounds.append(loopback_socks(f"probe-{i}", entry["port"], entry["password"]))
        outbound = dict(entry["outbound"], tag=f"out-{i}")
        if outbound["type"] in outbounds.OUTBOUND_ENDPOINT_TYPES:
            if outbound["type"] == "awg":
                outbound.setdefault("useIntegratedTun", False)
            endpoints.append(outbound)
        else:
            router_outbounds.append(outbound)
        rules.append({"inbound": [f"probe-{i}"], "outbound": f"out-{i}"})
    router_outbounds.append({"type": "direct", "tag": "direct"})
    via_db = settings.get("postgres_outbound") or ""
    if via_db and (settings.get("postgres_dsn") or "").strip():
        host, port = postgres.pg_forward_target(settings.get("postgres_dsn") or "")
        inbounds.append({"type": "direct", "tag": "postgres", "listen": "127.0.0.1", "listen_port": postgres.PG_FORWARD_PORT,
                         "network": "tcp", "override_address": host, "override_port": port})
        rules.append({"inbound": ["postgres"], "outbound": f"out-{index[via_db]}"})
    # Clients may connect by IP; sniffing recovers the host name for domain rules.
    rules.append({"inbound": ["router"], "action": "sniff"})

    def target(action, proxy):
        if action == "REJECT":
            return {"action": "reject"}
        if action == "DIRECT":
            return {"outbound": "direct"}
        return {"outbound": f"out-{index[proxy]}"}

    final_action = "REJECT" if final == "block" else "DIRECT" if final == "direct" else "PROXY"
    for inbound in ("router",):
        for policy in policies:
            action = target(policy["action"], (policy["proxyNames"] or [None])[0])
            match = {}
            if policy["domainNames"]:
                match["domain_suffix"] = policy["domainNames"]
            if policy["ipRanges"]:
                match["ip_cidr"] = policy["ipRanges"]
            if match:
                rules.append({"inbound": [inbound], **match, **action})
            tags = []
            for item in policy.get("geoUrls", []):
                path = geo.geo_snapshot_path(snapshots.get(item))
                if path is not None:
                    tag = "geo-" + path.stem
                    rule_sets[tag] = {"type": "local", "tag": tag, "format": "source", "path": str(path)}
                    tags.append(tag)
            if tags:
                rules.append({"inbound": [inbound], "rule_set": tags, **action})
        rules.append({"inbound": [inbound], **target(final_action, final)})
    config = {"log": {"level": "warn"}, "inbounds": inbounds, "outbounds": router_outbounds,
              "route": {"rules": rules, "final": "direct"}}
    if endpoints:
        config["endpoints"] = endpoints
    if rule_sets:
        config["route"]["rule_set"] = list(rule_sets.values())
    return config


def sing_box_config_or_none(settings):
    if not sing_box_needed(settings):
        return None
    try:
        return sing_box_config(settings)
    except (ValueError, KeyError):
        return None


def apply_routing(updated, previous, persist=None):
    """Bring sing-box in line with updated settings, then persist; roll back on failure."""
    ensure_router_password(updated)
    config = sing_box_config(updated) if sing_box_needed(updated) else None
    SING_BOX.replace(config, sing_box_config_or_none(previous),
                     persist or (lambda: storage.write_json(storage.SETTINGS_PATH, updated)))


# Track the router mode the running Mita started with. Switching between direct
# and sing-box routing requires a Mita restart; changes within sing-box do not.
def applied_outbounds_path():
    # Keep the existing marker filename so upgrades retain the running router state.
    return storage.DATA_DIR / "mita-applied-outbounds.json"


APPLIED_EGRESS = None  # fingerprint of the egress config the running Mita uses


def egress_fingerprint(settings):
    try:
        egress = mita_server.build_mita_config([], settings).get("egress", {})
    except (ValueError, storage.StateError):
        return None
    return hashlib.sha256(json.dumps(egress, sort_keys=True).encode()).hexdigest()


def record_applied_proxy_outbounds(persist=False):
    global APPLIED_EGRESS, APPLIED_ROUTER
    settings = storage.get_settings()
    APPLIED_EGRESS = egress_fingerprint(settings)
    APPLIED_ROUTER = routing_active(settings)
    if persist:
        storage.write_json(applied_outbounds_path(), {"egress": APPLIED_EGRESS, "router": APPLIED_ROUTER})


def load_applied_proxy_outbounds():
    """Read what `--init` or the last restart recorded for the running Mita; unknown means nothing is live."""
    global APPLIED_EGRESS, APPLIED_ROUTER
    value = storage.load_json(applied_outbounds_path(), None)
    if isinstance(value, dict):
        APPLIED_EGRESS = value.get("egress") if isinstance(value.get("egress"), str) else None
        APPLIED_ROUTER = value.get("router") is True
    else:
        APPLIED_EGRESS, APPLIED_ROUTER = None, False


def restart_pending(settings):
    """Only turning the Mita-to-sing-box bridge on/off requires a restart."""
    if os.environ.get("MITA_CONTROL_SOCKET"):
        load_applied_proxy_outbounds()
    return APPLIED_EGRESS is not None and routing_active(settings) != APPLIED_ROUTER


def restart_mita():
    """Apply the saved Mita config without restarting the backend or outbound router."""
    with storage.LOCK:
        mita_server.rebuild_mita_config()
        control_socket = os.environ.get("MITA_CONTROL_SOCKET")
        if control_socket:
            try:
                with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as conn:
                    conn.settimeout(30)
                    conn.connect(control_socket)
                    conn.sendall(b"restart\n")
                    reply = b""
                    while not reply.endswith(b"\n") and len(reply) < 8192:
                        block = conn.recv(8192 - len(reply))
                        if not block:
                            break
                        reply += block
                answer = json.loads(reply)
            except (OSError, ValueError) as exc:
                raise mita_server.MitaReloadError(f"Mita control service unavailable: {exc}") from exc
            if not answer.get("ok"):
                raise mita_server.MitaReloadError("Mita restart failed: " + str(answer.get("error", "unknown error")))
            output = ["Mita restarted in its own container"]
        else:
            # Local development and old single-container installations.
            output = []
            for command in ("stop", "start"):
                for attempt in range(2):
                    proc = subprocess.run(["/usr/bin/mita", command], stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                          text=True, timeout=30, env=os.environ.copy())
                    if proc.returncode == 0:
                        break
                    time.sleep(1)
                output.append(proc.stdout.strip())
                if proc.returncode:
                    raise mita_server.MitaReloadError(f"mita {command} failed: {proc.stdout.strip()}")
        record_applied_proxy_outbounds(persist=True)
        if not sing_box_needed(storage.get_settings()):
            SING_BOX.stop()  # Mita no longer routes through it
    return "\n".join(filter(None, output))


class SingBoxBridge:
    """Run one sing-box process with a loopback SOCKS5 inbound per outbound."""

    def __init__(self):
        self.process = None

    def running(self):
        return self.process is not None and self.process.poll() is None

    @staticmethod
    def stop_process(process):
        if process is not None and process.poll() is None:
            process.terminate()
            try:
                process.wait(timeout=3)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()

    def stop(self):
        self.stop_process(self.process)
        self.process = None

    @staticmethod
    def check(config):
        try:
            result = subprocess.run(
                [str(outbounds.SING_BOX_BINARY), "check", "-c", "/dev/stdin"],
                input=json.dumps(config), text=True, capture_output=True, timeout=10,
            )
        except (OSError, subprocess.TimeoutExpired) as exc:
            raise ValueError("could not validate the awgm-box configuration") from exc
        if result.returncode:
            detail = (result.stderr or result.stdout).strip().splitlines()
            raise ValueError("awgm-box rejected the configuration" + (f": {detail[-1][:300]}" if detail else ""))

    def start(self, config):
        ports = [inbound["listen_port"] for inbound in config["inbounds"]]
        for port in ports:
            try:
                with socket.socket() as probe:
                    probe.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
                    probe.bind(("127.0.0.1", port))
            except OSError as exc:
                raise ValueError(f"awgm-box needs loopback port {port} to be free") from exc

        with tempfile.TemporaryDirectory(prefix="mita-awgm-box-") as directory:
            path = Path(directory) / "config.json"
            storage.write_json(path, config)
            process = subprocess.Popen(
                [str(outbounds.SING_BOX_BINARY), "run", "-c", str(path)],
                stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
            )
            try:
                pending = set(ports)
                for _ in range(50):
                    if process.poll() is not None:
                        break
                    for port in list(pending):
                        try:
                            with socket.create_connection(("127.0.0.1", port), timeout=0.1):
                                pending.discard(port)
                        except OSError:
                            pass
                    if not pending and process.poll() is None:
                        self.process = process
                        return
                    time.sleep(0.1)
            finally:
                if self.process is not process:
                    self.stop_process(process)
        raise ValueError("awgm-box could not start its local SOCKS5 listeners")

    def replace(self, updated, previous, persist):
        """Switch to the updated config (None stops sing-box), or roll back to the previous one."""
        if updated:
            self.check(updated)
        self.stop()
        try:
            if updated:
                self.start(updated)
            persist()
        except (ValueError, OSError) as original:
            self.stop()
            if previous:
                try:
                    self.start(previous)
                except (ValueError, OSError) as rollback:
                    raise ValueError(f"{original}; previous awgm-box also failed to restart: {rollback}") from original
            raise


SING_BOX = SingBoxBridge()


def supervise_sing_box(stop_event):
    delay = 1
    while not stop_event.wait(delay):
        with storage.LOCK:
            if stop_event.is_set():
                return
            try:
                config = sing_box_config_or_none(storage.get_settings())
                if config and not SING_BOX.running():
                    SING_BOX.start(config)
                    print("[web] awgm-box restarted", flush=True)
                delay = 1
            except (ValueError, OSError, storage.StateError):
                delay = min(delay * 2, 60)
                print(f"[web] awgm-box unavailable; retrying in {delay}s", flush=True)
