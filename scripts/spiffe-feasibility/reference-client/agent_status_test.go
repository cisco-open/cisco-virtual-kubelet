// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentStatusRetainsCriticalCapabilitiesAndUnknowns(t *testing.T) {
	x := parseAgentStatus([]byte("Name:\tsecret-process-label\nUid:\t0\t0\t0\t0\nNoNewPrivs:\t1\nCapEff:\t0000000000281000\nCapBnd:\t0000000000000001\nCapPrm:\tnot-hex\n"))
	if x["no_new_privileges"] != true || x["uid"] != uint64(0) {
		t.Fatalf("missing observed facts: %v", x)
	}
	caps := x["capabilities"].(map[string]map[string]bool)
	for _, name := range []string{"net_admin", "sys_ptrace", "sys_admin"} {
		if !caps["CapEff"][name] || caps["CapBnd"][name] {
			t.Fatalf("wrong selected capability %s: %v", name, caps)
		}
	}
	if _, exists := caps["CapPrm"]; exists {
		t.Fatal("malformed field converted to absent capabilities")
	}
	empty := parseAgentStatus([]byte("NoNewPrivs:\tunknown\nUid:\tinvalid\n"))
	if empty["no_new_privileges"] != nil {
		t.Fatal("unknown NNP converted to false")
	}
	if _, exists := empty["uid"]; exists {
		t.Fatal("unknown UID converted to zero")
	}
	encoded, _ := json.Marshal(x)
	if strings.Contains(string(encoded), "secret-process-label") {
		t.Fatal("unapproved process status leaked")
	}
}

func TestAgentExecutableObservationSeparatesEmulation(t *testing.T) {
	native, emulator := agentExecutableFacts("/spire-agent")
	if !native || emulator {
		t.Fatal("native agent misclassified")
	}
	native, emulator = agentExecutableFacts("/run/rosetta/rosetta")
	if native || !emulator {
		t.Fatal("emulator misclassified as native executable")
	}
	if !agentCommandContainsExecutable([]byte("rosetta\x00/spire-agent\x00run\x00")) || agentCommandContainsExecutable([]byte("/other/spire-agent\x00")) {
		t.Fatal("agent command match must use exact argument")
	}
}

func TestProcessReadsAreBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status")
	if err := os.WriteFile(path, []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, status := boundedProcessFile(path, 4); status != "truncated" || data != nil {
		t.Fatal("oversized metadata returned")
	}
	if data, status := boundedProcessFile(path, 5); status != "ok" || string(data) != "12345" {
		t.Fatal("bounded data unavailable")
	}
}
