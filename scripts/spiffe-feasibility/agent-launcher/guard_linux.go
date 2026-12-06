// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package main

import "syscall"

func startupGuard() guardProof {
	return checkNoNewPrivileges(func(operation, argument uintptr) (uintptr, error) {
		// no_new_privs is a Linux thread flag. Synchronize existing Go threads;
		// threads subsequently created by them inherit the restriction. This
		// standard-library operation fails ENOTSUP in cgo-linked executables.
		value, _, err := syscall.AllThreadsSyscall6(syscall.SYS_PRCTL, operation, argument, 0, 0, 0, 0)
		if err != 0 {
			return value, err
		}
		return value, nil
	})
}
