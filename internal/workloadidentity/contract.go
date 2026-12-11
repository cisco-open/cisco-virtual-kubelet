// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package workloadidentity

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

const Version = "workload-identity.cisco.vk/v1alpha1"

var ErrInvalidContract = errors.New("WorkloadIdentityInvalidContract: invalid identity contract")

// ArtifactDigests distinguish the source image, transformed archive, helper
// manifest and effective configuration. Every value is lowercase SHA-256 hex
// over exact bytes; tags, filenames and telemetry values cannot replace them.
type ArtifactDigests struct {
	SourceImageSHA256     string `json:"sourceImageSHA256"`
	ArchiveSHA256         string `json:"archiveSHA256"`
	HelperManifestSHA256  string `json:"helperManifestSHA256"`
	EffectiveConfigSHA256 string `json:"effectiveConfigSHA256"`
}

// Profile is an internal versioned policy value, not a CRD or an authorization
// result. Only a future protected authority may supply a trusted profile. A
// matching annotation, ServiceAccount choice or successful Validate call does
// not establish entitlement. This first contract binds one exact subject and
// artifact set; it has no wildcard selectors or caller-supplied SPIFFE mapping.
type Profile struct {
	Version               string          `json:"version"`
	UID                   string          `json:"uid"`
	Revision              uint64          `json:"revision"`
	NamespaceUID          string          `json:"namespaceUID"`
	ServiceAccountUID     string          `json:"serviceAccountUID"`
	SPIFFEID              string          `json:"spiffeID"`
	PlatformProfile       string          `json:"platformProfile"`
	Artifacts             ArtifactDigests `json:"artifacts"`
	ReferencePolicySHA256 string          `json:"referencePolicySHA256"`
	PeerSPIFFEIDs         []string        `json:"peerSPIFFEIDs"`
	MaxTTLSeconds         int64           `json:"maxTTLSeconds"`
}

// Placement contains immutable object identifiers, never display names, DHCP
// addresses or DeviceSpec.PhysicalIdentity. UIDs use canonical lowercase UUID
// encoding in this initial contract. ClusterUID must be operator-provisioned;
// it is not the kubeconfig context. The same names after object replacement
// cannot satisfy these values. AppLocator retains CVK's existing app naming.
type Placement struct {
	ClusterUID            string `json:"clusterUID"`
	NamespaceUID          string `json:"namespaceUID"`
	ServiceAccountUID     string `json:"serviceAccountUID"`
	PodUID                string `json:"podUID"`
	ContainerName         string `json:"containerName"`
	ContainerIndex        uint32 `json:"containerIndex"`
	CiscoDeviceUID        string `json:"ciscoDeviceUID"`
	NodeUID               string `json:"nodeUID"`
	DeviceEnrollmentUID   string `json:"deviceEnrollmentUID"`
	DeviceEnrollmentEpoch uint64 `json:"deviceEnrollmentEpoch"`
	PlacementRevision     uint64 `json:"placementRevision"`
	AppLocator            string `json:"appLocator"`
}

// Binding is one frozen instance and key generation, not a bearer grant. It
// carries no private keys, signed evidence or issuer credentials. ProfileSHA256
// freezes the complete policy, including peer identities and validity limits,
// even if a future policy store mistakenly changes a UID/revision in place.
// The process
// instance is the challenged helper nonce; runtime incarnation is the trusted
// management observation. Neither may be accepted from the workload alone.
// Worker Pod identity belongs to request authorization, not application life.
// Every renewal advances Generation; an old generation must never be edited.
// Unix-second deadlines avoid timezone/float ambiguity. No validator here
// implements durable replay exclusion, evidence freshness or revocation.
type Binding struct {
	Version               string          `json:"version"`
	ProfileUID            string          `json:"profileUID"`
	ProfileRevision       uint64          `json:"profileRevision"`
	ProfileSHA256         string          `json:"profileSHA256"`
	SPIFFEID              string          `json:"spiffeID"`
	PlatformProfile       string          `json:"platformProfile"`
	Placement             Placement       `json:"placement"`
	Artifacts             ArtifactDigests `json:"artifacts"`
	ReferencePolicySHA256 string          `json:"referencePolicySHA256"`
	ActivationEpoch       uint64          `json:"activationEpoch"`
	RuntimeIncarnation    string          `json:"runtimeIncarnation"`
	ProcessInstance       string          `json:"processInstance"`
	Generation            uint64          `json:"generation"`
	CSRSHA256             string          `json:"csrSHA256"`
	SPKISHA256            string          `json:"spkiSHA256"`
	AuthorizedAt          int64           `json:"authorizedAt"`
	NotAfter              int64           `json:"notAfter"`
}

var (
	uidPattern       = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	digestPattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	containerPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	trustPattern     = regexp.MustCompile(`^[a-z0-9._-]+$`)
	pathPattern      = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
)

func validUID(value string) bool {
	return uidPattern.MatchString(value) && value != "00000000-0000-0000-0000-000000000000"
}

func validDigest(value string) bool {
	return digestPattern.MatchString(value) && value != strings.Repeat("0", 64)
}

