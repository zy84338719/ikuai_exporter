#!/usr/bin/env python3
"""Turn raw router payloads into the replay fixtures in metrics/testdata.

INPUT
    A directory holding the raw /monitoring/* responses of a real router
    (full envelopes, code 0). Read them from a throwaway location OUTSIDE
    the repository: they carry real MACs, hostnames and addresses and must
    never be committed.

OUTPUT
    metrics/testdata/real_*.json - only the fields the collector actually
    decodes, numeric values copied verbatim, identifiers replaced.

WHY THE SYNTHETIC VALUES MUST STAY DISTINCT
    The collector identifies a device by its MAC (clientKey). If every MAC
    collapses into one constant, a payload that meant "19 devices" reads as
    "1 device" and the fixture teaches the opposite of what the router does.
    So each distinct value maps to its own distinct synthetic twin (one MAC
    to one MAC, one address to one address), and the script asserts that
    afterwards instead of trusting it.
"""
import argparse
import json
import os
import re
import sys

CLIENT_FIELDS = ("mac", "hostname", "ip_addr", "interface", "comment",
                 "total_up", "total_down", "upload", "download", "connect_num")
STREAM_FIELDS = ("interface", "ip_addr", "comment", "total_up", "total_down",
                 "upload", "download", "connect_num")
CHECK_FIELDS = ("interface", "result", "ip_addr", "gateway", "internet",
                "parent_interface", "updatetime", "id")

MAC_RE = re.compile(r"\b[0-9a-f]{2}(?::[0-9a-f]{2}){5}\b", re.IGNORECASE)
IP_RE = re.compile(r"\b\d{1,3}(?:\.\d{1,3}){3}\b")

# Name-like fields: their value identifies a device or a network, so it is
# replaced. MAC-shaped and IP-shaped values are caught by the patterns above
# wherever they appear.
HOST_KEYS = ("hostname", "gwid", "ssid", "username", "webid", "termname",
             "dtalk_name", "apname")

# Free-text remarks the user typed on the router: they carry whatever the
# owner wrote (a name, a location), so they are blanked instead of mapped.
COMMENT_KEYS = ("comment",)


class Identities:
    """Maps each distinct real identifier onto its own synthetic twin."""

    def __init__(self):
        self.macs = {}
        self.ips = {}
        self.hosts = {}

    def mac(self, v):
        if not v:
            return v
        if v not in self.macs:
            i = len(self.macs)
            self.macs[v] = "aa:bb:cc:%02x:%02x:%02x" % (i >> 16 & 0xFF, i >> 8 & 0xFF, i & 0xFF)
        return self.macs[v]

    def ip(self, v):
        if not v:
            return v
        if v not in self.ips:
            i = len(self.ips)
            if i < 254:
                self.ips[v] = "192.0.2.%d" % (i + 1)
            elif i < 508:
                self.ips[v] = "198.51.100.%d" % (i - 253)
            else:
                self.ips[v] = "203.0.113.%d" % (i - 507)
        return self.ips[v]

    def host(self, v):
        if not v:
            return v
        if v not in self.hosts:
            self.hosts[v] = "dev-%03d" % (len(self.hosts) + 1)
        return self.hosts[v]

    def scrub(self, v, key=None):
        """Replaces the identifiers inside one value, keeps everything else."""
        if isinstance(v, str):
            if key in COMMENT_KEYS:
                return ""
            if key in HOST_KEYS:
                return self.host(v)
            v = MAC_RE.sub(lambda m: self.mac(m.group(0)), v)
            v = IP_RE.sub(lambda m: self.ip(m.group(0)), v)
            return v
        return v

    def scrub_obj(self, obj, key=None):
        if isinstance(obj, dict):
            return {k: self.scrub_obj(v, k) for k, v in obj.items()}
        if isinstance(obj, list):
            return [self.scrub_obj(v) for v in obj]
        return self.scrub(obj, key)


def pick(row, fields):
    """Keeps only the fields the collector decodes."""
    return {f: row[f] for f in fields if f in row}


def load(raw_dir, name):
    with open(os.path.join(raw_dir, name + ".json"), encoding="utf-8") as f:
        return json.load(f)


def results_of(doc):
    """The payload inside the v4 envelope."""
    r = doc.get("results")
    return r if isinstance(r, dict) else doc


def clients_page(raw_dir, name):
    """One clients-online page: its rows and the row count the router sent."""
    payload = results_of(load(raw_dir, name))
    return payload, payload.get("data") or []


