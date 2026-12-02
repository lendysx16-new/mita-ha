"""Egress rules and the awgm-box router: its config, process and Mita restarts."""
import hashlib
import json
import os
import secrets
import socket
import subprocess
import tempfile
import time
from pathlib import Path

from . import geo, helper, mita_server, outbounds, postgres, storage


EGRESS_RULE_DESTINATION_LIMIT = 4096


def normalize_egress(value, *, extra_proxy_names=()):
    return helper.run("egress-normalize", {"egress": value, "outbound_names": list(extra_proxy_names)})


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
    return helper.run("egress-policies", {"egress": settings.get("egress") or {},
                                          "outbound_names": list(egress_extra_proxy_names(settings))})


def normalize_routing_final(value, settings):
    return helper.run("egress-final", {"value": value, "outbound_names": list(egress_extra_proxy_names(settings))})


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
