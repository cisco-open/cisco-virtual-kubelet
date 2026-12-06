// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package workerhttp

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

const testAudience = "cisco-vk-test"
const privateFailure = "private-auth-backend-detail"

// Exercise the real Kubernetes REST clients: the delegated token authenticator
// obtains RESTClient(), which client-go's object fake does not implement.
type reviewAPI struct {
	mu            sync.Mutex
	server        *httptest.Server
	client        kubernetes.Interface
	authenticated bool
	allowed       bool
	allowedNode   string
	audiences     []string
	authnFailure  bool
	authzFailure  bool
	blockAuthn    bool
	authnStarted  chan struct{}
	tokens        []authenticationv1.TokenReview
	accesses      []authorizationv1.SubjectAccessReview
}

func newReviewAPI(t *testing.T) *reviewAPI {
	t.Helper()
	a := &reviewAPI{authenticated: true, allowed: true, audiences: []string{testAudience}, authnStarted: make(chan struct{}, 1)}
	a.server = httptest.NewServer(http.HandlerFunc(a.serve))
	t.Cleanup(a.server.Close)
	var err error
	a.client, err = kubernetes.NewForConfig(&rest.Config{Host: a.server.URL, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (a *reviewAPI) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/apis/authentication.k8s.io/v1/tokenreviews":
		var review authenticationv1.TokenReview
		if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
			http.Error(w, "bad review", 400)
			return
		}
		a.mu.Lock()
		a.tokens = append(a.tokens, *review.DeepCopy())
		authenticated, fail, block := a.authenticated, a.authnFailure, a.blockAuthn
		auds := append([]string(nil), a.audiences...)
		a.mu.Unlock()
		if block {
			select {
			case a.authnStarted <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		if fail {
			http.Error(w, privateFailure, http.StatusForbidden)
			return
		}
		review.Status = authenticationv1.TokenReviewStatus{Authenticated: authenticated, Audiences: auds, User: authenticationv1.UserInfo{Username: "system:serviceaccount:observability:scraper", UID: "scraper-uid", Groups: []string{"system:authenticated"}, Extra: map[string]authenticationv1.ExtraValue{"scope": {"read"}}}}
		_ = json.NewEncoder(w).Encode(review)
	case "/apis/authorization.k8s.io/v1/subjectaccessreviews":
		var review authorizationv1.SubjectAccessReview
		if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
			http.Error(w, "bad review", 400)
			return
		}
		a.mu.Lock()
		a.accesses = append(a.accesses, *review.DeepCopy())
		allowed, fail := a.allowed, a.authzFailure
		if a.allowedNode != "" {
			allowed = allowed && review.Spec.ResourceAttributes != nil && review.Spec.ResourceAttributes.Name == a.allowedNode
		}
		a.mu.Unlock()
		if fail {
			http.Error(w, privateFailure, http.StatusForbidden)
			return
		}
		review.Status = authorizationv1.SubjectAccessReviewStatus{Allowed: allowed, Reason: privateFailure}
		_ = json.NewEncoder(w).Encode(review)
	default:
		http.Error(w, "unexpected API path", http.StatusNotFound)
	}
}

func (a *reviewAPI) auth(t *testing.T, clientCA string) *Authenticator {
	t.Helper()
	auth, err := New(a.client, "virtual-node-1", testAudience, clientCA)
	if err != nil {
		t.Fatal(err)
	}
	return auth
}

func request(t *testing.T, auth *Authenticator, method, path, token string, metricsOnly bool) (int, string, bool) {
	t.Helper()
	req := httptest.NewRequest(method, "https://worker.example"+path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	called := false
	h := auth.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { called = true; w.WriteHeader(http.StatusNoContent) }), metricsOnly)
	out := httptest.NewRecorder()
	h.ServeHTTP(out, req)
	return out.Code, out.Body.String(), called
}

