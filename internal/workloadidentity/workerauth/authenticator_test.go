// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package workerauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	ciscov1 "github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity/authority"
	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"
)

type fixture struct {
	mu             sync.Mutex
	now            time.Time
	approval       Approval
	config         *rest.Config
	objects        map[string]runtime.Object
	review         authenticationv1.TokenReviewStatus
	token          string
	claims         map[string]any
	reviews, reads int
	failurePath    string
	afterReview    func()
}

func testUID(n int) types.UID { return types.UID(fmt.Sprintf("123e4567-e89b-12d3-a456-%012d", n)) }
func meta(name string, n int) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: "workers", UID: testUID(n)}
}
func ownerRef(version, kind, name string, n int) []metav1.OwnerReference {
	return []metav1.OwnerReference{{APIVersion: version, Kind: kind, Name: name, UID: testUID(n), Controller: ptr.To(true), BlockOwnerDeletion: ptr.To(true)}}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{now: time.Unix(1800000000, 0), objects: map[string]runtime.Object{}}
	ns := &corev1.Namespace{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"}, ObjectMeta: meta("workers", 1)}
	ns.Namespace = ""
	sa := &corev1.ServiceAccount{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"}, ObjectMeta: meta("worker", 2)}
	labels := map[string]string{"app.kubernetes.io/name": "cisco-vk", "app.kubernetes.io/instance": "device", "app.kubernetes.io/managed-by": "ciscodevice-controller", "telemetry.cisco.vk/worker-mode": "combined"}
	spec := corev1.PodSpec{ServiceAccountName: "worker", NodeName: "physical-host", Containers: []corev1.Container{{Name: "cisco-vk", Image: "example.invalid/reviewed@sha256:" + strings.Repeat("a", 64)}}}
	pod := &corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"}, ObjectMeta: meta("worker-pod", 3), Spec: spec}
	pod.Labels = labels
	pod.OwnerReferences = ownerRef("apps/v1", "ReplicaSet", "worker-rs", 4)
	rs := &appsv1.ReplicaSet{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "ReplicaSet"}, ObjectMeta: meta("worker-rs", 4), Spec: appsv1.ReplicaSetSpec{Selector: &metav1.LabelSelector{MatchLabels: labels}, Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}, Spec: spec}}}
	rs.OwnerReferences = ownerRef("apps/v1", "Deployment", "device-vk", 5)
	deploy := &appsv1.Deployment{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"}, ObjectMeta: meta("device-vk", 5), Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: labels}, Template: rs.Spec.Template}}
	deploy.OwnerReferences = ownerRef("cisco.vk/v1alpha1", "CiscoDevice", "device", 6)
	device := &ciscov1.CiscoDevice{TypeMeta: metav1.TypeMeta{APIVersion: "cisco.vk/v1alpha1", Kind: "CiscoDevice"}, ObjectMeta: meta("device", 6), Spec: ciscov1.DeviceSpec{Driver: ciscov1.DeviceDriverXE, Address: "192.0.2.1", NodeName: "virtual-device"}}
	node := &corev1.Node{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Node"}, ObjectMeta: meta("virtual-device", 7)}
	node.Namespace = ""
	for path, obj := range map[string]runtime.Object{"/api/v1/namespaces/workers": ns, "/api/v1/namespaces/workers/serviceaccounts/worker": sa, "/api/v1/namespaces/workers/pods/worker-pod": pod, "/apis/apps/v1/namespaces/workers/replicasets/worker-rs": rs, "/apis/apps/v1/namespaces/workers/deployments/device-vk": deploy, "/apis/cisco.vk/v1alpha1/namespaces/workers/ciscodevices/device": device, "/api/v1/nodes/virtual-device": node} {
		f.objects[path] = obj.DeepCopyObject()
	}
	pin := func(obj runtime.Object) ObjectPin {
		p, e := PinObject(obj)
		if e != nil {
			t.Fatal(e)
		}
		return p
	}
	podDigest, err := PodSpecSHA256(pod)
	if err != nil {
		t.Fatal(err)
	}
	f.approval = Approval{Namespace: pin(ns), ServiceAccount: pin(sa), Pod: pin(pod), ReplicaSet: pin(rs), Deployment: pin(deploy), Device: pin(device), Node: pin(node), Revision: "sha256:" + strings.Repeat("b", 64), PodSpecSHA256: podDigest, ExpiresAt: f.now.Add(time.Minute)}
	f.claims = map[string]any{"aud": []string{authority.Audience}, "sub": "system:serviceaccount:workers:worker", "exp": f.now.Add(10 * time.Minute).Unix(), "iat": f.now.Unix(), "nbf": f.now.Unix(), "kubernetes.io": map[string]any{"namespace": "workers", "serviceaccount": map[string]any{"name": "worker", "uid": string(sa.UID)}, "pod": map[string]any{"name": "worker-pod", "uid": string(pod.UID)}, "node": map[string]any{"name": "physical-host", "uid": string(testUID(80))}}}
	f.token = tokenJSON(f.claims)
	f.review = authenticationv1.TokenReviewStatus{Authenticated: true, Audiences: []string{authority.Audience}, User: authenticationv1.UserInfo{Username: "system:serviceaccount:workers:worker", UID: string(sa.UID), Extra: map[string]authenticationv1.ExtraValue{"authentication.kubernetes.io/pod-name": {"worker-pod"}, "authentication.kubernetes.io/pod-uid": {string(pod.UID)}, "authentication.kubernetes.io/node-name": {"untrusted-physical-node"}}}}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == f.failurePath {
			http.Error(w, "sensitive upstream message must not escape", http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == "/apis/authentication.k8s.io/v1/tokenreviews" {
			f.reviews++
			var request authenticationv1.TokenReview
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&request) != nil || request.Spec.Token != f.token || len(request.Spec.Audiences) != 1 || request.Spec.Audiences[0] != authority.Audience {
				t.Error("unexpected TokenReview request")
				http.Error(w, "bad", 400)
				return
			}
			if f.afterReview != nil {
				f.afterReview()
			}
			_ = json.NewEncoder(w).Encode(authenticationv1.TokenReview{TypeMeta: metav1.TypeMeta{APIVersion: "authentication.k8s.io/v1", Kind: "TokenReview"}, Status: f.review})
			return
		}
		f.reads++
		obj, ok := f.objects[r.URL.Path]
		if !ok || r.Method != http.MethodGet {
			http.Error(w, "not found", 404)
			return
		}
		_ = json.NewEncoder(w).Encode(obj)
	}))
	t.Cleanup(server.Close)
	f.config = &rest.Config{Host: server.URL, TLSClientConfig: rest.TLSClientConfig{CAData: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})}}
	return f
}

