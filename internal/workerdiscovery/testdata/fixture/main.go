// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

// This fixture runs only in the disposable worker-discovery integration cluster.
// Its worker listeners use the production delegated authentication middleware.
package main

import (
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cisco/virtual-kubelet-cisco/internal/workerhttp"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	common "go.opentelemetry.io/proto/otlp/common/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

var (
	mode           = flag.String("mode", "worker", "worker, sink, idle, probe, or certs")
	workerMode     = flag.String("worker-mode", "combined", "worker runtime mode")
	nodeName       = flag.String("node-name", "edge.a", "virtual Node authorization name")
	certFile       = flag.String("cert", "/tls/tls.crt", "serving certificate")
	keyFile        = flag.String("key", "/tls/tls.key", "serving key")
	ready          = flag.Bool("ready", true, "health readiness result")
	probeURL       = flag.String("url", "", "probe URL")
	probeCA        = flag.String("ca", "/tls/ca.crt", "probe CA file")
	probeName      = flag.String("server-name", "cvk-worker.metrics.test", "probe TLS name")
	tokenStdin     = flag.Bool("token-stdin", false, "read probe bearer token from stdin")
	expectedStatus = flag.Int("expected-status", 200, "required probe status")
)

var certOutput = flag.String("output", "", "certificate output directory")

type sample struct {
	Resource   map[string]string `json:"resource"`
	Metric     string            `json:"metric"`
	Attributes map[string]string `json:"attributes"`
	Value      float64           `json:"value"`
}

func attrs(kvs []*common.KeyValue) map[string]string {
	out := make(map[string]string, len(kvs))
	for _, kv := range kvs {
		out[kv.Key] = kv.Value.GetStringValue()
	}
	return out
}

func main() {
	flag.Parse()
	if *mode == "certs" {
		makeCerts()
		return
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	if *mode == "probe" {
		probe(ctx)
		return
	}
	if *mode == "idle" {
		<-ctx.Done()
		return
	}
	cert, err := tls.LoadX509KeyPair(*certFile, *keyFile)
	if err != nil {
		log.Fatal(err)
	}
	tlsCfg := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	start := func(addr string, h http.Handler, tlsConfig *tls.Config) {
		server := &http.Server{Addr: addr, Handler: h, TLSConfig: tlsConfig, ReadHeaderTimeout: 5 * time.Second}
		go func() {
			<-ctx.Done()
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = server.Shutdown(shutdown)
		}()
		go func() {
			var err error
			if tlsConfig != nil {
				err = server.ListenAndServeTLS("", "")
			} else {
				err = server.ListenAndServe()
			}
			if err != nil && err != http.ErrServerClosed {
				log.Fatal(err)
			}
		}()
	}
	health := http.NewServeMux()
	health.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	health.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !*ready {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(200)
	})
	start(":8081", health, nil)
	if *mode == "sink" {
		start(":8443", sink(), tlsCfg)
	} else {
		cfg, err := rest.InClusterConfig()
		if err != nil {
			log.Fatal(err)
		}
		client, err := kubernetes.NewForConfig(cfg)
		if err != nil {
			log.Fatal(err)
		}
		auth, err := workerhttp.New(client, *nodeName, workerhttp.DefaultTokenAudience, "")
		if err != nil {
			log.Fatal(err)
		}
		auth.ConfigureTLS(tlsCfg)
		metric := func(endpoint string) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" {
					http.Error(w, "credential reached downstream", 500)
					return
				}
				w.Header().Set("Content-Type", "text/plain; version=0.0.4")
				fmt.Fprintf(w, "# TYPE cvk_discovery_fixture gauge\ncvk_discovery_fixture{endpoint=%q,mode=%q} 1\n", endpoint, *workerMode)
				// The Collector must obtain resource identity from discovery, not
				// from a target_info metric returned by the scraped endpoint.
				fmt.Fprint(w, "# HELP target_info Unexpected resource identity override.\n# TYPE target_info gauge\ntarget_info{unexpected_resource_identity=\"spoof-target-info\",host_name=\"spoof-host\"} 1\n")
			})
		}
		if *workerMode == "combined" || *workerMode == "app-hosting" {
			start(":10250", auth.Wrap(metric("kubelet"), false), tlsCfg.Clone())
		}
		if *workerMode != "app-hosting" {
			start(":8080", auth.Wrap(metric("process"), true), tlsCfg.Clone())
		}
	}
	<-ctx.Done()
}

