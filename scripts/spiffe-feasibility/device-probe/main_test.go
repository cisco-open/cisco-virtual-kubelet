// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func testRoot(t *testing.T) string {
	t.Helper()
	// Short explicit path keeps Unix socket names below Linux and macOS limits.
	root, err := os.MkdirTemp("/tmp", "cvkpd-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	return root
}

func startFixture(t *testing.T, s settings) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan map[string]any, 1)
	done := make(chan string, 1)
	go func() { done <- idle(ctx, s, func(report map[string]any) { ready <- report }) }()
	select {
	case report := <-ready:
		if report["status"] != "ready" {
			t.Fatalf("unexpected startup: %v", report)
		}
	case result := <-done:
		cancel()
		t.Fatalf("fixture stopped before ready: %s", result)
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("fixture did not become ready")
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case result := <-done:
			if result != "stopped" {
				t.Errorf("fixture stop: %s", result)
			}
		case <-time.After(3 * time.Second):
			t.Error("fixture did not stop")
		}
	}
	t.Cleanup(stop)
	return stop
}

func TestIdenticalPathsDistinctRootsAndSharedCollision(t *testing.T) {
	a := settings{root: testRoot(t), fixture: "cvk-spiffe-probe-test", challenge: "own-a", siblingChallenge: "own-b"}
	b := settings{root: testRoot(t), fixture: a.fixture, challenge: "own-b", siblingChallenge: "own-a"}
	stopA := startFixture(t, a)
	startFixture(t, b)
	for _, s := range []settings{a, b} {
		report := inspect(s)
		if report["own_positive_control"] != true {
			t.Fatalf("own control failed: %+v", report)
		}
		for _, key := range []string{"own_marker", "own_socket"} {
			value := report[key].(observation)
			if value.SiblingMatch || value.Mode != "0600" {
				t.Errorf("%s: %+v", key, value)
			}
		}
	}
	// An explicitly supplied reachable sibling path is reported as accessible,
	// never converted into an isolation success.
	a.siblingRoot = b.root
	report := inspect(a)
	if !report["sibling_marker"].(observation).ExpectedMatch || !report["sibling_socket"].(observation).ExpectedMatch {
		t.Fatal("reachable sibling fixture was not identified")
	}
	// Same root and fixture name must fail, preserving A's marker and socket.
	b.root = a.root
	if result := idle(context.Background(), b, func(map[string]any) { t.Error("colliding fixture started") }); result != "already_exists" {
		t.Fatalf("collision result: %s", result)
	}
	if inspect(a)["own_positive_control"] != true {
		t.Fatal("collision changed existing fixture")
	}
	stopA()
	if _, err := os.Lstat(filepath.Join(a.root, a.fixture)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("owned fixture cleanup: %v", err)
	}
}

