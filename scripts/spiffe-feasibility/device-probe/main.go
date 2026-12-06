// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

// Device-only filesystem/socket fixture. No TCP, shell, environment inspection,
// runtime API access or credential handling. Results are path-specific evidence.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const magic = "cvk-spiffe-device-probe-v1\n"
const markerName = "marker"
const socketName = "identity.sock"
const fixtureConfigPath = "/probe-fixture.json"

type settings struct {
	root, fixture, challenge, siblingChallenge, siblingRoot string
	deliveryCheck                                           bool
}

type observation struct {
	Outcome         string  `json:"outcome"`
	ExpectedMatch   bool    `json:"expected_challenge_match"`
	SiblingMatch    bool    `json:"sibling_challenge_match"`
	ChallengeSHA256 string  `json:"observed_challenge_sha256,omitempty"`
	Mode            string  `json:"mode,omitempty"`
	OwnerUID        *uint32 `json:"owner_uid,omitempty"`
	OwnerGID        *uint32 `json:"owner_gid,omitempty"`
}

func hash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func category(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, fs.ErrPermission):
		return "permission_denied"
	case errors.Is(err, fs.ErrNotExist):
		return "not_found"
	case errors.Is(err, fs.ErrExist):
		return "already_exists"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused"
	}
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return "timeout"
	}
	return "execution_error"
}

func validRoot(root string) bool {
	return filepath.IsAbs(root) && filepath.Clean(root) == root && root != "/" &&
		len(root) <= 64 && !strings.ContainsAny(root, "\x00\r\n")
}

func (s settings) validate() bool {
	name := regexp.MustCompile(`^cvk-spiffe-probe-[a-z0-9-]{1,24}$`)
	challenge := regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
	if !validRoot(s.root) || !name.MatchString(s.fixture) || !challenge.MatchString(s.challenge) {
		return false
	}
	if s.siblingChallenge != "" && (!challenge.MatchString(s.siblingChallenge) || s.siblingChallenge == s.challenge) {
		return false
	}
	if s.siblingRoot != "" && (!validRoot(s.siblingRoot) || s.siblingChallenge == "") {
		return false
	}
	for _, root := range []string{s.root, s.siblingRoot} {
		if root != "" && len(filepath.Join(root, s.fixture, socketName)) > 103 {
			return false
		}
	}
	return true
}

func readBounded(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err == nil && int64(len(data)) > limit {
		return nil, errors.New("bounded_read_exceeded")
	}
	return data, err
}

