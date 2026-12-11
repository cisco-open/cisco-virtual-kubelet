// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

// Package workerhttp authenticates worker HTTP clients through Kubernetes.
// Serving TLS and client authentication trust are deliberately separate.
package workerhttp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/virtual-kubelet/virtual-kubelet/node/nodeutil"
	"k8s.io/apiserver/pkg/authentication/authenticator"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	"k8s.io/apiserver/pkg/server/dynamiccertificates"
	"k8s.io/client-go/kubernetes"
)

const (
	DefaultTokenAudience = "cisco-vk-worker"
	EnvTokenAudience     = "CISCO_VK_WORKER_TOKEN_AUDIENCE"
	EnvClientCAFile      = "CISCO_VK_WORKER_CLIENT_CA_FILE"
	reviewTimeout        = 10 * time.Second
)

// Authenticator shares the same delegated policy between kubelet and metrics
// listeners. No results are cached: revocations and API outages take effect on
// the next request, including requests by previously authorized clients.
type Authenticator struct {
	auth      nodeutil.Auth
	nodeName  string
	audience  string
	clientCAs *x509.CertPool
}

// New accepts only an explicit client-auth CA; neither the Kubernetes API CA nor
// the serving certificate is used as a client authentication authority. CA and
// serving certificate rotation require a worker restart.
func New(client kubernetes.Interface, nodeName, audience, clientCAFile string) (*Authenticator, error) {
	if client == nil {
		return nil, fmt.Errorf("worker authentication requires a Kubernetes client")
	}
	if audience == "" || len(audience) > 256 || strings.ContainsAny(audience, " \t\r\n") {
		return nil, fmt.Errorf("worker token audience must be nonempty, at most 256 bytes, without whitespace")
	}
	var ca dynamiccertificates.CAContentProvider
	var pool *x509.CertPool
	if clientCAFile != "" {
		content, err := os.ReadFile(clientCAFile)
		if err != nil {
			return nil, fmt.Errorf("read worker client CA: %w", err)
		}
		ca, err = dynamiccertificates.NewStaticCAContent("worker-client-ca", content)
		if err != nil {
			return nil, fmt.Errorf("load worker client CA: %w", err)
		}
		pool = x509.NewCertPool()
		if !pool.AppendCertsFromPEM(content) {
			return nil, fmt.Errorf("worker client CA contains no certificates")
		}
	}
	auth, err := nodeutil.WebhookAuth(client, nodeName, func(c *nodeutil.WebhookAuthConfig) error {
		c.AuthnConfig.CacheTTL = 0
		c.AuthnConfig.TokenAccessReviewTimeout = reviewTimeout
		// WithAudiences on each request requires an explicit matching review
		// response. Do not treat a missing response audience as this custom one.
		c.AuthnConfig.APIAudiences = nil
		c.AuthnConfig.ClientCertificateCAContentProvider = ca
		c.AuthzConfig.AllowCacheTTL = 0
		c.AuthzConfig.DenyCacheTTL = 0
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("configure worker delegated authentication: %w", err)
	}
	return &Authenticator{auth: auth, nodeName: nodeName, audience: audience, clientCAs: pool}, nil
}

// ConfigureTLS requests optional client certificates so bearer-token clients
// continue to work. The Kubernetes authenticator verifies certificates against
// the explicit CA and authorizes their identity via SubjectAccessReview.
func (a *Authenticator) ConfigureTLS(cfg *tls.Config) {
	cfg.ClientAuth = tls.NoClientCert
	cfg.ClientCAs = nil
	if a.clientCAs != nil {
		cfg.ClientAuth = tls.RequestClientCert
		cfg.ClientCAs = a.clientCAs
	}
}

// Wrap protects a kubelet handler with named nodes/{metrics,stats,log,proxy}
// authorization. metricsOnly uses standard non-resource GET /metrics policy;
// it never implies nodes/proxy access. Authentication headers and backend error
// details are not echoed to clients. Health probes use a separate listener.
func (a *Authenticator) Wrap(next http.Handler, metricsOnly bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if metricsOnly && r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		method := r.Method
		if method == http.MethodHead {
			method = http.MethodGet
		}
		switch method {
		case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		default:
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		if metricsOnly && method != http.MethodGet {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		if !metricsOnly && a.nodeName == "" {
			http.Error(w, "Service Unavailable", http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), reviewTimeout)
		defer cancel()
		ctx = authenticator.WithAudiences(ctx, authenticator.Audiences{a.audience})
		authRequest := r.Clone(ctx)
		authRequest.Method = method
		info, ok, err := a.auth.AuthenticateRequest(authRequest)
		if err != nil || !ok || info == nil || info.User == nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		attrs := a.auth.GetRequestAttributes(info.User, authRequest)
		if metricsOnly {
			attrs = authorizer.AttributesRecord{User: info.User, Verb: "get", Path: "/metrics", ResourceRequest: false}
		}
		decision, _, err := a.auth.Authorize(ctx, attrs)
		if err != nil || ctx.Err() != nil {
			http.Error(w, "Service Unavailable", http.StatusServiceUnavailable)
			return
		}
		if decision != authorizer.DecisionAllow {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		cancel()
		// Retain the authenticator's header sanitization, including removal of
		// bearer credentials when client-certificate authentication won first.
		authRequest.Header.Del("Authorization")
		authRequest.Method = r.Method
		// The authentication deadline must not truncate an authorized device call.
		next.ServeHTTP(w, authRequest.WithContext(r.Context()))
	})
}