func tokenJSON(claims any) string { raw, _ := json.Marshal(claims); return tokenRaw(string(raw)) }
func tokenRaw(raw string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + base64.RawURLEncoding.EncodeToString([]byte(raw)) + "." + base64.RawURLEncoding.EncodeToString([]byte("synthetic-reviewed-signature"))
}
func (f *fixture) auth(t *testing.T) *Authenticator {
	t.Helper()
	r, e := NewStaticApprovals([]Approval{f.approval})
	if e != nil {
		t.Fatal(e)
	}
	a, e := NewAuthenticator(f.config, r, func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.now })
	if e != nil {
		t.Fatal(e)
	}
	return a
}

func TestReviewedWorkerBindsExactApprovalAndFreshReads(t *testing.T) {
	f := newFixture(t)
	a := f.auth(t)
	for i := 0; i < 2; i++ {
		c, err := a.Authenticate(context.Background(), f.token)
		if err != nil {
			t.Fatal(err)
		}
		if !c.Authenticated || !c.PodBound || c.Identity.NodeUID != string(f.approval.Node.UID) || c.Identity.DeviceUID != string(f.approval.Device.UID) || c.Identity.OwnerUID != string(f.approval.Deployment.UID) || c.Identity.Revision != f.approval.Revision || c.Identity.Mode != authority.StandardWorker || !c.AuthenticatedAt.Equal(f.now) || !c.ExpiresAt.Equal(f.now.Add(authority.MaxSnapshotAge)) {
			t.Fatal("wrong approved identity or freshness")
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reviews != 2 || f.reads != 28 {
		t.Fatalf("authentication cached: reviews=%d reads=%d", f.reviews, f.reads)
	}
}

func TestTokenReviewAndLiveChangesFailClosed(t *testing.T) {
	for name, change := range map[string]func(*fixture){
		"unauthenticated":  func(f *fixture) { f.review.Authenticated = false },
		"review error":     func(f *fixture) { f.review.Error = "do not expose this" },
		"wrong audience":   func(f *fixture) { f.review.Audiences = []string{"other"} },
		"missing audience": func(f *fixture) { f.review.Audiences = nil },
		"wrong SA":         func(f *fixture) { f.review.User.Username = "system:serviceaccount:workers:other" },
		"wrong SA UID":     func(f *fixture) { f.review.User.UID = string(testUID(90)) },
		"unbound token":    func(f *fixture) { f.review.User.Extra = nil },
		"wrong bound Pod": func(f *fixture) {
			f.review.User.Extra["authentication.kubernetes.io/pod-uid"] = []string{string(testUID(90))}
		},
		"multiple Pod names": func(f *fixture) {
			f.review.User.Extra["authentication.kubernetes.io/pod-name"] = []string{"worker-pod", "other"}
		},
		"review unavailable":  func(f *fixture) { f.failurePath = "/apis/authentication.k8s.io/v1/tokenreviews" },
		"object unavailable":  func(f *fixture) { f.failurePath = "/api/v1/nodes/virtual-device" },
		"approval expired":    func(f *fixture) { f.approval.ExpiresAt = f.now },
		"expiry during reads": func(f *fixture) { f.afterReview = func() { f.now = f.now.Add(time.Minute) } },
		"latency deadline":    func(f *fixture) { f.afterReview = func() { f.now = f.now.Add(APIDeadline + time.Millisecond) } },
		"clock rollback":      func(f *fixture) { f.afterReview = func() { f.now = f.now.Add(-time.Second) } },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			change(f)
			_, err := f.auth(t).Authenticate(context.Background(), f.token)
			if !errors.Is(err, authority.ErrDenied) || err.Error() != authority.ErrDenied.Error() {
				t.Fatalf("unsafe authorization or leaked error: %v", err)
			}
		})
	}
	for _, kind := range []string{"Namespace", "ServiceAccount", "Pod", "ReplicaSet", "Deployment", "CiscoDevice", "Node"} {
		for _, change := range []string{"replacement", "deletion", "metadata"} {
			t.Run(kind+"/"+change, func(t *testing.T) {
				f := newFixture(t)
				for _, obj := range f.objects {
					if obj.GetObjectKind().GroupVersionKind().Kind != kind {
						continue
					}
					m := obj.(metav1.Object)
					switch change {
					case "replacement":
						m.SetUID(testUID(91))
					case "deletion":
						v := metav1.NewTime(f.now)
						m.SetDeletionTimestamp(&v)
					case "metadata":
						m.SetAnnotations(map[string]string{"changed": "security"})
					}
				}
				if _, err := f.auth(t).Authenticate(context.Background(), f.token); !errors.Is(err, authority.ErrDenied) {
					t.Fatal("mutated object authorized")
				}
			})
		}
	}
	for name, change := range map[string]func(*corev1.Pod){"image": func(p *corev1.Pod) { p.Spec.Containers[0].Image = "other" }, "env": func(p *corev1.Pod) { p.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "INJECT", Value: "true"}} }, "ephemeral": func(p *corev1.Pod) {
		p.Spec.EphemeralContainers = []corev1.EphemeralContainer{{EphemeralContainerCommon: corev1.EphemeralContainerCommon{Name: "debug", Image: "other"}}}
	}, "owner": func(p *corev1.Pod) { p.OwnerReferences[0].UID = testUID(90) }, "completed": func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded }} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			change(f.objects["/api/v1/namespaces/workers/pods/worker-pod"].(*corev1.Pod))
			if _, err := f.auth(t).Authenticate(context.Background(), f.token); !errors.Is(err, authority.ErrDenied) {
				t.Fatal("mutated Pod authorized")
			}
		})
	}
}