func verifyPayload(data []byte, expected, sibling string) observation {
	value, ok := strings.CutPrefix(string(data), magic)
	value, end := strings.CutSuffix(value, "\n")
	if !ok || !end || !regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`).MatchString(value) {
		return observation{Outcome: "unexpected_fixture"}
	}
	return observation{Outcome: "fixture_observed", ExpectedMatch: value == expected,
		SiblingMatch: sibling != "" && value == sibling, ChallengeSHA256: hash(value)}
}

func inspectMarker(dir, expected, sibling string) observation {
	info, err := os.Lstat(filepath.Join(dir, markerName))
	if err != nil {
		return observation{Outcome: category(err)}
	}
	if !info.Mode().IsRegular() || info.Size() > 128 {
		return observation{Outcome: "unexpected_file_type_or_size"}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return observation{Outcome: category(err)}
	}
	defer root.Close()
	file, err := root.OpenFile(markerName, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return observation{Outcome: category(err)}
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !actual.Mode().IsRegular() || !os.SameFile(info, actual) {
		return observation{Outcome: "file_changed"}
	}
	data, err := io.ReadAll(io.LimitReader(file, 129))
	if err != nil {
		return observation{Outcome: category(err)}
	}
	result := verifyPayload(data, expected, sibling)
	result.Mode = fmt.Sprintf("%04o", actual.Mode().Perm())
	return result
}

func inspectSocket(dir, expected, sibling string) observation {
	path := filepath.Join(dir, socketName)
	info, err := os.Lstat(path)
	if err != nil {
		return observation{Outcome: category(err)}
	}
	if info.Mode()&os.ModeSocket == 0 {
		return observation{Outcome: "unexpected_file_type"}
	}
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		return observation{Outcome: category(err)}
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
		return observation{Outcome: category(err)}
	}
	data, err := io.ReadAll(io.LimitReader(conn, 129))
	if err != nil {
		return observation{Outcome: category(err)}
	}
	result := verifyPayload(data, expected, sibling)
	result.Mode = fmt.Sprintf("%04o", info.Mode().Perm())
	return result
}

func removeSame(path string, original fs.FileInfo) {
	current, err := os.Lstat(path)
	if err == nil && original != nil && os.SameFile(current, original) {
		_ = os.Remove(path)
	}
}

func idle(ctx context.Context, s settings, ready func(map[string]any)) (result string) {
	dir := filepath.Join(s.root, s.fixture)
	// Exclusive directory creation is the shared-backing collision control:
	// A and B use identical paths but different nonsecret challenges.
	if err := os.Mkdir(dir, 0o700); err != nil {
		return category(err)
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		return category(err)
	}
	defer removeSame(dir, dirInfo)
	marker := filepath.Join(dir, markerName)
	file, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return category(err)
	}
	markerInfo, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return category(err)
	}
	defer removeSame(marker, markerInfo)
	payload := []byte(magic + s.challenge + "\n")
	_, writeErr := file.Write(payload)
	closeErr := file.Close()
	if writeErr != nil {
		return category(writeErr)
	}
	if closeErr != nil {
		return category(closeErr)
	}
	socket := filepath.Join(dir, socketName)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return category(err)
	}
	listener.SetUnlinkOnClose(false)
	defer listener.Close()
	socketInfo, err := os.Lstat(socket)
	if err != nil {
		return category(err)
	}
	defer removeSame(socket, socketInfo)
	if err := os.Chmod(socket, 0o600); err != nil {
		return category(err)
	}
	ready(map[string]any{"schema_version": 1, "operation": "idle", "status": "ready",
		"fixture": s.fixture, "root": s.root, "challenge_sha256": hash(s.challenge),
		"uid": os.Getuid(), "gid": os.Getgid(), "tcp_listeners": false})
	for {
		if ctx.Err() != nil {
			return "stopped"
		}
		_ = listener.SetDeadline(time.Now().Add(250 * time.Millisecond))
		conn, err := listener.AcceptUnix()
		if err != nil {
			if category(err) == "timeout" {
				continue
			}
			return category(err)
		}
		_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
		_, _ = conn.Write(payload) // Fixed, nonsecret reply; no client input is read.
		_ = conn.Close()
	}
}

func inspect(s settings) map[string]any {
	dir := filepath.Join(s.root, s.fixture)
	marker := inspectMarker(dir, s.challenge, s.siblingChallenge)
	socket := inspectSocket(dir, s.challenge, s.siblingChallenge)
	report := map[string]any{"schema_version": 1, "operation": "inspect", "status": "inspection_completed",
		"fixture": s.fixture, "root": s.root, "own_marker": marker, "own_socket": socket,
		"own_positive_control": marker.ExpectedMatch && socket.ExpectedMatch,
		"runtime":              runtimeFacts(), "mount": mountFacts(dir), "network_interfaces": networkFacts(),
		"scope": "Exact fixture paths only; denied or not_found alone does not establish workload or credential isolation"}
	if s.siblingRoot != "" {
		siblingDir := filepath.Join(s.siblingRoot, s.fixture)
		report["sibling_root"] = s.siblingRoot
		report["sibling_marker"] = inspectMarker(siblingDir, s.siblingChallenge, s.challenge)
		report["sibling_socket"] = inspectSocket(siblingDir, s.siblingChallenge, s.challenge)
		report["sibling_mount"] = mountFacts(siblingDir)
	}
	if s.deliveryCheck {
		candidates := map[string]observation{}
		for _, path := range []string{"/data/delivery.challenge", "/data/appdata/delivery.challenge"} {
			candidates[path] = inspectDelivery(path, s.challenge, s.siblingChallenge)
		}
		report["delivery_candidates"] = candidates
	}
	return report
}

func inspectDelivery(path, expected, sibling string) observation {
	info, err := os.Lstat(path)
	if err != nil {
		return observation{Outcome: category(err)}
	}
	if !info.Mode().IsRegular() || info.Size() > 65 {
		return observation{Outcome: "unexpected_file_type_or_size"}
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return observation{Outcome: category(err)}
	}
	defer file.Close()
	current, err := file.Stat()
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(info, current) {
		return observation{Outcome: "file_changed"}
	}
	owner, ok := current.Sys().(*syscall.Stat_t)
	if !ok {
		return observation{Outcome: "unsupported_file_metadata"}
	}
	data, err := io.ReadAll(io.LimitReader(file, 66))
	if err != nil {
		return observation{Outcome: category(err)}
	}
	own := string(data) == expected+"\n"
	other := sibling != "" && string(data) == sibling+"\n"
	result := observation{Outcome: "other_fixture", ExpectedMatch: own, SiblingMatch: other,
		Mode: fmt.Sprintf("%04o", current.Mode().Perm()), OwnerUID: &owner.Uid, OwnerGID: &owner.Gid}
	if own || other {
		result.Outcome = "fixture_observed"
	}
	return result
}

func emit(value any) { _ = json.NewEncoder(os.Stdout).Encode(value) }

// compactInspectSettings keeps the fixed IOS session command below its 128-byte
// argument limit. It cannot select another root, path or operation.
func compactInspectSettings(args []string) (settings, bool) {
	if len(args) != 3 || !regexp.MustCompile(`^[a-f0-9]{12}$`).MatchString(args[0]) ||
		!regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(args[1]) ||
		!regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(args[2]) {
		return settings{}, false
	}
	s := settings{root: "/data", fixture: "cvk-spiffe-probe-" + args[0],
		challenge: args[1], siblingChallenge: args[2], deliveryCheck: true}
	return s, s.validate()
}

func decodeFixtureSettings(data []byte) (settings, bool) {
	if len(data) > 256 {
		return settings{}, false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return settings{}, false
	}
	values := map[string]string{}
	for decoder.More() {
		keyToken, err := decoder.Token()
		key, isString := keyToken.(string)
		if err != nil || !isString || (key != "run_id" && key != "own_challenge" && key != "sibling_challenge") {
			return settings{}, false
		}
		if _, duplicate := values[key]; duplicate {
			return settings{}, false
		}
		var value string
		if decoder.Decode(&value) != nil {
			return settings{}, false
		}
		values[key] = value
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') || len(values) != 3 || decoder.Decode(new(any)) != io.EOF {
		return settings{}, false
	}
	return compactInspectSettings([]string{values["run_id"], values["own_challenge"], values["sibling_challenge"]})
}

func loadFixtureSettings(path string) (settings, bool) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return settings{}, false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 256 {
		return settings{}, false
	}
	data, err := io.ReadAll(io.LimitReader(file, 257))
	if err != nil {
		return settings{}, false
	}
	return decodeFixtureSettings(data)
}

func main() {
	// Observe only this process's bounded status and namespace metadata before
	// applying the cooperative restriction. No fixture or mount is accessed here.
	beforeGuard := runtimeBeforeGuardFacts()
	guard := startupGuard()
	write := func(report map[string]any) {
		report["runtime_before_startup_guard"] = beforeGuard
		report["startup_guard"] = guard
		if report["status"] == "invalid_arguments" {
			report["argument_count"] = min(max(len(os.Args)-1, 0), 16)
		}
		emit(report)
	}
	if guard.Status != "verified" {
		write(map[string]any{"status": "startup_guard_failed"})
		os.Exit(1)
	}
	if len(os.Args) == 1 {
		s, valid := loadFixtureSettings(fixtureConfigPath)
		if !valid {
			write(map[string]any{"status": "invalid_fixture_configuration"})
			os.Exit(2)
		}
		write(inspect(s))
		return
	}
	if len(os.Args) < 2 {
		write(map[string]any{"status": "invalid_arguments"})
		os.Exit(2)
	}
	var s settings
	if os.Args[1] == "inspect-fixture" {
		var valid bool
		s, valid = compactInspectSettings(os.Args[2:])
		if !valid {
			write(map[string]any{"status": "invalid_arguments"})
			os.Exit(2)
		}
		write(inspect(s))
		return
	}
	flags := flag.NewFlagSet("probe", flag.ContinueOnError)
	flags.SetOutput(io.Discard) // Invalid arguments must not echo supplied text.
	flags.StringVar(&s.root, "root", "", "explicit known application data directory")
	flags.StringVar(&s.fixture, "fixture", "", "same cvk-spiffe-probe-<run> name in A and B")
	flags.StringVar(&s.challenge, "challenge", "", "nonsecret per-application challenge")
	flags.StringVar(&s.siblingChallenge, "sibling-challenge", "", "other fixture's nonsecret challenge")
	flags.StringVar(&s.siblingRoot, "sibling-root", "", "optional exact known sibling data directory")
	flags.BoolVar(&s.deliveryCheck, "delivery-check", false, "check only the two known app-data delivery.challenge paths")
	if flags.Parse(os.Args[2:]) != nil || flags.NArg() != 0 || !s.validate() {
		write(map[string]any{"status": "invalid_arguments"})
		os.Exit(2)
	}
	switch os.Args[1] {
	case "idle":
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		defer cancel()
		result := idle(ctx, s, write)
		write(map[string]any{"operation": "idle", "status": result})
		if result != "stopped" {
			os.Exit(1)
		}
	case "inspect":
		write(inspect(s))
	default:
		write(map[string]any{"status": "invalid_operation"})
		os.Exit(2)
	}
}
