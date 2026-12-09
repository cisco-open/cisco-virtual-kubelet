// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package workerauth

import (
	"context"
	"net/url"
	"strings"
	"time"

	ciscov1 "github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity/authority"
	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
)

const APIDeadline = 5 * time.Second

var deviceResource = schema.GroupVersionResource{Group: "cisco.vk", Version: "v1alpha1", Resource: "ciscodevices"}

type Authenticator struct {
	kube      kubernetes.Interface
	devices   dynamic.Interface
	approvals *StaticApprovals
	now       func() time.Time
}

var _ authority.Authenticator = (*Authenticator)(nil)

// NewAuthenticator constructs uncached Kubernetes clients with verified HTTPS.
// Configuration and approvals belong to the administrator trust domain. Custom
// transports are refused so a supplied transport cannot silently bypass TLS.
// No token, approval contents or API response body is included in errors/logs.
func NewAuthenticator(config *rest.Config, approvals *StaticApprovals, now func() time.Time) (*Authenticator, error) {
	if config == nil || approvals == nil || len(approvals.workers) == 0 || now == nil {
		return nil, authority.ErrDenied
	}
	u, err := url.Parse(config.Host)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || config.Insecure || config.Transport != nil || config.WrapTransport != nil {
		return nil, authority.ErrDenied
	}
	cfg := rest.CopyConfig(config)
	cfg.ContentType, cfg.AcceptContentTypes = "application/json", "application/json"
	if cfg.Timeout <= 0 || cfg.Timeout > APIDeadline {
		cfg.Timeout = APIDeadline
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, authority.ErrDenied
	}
	devices, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, authority.ErrDenied
	}
	return &Authenticator{kube: kube, devices: devices, approvals: approvals, now: now}, nil
}

func (a *Authenticator) Authenticate(parent context.Context, token string) (authority.Caller, error) {
	deny := authority.Caller{}
	ctx, cancel := context.WithTimeout(parent, APIDeadline)
	defer cancel()
	// client-go's verbose request/response logging can contain TokenReview
	// credentials. Silence this operation's contextual logger, and fail closed
	// if an embedding process disabled contextual logging instead of risking it.
	ctx = klog.NewContext(ctx, logr.Discard())
	if klog.FromContext(ctx).GetSink() != nil {
		return deny, authority.ErrDenied
	}
	started := a.now()
	claims, err := parseClaims(token, started)
	if err != nil {
		return deny, authority.ErrDenied
	}
	approved, ok := a.approvals.workers[approvalKey(claims.namespace, claims.podUID)]
	if !ok || claims.serviceAccount != approved.ServiceAccount.Name || claims.serviceAccountUID != approved.ServiceAccount.UID || claims.pod != approved.Pod.Name || !started.Before(approved.ExpiresAt) {
		return deny, authority.ErrDenied
	}
	review, err := a.kube.AuthenticationV1().TokenReviews().Create(ctx, &authenticationv1.TokenReview{Spec: authenticationv1.TokenReviewSpec{Token: token, Audiences: []string{authority.Audience}}}, metav1.CreateOptions{})
	if err != nil || review == nil || !review.Status.Authenticated || review.Status.Error != "" || len(review.Status.Audiences) != 1 || review.Status.Audiences[0] != authority.Audience || review.Status.User.Username != claims.subject || review.Status.User.UID != string(claims.serviceAccountUID) {
		return deny, authority.ErrDenied
	}
	extra := review.Status.User.Extra
	if !singleExtra(extra, "authentication.kubernetes.io/pod-name", claims.pod) || !singleExtra(extra, "authentication.kubernetes.io/pod-uid", string(claims.podUID)) {
		return deny, authority.ErrDenied
	}
	// Each full pass reads exact names from the trusted approval, never selectors.
	// A second pass catches replacement/mutation during the first owner-chain
	// walk. This is a bounded observation, not an atomic Kubernetes snapshot or
	// a substitute for protected workload-intent resolution at the authority.
	for i := 0; i < 2; i++ {
		if a.readApproved(ctx, approved) != nil {
			return deny, authority.ErrDenied
		}
	}
	finished := a.now()
	if ctx.Err() != nil || finished.Before(started) || finished.Sub(started) > APIDeadline || !finished.Before(claims.expiresAt) || !finished.Before(approved.ExpiresAt) {
		return deny, authority.ErrDenied
	}
	expires := claims.expiresAt
	if approved.ExpiresAt.Before(expires) {
		expires = approved.ExpiresAt
	}
	if fresh := started.Add(authority.MaxSnapshotAge); fresh.Before(expires) {
		expires = fresh
	}
	return authority.Caller{Authenticated: true, PodBound: true, Audience: authority.Audience,
		Identity:        authority.WorkerIdentity{NamespaceUID: string(approved.Namespace.UID), ServiceAccountUID: string(approved.ServiceAccount.UID), PodUID: string(approved.Pod.UID), OwnerUID: string(approved.Deployment.UID), Revision: approved.Revision, DeviceUID: string(approved.Device.UID), NodeUID: string(approved.Node.UID), Mode: authority.StandardWorker},
		AuthenticatedAt: started, ExpiresAt: expires}, nil
}

