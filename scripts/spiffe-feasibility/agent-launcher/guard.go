// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package main

const prSetNoNewPrivs = 38
const prGetNoNewPrivs = 39

type guardProof struct {
	Status          string `json:"status"`
	Mechanism       string `json:"mechanism"`
	Scope           string `json:"scope"`
	NoNewPrivileges bool   `json:"no_new_privileges"`
	AllGoThreads    bool   `json:"all_go_threads"`
}

// checkNoNewPrivileges is also exercised with failed syscall results. The real
// Linux adapter MUST use AllThreadsSyscall6; a single Go thread is insufficient.
func checkNoNewPrivileges(prctl func(uintptr, uintptr) (uintptr, error)) guardProof {
	proof := guardProof{Mechanism: "PR_SET_NO_NEW_PRIVS then PR_GET_NO_NEW_PRIVS through AllThreadsSyscall6", Scope: "launcher, replacement SPIRE agent and descendants; not container-wide runtime policy"}
	value, err := prctl(prSetNoNewPrivs, 1)
	if err != nil || value != 0 {
		proof.Status = "set_failed"
		return proof
	}
	value, err = prctl(prGetNoNewPrivs, 0)
	if err != nil {
		proof.Status = "verification_failed"
		return proof
	}
	if value != 1 {
		proof.Status = "verification_mismatch"
		return proof
	}
	proof.Status = "verified"
	proof.NoNewPrivileges = true
	proof.AllGoThreads = true
	return proof
}
