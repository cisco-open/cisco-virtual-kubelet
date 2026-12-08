// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cisco/virtual-kubelet-cisco/internal/tlsutil"
	"github.com/cisco/virtual-kubelet-cisco/internal/workerhttp"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

func TestWorkerMetricsServerRequiresHTTPSAndAuthorization(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/tokenreviews"):
			var review authenticationv1.TokenReview
			if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			if len(review.Spec.Audiences) != 1 || review.Spec.Audiences[0] != workerhttp.DefaultTokenAudience {
				t.Errorf("unexpected token audiences: %v", review.Spec.Audiences)
			}
			review.Status = authenticationv1.TokenReviewStatus{Authenticated: true, Audiences: review.Spec.Audiences, User: authenticationv1.UserInfo{Username: review.Spec.Token}}
			_ = json.NewEncoder(w).Encode(review)
		case strings.HasSuffix(r.URL.Path, "/subjectaccessreviews"):
			var review authorizationv1.SubjectAccessReview
			if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			attrs := review.Spec.NonResourceAttributes
			if review.Spec.ResourceAttributes != nil || attrs == nil || attrs.Path != "/metrics" || attrs.Verb != "get" {
				t.Errorf("unexpected metrics review: %#v", review.Spec)
			}
			review.Status.Allowed = review.Spec.User == "scraper"
			_ = json.NewEncoder(w).Encode(review)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	cfg := &rest.Config{Host: api.URL}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := workerhttp.New(client, "", workerhttp.DefaultTokenAudience, "")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	tlsCfg, err := tlsutil.EnsureTLSConfig(filepath.Join(dir, "absent.crt"), filepath.Join(dir, "absent.key"), filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key"))
	if err != nil {
		t.Fatal(err)
	}
	server, err := metricsserver.NewServer(workerMetricsOptions("127.0.0.1:0", tlsCfg, auth), cfg, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Start(ctx) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("metrics server did not stop")
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for server.(interface{ GetBindAddr() string }).GetBindAddr() == "" {
		if time.Now().After(deadline) {
			t.Fatal("metrics server did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cert, err := x509.ParseCertificate(tlsCfg.Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	defer transport.CloseIdleConnections()
	httpClient := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	for _, tt := range []struct {
		token string
		want  int
	}{{"", 401}, {"scraper", 200}, {"other", 403}} {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+server.(interface{ GetBindAddr() string }).GetBindAddr()+"/metrics", nil)
		if tt.token != "" {
			req.Header.Set("Authorization", "Bearer "+tt.token)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != tt.want {
			t.Fatalf("token %q: status=%d body=%s", tt.token, resp.StatusCode, body)
		}
		if tt.want == 200 && !strings.Contains(string(body), "go_goroutines") {
			t.Fatal("authorized response did not contain real registry metrics")
		}
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+server.(interface{ GetBindAddr() string }).GetBindAddr()+"/metrics", nil)
	resp, err := httpClient.Do(req)
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("plaintext status=%d; expected TLS rejection", resp.StatusCode)
		}
	}
}

func TestWorkerMetricsDisabledDoesNotInitializeCredentials(t *testing.T) {
	t.Setenv(workerhttp.EnvTokenAudience, "")
	t.Setenv(workerhttp.EnvClientCAFile, "/missing/client-ca")
	opts, err := secureWorkerMetricsOptions(nil, "0")
	if err != nil {
		t.Fatal(err)
	}
	server, err := metricsserver.NewServer(opts, nil, nil)
	if err != nil || server != nil {
		t.Fatalf("disabled metrics created a listener: %v, %v", server, err)
	}
}

func TestWorkerMetricsInvalidAuthFailsBeforeServing(t *testing.T) {
	t.Setenv(workerhttp.EnvTokenAudience, "")
	if _, err := secureWorkerMetricsOptions(&rest.Config{Host: "https://127.0.0.1"}, ":8080"); err == nil {
		t.Fatal("empty audience accepted")
	}
	t.Setenv(workerhttp.EnvTokenAudience, workerhttp.DefaultTokenAudience)
	t.Setenv(workerhttp.EnvClientCAFile, filepath.Join(t.TempDir(), "missing-ca"))
	if _, err := secureWorkerMetricsOptions(&rest.Config{Host: "https://127.0.0.1"}, ":8080"); err == nil {
		t.Fatal("missing client CA accepted")
	}
}
