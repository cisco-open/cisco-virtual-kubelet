// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package authority

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/hex"

	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity"
)

var oidSAN = asn1.ObjectIdentifier{2, 5, 29, 17}
var oidExtensionRequest = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 14}

func validateCSR(der []byte, b workloadidentity.Binding) error {
	csr, err := x509.ParseCertificateRequest(der)
	if err != nil || csr.CheckSignature() != nil || csr.Version != 0 || !bytes.Equal(csr.RawSubject, []byte{0x30, 0}) ||
		len(csr.URIs) != 1 || csr.URIs[0].String() != b.SPIFFEID || len(csr.DNSNames) != 0 || len(csr.IPAddresses) != 0 || len(csr.EmailAddresses) != 0 ||
		len(csr.Extensions) != 1 || !csr.Extensions[0].Id.Equal(oidSAN) || csr.Extensions[0].Critical {
		return ErrDenied
	}
	key, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok || key.Curve != elliptic.P256() {
		return ErrDenied
	}
	// x509 may ignore unsupported GeneralName choices. Inspect raw SAN bytes to
	// require exactly one URI, and reject every other requested attribute/claim.
	var names asn1.RawValue
	rest, err := asn1.Unmarshal(csr.Extensions[0].Value, &names)
	if err != nil || len(rest) != 0 || names.Class != 0 || names.Tag != 16 || !names.IsCompound {
		return ErrDenied
	}
	var uri asn1.RawValue
	rest, err = asn1.Unmarshal(names.Bytes, &uri)
	if err != nil || len(rest) != 0 || uri.Class != 2 || uri.Tag != 6 || uri.IsCompound || string(uri.Bytes) != b.SPIFFEID {
		return ErrDenied
	}
	var tbs struct {
		Raw        asn1.RawContent
		Version    int
		Subject    asn1.RawValue
		PublicKey  asn1.RawValue
		Attributes []asn1.RawValue `asn1:"tag:0"`
	}
	rest, err = asn1.Unmarshal(csr.RawTBSCertificateRequest, &tbs)
	if err != nil || len(rest) != 0 || len(tbs.Attributes) != 1 {
		return ErrDenied
	}
	var attribute struct {
		ID     asn1.ObjectIdentifier
		Values []asn1.RawValue `asn1:"set"`
	}
	rest, err = asn1.Unmarshal(tbs.Attributes[0].FullBytes, &attribute)
	if err != nil || len(rest) != 0 || !attribute.ID.Equal(oidExtensionRequest) || len(attribute.Values) != 1 {
		return ErrDenied
	}
	csrHash := sha256.Sum256(der)
	spkiHash := sha256.Sum256(csr.RawSubjectPublicKeyInfo)
	if hex.EncodeToString(csrHash[:]) != b.CSRSHA256 || hex.EncodeToString(spkiHash[:]) != b.SPKISHA256 {
		return ErrDenied
	}
	return nil
}
