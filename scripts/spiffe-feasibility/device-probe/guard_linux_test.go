// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build linux && !cgo

package main

import (
	"runtime"
	"syscall"
	"testing"
)

func TestActualLinuxPrivilegeGuardAcrossThreads(t *testing.T) {
	// Hold several existing OS threads while the all-thread guard is applied.
	ready := make(chan struct{}, 4)
	inspect := make(chan struct{})
	results := make(chan bool, 8)
	for range 4 {
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			ready <- struct{}{}
			<-inspect
			value, _, err := syscall.RawSyscall6(syscall.SYS_PRCTL, prGetNoNewPrivs, 0, 0, 0, 0, 0)
			results <- err == 0 && value == 1
		}()
	}
	for range 4 {
		<-ready
	}
	proof := startupGuard()
	close(inspect)
	if proof.Status != "verified" {
		t.Fatalf("Linux startup guard: %+v", proof)
	}
	for range 4 {
		if !<-results {
			t.Fatal("an existing thread lacks no_new_privs")
		}
	}
	for range 4 {
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			value, _, err := syscall.RawSyscall6(syscall.SYS_PRCTL, prGetNoNewPrivs, 0, 0, 0, 0, 0)
			results <- err == 0 && value == 1
		}()
	}
	for range 4 {
		if !<-results {
			t.Fatal("a subsequently scheduled thread lacks no_new_privs")
		}
	}
}
