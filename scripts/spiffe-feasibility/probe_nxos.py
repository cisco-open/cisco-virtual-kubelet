#!/usr/bin/env python3
"""Read-only, credential-redacting NX-API inventory for SPIFFE feasibility.

Uses NXOS_HOST, NXOS_USERNAME, NXOS_PASSWORD and optional NXOS_PORT (443),
NXOS_CA_FILE. TLS hostname/certificate verification is always enabled. Output
contains selected facts only; raw responses, app names, credentials, run options
and configuration payloads are never printed or written. No device shell,
application execution, installation, configuration or restart commands exist.
"""

import base64
import collections
import datetime
import ipaddress
import json
import os
import re
import ssl
import sys
import urllib.error
import urllib.request


COMMANDS = (
    "show version",
    "show feature",
    "show app-hosting infra",
    "show app-hosting list",
    "show app-hosting resource",
)
MAX_RESPONSE_BYTES = 1024 * 1024
REQUIRED = ("NXOS_HOST", "NXOS_USERNAME", "NXOS_PASSWORD")


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def selected_facts(command, body):
    """Allowlist harmless CLI lines; unfamiliar output fails without raw data."""
    if not isinstance(body, str):
        return {"format": "unrecognized", "facts": []}
    if command == "show app-hosting list":
        states = collections.Counter()
        header_seen = False
        unknown_rows = 0
        for line in body.splitlines():
            line = line.strip()
            if not line or re.fullmatch(r"[-=\s]+", line):
                continue
            if re.fullmatch(r"App\s+id\s+State", line, re.I):
                header_seen = True
                continue
            match = re.fullmatch(
                r"\s*\S+\s+(RUNNING|STARTED|STOPPED|DEPLOYED|ACTIVATED|"
                r"INSTALLING|UNINSTALLED|ERROR|FAILED|INVALID)\s*", line,
                flags=re.IGNORECASE,
            )
            if match:
                states[match.group(1).upper()] += 1
            else:
                unknown_rows += 1
        recognized = header_seen and unknown_rows == 0
        return {"application_count": sum(states.values()) if recognized else None,
                "recognized_application_count": sum(states.values()),
                "unknown_row_count": unknown_rows, "states": dict(states),
                "inventory_recognized": recognized,
                "format": "recognized" if recognized else "partial" if header_seen else "unrecognized"}
    patterns = {
        "show version": (
            r"(?:NXOS|NX-OS|kickstart|system|BIOS):\s*version\s+[A-Za-z0-9()._-]+",
            r"cisco\s+Nexus[0-9]+\s+[A-Za-z0-9()/_-]+\s+[Cc]hassis",
            r"with\s+\d+\s+[kKmMgG][bB]\s+of\s+memory[. ]*",
        ),
        "show feature": (r"(?:bash-shell|app-hosting|nxapi)\s+\d+\s+(?:enabled|disabled)",),
        "show app-hosting infra": (
            r"App signature verification:\s*(?:enabled|disabled)",
            r"Docker partition size:\s*\d+\s*\w*",
            r"(?:CAF|HA|App Manager|Libvirtd|Dockerd|Linux kernel)(?:\s+[A-Za-z0-9()._-]+)*\s*:\s*(?:Running|Not Running|Stopped)",
        ),
        "show app-hosting resource": (
            r"(?:CPU|VCPU|Memory|Storage space|Disk):?",
            r"(?:Total|Available|Count):\s*\d+(?:\([^)]{1,8}\))?",
        ),
    }
    facts = []
    for line in body.splitlines():
        line = line.strip()
        if any(re.fullmatch(pattern, line, re.I) for pattern in patterns[command]):
            facts.append(line[:256])
    return {"facts": facts, "format": "recognized" if facts else "unrecognized"}


def run():
    result = {"observed_at_utc": datetime.datetime.now(datetime.timezone.utc).isoformat(),
              "scope": "read-only NX-API inventory; no SPIFFE attestation test",
              "credential_environment_names_present": [k for k in REQUIRED if os.environ.get(k)],
              "tls_verification": "required", "commands": []}
    missing = [k for k in REQUIRED if not os.environ.get(k)]
    if missing:
        result.update(status="not_configured", missing_environment_names=missing)
        return result, 2
    host = os.environ["NXOS_HOST"]
    try:
        address = ipaddress.ip_address(host)
        urlhost = "[" + host + "]" if address.version == 6 else host
    except ValueError:
        if len(host) > 253 or not re.fullmatch(r"[A-Za-z0-9.-]+", host):
            result.update(status="invalid_target")
            return result, 2
        urlhost = host
    try:
        port = int(os.environ.get("NXOS_PORT", "443"))
        if not 1 <= port <= 65535:
            raise ValueError()
        context = ssl.create_default_context(cafile=os.environ.get("NXOS_CA_FILE") or None)
    except (ValueError, OSError):
        result.update(status="invalid_port_or_trust_configuration")
        return result, 2
    result["trust_source"] = "explicit_ca_file" if os.environ.get("NXOS_CA_FILE") else "system_roots"
    opener = urllib.request.build_opener(
        urllib.request.ProxyHandler({}), NoRedirect(), urllib.request.HTTPSHandler(context=context))
    credentials = (os.environ["NXOS_USERNAME"] + ":" + os.environ["NXOS_PASSWORD"]).encode()
    authorization = "Basic " + base64.b64encode(credentials).decode()
    for command in COMMANDS:
        outcome = {"command": command}
        result["commands"].append(outcome)
        payload = {"ins_api": {"version": "1.0", "type": "cli_show_ascii", "chunk": "0",
                               "sid": "1", "input": command, "output_format": "json"}}
        request = urllib.request.Request(
            f"https://{urlhost}:{port}/ins", data=json.dumps(payload).encode(),
            headers={"Content-Type": "application/json", "Authorization": authorization}, method="POST")
        try:
            with opener.open(request, timeout=15) as response:
                raw = response.read(MAX_RESPONSE_BYTES + 1)
                if len(raw) > MAX_RESPONSE_BYTES:
                    raise ValueError("response too large")
            output = json.loads(raw)["ins_api"]["outputs"]["output"]
            if isinstance(output, list):
                if len(output) != 1:
                    raise ValueError("unexpected output count")
                output = output[0]
            code = str(output.get("code", ""))
            outcome["status"] = "ok" if code == "200" else "device_command_rejected"
            if code == "200":
                outcome.update(selected_facts(command, output.get("body")))
                if outcome["format"] != "recognized":
                    outcome["status"] = "output_" + outcome["format"]
        except urllib.error.HTTPError as error:
            outcome.update(status="http_error", http_status=error.code)
            break
        except urllib.error.URLError as error:
            outcome["status"] = "tls_verification_failed" if isinstance(error.reason, ssl.SSLCertVerificationError) else "transport_failed"
            break
        except (OSError, ValueError, KeyError, TypeError):
            outcome["status"] = "transport_or_response_failed"
            break
    result["status"] = "completed" if len(result["commands"]) == len(COMMANDS) and all(c["status"] == "ok" for c in result["commands"]) else "incomplete"
    return result, 0 if result["status"] == "completed" else 1


if __name__ == "__main__":
    document, status = run()
    print(json.dumps(document, indent=2, sort_keys=True))
    sys.exit(status)
