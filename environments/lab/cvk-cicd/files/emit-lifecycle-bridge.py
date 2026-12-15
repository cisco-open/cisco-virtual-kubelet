#!/usr/bin/env python3
"""Emit a lifecycle anchor and optional submitter link into an Argo trace."""

from __future__ import annotations

import json
import os
import re
import secrets
import sys
import time
import urllib.request


ENDPOINT = "http://splunk-otel-collector-agent.default.svc.cluster.local:4318/v1/traces"
EXPORT_ATTEMPTS = 3
MAX_RESPONSE_BYTES = 64 * 1024
TRACEPARENT = re.compile(
    r"^00-([0-9a-f]{32})-([0-9a-f]{16})-(0[0-3])$"
)
LIFECYCLE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._:/@+\-]{0,127}$")
TRACESTATE = re.compile(r"^[A-Za-z0-9_*/@.=,:+\-]{1,512}$")


class BridgeError(ValueError):
    """The lifecycle anchor cannot be constructed or accepted safely."""


def parse_traceparent(value: str) -> tuple[str, str, int] | None:
    match = TRACEPARENT.fullmatch(value)
    if match is None or match.group(1) == "0" * 32 or match.group(2) == "0" * 16:
        return None
    return match.group(1), match.group(2), int(match.group(3), 16)


def attribute(key: str, value: str) -> dict[str, object]:
    return {"key": key, "value": {"stringValue": value}}


def payload() -> dict[str, object]:
    primary = parse_traceparent(os.environ.get("TRACEPARENT", ""))
    lifecycle = os.environ.get("CVK_LIFECYCLE_ID") or os.environ.get(
        "ARGO_WORKFLOW_NAME", ""
    )
    if primary is None:
        raise BridgeError("Argo TRACEPARENT is missing or malformed")
    if LIFECYCLE.fullmatch(lifecycle) is None:
        raise BridgeError("lifecycle ID is missing or malformed")

    trace_id, parent_span_id, flags = primary
    upstream_raw = os.environ.get("CVK_UPSTREAM_TRACEPARENT", "")
    upstream = parse_traceparent(upstream_raw) if upstream_raw else None
    if upstream_raw and upstream is None:
        raise BridgeError("upstream traceparent is malformed")
    if upstream is None:
        span_name = "cvk.lifecycle.argo-anchor"
        boundary = "argo"
    else:
        span_name = "cvk.lifecycle.github-argo-bridge"
        boundary = "github-argo"
    span_id = secrets.token_hex(8)
    while span_id == "0" * 16:
        span_id = secrets.token_hex(8)
    now = time.time_ns()
    span: dict[str, object] = {
        "traceId": trace_id,
        "spanId": span_id,
        "parentSpanId": parent_span_id,
        "name": span_name,
        "kind": 1,
        "startTimeUnixNano": str(now),
        "endTimeUnixNano": str(now + 1),
        "flags": flags,
        "attributes": [
            attribute("cvk.lifecycle.id", lifecycle),
            attribute("cvk.correlation.boundary", boundary),
            attribute("workflow.name", os.environ.get("ARGO_WORKFLOW_NAME", "")),
        ],
        "status": {"code": 1},
    }
    tracestate = os.environ.get("TRACESTATE", "")
    if tracestate and TRACESTATE.fullmatch(tracestate) is None:
        raise BridgeError("Argo TRACESTATE is malformed")
    if tracestate:
        span["traceState"] = tracestate

    if upstream is not None:
        upstream_trace, upstream_span, upstream_flags = upstream
        span["links"] = [
            {
                "traceId": upstream_trace,
                "spanId": upstream_span,
                "flags": upstream_flags,
                "attributes": [
                    attribute("cvk.link.type", "workflow.submit"),
                    attribute("cvk.lifecycle.id", lifecycle),
                ],
            }
        ]

    return {
        "resourceSpans": [
            {
                "resource": {
                    "attributes": [
                        attribute("service.name", "cvk-lifecycle-bridge"),
                        attribute("service.namespace", "cvk-cicd"),
                        attribute("deployment.environment.name", "validation"),
                        attribute("k8s.cluster.name", "svr-xl"),
                    ]
                },
                "scopeSpans": [
                    {
                        "scope": {"name": "cisco-open.cvk.lifecycle-bridge", "version": "1"},
                        "spans": [span],
                    }
                ],
            }
        ]
    }


def validate_otlp_response(raw: bytes) -> None:
    if not raw:
        return
    try:
        response = json.loads(raw)
    except (UnicodeDecodeError, json.JSONDecodeError) as error:
        raise BridgeError("OTLP response is not valid JSON") from error
    if not isinstance(response, dict):
        raise BridgeError("OTLP response is not an object")
    partial = response.get("partialSuccess")
    if partial is None:
        return
    if not isinstance(partial, dict):
        raise BridgeError("OTLP partialSuccess is not an object")
    rejected_raw = partial.get("rejectedSpans", 0)
    if (
        isinstance(rejected_raw, bool)
        or re.fullmatch(r"[0-9]+", str(rejected_raw)) is None
    ):
        raise BridgeError("OTLP rejectedSpans is malformed")
    rejected = int(rejected_raw)
    if rejected:
        raise BridgeError(f"OTLP rejected {rejected} lifecycle span(s)")


def export_once(body: dict[str, object]) -> None:
    request = urllib.request.Request(
        ENDPOINT,
        data=json.dumps(body, separators=(",", ":")).encode(),
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    with urllib.request.urlopen(request, timeout=5) as response:
        if not 200 <= response.status < 300:
            raise BridgeError(f"OTLP endpoint returned HTTP {response.status}")
        raw = response.read(MAX_RESPONSE_BYTES + 1)
        if len(raw) > MAX_RESPONSE_BYTES:
            raise BridgeError("OTLP response exceeded the size limit")
        validate_otlp_response(raw)


def main() -> int:
    try:
        body = payload()
    except BridgeError as error:
        print(f"lifecycle trace gate failed: {error}", file=sys.stderr)
        return 2

    for attempt in range(1, EXPORT_ATTEMPTS + 1):
        try:
            export_once(body)
            break
        except Exception as error:
            if attempt == EXPORT_ATTEMPTS:
                print(
                    "lifecycle trace gate failed after "
                    f"{EXPORT_ATTEMPTS} export attempts: {type(error).__name__}",
                    file=sys.stderr,
                )
                return 1
            time.sleep(attempt)
    print("lifecycle anchor span exported")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