def build(raw_dir, out_dir):
    ids = Identities()

    clients, raw_rows = clients_page(raw_dir, "clients_p1")
    total = clients.get("total")
    client_rows = [ids.scrub_obj(pick(r, CLIENT_FIELDS)) for r in raw_rows]

    ifaces = results_of(load(raw_dir, "interfaces"))
    checks = [ids.scrub_obj(pick(r, CHECK_FIELDS)) for r in ifaces.get("iface_check") or []]
    streams = [ids.scrub_obj(pick(r, STREAM_FIELDS)) for r in ifaces.get("iface_stream") or []]

    traffic = results_of(load(raw_dir, "traffic"))
    history = [ids.scrub_obj(r) for r in traffic.get("wans_stat_history") or []]

    physical = results_of(load(raw_dir, "physical"))
    ether = {k: ids.scrub_obj(v) for k, v in (physical.get("ether_info") or {}).items()}

    system = results_of(load(raw_dir, "system"))
    sysinfo = ids.scrub_obj(system.get("sysinfo") or {})

    out = {
        "real_clients.json": {"data": client_rows, "total": total},
        "real_interfaces.json": {"iface_check": checks, "iface_stream": streams},
        "real_traffic.json": {"wans_stat_history": history},
        "real_physical.json": {"ether_info": ether},
        "real_system.json": {"sysinfo": sysinfo},
    }

    # A second snapshot of the same endpoint, taken minutes later: the router
    # was listing one MAC twice, once per address. It is kept as its own
    # fixture - that shape is what folding rows by MAC alone gets wrong.
    dup_rows = []
    if os.path.exists(os.path.join(raw_dir, "clients_dup.json")):
        dup_payload, dup_raw = clients_page(raw_dir, "clients_dup")
        dup_rows = [ids.scrub_obj(pick(r, CLIENT_FIELDS)) for r in dup_raw]
        out["real_clients_dup.json"] = {"data": dup_rows, "total": dup_payload.get("total")}

    # Assertion 1: the distinctness of the device identifiers survives.
    raw_macs = {r.get("mac") for r in raw_rows if r.get("mac")}
    out_macs = {r.get("mac") for r in client_rows if r.get("mac")}
    if len(out_macs) != len(raw_macs):
        raise SystemExit("MAC uniqueness broke: router has %d, fixture has %d"
                         % (len(raw_macs), len(out_macs)))
    if total is not None and total != len(client_rows):
        print("  note: router total=%s but the page carried %d rows (kept as is)"
              % (total, len(client_rows)))

    # Assertion 2: nothing that looks like a real identifier is left.
    synthetic = set(ids.macs.values()) | set(ids.ips.values())
    for name, obj in out.items():
        text = json.dumps(obj, ensure_ascii=False)
        for m in MAC_RE.finditer(text):
            if m.group(0) not in synthetic:
                raise SystemExit("%s still carries a MAC-like value" % name)
        for m in IP_RE.finditer(text):
            if m.group(0) not in synthetic:
                raise SystemExit("%s still carries an IP-like value" % name)

    os.makedirs(out_dir, exist_ok=True)
    for name, obj in out.items():
        path = os.path.join(out_dir, name)
        with open(path, "w", encoding="utf-8") as f:
            json.dump(obj, f, ensure_ascii=False, indent=2, sort_keys=True)
            f.write("\n")
        print("  %s: %d bytes" % (name, os.path.getsize(path)))

    for label, rows in (("clients", client_rows), ("clients_dup", dup_rows)):
        if not rows:
            continue
        macs = [r.get("mac") for r in rows]
        pairs = {(r.get("mac"), r.get("ip_addr")) for r in rows}
        print("  %s: %d rows, %d distinct MACs, %d distinct (mac, ip), %d MAC listed twice"
              % (label, len(rows), len(set(macs)), len(pairs), len(macs) - len(set(macs))))
    print("  interfaces: %d checked, %d streaming" % (len(checks), len(streams)))
    print("  traffic: %d samples, physical: %d ports" % (len(history), len(ether)))
    return 0


def main():
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--raw-dir", default="/tmp/real",
                    help="directory with the raw /monitoring/* payloads")
    ap.add_argument("--out-dir", default="metrics/testdata",
                    help="where the fixtures are written")
    args = ap.parse_args()
    return build(args.raw_dir, args.out_dir)


if __name__ == "__main__":
    sys.exit(main())