func sink() http.Handler {
	token := os.Getenv("SINK_AUTHORIZATION")
	if token == "" {
		log.Fatal("sink Authorization must be configured")
	}
	var mu sync.Mutex
	records := map[string]sample{}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/metrics", func(w http.ResponseWriter, r *http.Request) {
		var reader io.Reader = http.MaxBytesReader(w, r.Body, 8<<20)
		if r.Header.Get("Content-Encoding") == "gzip" {
			gz, err := gzip.NewReader(reader)
			if err != nil {
				http.Error(w, "gzip", 400)
				return
			}
			defer gz.Close()
			reader = gz
		}
		data, err := io.ReadAll(io.LimitReader(reader, 8<<20))
		if err != nil {
			http.Error(w, "read", 400)
			return
		}
		var request collectormetrics.ExportMetricsServiceRequest
		if err := proto.Unmarshal(data, &request); err != nil {
			http.Error(w, "protobuf", 400)
			return
		}
		mu.Lock()
		for _, rm := range request.ResourceMetrics {
			resource := attrs(rm.GetResource().GetAttributes())
			for _, scope := range rm.ScopeMetrics {
				for _, metric := range scope.Metrics {
					if metric.Name != "cvk_discovery_fixture" && metric.Name != "up" {
						continue
					}
					points := metric.GetGauge().GetDataPoints()
					if len(points) == 0 {
						points = metric.GetSum().GetDataPoints()
					}
					for _, point := range points {
						value := point.GetAsDouble()
						if _, ok := point.Value.(*metricsv1.NumberDataPoint_AsInt); ok {
							value = float64(point.GetAsInt())
						}
						entry := sample{Resource: resource, Metric: metric.Name, Attributes: attrs(point.Attributes), Value: value}
						key, _ := json.Marshal(struct {
							R map[string]string
							M string
							A map[string]string
						}{entry.Resource, entry.Metric, entry.Attributes})
						records[string(key)] = entry
					}
				}
			}
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/snapshot", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		entries := make([]sample, 0, len(records))
		for _, entry := range records {
			entries = append(entries, entry)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(entries)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != token {
			http.Error(w, "Unauthorized", 401)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func probe(ctx context.Context) {
	ca, err := os.ReadFile(*probeCA)
	if err != nil {
		log.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		log.Fatal("invalid CA")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: *probeName, MinVersion: tls.VersionTLS12}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, *probeURL, nil)
	if err != nil {
		log.Fatal(err)
	}
	if *tokenStdin {
		data, err := io.ReadAll(io.LimitReader(os.Stdin, 16<<10))
		if err != nil {
			log.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(data)))
	}
	resp, err := client.Do(req)
	if err != nil {
		log.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != *expectedStatus {
		log.Fatalf("unexpected probe status %d, want %d", resp.StatusCode, *expectedStatus)
	}
	fmt.Println("probe status", resp.StatusCode)
}

func makeCerts() {
	if *certOutput == "" {
		log.Fatal("certificate output directory required")
	}
	if err := os.MkdirAll(*certOutput, 0700); err != nil {
		log.Fatal(err)
	}
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		log.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "CVK discovery integration CA"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		log.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		log.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "cvk-worker.metrics.test"}, DNSNames: []string{"cvk-worker.metrics.test", "sink.cvk-observability.svc", "sink.cvk-observability.svc.cluster.local", "localhost"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		log.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		log.Fatal(err)
	}
	for name, block := range map[string]*pem.Block{"ca.crt": {Type: "CERTIFICATE", Bytes: caDER}, "tls.crt": {Type: "CERTIFICATE", Bytes: leafDER}, "tls.key": {Type: "PRIVATE KEY", Bytes: keyDER}} {
		if err := os.WriteFile(filepath.Join(*certOutput, name), pem.EncodeToMemory(block), 0600); err != nil {
			log.Fatal(err)
		}
	}
}
