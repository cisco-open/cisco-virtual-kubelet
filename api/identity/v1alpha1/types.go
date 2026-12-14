// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// ObjectReference always binds an API object incarnation; name alone is never
// authority. These references are not Kubernetes garbage-collection owners.
type ObjectReference struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name"`
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`
	// +kubebuilder:validation:MaxLength=36
	// +kubebuilder:validation:XValidation:rule="self != '00000000-0000-0000-0000-000000000000'",message="zero UID is not an identity"
	// +kubebuilder:validation:Type=string
	UID types.UID `json:"uid"`
}

type NamespacedObjectReference struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Namespace string `json:"namespace"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name"`
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`
	// +kubebuilder:validation:MaxLength=36
	// +kubebuilder:validation:XValidation:rule="self != '00000000-0000-0000-0000-000000000000'",message="zero UID is not an identity"
	// +kubebuilder:validation:Type=string
	UID types.UID `json:"uid"`
}

// ArtifactDigests bind exact approved bytes, independently of image tags.
type ArtifactDigests struct {
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	// +kubebuilder:validation:MaxLength=64
	SourceImageSHA256 string `json:"sourceImageSHA256"`
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	// +kubebuilder:validation:MaxLength=64
	ArchiveSHA256 string `json:"archiveSHA256"`
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	// +kubebuilder:validation:MaxLength=64
	HelperManifestSHA256 string `json:"helperManifestSHA256"`
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	// +kubebuilder:validation:MaxLength=64
	EffectiveConfigSHA256 string `json:"effectiveConfigSHA256"`
}

// RevocationStatus is an irreversible observation, not an issuance grant.
// +kubebuilder:validation:XValidation:rule="!oldSelf.revoked || self.revoked",message="revocation cannot be cleared"
type RevocationStatus struct {
	Revoked bool `json:"revoked"`
}

// DeviceIdentityEnrollmentSpec is administrator intent. Public certificate and
// reference digests do not prove SUDI/TAM authenticity or live PCR compliance.
// A separately trusted verifier must establish that evidence before issuance.
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="identity enrollment is immutable; create a new epoch record"
type DeviceIdentityEnrollmentSpec struct {
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`
	// +kubebuilder:validation:MaxLength=36
	// +kubebuilder:validation:XValidation:rule="self != '00000000-0000-0000-0000-000000000000'",message="zero UID is not an identity"
	ClusterUID string                    `json:"clusterUID"`
	DeviceRef  NamespacedObjectReference `json:"deviceRef"`
	NodeRef    ObjectReference           `json:"nodeRef"`
	// +kubebuilder:validation:Minimum=1
	Epoch int64 `json:"epoch"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	PlatformProfile string `json:"platformProfile"`
	// ManagementEndpoint names the pinned management origin/path; its trust digest
	// must be resolved from independently approved material, never from this URL.
	// +kubebuilder:validation:MinLength=9
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https://[^?#@ ]+$`
	ManagementEndpoint string `json:"managementEndpoint"`
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	// +kubebuilder:validation:MaxLength=64
	ManagementTrustSHA256 string `json:"managementTrustSHA256"`
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	// +kubebuilder:validation:MaxLength=64
	SUDISHA256 string `json:"sudiSHA256"`
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	// +kubebuilder:validation:MaxLength=64
	ReferencePolicySHA256 string `json:"referencePolicySHA256"`
}