func validOpaque(value string) bool {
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

// validSPIFFEID deliberately accepts a narrow unambiguous initial URI subset:
// lowercase trust domain, a nonempty segmented path and no URI escapes, query,
// fragments, ports, empty/dot segments or wildcards. It performs no discovery.
func validSPIFFEID(value string) bool {
	if len(value) > 2048 || !strings.HasPrefix(value, "spiffe://") {
		return false
	}
	domain, path, ok := strings.Cut(strings.TrimPrefix(value, "spiffe://"), "/")
	if !ok || len(domain) == 0 || len(domain) > 255 || !trustPattern.MatchString(domain) {
		return false
	}
	for _, segment := range strings.Split(path, "/") {
		if !pathPattern.MatchString(segment) || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

func (a ArtifactDigests) valid() bool {
	return validDigest(a.SourceImageSHA256) && validDigest(a.ArchiveSHA256) &&
		validDigest(a.HelperManifestSHA256) && validDigest(a.EffectiveConfigSHA256)
}

func (p Profile) Validate() error {
	if p.Version != Version || !validUID(p.UID) || p.Revision == 0 ||
		!validUID(p.NamespaceUID) || !validUID(p.ServiceAccountUID) ||
		!validSPIFFEID(p.SPIFFEID) || !validOpaque(p.PlatformProfile) ||
		!p.Artifacts.valid() || !validDigest(p.ReferencePolicySHA256) ||
		p.MaxTTLSeconds <= 0 || p.PeerSPIFFEIDs == nil || len(p.PeerSPIFFEIDs) > 64 {
		return ErrInvalidContract
	}
	// The peer set is supplied in sorted, unique order so equivalent policies
	// have one representation. An explicit empty set authorizes no peer.
	for i, peer := range p.PeerSPIFFEIDs {
		if !validSPIFFEID(peer) || (i > 0 && p.PeerSPIFFEIDs[i-1] >= peer) {
			return ErrInvalidContract
		}
	}
	return nil
}

func (p Placement) valid() bool {
	for _, uid := range []string{p.ClusterUID, p.NamespaceUID, p.ServiceAccountUID,
		p.PodUID, p.CiscoDeviceUID, p.NodeUID, p.DeviceEnrollmentUID} {
		if !validUID(uid) {
			return false
		}
	}
	return len(p.ContainerName) <= 63 && containerPattern.MatchString(p.ContainerName) &&
		p.ContainerIndex == 0 && p.DeviceEnrollmentEpoch != 0 && p.PlacementRevision != 0 && validOpaque(p.AppLocator)
}

func (b Binding) Validate() error {
	if b.Version != Version || !validUID(b.ProfileUID) || b.ProfileRevision == 0 ||
		!validDigest(b.ProfileSHA256) || !validSPIFFEID(b.SPIFFEID) || !validOpaque(b.PlatformProfile) || !b.Placement.valid() ||
		!b.Artifacts.valid() || !validDigest(b.ReferencePolicySHA256) || b.ActivationEpoch == 0 ||
		!validOpaque(b.RuntimeIncarnation) || !validDigest(b.ProcessInstance) || b.Generation == 0 ||
		!validDigest(b.CSRSHA256) || !validDigest(b.SPKISHA256) ||
		b.AuthorizedAt <= 0 || b.NotAfter <= b.AuthorizedAt || b.NotAfter > 253402300799 {
		return ErrInvalidContract
	}
	return nil
}

// CheckProfile compares a frozen binding with a separately obtained profile
// and time. Success checks equality/validity limits only; it is NOT authority
// to enroll. Callers must still prove live intent, ownership, runtime evidence,
// key possession, trusted policy and a fresh durable generation transaction.
func (b Binding) CheckProfile(p Profile, now time.Time) error {
	profileDigest, err := p.Digest()
	if b.Validate() != nil || err != nil || b.ProfileSHA256 != profileDigest || b.ProfileUID != p.UID ||
		b.ProfileRevision != p.Revision || b.SPIFFEID != p.SPIFFEID || b.PlatformProfile != p.PlatformProfile ||
		b.Placement.NamespaceUID != p.NamespaceUID || b.Placement.ServiceAccountUID != p.ServiceAccountUID ||
		b.Artifacts != p.Artifacts || b.ReferencePolicySHA256 != p.ReferencePolicySHA256 ||
		b.NotAfter-b.AuthorizedAt > p.MaxTTLSeconds || now.Unix() < b.AuthorizedAt || now.Unix() >= b.NotAfter {
		return ErrInvalidContract
	}
	return nil
}

// Canonical returns this schema's fixed-field, compact JSON encoding. It is an
// internal versioned format, not a claim of RFC 8785 support. Wire encodings may
// vary in whitespace/key order but must be strictly decoded before hashing.
func (p Profile) Canonical() ([]byte, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(p)
}

func (b Binding) Canonical() ([]byte, error) {
	if err := b.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(b)
}

func contractDigest(kind string, canonical []byte) string {
	sum := sha256.Sum256(append([]byte("cvk-workload-identity\x00"+Version+"\x00"+kind+"\x00"), canonical...))
	return hex.EncodeToString(sum[:])
}

func (p Profile) Digest() (string, error) {
	data, err := p.Canonical()
	if err != nil {
		return "", err
	}
	return contractDigest("profile", data), nil
}

func (b Binding) Digest() (string, error) {
	data, err := b.Canonical()
	if err != nil {
		return "", err
	}
	return contractDigest("binding", data), nil
}