func TestMissingForeignAndDeniedAreDifferent(t *testing.T) {
	root := testRoot(t)
	if got := inspectMarker(root, "a", "b"); got.Outcome != "not_found" {
		t.Fatal(got)
	}
	if got := category(&os.PathError{Op: "open", Path: "not-retained", Err: syscall.EACCES}); got != "permission_denied" {
		t.Fatal(got)
	}
	if got := category(errors.New("SECRET_SENTINEL")); got != "execution_error" {
		t.Fatal(got)
	}
	if err := os.WriteFile(filepath.Join(root, markerName), []byte("SECRET_SENTINEL"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := inspectMarker(root, "a", "b")
	encoded, _ := json.Marshal(got)
	if got.Outcome != "unexpected_fixture" || strings.Contains(string(encoded), "SECRET_SENTINEL") {
		t.Fatalf("unexpected/redaction result: %s", encoded)
	}
	if err := os.Symlink(filepath.Join(root, markerName), filepath.Join(root, socketName)); err != nil {
		t.Fatal(err)
	}
	if got := inspectSocket(root, "a", "b"); got.Outcome != "unexpected_file_type" {
		t.Fatal(got)
	}
}

func TestKnownCopyMarkerOnly(t *testing.T) {
	path := filepath.Join(testRoot(t), "delivery.challenge")
	for _, tc := range []struct {
		data       string
		own, other bool
	}{{"a\n", true, false}, {"b\n", false, true}, {"SECRET_SENTINEL", false, false}} {
		if err := os.WriteFile(path, []byte(tc.data), 0o600); err != nil {
			t.Fatal(err)
		}
		got := inspectDelivery(path, "a", "b")
		encoded, _ := json.Marshal(got)
		if got.ExpectedMatch != tc.own || got.SiblingMatch != tc.other || strings.Contains(string(encoded), "SECRET_SENTINEL") {
			t.Fatalf("delivery result: %s", encoded)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		owner := info.Sys().(*syscall.Stat_t)
		if got.OwnerUID == nil || *got.OwnerUID != owner.Uid ||
			got.OwnerGID == nil || *got.OwnerGID != owner.Gid || got.Mode != "0600" {
			t.Fatalf("delivery file ownership not observed: %s", encoded)
		}
	}
}

func TestObservedRootOwnershipIsNotOmitted(t *testing.T) {
	zero := uint32(0)
	encoded, err := json.Marshal(observation{OwnerUID: &zero, OwnerGID: &zero})
	if err != nil || !strings.Contains(string(encoded), `"owner_uid":0`) || !strings.Contains(string(encoded), `"owner_gid":0`) {
		t.Fatal("root ownership was omitted or changed")
	}
	encoded, err = json.Marshal(observation{Outcome: "not_found"})
	if err != nil || strings.Contains(string(encoded), "owner_uid") || strings.Contains(string(encoded), "owner_gid") {
		t.Fatal("unobserved ownership was fabricated")
	}
}

func TestArgumentFreeFixtureConfigurationIsStrictAndBounded(t *testing.T) {
	values := map[string]string{"run_id": "012345abcdef", "own_challenge": strings.Repeat("a", 32), "sibling_challenge": strings.Repeat("b", 32)}
	data, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	s, ok := decodeFixtureSettings(data)
	if !ok || s.root != "/data" || s.fixture != "cvk-spiffe-probe-012345abcdef" ||
		s.challenge != values["own_challenge"] || s.siblingChallenge != values["sibling_challenge"] || !s.deliveryCheck || s.siblingRoot != "" {
		t.Fatal("argument-free fixture did not expand to the fixed inspection")
	}
	valid := string(data)
	for _, bad := range []string{"", "null", "[]", "{}", valid + "{}", valid + "garbage", strings.Repeat(" ", 257),
		strings.Replace(valid, `"run_id":"012345abcdef"`, `"run_id":"012345abcdef","run_id":"012345abcdef"`, 1),
		strings.Replace(valid, `"run_id":"012345abcdef"`, `"root":"/etc"`, 1),
		strings.Replace(valid, `"run_id":"012345abcdef"`, `"run_id":"../../secret"`, 1),
		strings.Replace(valid, `"run_id":"012345abcdef"`, `"run_id":123`, 1),
		strings.Replace(valid, values["sibling_challenge"], values["own_challenge"], 1)} {
		if _, ok := decodeFixtureSettings([]byte(bad)); ok {
			t.Fatal("invalid, duplicate, trailing or unbounded fixture configuration accepted")
		}
	}
	path := filepath.Join(testRoot(t), "probe-fixture.json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadFixtureSettings(path); !ok {
		t.Fatal("regular bounded public fixture file rejected")
	}
	link := path + ".link"
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{link, filepath.Dir(path), path + ".missing"} {
		if _, ok := loadFixtureSettings(bad); ok {
			t.Fatal("nonregular, symlink or missing fixture file accepted")
		}
	}
	if err := os.WriteFile(path, []byte(valid+strings.Repeat(" ", 257)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadFixtureSettings(path); ok {
		t.Fatal("oversized fixture file accepted")
	}
}

func TestMountFactsDoNotExposeBackingSource(t *testing.T) {
	data := "10 1 0:1 / / rw,relatime - overlay SECRET_SOURCE rw\n11 10 8:1 /SECRET_ROOT /data rw,nosuid,nodev shared:1 - ext4 /dev/SECRET_SOURCE rw\n12 10 8:2 / /database rw - ext4 /dev/irrelevant rw\n"
	got := parseMountFacts(data, "/data/cvk-spiffe-probe-test/marker")
	encoded, _ := json.Marshal(got)
	if got["mount_id"] != uint64(11) || got["filesystem"] != "ext4" || strings.Contains(string(encoded), "SECRET") {
		t.Fatalf("mount selection/redaction: %s", encoded)
	}
}

func TestValidationIsExplicitAndBounded(t *testing.T) {
	base := settings{root: "/data", fixture: "cvk-spiffe-probe-test", challenge: "a", siblingChallenge: "b"}
	if !base.validate() {
		t.Fatal("valid explicit fixture rejected")
	}
	for _, bad := range []settings{{fixture: base.fixture, challenge: "a"}, {root: "/", fixture: base.fixture, challenge: "a"}, {root: "/data/../etc", fixture: base.fixture, challenge: "a"}, {root: "/data", fixture: "../other", challenge: "a"}, {root: "/data", fixture: base.fixture, challenge: "a\nsecret"}, {root: "/data", fixture: base.fixture, challenge: "a", siblingChallenge: "a"}} {
		if bad.validate() {
			t.Fatal("unsafe/ambiguous path or challenge accepted")
		}
	}
}

func TestCompactInspectSettingsAreFixedAndBounded(t *testing.T) {
	valid := []string{"012345abcdef", strings.Repeat("a", 32), strings.Repeat("b", 32)}
	s, ok := compactInspectSettings(valid)
	if !ok || s.root != "/data" || s.fixture != "cvk-spiffe-probe-012345abcdef" ||
		s.challenge != valid[1] || s.siblingChallenge != valid[2] || s.siblingRoot != "" || !s.deliveryCheck {
		t.Fatalf("incorrect compact expansion: %+v, %v", s, ok)
	}
	if len("/probe inspect-fixture "+strings.Join(valid, " ")) > 128 {
		t.Fatal("compact command exceeds IOS session argument limit")
	}
	for _, args := range [][]string{nil, valid[:1], valid[:2], append(append([]string{}, valid...), "extra"),
		{"../data/path", valid[1], valid[2]}, {"012345abcde", valid[1], valid[2]},
		{"012345abcdef0", valid[1], valid[2]}, {"012345ABCDEF", valid[1], valid[2]},
		{valid[0], "../../secret", valid[2]}, {valid[0], valid[1] + "\n", valid[2]},
		{valid[0], valid[1], valid[1]}, {valid[0], valid[1], strings.Repeat("b", 33)},
		{valid[0], valid[1], "--delivery-check"}} {
		if _, ok := compactInspectSettings(args); ok {
			t.Fatal("unsafe, malformed or ambiguous compact arguments accepted")
		}
	}
}
