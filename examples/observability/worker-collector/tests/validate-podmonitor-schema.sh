#!/usr/bin/env bash
# Copyright 2026 Cisco Systems Inc.
# SPDX-License-Identifier: Apache-2.0
# Read-only validation; requires Go, Helm and HTTPS access to official v0.79.0
# Prometheus Operator CRDs. It never uses kubectl or changes a cluster.
set -euo pipefail

cvk_schema_script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
cvk_schema_repo_root="$(cd -- "$cvk_schema_script_dir/../../../.." && pwd)"
command -v go >/dev/null
command -v helm >/dev/null
cd "$cvk_schema_repo_root"
go run "$cvk_schema_script_dir/validate_podmonitor_schema.go" "$cvk_schema_repo_root"
