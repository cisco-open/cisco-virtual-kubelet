// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/tls"
	"fmt"
	"github.com/go-logr/logr"
	"net/http"
	"os"
	"path/filepath"

	"github.com/cisco/virtual-kubelet-cisco/internal/tlsutil"
	"github.com/cisco/virtual-kubelet-cisco/internal/workerhttp"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

func newWorkerHTTPAuth(client kubernetes.Interface, nodeName string) (*workerhttp.Authenticator, error) {
	audience, set := os.LookupEnv(workerhttp.EnvTokenAudience)
	if !set {
		audience = workerhttp.DefaultTokenAudience
	}
	return workerhttp.New(client, nodeName, audience, os.Getenv(workerhttp.EnvClientCAFile))
}

// All worker variants use the same authenticated HTTPS metrics listener. The
// manager's listener and independent health probes are configured separately.
func secureWorkerMetricsOptions(cfg *rest.Config, bindAddress string) (metricsserver.Options, error) {
	if bindAddress == "0" {
		return metricsserver.Options{BindAddress: "0"}, nil
	}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return metricsserver.Options{}, fmt.Errorf("build worker metrics authentication client: %w", err)
	}
	auth, err := newWorkerHTTPAuth(client, "")
	if err != nil {
		return metricsserver.Options{}, err
	}
	certFile, keyFile := tlsCertFile, tlsKeyFile
	if certFile == "" {
		certFile = tlsutil.DefaultCertFile
	}
	if keyFile == "" {
		keyFile = tlsutil.DefaultKeyFile
	}
	// Distinct development fallback files avoid rewriting the kubelet's pair.
	// Production deployments mount one trusted serving Secret for both ports.
	tlsCfg, err := tlsutil.EnsureTLSConfig(certFile, keyFile,
		filepath.Join(filepath.Dir(tlsutil.DefaultGenCertFile), "metrics.crt"),
		filepath.Join(filepath.Dir(tlsutil.DefaultGenKeyFile), "metrics.key"),
		os.Getenv(envKubeletInternalIP))
	if err != nil {
		return metricsserver.Options{}, fmt.Errorf("configure worker metrics TLS: %w", err)
	}
	return workerMetricsOptions(bindAddress, tlsCfg, auth), nil
}

func workerMetricsOptions(bindAddress string, tlsCfg *tls.Config, auth *workerhttp.Authenticator) metricsserver.Options {
	return metricsserver.Options{
		BindAddress:   bindAddress,
		SecureServing: true,
		TLSOpts: []func(*tls.Config){func(cfg *tls.Config) {
			cfg.MinVersion = tls.VersionTLS12
			cfg.GetCertificate = func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &tlsCfg.Certificates[0], nil }
			auth.ConfigureTLS(cfg)
		}},
		FilterProvider: func(*rest.Config, *http.Client) (metricsserver.Filter, error) {
			return func(_ logr.Logger, handler http.Handler) (http.Handler, error) { return auth.Wrap(handler, true), nil }, nil
		},
	}
}
