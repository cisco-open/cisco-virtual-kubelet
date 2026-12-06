// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

// Disposable pilot launcher. No device management or bootstrap transport.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func bootstrapPath(args []string) (string, bool) {
	if len(args) != 2 || args[0] != "--bootstrap-file" {
		return "", false
	}
	path := args[1]
	return path, filepath.IsAbs(path) && filepath.Clean(path) == path && path != "/" &&
		len(path) <= 200 && !strings.ContainsAny(path, "\x00\r\n")
}

func bootstrapStatus(path string) string {
	info, err := os.Lstat(path)
	if err != nil {
		return "stat_failed"
	}
	if !info.Mode().IsRegular() {
		return "not_regular"
	}
	if info.Mode().Perm() != 0o600 {
		return "mode_not_0600"
	}
	if info.Size() < 1 || info.Size() > 4096 {
		return "size_outside_bounds"
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != uint32(os.Getuid()) {
		return "owner_mismatch"
	}
	return "valid"
}

func privateBootstrap(path string) bool {
	return bootstrapStatus(path) == "valid"
}

func report(status string, proof guardProof) {
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"status": status, "startup_guard": proof})
}

func main() {
	// This must precede bootstrap inspection and exec. All existing Go threads
	// are restricted, and Linux preserves NNP across the replacement executable.
	proof := startupGuard()
	if !proof.NoNewPrivileges || !proof.AllGoThreads {
		report("guard_failed", proof)
		os.Exit(1)
	}
	path, valid := bootstrapPath(os.Args[1:])
	if !valid {
		report("invalid_private_bootstrap", proof)
		os.Exit(1)
	}
	if status := bootstrapStatus(path); status != "valid" {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"status": "invalid_private_bootstrap", "bootstrap_category": status, "startup_guard": proof})
		os.Exit(1)
	}
	report("guard_verified_exec_pending", proof)
	// SPIRE diagnostics can contain the token-derived primary agent ID. This
	// pilot never captures them. The separate SDK probe emits sanitized results.
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		os.Exit(1)
	}
	defer null.Close()
	if syscall.Dup2(int(null.Fd()), 1) != nil || syscall.Dup2(int(null.Fd()), 2) != nil {
		os.Exit(1)
	}
	args := []string{"/spire-agent", "run", "-config", "/config/agent.conf", "-joinTokenFile", path}
	if syscall.Exec(args[0], args, []string{"GOMEMLIMIT=64MiB", "GOMAXPROCS=1"}) != nil {
		os.Exit(1)
	}
}
