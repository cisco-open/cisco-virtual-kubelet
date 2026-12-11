// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

// Package workerauth authenticates explicitly approved Standard workers using
// fresh Kubernetes TokenReview and object reads. It neither approves workers nor
// resolves workload entitlement, deploys tokens, or enables an issuer.
package workerauth

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"regexp"
	"time"

	ciscov1 "github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity/authority"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	validation "k8s.io/apimachinery/pkg/util/validation"
)

type ObjectPin struct {
	Name           string
	UID            types.UID
	SecuritySHA256 string
}

// Approval is independently reviewed administrator intent. The adapter never
// populates it from a token, mutable label, or a request. All namespaced objects
// are in Namespace. Node is the virtual Node, not the worker Pod's hosting node.
// Standard workers do not currently publish the managed-worker revision; Revision
// is an administrator-reviewed content revision, not a self-reported annotation.
type Approval struct {
	Namespace, ServiceAccount, Pod, ReplicaSet, Deployment, Device, Node ObjectPin
	Revision                                                             string
	PodSpecSHA256                                                        string
	ExpiresAt                                                            time.Time
}

// StaticApprovals is immutable after construction. Changing approvals requires
// constructing a new registry and authenticator; no live controller is provided.
type StaticApprovals struct{ workers map[string]Approval }

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func validUID(uid types.UID) bool {
	return uuidPattern.MatchString(string(uid)) && uid != "00000000-0000-0000-0000-000000000000"
}
func validDigest(s string) bool {
	return digestPattern.MatchString(s) && s != "0000000000000000000000000000000000000000000000000000000000000000"
}
func approvalKey(namespace string, uid types.UID) string { return namespace + "/" + string(uid) }

func NewStaticApprovals(approvals []Approval) (*StaticApprovals, error) {
	if len(approvals) == 0 || len(approvals) > 1024 {
		return nil, authority.ErrDenied
	}
	r := &StaticApprovals{workers: make(map[string]Approval, len(approvals))}
	seenUID := map[types.UID]bool{}
	for _, a := range approvals {
		for _, pin := range []ObjectPin{a.Namespace, a.ServiceAccount, a.Pod, a.ReplicaSet, a.Deployment, a.Device, a.Node} {
			if !validUID(pin.UID) || len(validation.IsDNS1123Subdomain(pin.Name)) != 0 || !validDigest(pin.SecuritySHA256) {
				return nil, authority.ErrDenied
			}
		}
		if len(validation.IsDNS1123Label(a.Namespace.Name)) != 0 || !validDigest(a.PodSpecSHA256) ||
			len(a.Revision) != 71 || a.Revision[:7] != "sha256:" || !validDigest(a.Revision[7:]) ||
			a.ExpiresAt.IsZero() || a.ExpiresAt.Unix() > 253402300799 || a.Device.UID == a.Node.UID || seenUID[a.Pod.UID] {
			return nil, authority.ErrDenied
		}
		seenUID[a.Pod.UID] = true
		r.workers[approvalKey(a.Namespace.Name, a.Pod.UID)] = a
	}
	return r, nil
}

// PinObject hashes reviewed stable security content, excluding resourceVersion,
// generation, timestamps and status. Computing a digest does not approve an
// object: callers must review it and install explicit, expiring Approval intent.
// Metadata includes all labels, annotations, finalizers and owner references.
func PinObject(obj runtime.Object) (ObjectPin, error) {
	if obj == nil || reflect.ValueOf(obj).Kind() != reflect.Pointer || reflect.ValueOf(obj).IsNil() {
		return ObjectPin{}, authority.ErrDenied
	}
	m, ok := obj.(metav1.Object)
	if !ok || !validUID(m.GetUID()) || m.GetDeletionTimestamp() != nil {
		return ObjectPin{}, authority.ErrDenied
	}
	var spec any
	var kind string
	switch o := obj.(type) {
	case *corev1.Namespace:
		kind, spec = "Namespace", o.Spec
	case *corev1.ServiceAccount:
		kind, spec = "ServiceAccount", struct {
			Automount        *bool
			Secrets          []corev1.ObjectReference
			ImagePullSecrets []corev1.LocalObjectReference
		}{o.AutomountServiceAccountToken, o.Secrets, o.ImagePullSecrets}
	case *corev1.Pod:
		kind, spec = "Pod", o.Spec
	case *appsv1.ReplicaSet:
		kind, spec = "ReplicaSet", o.Spec
	case *appsv1.Deployment:
		kind, spec = "Deployment", o.Spec
	case *ciscov1.CiscoDevice:
		kind, spec = "CiscoDevice", o.Spec
	case *corev1.Node:
		kind, spec = "Node", o.Spec
	default:
		return ObjectPin{}, authority.ErrDenied
	}
	metadata := struct {
		Namespace, Name     string
		UID                 types.UID
		Labels, Annotations map[string]string
		Owners              []metav1.OwnerReference
		Finalizers          []string
	}{
		m.GetNamespace(), m.GetName(), m.GetUID(), m.GetLabels(), m.GetAnnotations(), m.GetOwnerReferences(), m.GetFinalizers(),
	}
	digest, err := hash(struct {
		Kind     string
		Metadata any
		Spec     any
	}{kind, metadata, spec})
	if err != nil {
		return ObjectPin{}, err
	}
	return ObjectPin{Name: m.GetName(), UID: m.GetUID(), SecuritySHA256: digest}, nil
}

func PodSpecSHA256(pod *corev1.Pod) (string, error) {
	if pod == nil {
		return "", authority.ErrDenied
	}
	return hash(pod.Spec)
}

func hash(value any) (string, error) {
	b, err := json.Marshal(value)
	if err != nil {
		return "", authority.ErrDenied
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}