func TestAnonymousAndSpoofedIdentityDenied(t *testing.T) {
	api := newReviewAPI(t)
	auth := api.auth(t, "")
	for _, spoof := range []bool{false, true} {
		req := httptest.NewRequest(http.MethodGet, "https://worker.example/metrics/resource", nil)
		if spoof {
			req.Header.Set("X-Remote-User", "admin")
			req.Header.Set("X-Remote-Group", "system:masters")
		}
		called := false
		out := httptest.NewRecorder()
		auth.Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }), false).ServeHTTP(out, req)
		if out.Code != http.StatusUnauthorized || called {
			t.Fatalf("spoof=%v: code=%d called=%v", spoof, out.Code, called)
		}
	}
	if len(api.tokens) != 0 || len(api.accesses) != 0 {
		t.Fatal("anonymous requests reached delegated authorization")
	}
}

func TestBearerAudienceAndIdentityDelegation(t *testing.T) {
	api := newReviewAPI(t)
	code, _, called := request(t, api.auth(t, ""), http.MethodGet, "/metrics/resource", "valid-token", false)
	if code != http.StatusNoContent || !called {
		t.Fatalf("code=%d called=%v", code, called)
	}
	if len(api.tokens) != 1 || !reflect.DeepEqual(api.tokens[0].Spec.Audiences, []string{testAudience}) {
		t.Fatalf("TokenReview does not enforce audience: %+v", api.tokens)
	}
	if api.tokens[0].Spec.Token != "valid-token" {
		t.Fatal("bearer token was not delegated")
	}
	if len(api.accesses) != 1 {
		t.Fatalf("SAR count=%d", len(api.accesses))
	}
	spec := api.accesses[0].Spec
	if spec.User != "system:serviceaccount:observability:scraper" || spec.UID != "scraper-uid" || !reflect.DeepEqual(spec.Groups, []string{"system:authenticated"}) || !reflect.DeepEqual(spec.Extra["scope"], authorizationv1.ExtraValue{"read"}) {
		t.Fatalf("SAR lost authenticated identity: %+v", spec)
	}
}

func TestAuthenticationAndAuthorizationFailuresAreSanitized(t *testing.T) {
	for _, tc := range []struct {
		name      string
		configure func(*reviewAPI)
		want      int
	}{
		{"invalid-token", func(a *reviewAPI) { a.authenticated = false }, http.StatusUnauthorized},
		{"wrong-audience", func(a *reviewAPI) { a.audiences = []string{"other-service"} }, http.StatusUnauthorized},
		{"missing-audience", func(a *reviewAPI) { a.audiences = nil }, http.StatusUnauthorized},
		{"authn-error", func(a *reviewAPI) { a.authnFailure = true }, http.StatusUnauthorized},
		{"sar-denial", func(a *reviewAPI) { a.allowed = false }, http.StatusForbidden},
		{"sar-error", func(a *reviewAPI) { a.authzFailure = true }, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newReviewAPI(t)
			tc.configure(api)
			code, body, called := request(t, api.auth(t, ""), http.MethodGet, "/metrics/resource", "test-token", false)
			if code != tc.want || called {
				t.Fatalf("code=%d want=%d called=%v body=%q", code, tc.want, called, body)
			}
			if strings.Contains(body, privateFailure) || strings.Contains(body, "test-token") || strings.Contains(body, "scraper-uid") {
				t.Fatalf("private auth detail leaked: %q", body)
			}
			if tc.want == http.StatusUnauthorized && len(api.accesses) != 0 {
				t.Fatal("failed authentication reached authorization")
			}
		})
	}
}

