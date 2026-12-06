// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"testing"
)

func TestPrivilegeGuardFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name           string
		set, get       uintptr
		setErr, getErr error
		want           string
	}{
		{"verified", 0, 1, nil, nil, "verified"},
		{"unsupported", 0, 0, errors.New("unsupported"), nil, "set_failed"},
		{"bad-set-result", 1, 1, nil, nil, "set_failed"},
		{"get-error", 0, 0, nil, errors.New("denied"), "verification_failed"},
		{"not-restricted", 0, 0, nil, nil, "verification_mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			proof := checkNoNewPrivileges(func(op, arg uintptr) (uintptr, error) {
				calls++
				if calls == 1 {
					if op != prSetNoNewPrivs || arg != 1 {
						t.Fatal("incorrect SET operation")
					}
					return tc.set, tc.setErr
				}
				if op != prGetNoNewPrivs || arg != 0 {
					t.Fatal("incorrect GET operation")
				}
				return tc.get, tc.getErr
			})
			if proof.Status != tc.want || proof.NoNewPrivileges != (tc.want == "verified") || proof.AllGoThreads != (tc.want == "verified") {
				t.Fatalf("incorrect guard result: %+v", proof)
			}
			if tc.want == "set_failed" && calls != 1 {
				t.Fatal("continued after failed SET")
			}
		})
	}
}