func singleExtra(extra map[string]authenticationv1.ExtraValue, key, want string) bool {
	got := extra[key]
	return len(got) == 1 && got[0] == want
}

func matches(obj runtime.Object, pin ObjectPin) bool {
	got, err := PinObject(obj)
	return err == nil && got == pin
}

func (a *Authenticator) readApproved(ctx context.Context, p Approval) error {
	ns := p.Namespace.Name
	namespace, err := a.kube.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
	if err != nil || !matches(namespace, p.Namespace) || namespace.Status.Phase == corev1.NamespaceTerminating {
		return authority.ErrDenied
	}
	sa, err := a.kube.CoreV1().ServiceAccounts(ns).Get(ctx, p.ServiceAccount.Name, metav1.GetOptions{})
	if err != nil || !matches(sa, p.ServiceAccount) {
		return authority.ErrDenied
	}
	pod, err := a.kube.CoreV1().Pods(ns).Get(ctx, p.Pod.Name, metav1.GetOptions{})
	if err != nil || !matches(pod, p.Pod) || pod.Spec.ServiceAccountName != p.ServiceAccount.Name || pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded {
		return authority.ErrDenied
	}
	digest, err := PodSpecSHA256(pod)
	if err != nil || digest != p.PodSpecSHA256 || !owner(pod.OwnerReferences, "apps/v1", "ReplicaSet", p.ReplicaSet) || !standardTemplate(pod.Labels, pod.Annotations, pod.Spec, p.Device.Name) {
		return authority.ErrDenied
	}
	rs, err := a.kube.AppsV1().ReplicaSets(ns).Get(ctx, p.ReplicaSet.Name, metav1.GetOptions{})
	if err != nil || !matches(rs, p.ReplicaSet) || !owner(rs.OwnerReferences, "apps/v1", "Deployment", p.Deployment) || !standardTemplate(rs.Spec.Template.Labels, rs.Spec.Template.Annotations, rs.Spec.Template.Spec, p.Device.Name) {
		return authority.ErrDenied
	}
	deploy, err := a.kube.AppsV1().Deployments(ns).Get(ctx, p.Deployment.Name, metav1.GetOptions{})
	if err != nil || !matches(deploy, p.Deployment) || deploy.Name != p.Device.Name+"-vk" || !owner(deploy.OwnerReferences, "cisco.vk/v1alpha1", "CiscoDevice", p.Device) || !standardTemplate(deploy.Spec.Template.Labels, deploy.Spec.Template.Annotations, deploy.Spec.Template.Spec, p.Device.Name) {
		return authority.ErrDenied
	}
	if !templateConsistent(pod, rs, deploy) {
		return authority.ErrDenied
	}
	u, err := a.devices.Resource(deviceResource).Namespace(ns).Get(ctx, p.Device.Name, metav1.GetOptions{})
	if err != nil {
		return authority.ErrDenied
	}
	device := &ciscov1.CiscoDevice{}
	if runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, device) != nil || !matches(device, p.Device) {
		return authority.ErrDenied
	}
	nodeName := device.Spec.NodeName
	if nodeName == "" {
		nodeName = device.Name
	}
	if nodeName != p.Node.Name {
		return authority.ErrDenied
	}
	node, err := a.kube.CoreV1().Nodes().Get(ctx, p.Node.Name, metav1.GetOptions{})
	if err != nil || !matches(node, p.Node) {
		return authority.ErrDenied
	}
	return nil
}

