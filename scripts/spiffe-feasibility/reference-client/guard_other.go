// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build !linux

package main

func startupGuard() guardProof {
	return guardProof{Status: "unsupported_platform", Mechanism: "Linux PR_SET_NO_NEW_PRIVS required", Scope: "non-Linux helper tests do not qualify device execution"}
}
