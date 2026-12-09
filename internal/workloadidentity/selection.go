// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

// Package workloadidentity defines the initial, disabled workload identity
// contract. It does not authenticate callers, verify device evidence, authorize
// profile use, issue credentials, or implement a protected workload lifecycle.
package workloadidentity

import (
	"errors"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

const (
	AnnotationPrefix  = "workload-identity.cisco.vk/"
	ProfileAnnotation = AnnotationPrefix + "profile"
	ReasonDisabled    = "WorkloadIdentityDisabled"
	ReasonUnavailable = "WorkloadIdentityUnavailable"
)

var (
	ErrDisabled    = errors.New(ReasonDisabled + ": workload identity is disabled")
	ErrUnavailable = errors.New(ReasonUnavailable + ": workload identity integration is not available")
)

// Config reserves the installation gate. The zero value preserves ordinary
// workloads. Enabling is rejected until the authority and protected lifecycle
// are implemented and qualified; it must never silently enable partial support.
type Config struct {
	Enabled bool `json:"enabled" yaml:"enabled"`
}

func (c Config) Validate() error {
	if c.Enabled {
		return ErrUnavailable
	}
	return nil
}

// RejectSelection refuses every reserved annotation, including empty values,
// unknown claims and copied profile selections. Pod metadata cannot grant
// authority. Call this before any forward lifecycle or status-recovery work;
// deletion remains possible. There is intentionally no enabled path in PR1.
func RejectSelection(pod *corev1.Pod) error {
	if pod == nil {
		return nil
	}
	for key := range pod.Annotations {
		if strings.HasPrefix(key, AnnotationPrefix) {
			return ErrDisabled
		}
	}
	return nil
}