func TestKubeletAuthorizationScopes(t *testing.T) {
	for _, tc := range []struct{ method, path, verb, subresource string }{
		{"GET", "/metrics/resource", "get", "metrics"},
		{"HEAD", "/metrics/resource", "get", "metrics"},
		{"GET", "/metrics/", "get", "metrics"},
		{"GET", "/metricsx", "get", "proxy"},
		{"GET", "/stats/summary", "get", "stats"},
		{"GET", "/logs/example", "get", "log"},
		{"GET", "/pods", "get", "proxy"},
		{"POST", "/exec/ns/pod/container", "create", "proxy"},
		{"PUT", "/pods", "update", "proxy"},
		{"PATCH", "/pods", "patch", "proxy"},
		{"DELETE", "/pods", "delete", "proxy"},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			api := newReviewAPI(t)
			code, _, called := request(t, api.auth(t, ""), tc.method, tc.path, "valid-token", false)
			if code != http.StatusNoContent || !called || len(api.accesses) != 1 {
				t.Fatalf("code=%d called=%v reviews=%d", code, called, len(api.accesses))
			}
			attrs := api.accesses[0].Spec.ResourceAttributes
			if attrs == nil || attrs.Namespace != "" || attrs.Group != "" || attrs.Version != "v1" || attrs.Resource != "nodes" || attrs.Name != "virtual-node-1" || attrs.Subresource != tc.subresource || attrs.Verb != tc.verb || api.accesses[0].Spec.NonResourceAttributes != nil {
				t.Fatalf("wrong scope: %+v", api.accesses[0].Spec)
			}
		})
	}
	api := newReviewAPI(t)
	if code, _, called := request(t, api.auth(t, ""), http.MethodOptions, "/metrics/resource", "valid-token", false); code != http.StatusMethodNotAllowed || called {
		t.Fatalf("OPTIONS: code=%d called=%v", code, called)
	}
}

func TestMetricsOnlySurfaceUsesNonResourceAuthorization(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		api := newReviewAPI(t)
		code, _, called := request(t, api.auth(t, ""), method, "/metrics", "valid-token", true)
		if code != http.StatusNoContent || !called || len(api.accesses) != 1 {
			t.Fatalf("%s: code=%d called=%v", method, code, called)
		}
		spec := api.accesses[0].Spec
		if spec.ResourceAttributes != nil || spec.NonResourceAttributes == nil || spec.NonResourceAttributes.Path != "/metrics" || spec.NonResourceAttributes.Verb != "get" {
			t.Fatalf("metrics scope: %+v", spec)
		}
	}
	for _, path := range []string{"/", "/metrics/", "/metrics/resource", "/pods", "/metricsx"} {
		api := newReviewAPI(t)
		if code, _, called := request(t, api.auth(t, ""), http.MethodGet, path, "valid-token", true); code != http.StatusNotFound || called {
			t.Fatalf("path=%s code=%d called=%v", path, code, called)
		}
	}
	api := newReviewAPI(t)
	if code, _, called := request(t, api.auth(t, ""), http.MethodPost, "/metrics", "valid-token", true); (code != http.StatusNotFound && code != http.StatusMethodNotAllowed) || called {
		t.Fatalf("POST metrics: code=%d called=%v", code, called)
	}
}

func TestNamedNodePermissionCannotBeReusedForAnotherWorker(t *testing.T) {
	api := newReviewAPI(t)
	api.allowedNode = "owned-virtual-node"
	for _, nodeName := range []string{"owned-virtual-node", "other-virtual-node"} {
		auth, err := New(api.client, nodeName, testAudience, "")
		if err != nil {
			t.Fatal(err)
		}
		// A caller-controlled query cannot change the runtime Node identity.
		code, _, called := request(t, auth, "GET", "/metrics/resource?node=owned-virtual-node", "same-token", false)
		want := http.StatusForbidden
		if nodeName == api.allowedNode {
			want = http.StatusNoContent
		}
		if code != want || called != (want == http.StatusNoContent) {
			t.Fatalf("node=%s code=%d called=%v", nodeName, code, called)
		}
	}
}

func TestSuccessfulRequestsDoNotCacheRevokedCredentialsOrPermissions(t *testing.T) {
	for _, stage := range []string{"token", "permission", "authn-outage", "authz-outage"} {
		t.Run(stage, func(t *testing.T) {
			api := newReviewAPI(t)
			auth := api.auth(t, "")
			if code, _, _ := request(t, auth, "GET", "/metrics/resource", "same-token", false); code != http.StatusNoContent {
				t.Fatal(code)
			}
			api.mu.Lock()
			want := http.StatusForbidden
			switch stage {
			case "token":
				api.authenticated = false
				want = http.StatusUnauthorized
			case "permission":
				api.allowed = false
			case "authn-outage":
				api.authnFailure = true
				want = http.StatusUnauthorized
			case "authz-outage":
				api.authzFailure = true
				want = http.StatusServiceUnavailable
			}
			api.mu.Unlock()
			code, _, called := request(t, auth, "GET", "/metrics/resource", "same-token", false)
			if code != want || called || len(api.tokens) != 2 {
				t.Fatalf("stale decision reused: code=%d want=%d called=%v tokenreviews=%d", code, want, called, len(api.tokens))
			}
		})
	}
}

