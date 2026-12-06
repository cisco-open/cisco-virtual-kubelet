// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBootstrapPathRequiresExplicitCleanAbsoluteFile(t *testing.T) {
	for _, args := range [][]string{nil, {"--bootstrap-file"}, {"--bootstrap-file", "/"},
		{"--bootstrap-file", "token"}, {"--bootstrap-file", "/data/../token"},
		{"--bootstrap-file", "/data/token\n"}, {"--bootstrap-file", "/data/token", "extra"}} {
		if _, ok := bootstrapPath(args); ok {
			t.Fatalf("accepted invalid path arguments: %q", args)
		}
	}
	if got, ok := bootstrapPath([]string{"--bootstrap-file", "/data/appdata/join.token"}); !ok || got != "/data/appdata/join.token" {
		t.Fatal("explicit qualified path rejected")
	}
}

func TestPrivateBootstrapDoesNotRepairUnsafeFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "join.token")
	if privateBootstrap(path) {
		t.Fatal("accepted missing file")
	}
	if err := os.WriteFile(path, []byte("nonsecret-test-token"), 0o644); err != nil {
		t.Fatal(err)
	}
	if privateBootstrap(path) {
		t.Fatal("accepted group/world-readable bootstrap")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if !privateBootstrap(path) {
		t.Fatal("rejected own regular 0600 bootstrap")
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if privateBootstrap(link) {
		t.Fatal("accepted symlink bootstrap")
	}
	if privateBootstrap(dir) {
		t.Fatal("accepted directory")
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if privateBootstrap(path) {
		t.Fatal("accepted empty bootstrap")
	}
	if err := os.WriteFile(path, make([]byte, 4097), 0o600); err != nil {
		t.Fatal(err)
	}
	if privateBootstrap(path) {
		t.Fatal("accepted oversized bootstrap")
	}
}