func owner(refs []metav1.OwnerReference, version, kind string, pin ObjectPin) bool {
	if len(refs) != 1 {
		return false
	}
	r := refs[0]
	return r.APIVersion == version && r.Kind == kind && r.Name == pin.Name && r.UID == pin.UID && r.Controller != nil && *r.Controller && r.BlockOwnerDeletion != nil && *r.BlockOwnerDeletion
}

func standardTemplate(labels, annotations map[string]string, spec corev1.PodSpec, device string) bool {
	if labels["app.kubernetes.io/name"] != "cisco-vk" || labels["app.kubernetes.io/instance"] != device || labels["app.kubernetes.io/managed-by"] != "ciscodevice-controller" || labels["telemetry.cisco.vk/worker-mode"] != "combined" || annotations["topology.cisco.vk/worker-config-revision"] != "" || len(spec.Containers) != 1 || spec.Containers[0].Name != "cisco-vk" || len(spec.InitContainers) != 0 || len(spec.EphemeralContainers) != 0 {
		return false
	}
	// An administrator's approved spec must pin the worker artifact; a mutable
	// tag can change its bytes without changing any stored Kubernetes object.
	image := strings.Split(spec.Containers[0].Image, "@")
	if len(image) != 2 || image[0] == "" || strings.ContainsAny(image[0], " \t\r\n") || !strings.HasPrefix(image[1], "sha256:") || !validDigest(strings.TrimPrefix(image[1], "sha256:")) {
		return false
	}
	count := 0
	for _, env := range spec.Containers[0].Env {
		if env.Name == "CISCO_VK_WORKER_MODE" {
			count++
			if count > 1 || env.ValueFrom != nil || env.Value != "combined" {
				return false
			}
		}
	}
	args := spec.Containers[0].Args
	count = 0
	for i, arg := range args {
		if arg == "--worker-mode" {
			count++
			if count > 1 || i+1 >= len(args) || args[i+1] != "combined" {
				return false
			}
		}
		if strings.HasPrefix(arg, "--worker-mode=") {
			count++
			if count > 1 || arg != "--worker-mode=combined" {
				return false
			}
		}
	}
	return true
}

// API defaulting/admission may change the actual PodSpec relative to templates;
// every stored spec is separately pinned. Only the shared service-account and
// controller selectors are checked here rather than pretending byte equality.
func templateConsistent(pod *corev1.Pod, rs *appsv1.ReplicaSet, deploy *appsv1.Deployment) bool {
	if rs.Spec.Template.Spec.ServiceAccountName != pod.Spec.ServiceAccountName || deploy.Spec.Template.Spec.ServiceAccountName != pod.Spec.ServiceAccountName || rs.Spec.Selector == nil || deploy.Spec.Selector == nil {
		return false
	}
	if pod.Spec.Containers[0].Image != rs.Spec.Template.Spec.Containers[0].Image || pod.Spec.Containers[0].Image != deploy.Spec.Template.Spec.Containers[0].Image {
		return false
	}
	for _, selector := range []*metav1.LabelSelector{rs.Spec.Selector, deploy.Spec.Selector} {
		s, err := metav1.LabelSelectorAsSelector(selector)
		if err != nil || !s.Matches(labels.Set(pod.Labels)) {
			return false
		}
	}
	return true
}
