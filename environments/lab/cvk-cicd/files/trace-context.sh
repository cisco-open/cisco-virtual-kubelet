#!/bin/sh

# Shared W3C trace-context validation for CVK lifecycle workflows. This file is
# sourced by steps that create Kubernetes resources on ubuntu12. The companion
# ssh wrapper performs the same checks for every other SSH boundary.

cvk_trace_fail() {
  printf '%s\n' "lifecycle trace context rejected: $*" >&2
  return 1
}

cvk_traceparent_valid() {
  value=${1:-}
  case "$value" in
    00-[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]-[0-9a-f][0-9a-f]) ;;
    *) return 1 ;;
  esac
  trace_id=$(printf '%s' "$value" | cut -d- -f2)
  span_id=$(printf '%s' "$value" | cut -d- -f3)
  flags=$(printf '%s' "$value" | cut -d- -f4)
  case "$flags" in
    00|01|02|03) ;;
    *) return 1 ;;
  esac
  [ "$trace_id" != 00000000000000000000000000000000 ] && \
    [ "$span_id" != 0000000000000000 ]
}

cvk_tracestate_valid() {
  value=${1:-}
  [ ${#value} -le 512 ] || return 1
  [ -z "$value" ] && return 0
  case "$value" in
    *[!A-Za-z0-9_*/@.=,:+-]*) return 1 ;;
  esac
}

cvk_lifecycle_id_valid() {
  value=${1:-}
  [ -n "$value" ] && [ ${#value} -le 128 ] || return 1
  case "$value" in
    *[!A-Za-z0-9._:/@+-]*) return 1 ;;
  esac
}

cvk_trace_init() {
  window_seconds=${1:-${CVK_TRACE_WINDOW_SECONDS:-}}
  case "$window_seconds" in
    ''|*[!0-9]*) cvk_trace_fail "trace window must be an integer number of seconds" ;;
  esac
  [ "$window_seconds" -ge 60 ] && [ "$window_seconds" -le 900 ] || \
    cvk_trace_fail "trace window must be between 60 and 900 seconds"

  cvk_traceparent_valid "${TRACEPARENT:-}" || \
    cvk_trace_fail "Argo TRACEPARENT is missing or malformed"
  cvk_tracestate_valid "${TRACESTATE:-}" || \
    cvk_trace_fail "Argo TRACESTATE is malformed"

  if [ -n "${CVK_UPSTREAM_TRACEPARENT:-}" ]; then
    cvk_traceparent_valid "$CVK_UPSTREAM_TRACEPARENT" || \
      cvk_trace_fail "upstream_traceparent is malformed"
  fi

  CVK_LIFECYCLE_ID=${CVK_LIFECYCLE_ID:-${ARGO_WORKFLOW_NAME:-}}
  cvk_lifecycle_id_valid "$CVK_LIFECYCLE_ID" || \
    cvk_trace_fail "lifecycle_id is missing or malformed"

  now_epoch=$(date +%s)
  window_epoch=$((now_epoch + window_seconds))
  CVK_TRACE_WINDOW_END=$(
    date -u -d "@$window_epoch" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null ||
      date -u -r "$window_epoch" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null
  ) || cvk_trace_fail "could not calculate trace window end"

  export TRACEPARENT TRACESTATE CVK_UPSTREAM_TRACEPARENT
  export CVK_LIFECYCLE_ID CVK_TRACE_WINDOW_END
}