// WorkloadIdentityProfileSpec is immutable policy. Contract() derives the logical
// profile UID from the API-assigned metadata.UID after creation, so a recreated
// object cannot inherit the prior identity. No caller-supplied profile UID exists.
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="identity profile is immutable; create a new policy record"
type WorkloadIdentityProfileSpec struct {
	// +kubebuilder:validation:Minimum=1
	Revision int64 `json:"revision"`
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`
	// +kubebuilder:validation:MaxLength=36
	// +kubebuilder:validation:XValidation:rule="self != '00000000-0000-0000-0000-000000000000'",message="zero UID is not an identity"
	NamespaceUID string `json:"namespaceUID"`
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`
	// +kubebuilder:validation:MaxLength=36
	// +kubebuilder:validation:XValidation:rule="self != '00000000-0000-0000-0000-000000000000'",message="zero UID is not an identity"
	ServiceAccountUID string `json:"serviceAccountUID"`
	// +kubebuilder:validation:MinLength=10
	// +kubebuilder:validation:MaxLength=2048
	SPIFFEID string `json:"spiffeID"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	PlatformProfile string          `json:"platformProfile"`
	Artifacts       ArtifactDigests `json:"artifacts"`
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	// +kubebuilder:validation:MaxLength=64
	ReferencePolicySHA256 string `json:"referencePolicySHA256"`
	// Contract() also enforces exact ID syntax and sorted unique order. An empty
	// list intentionally authorizes no peer; absence is invalid.
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=2048
	PeerSPIFFEIDs []string `json:"peerSPIFFEIDs"`
	// +kubebuilder:validation:Minimum=1
	MaxTTLSeconds int64 `json:"maxTTLSeconds"`
}

// WorkloadIdentityBindingSpec freezes a strictly decoded contract and the actual
// API UIDs of its protected inputs. CRD string limits do NOT validate the JSON
// payload; every consumer must call Contract() and reauthorize current intent.
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="identity binding is immutable"
type WorkloadIdentityBindingSpec struct {
	ProfileRef    ObjectReference `json:"profileRef"`
	EnrollmentRef ObjectReference `json:"enrollmentRef"`
	// +kubebuilder:validation:MinLength=2
	// +kubebuilder:validation:MaxLength=65536
	ContractJSON string `json:"contractJSON"`
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	// +kubebuilder:validation:MaxLength=64
	SHA256 string `json:"sha256"`
}

type GenerationPhase string

const (
	GenerationReserved      GenerationPhase = "reserved"
	GenerationSignRequested GenerationPhase = "sign-requested"
	GenerationAccepted      GenerationPhase = "accepted"
	GenerationUncertain     GenerationPhase = "uncertain"
	GenerationRevoked       GenerationPhase = "revoked"
)

// WorkloadIdentityGenerationSpec identifies one consumed generation. Kubernetes
// status is only an observation of the authority transaction, not a transaction
// store, active-generation exclusion mechanism, or proof that a CA did not sign.
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="identity generation is immutable"
type WorkloadIdentityGenerationSpec struct {
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	// +kubebuilder:validation:MaxLength=64
	StreamSHA256 string `json:"streamSHA256"`
	// +kubebuilder:validation:Minimum=1
	Generation int64           `json:"generation"`
	BindingRef ObjectReference `json:"bindingRef"`
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{64}$`
	// +kubebuilder:validation:MaxLength=64
	BindingSHA256 string `json:"bindingSHA256"`
}

// Uncertain is terminal for signing: it may be revoked, never replayed or reset.
// This fake-only slice deliberately has no positive ambiguous-CA reconciliation.
// +kubebuilder:validation:XValidation:rule="self.phase == oldSelf.phase || (oldSelf.phase == 'reserved' && self.phase in ['sign-requested', 'revoked']) || (oldSelf.phase == 'sign-requested' && self.phase in ['accepted', 'uncertain', 'revoked']) || (oldSelf.phase in ['accepted', 'uncertain'] && self.phase == 'revoked')",message="identity generation phase cannot regress or replay"
type GenerationStatus struct {
	// +kubebuilder:validation:Enum=reserved;sign-requested;accepted;uncertain;revoked
	Phase GenerationPhase `json:"phase"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster,path=deviceidentityenrollments
// +kubebuilder:subresource:status
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.status) || has(self.status)",message="identity status cannot be removed"
type DeviceIdentityEnrollment struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              DeviceIdentityEnrollmentSpec `json:"spec"`
	// +optional
	Status RevocationStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type DeviceIdentityEnrollmentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []DeviceIdentityEnrollment `json:"items"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster,path=workloadidentityprofiles
// +kubebuilder:subresource:status
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.status) || has(self.status)",message="identity status cannot be removed"
type WorkloadIdentityProfile struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              WorkloadIdentityProfileSpec `json:"spec"`
	// +optional
	Status RevocationStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type WorkloadIdentityProfileList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []WorkloadIdentityProfile `json:"items"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster,path=workloadidentitybindings
// +kubebuilder:subresource:status
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.status) || has(self.status)",message="identity status cannot be removed"
type WorkloadIdentityBinding struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              WorkloadIdentityBindingSpec `json:"spec"`
	// +optional
	Status RevocationStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type WorkloadIdentityBindingList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []WorkloadIdentityBinding `json:"items"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster,path=workloadidentitygenerations
// +kubebuilder:subresource:status
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.status) || has(self.status)",message="identity status cannot be removed"
// +kubebuilder:validation:XValidation:rule="has(oldSelf.status) || !has(self.status) || self.status.phase == 'reserved'",message="identity generation must start reserved"
type WorkloadIdentityGeneration struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              WorkloadIdentityGenerationSpec `json:"spec"`
	// +optional
	Status GenerationStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type WorkloadIdentityGenerationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []WorkloadIdentityGeneration `json:"items"`
}

func init() {
	SchemeBuilder.Register(
		&DeviceIdentityEnrollment{}, &DeviceIdentityEnrollmentList{},
		&WorkloadIdentityProfile{}, &WorkloadIdentityProfileList{},
		&WorkloadIdentityBinding{}, &WorkloadIdentityBindingList{},
		&WorkloadIdentityGeneration{}, &WorkloadIdentityGenerationList{},
	)
}