func TestCanceledAuthenticationDoesNotReachHandler(t *testing.T) {
	api := newReviewAPI(t)
	api.blockAuthn = true
	auth := api.auth(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest("GET", "https://worker.example/metrics/resource", nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer blocked-token")
	out := httptest.NewRecorder()
	done := make(chan struct{})
	called := false
	go func() {
		defer close(done)
		auth.Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }), false).ServeHTTP(out, req)
	}()
	select {
	case <-api.authnStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("TokenReview did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("request cancellation did not bound auth call")
	}
	if out.Code != http.StatusUnauthorized || called {
		t.Fatalf("code=%d called=%v", out.Code, called)
	}
}

func TestAuthorizedHandlerRetainsOriginalRequestContextAndMethod(t *testing.T) {
	api := newReviewAPI(t)
	auth := api.auth(t, "")
	type contextKey struct{}
	req := httptest.NewRequest(http.MethodHead, "https://worker.example/metrics/resource", nil)
	req = req.WithContext(context.WithValue(req.Context(), contextKey{}, "original"))
	req.Header.Set("Authorization", "Bearer valid-token")
	req.Header.Set("X-Request-Id", "retained-request")
	called := false
	out := httptest.NewRecorder()
	auth.Wrap(http.HandlerFunc(func(w http.ResponseWriter, actual *http.Request) {
		called = true
		if actual.Method != http.MethodHead || actual.Context().Err() != nil || actual.Context().Value(contextKey{}) != "original" {
			t.Errorf("authentication replaced/canceled the downstream request: method=%s context=%v", actual.Method, actual.Context().Err())
		}
		if _, limited := actual.Context().Deadline(); limited {
			t.Error("authentication timeout leaked into the device operation")
		}
		if actual.Header.Get("Authorization") != "" {
			t.Error("inbound credentials reached the downstream handler")
		}
		if actual.Header.Get("X-Request-Id") != "retained-request" {
			t.Error("noncredential request headers were lost")
		}
		w.WriteHeader(http.StatusNoContent)
	}), false).ServeHTTP(out, req)
	if !called || out.Code != http.StatusNoContent {
		t.Fatalf("authorized handler not reached: %d", out.Code)
	}
	if req.Header.Get("Authorization") != "Bearer valid-token" || req.Method != http.MethodHead {
		t.Error("authentication mutated the caller-owned request")
	}
}

type testCA struct {
	certificate *x509.Certificate
	key         *ecdsa.PrivateKey
	pem         []byte
}

func makeCA(t *testing.T) testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "explicit-client-authority"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return testCA{cert, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

func (ca testCA) clientCertificate(t *testing.T, usage x509.ExtKeyUsage) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "kube-apiserver-kubelet-client", Organization: []string{"kubelet-readers"}}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.certificate, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der, ca.certificate.Raw}, PrivateKey: key}
}

