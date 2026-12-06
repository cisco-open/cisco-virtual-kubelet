// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0
// Disposable reference probe: never serializes a private key, certificate or token.
package main

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"flag"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spiffe/go-spiffe/v2/workloadapi"
	"google.golang.org/grpc/status"
)

type identity struct {
	ID                    string    `json:"spiffe_id"`
	CertificateSHA256     string    `json:"certificate_sha256"`
	PublicKeySHA256       string    `json:"public_key_sha256"`
	NotAfter              time.Time `json:"not_after"`
	KeyMatchesCertificate bool      `json:"key_matches_certificate"`
}

func fingerprint(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func commandArguments(args []string) []string {
	if len(args) == 1 {
		switch filepath.Base(args[0]) {
		case "svid-fetch":
			return []string{args[0], "fetch", "--socket", "/data/agent.sock"}
		case "agent-status":
			return []string{args[0], "agent-status"}
		}
	}
	return args
}

func main() {
	proof := startupGuard()
	if !proof.NoNewPrivileges || !proof.AllGoThreads {
		json.NewEncoder(os.Stdout).Encode(map[string]any{"status": "guard_failed", "startup_guard": proof})
		os.Exit(1)
	}
	args := commandArguments(os.Args)
	if len(args) == 2 && args[1] == "agent-status" {
		json.NewEncoder(os.Stdout).Encode(map[string]any{"status": "inspection_completed", "operation": "agent-status", "startup_guard": proof, "pid1": inspectAgent()})
		return
	}
	if len(args) < 2 || args[1] == "idle" {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		defer stop()
		<-ctx.Done()
		return
	}
	flags := flag.NewFlagSet("fetch", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	socket := flags.String("socket", "/workload/agent.sock", "Explicit own application Workload API socket")
	if args[1] != "fetch" || flags.Parse(args[2:]) != nil || flags.NArg() != 0 || !validSocket(*socket) {
		json.NewEncoder(os.Stdout).Encode(map[string]string{"status": "invalid_arguments"})
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	client, err := workloadapi.New(ctx, workloadapi.WithAddr("unix://"+*socket))
	if err != nil {
		outputError(err)
		return
	}
	defer client.Close()
	svids, err := client.FetchX509SVIDs(ctx)
	if err != nil {
		outputError(err)
		return
	}
	ids := make([]identity, 0, len(svids))
	for _, svid := range svids {
		cert := svid.Certificates[0]
		pub, err := x509.MarshalPKIXPublicKey(svid.PrivateKey.Public())
		if err != nil {
			outputError(err)
			return
		}
		ids = append(ids, identity{ID: svid.ID.String(), CertificateSHA256: fingerprint(cert.Raw), PublicKeySHA256: fingerprint(pub), NotAfter: cert.NotAfter, KeyMatchesCertificate: fingerprint(pub) == fingerprint(cert.RawSubjectPublicKeyInfo)})
	}
	json.NewEncoder(os.Stdout).Encode(map[string]any{"status": "ok", "identities": ids, "startup_guard": proof})
}

func validSocket(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && path != "/" && len(path) <= 103 && !strings.ContainsAny(path, "\x00\r\n")
}
func outputError(err error) {
	json.NewEncoder(os.Stdout).Encode(map[string]string{"status": "denied", "grpc_code": status.Code(err).String()})
	os.Exit(2)
}