func TestJWTParserRejectsAmbiguousAndUnboundClaims(t *testing.T) {
	f := newFixture(t)
	valid, _ := json.Marshal(f.claims)
	for name, raw := range map[string]string{
		"duplicate exp":       strings.Replace(string(valid), `"exp":`, `"exp":1800000600,"exp":`, 1),
		"case alias":          strings.Replace(string(valid), `"exp":`, `"EXP":1800000600,"exp":`, 1),
		"fraction":            strings.Replace(string(valid), `"exp":1800000600`, `"exp":1800000600.5`, 1),
		"exponent":            strings.Replace(string(valid), `"exp":1800000600`, `"exp":1.8000006e9`, 1),
		"expired":             strings.Replace(string(valid), `"exp":1800000600`, `"exp":1800000000`, 1),
		"future iat":          strings.Replace(string(valid), `"iat":1800000000`, `"iat":1800000001`, 1),
		"future nbf":          strings.Replace(string(valid), `"nbf":1800000000`, `"nbf":1800000001`, 1),
		"missing bound pod":   strings.Replace(string(valid), `"pod":`, `"unbound":`, 1),
		"audience string":     strings.Replace(string(valid), `["cvk-workload-identity"]`, `"cvk-workload-identity"`, 1),
		"additional audience": strings.Replace(string(valid), `["cvk-workload-identity"]`, `["cvk-workload-identity","api"]`, 1),
		"nested duplicate":    strings.Replace(string(valid), `"namespace":"workers"`, `"namespace":"workers","namespace":"other"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseClaims(tokenRaw(raw), f.now); !errors.Is(err, authority.ErrDenied) {
				t.Fatal("ambiguous token accepted")
			}
		})
	}
	for _, alg := range []string{"none", "RS256|RS384", "", "rs256"} {
		header, _ := json.Marshal(map[string]string{"alg": alg})
		parts := strings.Split(f.token, ".")
		parts[0] = base64.RawURLEncoding.EncodeToString(header)
		if _, err := parseClaims(strings.Join(parts, "."), f.now); !errors.Is(err, authority.ErrDenied) {
			t.Fatal("unsupported algorithm accepted")
		}
	}
}

func TestConstructorRequiresVerifiedTLSAndImmutableApproval(t *testing.T) {
	f := newFixture(t)
	registry, err := NewStaticApprovals([]Approval{f.approval})
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*rest.Config){func(c *rest.Config) { c.Host = "http://127.0.0.1" }, func(c *rest.Config) { c.Insecure = true }, func(c *rest.Config) { c.Host = "https://user:password@example.invalid" }, func(c *rest.Config) { c.Transport = http.DefaultTransport }, func(c *rest.Config) { c.WrapTransport = func(r http.RoundTripper) http.RoundTripper { return r } }} {
		c := rest.CopyConfig(f.config)
		mutate(c)
		if _, err := NewAuthenticator(c, registry, time.Now); !errors.Is(err, authority.ErrDenied) {
			t.Fatal("insecure configuration accepted")
		}
	}
	if _, err := NewStaticApprovals([]Approval{f.approval, f.approval}); !errors.Is(err, authority.ErrDenied) {
		t.Fatal("ambiguous approvals accepted")
	}
	wrong := f.approval
	wrong.Node.UID = wrong.Device.UID
	if _, err := NewStaticApprovals([]Approval{wrong}); !errors.Is(err, authority.ErrDenied) {
		t.Fatal("device/node identity collapse accepted")
	}
	pod := f.objects["/api/v1/namespaces/workers/pods/worker-pod"].(*corev1.Pod)
	pinned, _ := PinObject(pod)
	pod.ResourceVersion = "changed"
	pod.Status.Phase = corev1.PodRunning
	after, _ := PinObject(pod)
	if after != pinned {
		t.Fatal("volatile observations changed stable pin")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.auth(t).Authenticate(ctx, f.token); !errors.Is(err, authority.ErrDenied) {
		t.Fatal("cancelled API work authorized")
	}
}

func TestIndependentPinsDoNotReplaceOwnerAndModeChecks(t *testing.T) {
	for name, mutate := range map[string]func(*corev1.Pod){
		"wrong owner UID":      func(p *corev1.Pod) { p.OwnerReferences[0].UID = testUID(99) },
		"non-controller owner": func(p *corev1.Pod) { p.OwnerReferences[0].Controller = ptr.To(false) },
		"multiple owners":      func(p *corev1.Pod) { p.OwnerReferences = append(p.OwnerReferences, p.OwnerReferences[0]) },
		"network mode": func(p *corev1.Pod) {
			p.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "CISCO_VK_WORKER_MODE", Value: "network-management"}}
		},
		"mode from env reference": func(p *corev1.Pod) {
			p.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "CISCO_VK_WORKER_MODE", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}}}}
		},
		"app mode argument":     func(p *corev1.Pod) { p.Spec.Containers[0].Args = []string{"--worker-mode=app-hosting"} },
		"wrong service account": func(p *corev1.Pod) { p.Spec.ServiceAccountName = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			pod := f.objects["/api/v1/namespaces/workers/pods/worker-pod"].(*corev1.Pod)
			mutate(pod)
			f.approval.Pod, _ = PinObject(pod)
			f.approval.PodSpecSHA256, _ = PodSpecSHA256(pod)
			if _, err := f.auth(t).Authenticate(context.Background(), f.token); !errors.Is(err, authority.ErrDenied) {
				t.Fatal("pins bypassed live owner or Standard mode")
			}
		})
	}
}

func TestExpiryAndFreshnessAreNeverExtendedByAPILatency(t *testing.T) {
	for _, cap := range []string{"approval", "credential", "freshness"} {
		t.Run(cap, func(t *testing.T) {
			f := newFixture(t)
			started := f.now
			want := started.Add(authority.MaxSnapshotAge)
			switch cap {
			case "approval":
				f.approval.ExpiresAt = started.Add(10 * time.Second)
				want = f.approval.ExpiresAt
			case "credential":
				f.claims["exp"] = started.Add(10 * time.Second).Unix()
				f.token = tokenJSON(f.claims)
				want = started.Add(10 * time.Second)
			}
			f.afterReview = func() { f.now = f.now.Add(time.Second) }
			c, err := f.auth(t).Authenticate(context.Background(), f.token)
			if err != nil || !c.AuthenticatedAt.Equal(started) || !c.ExpiresAt.Equal(want) {
				t.Fatal("API latency extended approval, token expiry or freshness")
			}
		})
	}
}

type recordingSink struct{ calls *int }

func (s recordingSink) Init(logr.RuntimeInfo)          {}
func (s recordingSink) Enabled(int) bool               { return true }
func (s recordingSink) Info(int, string, ...any)       { *s.calls++ }
func (s recordingSink) Error(error, string, ...any)    { *s.calls++ }
func (s recordingSink) WithValues(...any) logr.LogSink { return s }
func (s recordingSink) WithName(string) logr.LogSink   { return s }

func TestCredentialOperationSuppressesVerboseClientLogging(t *testing.T) {
	f := newFixture(t)
	calls := 0
	ctx := klog.NewContext(context.Background(), logr.New(recordingSink{calls: &calls}))
	if _, err := f.auth(t).Authenticate(ctx, f.token); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatal("client-go logged the credential operation")
	}
}

func TestApprovedWorkerArtifactMustBePinnedAndConsistent(t *testing.T) {
	for _, kind := range []string{"Pod", "ReplicaSet", "Deployment"} {
		for name, image := range map[string]string{
			"mutable tag":            "example.invalid/worker:latest",
			"empty digest":           "example.invalid/worker@sha256:",
			"zero digest":            "example.invalid/worker@sha256:" + strings.Repeat("0", 64),
			"uppercase digest":       "example.invalid/worker@sha256:" + strings.Repeat("A", 64),
			"different pinned image": "example.invalid/reviewed@sha256:" + strings.Repeat("c", 64),
		} {
			t.Run(kind+"/"+name, func(t *testing.T) {
				f := newFixture(t)
				for _, obj := range f.objects {
					if obj.GetObjectKind().GroupVersionKind().Kind != kind {
						continue
					}
					switch o := obj.(type) {
					case *corev1.Pod:
						o.Spec.Containers[0].Image = image
						f.approval.Pod, _ = PinObject(o)
						f.approval.PodSpecSHA256, _ = PodSpecSHA256(o)
					case *appsv1.ReplicaSet:
						o.Spec.Template.Spec.Containers[0].Image = image
						f.approval.ReplicaSet, _ = PinObject(o)
					case *appsv1.Deployment:
						o.Spec.Template.Spec.Containers[0].Image = image
						f.approval.Deployment, _ = PinObject(o)
					}
				}
				if _, err := f.auth(t).Authenticate(context.Background(), f.token); !errors.Is(err, authority.ErrDenied) {
					t.Fatal("mutable or inconsistent worker artifact accepted")
				}
			})
		}
	}
}
