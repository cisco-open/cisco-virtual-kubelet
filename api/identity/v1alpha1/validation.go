// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"bytes"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilvalidation "k8s.io/apimachinery/pkg/util/validation"
)

var ErrInvalidRecord = errors.New("WorkloadIdentityInvalidRecord: invalid protected identity record")

var recordUIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var recordDigestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
var endpointHostPattern = regexp.MustCompile(`^[a-z0-9.-]+$`)

func validRecordUID(value string) bool {
	return recordUIDPattern.MatchString(value) && value != "00000000-0000-0000-0000-000000000000"
}

func validRecordDigest(value string) bool {
	return recordDigestPattern.MatchString(value) && value != strings.Repeat("0", 64)
}

func validRecordToken(value string) bool {
	if len(value) == 0 || len(value) > 256 {
		return false
	}
	for _, c := range value {
		if c <= 32 || c >= 127 {
			return false
		}
	}
	return true
}

func validObjectReference(ref ObjectReference) bool {
	return len(utilvalidation.IsDNS1123Subdomain(ref.Name)) == 0 && validRecordUID(string(ref.UID))
}

// ValidateRecordMetadata checks the protected envelope shape after API creation.
// It does not authenticate its reader/writer, establish storage provenance or
// prove that the record is current. The authorization boundary must do that.
func ValidateRecordMetadata(meta metav1.ObjectMeta) error {
	if meta.Namespace != "" || !validRecordUID(string(meta.UID)) || len(utilvalidation.IsDNS1123Subdomain(meta.Name)) != 0 ||
		meta.DeletionTimestamp != nil || len(meta.OwnerReferences) != 0 || len(meta.Finalizers) != 1 || meta.Finalizers[0] != RetainFinalizer {
		return ErrInvalidRecord
	}
	return nil
}

func (r DeviceIdentityEnrollment) Validate() error {
	s := r.Spec
	if ValidateRecordMetadata(r.ObjectMeta) != nil || !validRecordUID(s.ClusterUID) ||
		len(utilvalidation.IsDNS1123Label(s.DeviceRef.Namespace)) != 0 ||
		!validObjectReference(ObjectReference{Name: s.DeviceRef.Name, UID: s.DeviceRef.UID}) ||
		!validObjectReference(s.NodeRef) || s.Epoch < 1 || !validRecordToken(s.PlatformProfile) ||
		!validRecordDigest(s.ManagementTrustSHA256) || !validRecordDigest(s.SUDISHA256) || !validRecordDigest(s.ReferencePolicySHA256) {
		return ErrInvalidRecord
	}
	u, err := url.ParseRequestURI(s.ManagementEndpoint)
	if err != nil || len(s.ManagementEndpoint) > 2048 || u.Scheme != "https" || u.User != nil || u.Host == "" ||
		u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" ||
		!endpointHostPattern.MatchString(u.Hostname()) || len(utilvalidation.IsDNS1123Subdomain(u.Hostname())) != 0 || u.String() != s.ManagementEndpoint {
		return ErrInvalidRecord
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return ErrInvalidRecord
		}
	} else if u.Host != u.Hostname() {
		return ErrInvalidRecord
	}
	return nil
}

// Contract derives the canonical profile identity from the API-assigned UID.
// A spec can be submitted before that UID exists; it cannot nominate another
// object's identity. Validation is not authorization or a trusted-policy proof.
func (r WorkloadIdentityProfile) Contract() (workloadidentity.Profile, error) {
	if ValidateRecordMetadata(r.ObjectMeta) != nil || r.Spec.Revision < 1 {
		return workloadidentity.Profile{}, ErrInvalidRecord
	}
	s := r.Spec
	p := workloadidentity.Profile{
		Version: workloadidentity.Version, UID: string(r.UID), Revision: uint64(s.Revision),
		NamespaceUID: s.NamespaceUID, ServiceAccountUID: s.ServiceAccountUID,
		SPIFFEID: s.SPIFFEID, PlatformProfile: s.PlatformProfile,
		Artifacts: workloadidentity.ArtifactDigests{
			SourceImageSHA256: s.Artifacts.SourceImageSHA256, ArchiveSHA256: s.Artifacts.ArchiveSHA256,
			HelperManifestSHA256: s.Artifacts.HelperManifestSHA256, EffectiveConfigSHA256: s.Artifacts.EffectiveConfigSHA256,
		},
		ReferencePolicySHA256: s.ReferencePolicySHA256,
		PeerSPIFFEIDs:         append([]string(nil), s.PeerSPIFFEIDs...), MaxTTLSeconds: s.MaxTTLSeconds,
	}
	// An explicit empty deny-all set is distinct from a missing peer policy.
	if s.PeerSPIFFEIDs != nil && len(s.PeerSPIFFEIDs) == 0 {
		p.PeerSPIFFEIDs = []string{}
	}
	if p.Validate() != nil {
		return workloadidentity.Profile{}, ErrInvalidRecord
	}
	return p, nil
}

// Contract strictly decodes and hashes the frozen JSON. Both object UID
// references must agree with the inner contract; lookup by names alone is not
// enough. No method here proves current intent, attestation or key possession.
func (r WorkloadIdentityBinding) Contract() (workloadidentity.Binding, error) {
	if ValidateRecordMetadata(r.ObjectMeta) != nil || !validObjectReference(r.Spec.ProfileRef) ||
		!validObjectReference(r.Spec.EnrollmentRef) || !validRecordDigest(r.Spec.SHA256) {
		return workloadidentity.Binding{}, ErrInvalidRecord
	}
	b, err := workloadidentity.DecodeBinding([]byte(r.Spec.ContractJSON))
	if err != nil || b.ProfileUID != string(r.Spec.ProfileRef.UID) || b.Placement.DeviceEnrollmentUID != string(r.Spec.EnrollmentRef.UID) {
		return workloadidentity.Binding{}, ErrInvalidRecord
	}
	canonical, err := b.Canonical()
	if err != nil || !bytes.Equal(canonical, []byte(r.Spec.ContractJSON)) {
		return workloadidentity.Binding{}, ErrInvalidRecord
	}
	digest, err := b.Digest()
	if err != nil || digest != r.Spec.SHA256 {
		return workloadidentity.Binding{}, ErrInvalidRecord
	}
	return b, nil
}

func (r WorkloadIdentityGeneration) Validate() error {
	if ValidateRecordMetadata(r.ObjectMeta) != nil || !validRecordDigest(r.Spec.StreamSHA256) ||
		!validRecordDigest(r.Spec.BindingSHA256) || r.Spec.Generation < 1 || !validObjectReference(r.Spec.BindingRef) {
		return ErrInvalidRecord
	}
	switch r.Status.Phase {
	case "", GenerationReserved, GenerationSignRequested, GenerationAccepted, GenerationUncertain, GenerationRevoked:
		return nil
	default:
		return ErrInvalidRecord
	}
}