func TestExplicitClientCAAndBearerOnlyTLS(t *testing.T) {
	ca := makeCA(t)
	caPath := filepath.Join(t.TempDir(), "client-ca.pem")
	if err := os.WriteFile(caPath, ca.pem, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		certificate *tls.Certificate
		token       string
		configureCA bool
		want        int
	}{
		{"bearer-no-client-cert", nil, "valid-token", true, http.StatusNoContent},
		{"anonymous", nil, "", true, http.StatusUnauthorized},
		{"trusted-client-cert", ptrCertificate(ca.clientCertificate(t, x509.ExtKeyUsageClientAuth)), "", true, http.StatusNoContent},
		{"trusted-client-cert-with-bearer", ptrCertificate(ca.clientCertificate(t, x509.ExtKeyUsageClientAuth)), "unused-token", true, http.StatusNoContent},
		{"trusted-client-cert-denied", ptrCertificate(ca.clientCertificate(t, x509.ExtKeyUsageClientAuth)), "", true, http.StatusForbidden},
		{"untrusted-client-cert", ptrCertificate(makeCA(t).clientCertificate(t, x509.ExtKeyUsageClientAuth)), "", true, http.StatusUnauthorized},
		{"server-only-certificate", ptrCertificate(ca.clientCertificate(t, x509.ExtKeyUsageServerAuth)), "", true, http.StatusUnauthorized},
		{"no-implicit-client-ca", ptrCertificate(ca.clientCertificate(t, x509.ExtKeyUsageClientAuth)), "", false, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newReviewAPI(t)
			path := ""
			if tc.want == http.StatusForbidden {
				api.allowed = false
			}
			if tc.configureCA {
				path = caPath
			}
			auth := api.auth(t, path)
			var called atomic.Bool
			server := httptest.NewUnstartedServer(auth.Wrap(http.HandlerFunc(func(w http.ResponseWriter, actual *http.Request) {
				called.Store(true)
				if actual.Header.Get("Authorization") != "" {
					t.Error("inbound credentials reached the downstream handler")
				}
				w.WriteHeader(http.StatusNoContent)
			}), false))
			server.TLS = &tls.Config{MinVersion: tls.VersionTLS12}
			auth.ConfigureTLS(server.TLS)
			if tc.configureCA && server.TLS.ClientAuth != tls.RequestClientCert {
				t.Fatalf("client policy %v prevents optional bearer auth", server.TLS.ClientAuth)
			}
			server.StartTLS()
			defer server.Close()
			roots := x509.NewCertPool()
			roots.AddCert(server.Certificate())
			transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
			defer transport.CloseIdleConnections()
			if tc.certificate != nil {
				transport.TLSClientConfig.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return tc.certificate, nil }
			}
			client := &http.Client{Transport: transport, Timeout: 2 * time.Second}
			req, err := http.NewRequest("GET", server.URL+"/metrics/resource", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			response, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != tc.want || called.Load() != (tc.want == http.StatusNoContent) {
				t.Fatalf("code=%d want=%d called=%v body=%q", response.StatusCode, tc.want, called.Load(), body)
			}
			if tc.name == "trusted-client-cert" || tc.name == "trusted-client-cert-with-bearer" {
				if len(api.tokens) != 0 || len(api.accesses) != 1 || api.accesses[0].Spec.User != "kube-apiserver-kubelet-client" || !reflect.DeepEqual(api.accesses[0].Spec.Groups, []string{"kubelet-readers", "system:authenticated"}) {
					t.Fatalf("certificate identity was not authorized: %+v", api.accesses)
				}
			}
		})
	}
}

func ptrCertificate(cert tls.Certificate) *tls.Certificate { return &cert }

func TestInvalidClientCAFailsConstruction(t *testing.T) {
	api := newReviewAPI(t)
	for _, data := range []string{"", "not a certificate"} {
		path := filepath.Join(t.TempDir(), "client-ca.pem")
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := New(api.client, "virtual-node-1", testAudience, path); err == nil {
			t.Fatalf("accepted invalid client CA %q", data)
		}
	}
	if _, err := New(api.client, "virtual-node-1", testAudience, filepath.Join(t.TempDir(), "missing.pem")); err == nil {
		t.Fatal("accepted missing configured client CA")
	}
}

func TestConstructionAndEmptyNodeFailClosed(t *testing.T) {
	api := newReviewAPI(t)
	for _, audience := range []string{"", " ", " leading", "two audiences", strings.Repeat("a", 257)} {
		if _, err := New(api.client, "virtual-node-1", audience, ""); err == nil {
			t.Fatalf("accepted invalid audience %q", audience)
		}
	}
	if _, err := New(nil, "virtual-node-1", testAudience, ""); err == nil {
		t.Fatal("accepted nil review client")
	}
	auth, err := New(api.client, "", testAudience, "")
	if err != nil {
		t.Fatal(err)
	}
	if code, _, called := request(t, auth, "GET", "/metrics/resource", "valid-token", false); code != http.StatusServiceUnavailable || called {
		t.Fatalf("empty Node identity: code=%d called=%v", code, called)
	}
	if code, _, called := request(t, auth, "GET", "/metrics", "valid-token", true); code != http.StatusNoContent || !called {
		t.Fatalf("non-resource metrics must not need a Node: code=%d called=%v", code, called)
	}
}
