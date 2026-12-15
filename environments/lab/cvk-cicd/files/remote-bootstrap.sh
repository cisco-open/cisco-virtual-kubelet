#!/bin/bash
set -euo pipefail

# Runs on ubuntu12 after the local SSH wrapper validates and base64-encodes the
# carriers. Keep the original command opaque, export the W3C values, and wrap
# only manifest streams (`kubectl ... -f -`). This attaches causality to every
# ephemeral test object without changing the reviewed scenario YAML bodies.

decode() {
  printf '%s' "$1" | base64 -d
}

export TRACEPARENT="$(decode "$CVK_TP_B64")"
export TRACESTATE="$(decode "$CVK_TS_B64")"
export CVK_UPSTREAM_TRACEPARENT="$(decode "$CVK_UPSTREAM_TP_B64")"
export CVK_TRACE_WINDOW_END="$(decode "$CVK_WINDOW_B64")"
export CVK_LIFECYCLE_ID="$(decode "$CVK_LIFECYCLE_B64")"
cvk_command="$(decode "$CVK_COMMAND_B64")"

CVK_REAL_KUBECTL="$(type -P kubectl || true)"
export CVK_REAL_KUBECTL

kubectl() {
  if [[ -z "${CVK_REAL_KUBECTL:-}" ]]; then
    printf '%s\n' 'lifecycle trace context: kubectl is not installed' >&2
    return 127
  fi

  local operation="${1:-}"
  local previous=""
  local argument=""
  local stdin_manifest=false
  for argument in "$@"; do
    if [[ "$previous" == "-f" || "$previous" == "--filename" ]] && [[ "$argument" == "-" ]]; then
      stdin_manifest=true
    fi
    if [[ "$argument" == "--filename=-" || "$argument" == "-f=-" ]]; then
      stdin_manifest=true
    fi
    previous="$argument"
  done

  if [[ "$stdin_manifest" == true ]] && [[ "$operation" == "apply" || "$operation" == "create" || "$operation" == "replace" ]]; then
    local annotations=(
      "cisco.vk/traceparent=${TRACEPARENT}"
      "cisco.vk/trace-window-end=${CVK_TRACE_WINDOW_END}"
      "cisco.vk/lifecycle-id=${CVK_LIFECYCLE_ID}"
    )
    if [[ -n "${TRACESTATE:-}" ]]; then
      annotations+=("cisco.vk/tracestate=${TRACESTATE}")
    fi
    if [[ -n "${CVK_UPSTREAM_TRACEPARENT:-}" ]]; then
      annotations+=("cisco.vk/upstream-traceparent=${CVK_UPSTREAM_TRACEPARENT}")
    fi
    "$CVK_REAL_KUBECTL" annotate --local --overwrite -f - -o yaml "${annotations[@]}" \
      | "$CVK_REAL_KUBECTL" "$@"
    return
  fi

  "$CVK_REAL_KUBECTL" "$@"
}
export -f kubectl

exec /bin/bash -c "$cvk_command"
