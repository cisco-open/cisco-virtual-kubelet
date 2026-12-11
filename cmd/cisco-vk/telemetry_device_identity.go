// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/util/validation"
)

var errInvalidTelemetryDeviceIdentity = errors.New("invalid telemetry device identity")

const (
	envTelemetryDeviceName      = "CISCO_VK_TELEMETRY_DEVICE_NAME"
	envTelemetryDeviceNamespace = "CISCO_VK_TELEMETRY_DEVICE_NAMESPACE"
	envTelemetryDeviceUID       = "CISCO_VK_TELEMETRY_DEVICE_UID"
)

// telemetryDeviceIdentity describes the observed CiscoDevice, independently
// of the legacy runtime name used for reconciliation and mutation leases.
// Generated workers receive these values from manager-owned Pod annotations.
type telemetryDeviceIdentity struct {
	Name, Namespace, UID string
}

func resolveTelemetryDeviceIdentity(runtime workerRuntimeIdentity) (telemetryDeviceIdentity, error) {
	name, hasName := os.LookupEnv(envTelemetryDeviceName)
	namespace, hasNamespace := os.LookupEnv(envTelemetryDeviceNamespace)
	uid, hasUID := os.LookupEnv(envTelemetryDeviceUID)
	if !hasName && !hasNamespace && !hasUID {
		// Existing standalone workers have no owning CiscoDevice projection.
		// Preserve their configured identity, including an unknown object UID.
		return telemetryDeviceIdentity{Name: runtime.DeviceName, Namespace: runtime.DeviceNamespace, UID: runtime.DeviceUID}, nil
	}
	// An incomplete projection is a configuration error, not evidence that the
	// Node name is the device name. Reject only this telemetry provider stack;
	// callers retain their existing operational identity and startup fallbacks.
	if !hasName || !hasNamespace || !hasUID || name == "" || namespace == "" || uid == "" {
		return telemetryDeviceIdentity{}, fmt.Errorf("%w: requires nonempty %s, %s and %s together", errInvalidTelemetryDeviceIdentity, envTelemetryDeviceName, envTelemetryDeviceNamespace, envTelemetryDeviceUID)
	}
	if len(validation.IsDNS1123Subdomain(name)) != 0 {
		return telemetryDeviceIdentity{}, fmt.Errorf("%w: %s must be a valid Kubernetes object name", errInvalidTelemetryDeviceIdentity, envTelemetryDeviceName)
	}
	if len(validation.IsDNS1123Label(namespace)) != 0 {
		return telemetryDeviceIdentity{}, fmt.Errorf("%w: %s must be a valid Kubernetes namespace", errInvalidTelemetryDeviceIdentity, envTelemetryDeviceNamespace)
	}
	// UIDs are opaque, not inferred from names. Use the runtime identity's size
	// bound without requiring a UUID spelling; never echo bad input into logs.
	if len(uid) > 128 || !utf8.ValidString(uid) || strings.IndexFunc(uid, func(r rune) bool {
		return unicode.IsSpace(r) || !unicode.IsPrint(r)
	}) >= 0 {
		return telemetryDeviceIdentity{}, fmt.Errorf("%w: %s must contain 1-128 bytes of printable non-whitespace characters", errInvalidTelemetryDeviceIdentity, envTelemetryDeviceUID)
	}
	return telemetryDeviceIdentity{Name: name, Namespace: namespace, UID: uid}, nil
}
