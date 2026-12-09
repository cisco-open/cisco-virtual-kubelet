// Copyright © 2026 Cisco Systems Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ciskov1 "github.com/cisco/virtual-kubelet-cisco/api/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/managedprotocol"
	configprovider "github.com/cisco/virtual-kubelet-cisco/internal/provider"
	"github.com/cisco/virtual-kubelet-cisco/internal/topology"
	"github.com/cisco/virtual-kubelet-cisco/internal/topologyrollout"
)

// managedTopologyResult tells the CiscoDevice reconciler whether this device
// has entered managed ownership and whether its worker may be reconciled.
type managedTopologyResult struct {
	Managed              bool
	LegacyWorker         bool
	WorkerServiceAccount string
	HoldWorker           bool
	NodeName             string
	Policy               *topologyrollout.ParsedAdminPolicy
	RequeueAfter         time.Duration
}

// managedMaintenanceFenceError reports a rejected maintenance request after
// the manager has durably retained the Node guard and surfaced the topology
// failure. The CiscoDevice reconciler may use this narrow state to repair only
// its manager-authored worker substrate; device-side prerequisites and normal
// topology completion remain blocked until maintenance converges.
type managedMaintenanceFenceError struct {
	cause error
}

func (e *managedMaintenanceFenceError) Error() string {
	return fmt.Sprintf("managed maintenance fence: %v", e.cause)
}

func (e *managedMaintenanceFenceError) Unwrap() error {
	return e.cause
}

func (r *CiscoDeviceReconciler) reconcileManagedTopology(
	ctx context.Context,
	device *ciskov1.CiscoDevice,
) (managedTopologyResult, error) {
	if !r.ManagedTopology {
		if device.Status.NodeIdentity == nil {
			if device.Status.LegacyHandoff == nil {
				isolated, err := r.recoverIsolatedLegacyWorker(ctx, device)
				if err != nil {
					return managedTopologyResult{}, err
				}
				if isolated {
					return managedTopologyResult{LegacyWorker: true, NodeName: resolvedNodeName(device)}, nil
				}
				return managedTopologyResult{}, nil
			}
			return r.reconcileCompletedLegacyHandoff(ctx, device)
		}
		return r.reconcileLegacyWriterHandoff(ctx, device, "ManagedTopologyDisabled")
	}
	// A recorded reverse handoff is a consumed, manager-authenticated request.
	// Configuration rollback or selector re-entry cannot safely resurrect the
	// managed writer midway through the transfer. Finish the durable protocol;
	// a later forward enrollment is allowed only from Complete.
	if handoff := device.Status.LegacyHandoff; handoff != nil && handoff.Phase != ciskov1.DeviceLegacyHandoffComplete {
		if handoff.Phase == ciskov1.DeviceLegacyHandoffSharedWriterPending {
			return r.reconcileCompletedLegacyHandoff(ctx, device)
		}
		if device.Status.NodeIdentity == nil {
			return managedTopologyResult{}, fmt.Errorf("incomplete legacy writer handoff lost its managed Node identity")
		}
		return r.reconcileLegacyWriterHandoff(ctx, device, "LegacyHandoffInProgress")
	}
	if err := validateTopologyWorkerNodeName(device); err != nil {
		if device.Status.NodeIdentity != nil {
			result := managedTopologyResult{Managed: true, NodeName: resolvedNodeName(device)}
			return r.failManagedTopology(ctx, device, result,
				ciskov1.CiscoDeviceConditionTopologyConflict,
				"WorkerIdentityInvalid",
				err.Error(),
			)
		}
		return managedTopologyResult{}, err
	}
	policy, err := topologyrollout.BootstrapAdminPolicy(
		ctx,
		r.Client,
		r.APIReader,
		types.NamespacedName{Namespace: r.TopologyPolicyNamespace, Name: r.TopologyPolicyName},
	)
	if err != nil {
		if device.Status.NodeIdentity != nil {
			result := managedTopologyResult{Managed: true, NodeName: resolvedNodeName(device)}
			return r.failManagedTopology(ctx, device, result,
				ciskov1.CiscoDeviceConditionTopologyConflict,
				"TopologyPolicyUnavailable",
				err.Error(),
			)
		}
		return managedTopologyResult{}, fmt.Errorf("managed topology policy: %w", err)
	}
	if err := r.validateSharedWorkerIdentityPolicy(policy); err != nil {
		return r.failManagedTopology(ctx, device,
			managedTopologyResult{Managed: device.Status.NodeIdentity != nil, NodeName: resolvedNodeName(device)},
			ciskov1.CiscoDeviceConditionTopologyConflict,
			"SharedWorkerIdentityPolicyMismatch",
			err.Error(),
		)
	}

	selected := policy.Selector.Matches(labels.Set(device.Labels))
	wasManaged := device.Status.NodeIdentity != nil
	if selected && device.Spec.Driver == ciskov1.DeviceDriverAP {
		return r.failManagedTopology(ctx, device,
			managedTopologyResult{Managed: wasManaged, NodeName: resolvedNodeName(device)},
			ciskov1.CiscoDeviceConditionTopologyConflict, "WorkerTopologyUnsupported",
			"Catalyst AP app hosting requires a standalone or compatibility worker",
		)
	}
	if selected && !wasManaged && device.Status.LegacyHandoff != nil {
		if device.Status.LegacyHandoff.Phase != ciskov1.DeviceLegacyHandoffComplete {
			return managedTopologyResult{}, fmt.Errorf("legacy writer handoff is incomplete in phase %q", device.Status.LegacyHandoff.Phase)
		}
		if request := strings.TrimSpace(device.Annotations[managedprotocol.AnnotationRequestLegacyHandoff]); request != "" {
			return managedTopologyResult{LegacyWorker: true, WorkerServiceAccount: r.vkServiceAccountName(), NodeName: device.Status.LegacyHandoff.NodeName},
				fmt.Errorf("remove completed %s request before re-enrolling the device into managed topology", managedprotocol.AnnotationRequestLegacyHandoff)
		}
		ready, err := r.prepareCompletedLegacyHandoffForEnrollment(ctx, device)
		if err != nil {
			return managedTopologyResult{}, err
		}
		if !ready {
			return sharedPendingLegacyHandoffResult(device, r.vkServiceAccountName(), true), nil
		}
	}
	if selected && !wasManaged {
		sharedAuthority, err := r.sharedWorkerAuthorityPresent(ctx)
		if err != nil {
			return managedTopologyResult{}, fmt.Errorf("verify shared-worker migration boundary: %w", err)
		}
		if sharedAuthority {
			// Phase zero migrates every old shared writer to a unique, owned
			// legacy identity before any device is admitted into managed mode.
			// This avoids a transition window where a still-valid shared token
			// can bypass per-node admission on a newly managed object.
			return managedTopologyResult{}, nil
		}
	}
	if !selected && !wasManaged {
		if device.Status.LegacyHandoff != nil {
			return r.reconcileCompletedLegacyHandoff(ctx, device)
		}
		// Topology-on steady state has only the two namespace-shared functional
		// identities. A selector miss must not silently manufacture another
		// per-device writer. UID-bound legacy identities remain valid only as a
		// bounded reverse-handoff/migration state recorded in status.
		message := fmt.Sprintf("CiscoDevice %s/%s is excluded by the managed topology fleet selector; no worker or per-device credentials were provisioned", device.Namespace, device.Name)
		return r.failManagedTopology(ctx, device,
			managedTopologyResult{NodeName: resolvedNodeName(device)},
			ciskov1.CiscoDeviceConditionTopologyIncomplete,
			"ManagedFleetSelectorExcluded",
			message,
		)
	}
	result := managedTopologyResult{Managed: true, NodeName: resolvedNodeName(device), Policy: policy}
	if !selected {
		return r.reconcileLegacyWriterHandoff(ctx, device, "ManagedFleetSelectorExit")
	}
	if err := topology.ValidateManagedMaxPods(int64(device.Spec.MaxPods)); err != nil {
		return r.failManagedTopology(ctx, device, result,
			ciskov1.CiscoDeviceConditionTopologyIncomplete,
			"ManagedCapacityInvalid",
			err.Error(),
		)
	}
	if _, err := r.validateManagedPhysicalIdentity(ctx, device, policy); err != nil {
		return r.failManagedTopology(ctx, device, result,
			ciskov1.CiscoDeviceConditionTopologyConflict,
			"PhysicalIdentityConflict",
			err.Error(),
		)
	}
	if r.AggregatorEnabled {
		return r.failManagedTopology(ctx, device, result,
			ciskov1.CiscoDeviceConditionTopologyConflict,
			"WorkerTopologyUnsupported",
			"managed topology currently requires a per-device worker; disable the config aggregator for this device fleet",
		)
	}

	sourceLabels, err := managedProjectionLabels(device, policy)
	if err != nil {
		return r.failManagedTopology(ctx, device, result,
			ciskov1.CiscoDeviceConditionTopologyIncomplete,
			"InvalidTopology",
			err.Error(),
		)
	}
	projectionSpec := device.Spec.DeepCopy()
	projectionSpec.Labels = sourceLabels
	projectionSpec.Region = ""
	projectionSpec.Zone = ""
	desired, err := configprovider.GetInitialNodeSpecWithTopologyMode(result.NodeName, projectionSpec, topology.ProjectionModeManaged)
	if err != nil {
		return r.failManagedTopology(ctx, device, result,
			ciskov1.CiscoDeviceConditionTopologyConflict,
			"ProjectionRejected",
			err.Error(),
		)
	}

	projectionHash, err := topologyProjectionHash(desired.Labels)
	if err != nil {
		return r.failManagedTopology(ctx, device, result,
			ciskov1.CiscoDeviceConditionTopologyConflict, "ProjectionHashFailed", err.Error())
	}
	if prior := device.Status.TopologyProjection; prior != nil && prior.EffectiveLabelHash != projectionHash {
		if lock := device.Status.TopologyLock; lock != nil {
			return r.failManagedTopology(ctx, device, result,
				ciskov1.CiscoDeviceConditionTopologyConflict,
				"ReclassificationLocked",
				fmt.Sprintf("topology projection is locked by rollout %s/%s reservation %s until exact settlement", lock.CampaignNamespace, lock.CampaignName, lock.ReservationID),
			)
		}
		if session := device.Status.MaintenanceSession; session != nil && session.Phase != ciskov1.DeviceMaintenanceSessionSettled {
			return r.failManagedTopology(ctx, device, result,
				ciskov1.CiscoDeviceConditionTopologyConflict,
				"ReclassificationMaintenanceActive",
				fmt.Sprintf("topology projection remains unchanged while maintenance session %s is %s", session.SessionToken, session.Phase),
			)
		}
		if device.Annotations[managedprotocol.AnnotationReclassifyFrom] != prior.EffectiveLabelHash {
			return r.failManagedTopology(ctx, device, result,
				ciskov1.CiscoDeviceConditionTopologyConflict,
				"ReclassificationApprovalRequired",
				fmt.Sprintf("topology changed from %s to %s; guard is retained until annotation %s names the prior hash", prior.EffectiveLabelHash, projectionHash, managedprotocol.AnnotationReclassifyFrom),
			)
		}
	}

	node, err := r.reserveManagedNode(ctx, device, desired.Labels, projectionHash)
	if err != nil {
		return r.failManagedTopology(ctx, device, result,
			ciskov1.CiscoDeviceConditionNodeIdentityReady,
			"NodeIdentityConflict",
			err.Error(),
		)
	}
	if err := r.repairManagedWorkerBindings(ctx, device); err != nil {
		return r.failManagedTopology(ctx, device, result,
			ciskov1.CiscoDeviceConditionTopologyConflict, "WorkerBindingRepairFailed", err.Error())
	}
	// Binding repair patches Node metadata through the uncached reader. Refresh
	// this object before validating the maintenance fence or patching projection.
	if err := r.reader().Get(ctx, client.ObjectKeyFromObject(node), node); err != nil {
		return result, err
	}
	if err := r.ensureManagedWorkerLeases(ctx, device, node); err != nil {
		return r.failManagedTopology(ctx, device, result,
			ciskov1.CiscoDeviceConditionTopologyConflict,
			"WorkerLeaseConflict",
			err.Error(),
		)
	}
	maintenanceDecision := r.resolveManagedMaintenance(ctx, device, node)
	if err := r.reconcileManagedNodeMetadata(ctx, device, node, desired.Labels, policy, projectionHash, maintenanceDecision); err != nil {
		return r.failManagedTopology(ctx, device, result,
			ciskov1.CiscoDeviceConditionTopologyConflict, "NodeProjectionFailed", err.Error())
	}
	if err := r.patchManagedTopologyStatus(ctx, device, node, projectionHash, maintenanceDecision); err != nil {
		return r.failManagedTopology(ctx, device, result,
			ciskov1.CiscoDeviceConditionTopologyConflict, "TopologyStatusFailed", err.Error())
	}
	if maintenanceDecision.err != nil {
		recoveryAllowed, recoveryErr := r.managedCancellationWorkerRecoveryReady(ctx, device, node)
		if recoveryErr != nil || !recoveryAllowed {
			message := maintenanceDecision.err.Error()
			if recoveryErr != nil {
				message = errors.Join(maintenanceDecision.err, recoveryErr).Error()
			}
			return r.failManagedTopology(ctx, device, result,
				ciskov1.CiscoDeviceConditionTopologyConflict, "MaintenanceFenceFailed", message)
		}
		// A replacement worker may be the only actor able to acknowledge a
		// cancellation and retire an unused mutation Lease. Keep every scheduling
		// and maintenance fence fail-closed. This path is reachable only for an
		// exact, manager-cancelled, pre-mutation drain recovery; distinguish the
		// successfully persisted failure so Reconcile can repair only the
		// manager-authored worker substrate and its exact revision proof.
		guardErr := r.guardBoundNode(ctx, device)
		statusErr := r.recordTopologyFailure(ctx, device,
			ciskov1.CiscoDeviceConditionTopologyConflict, "MaintenanceFenceFailed", maintenanceDecision.err.Error())
		if writeErr := errors.Join(guardErr, statusErr); writeErr != nil {
			return result, errors.Join(maintenanceDecision.err, writeErr)
		}
		return result, &managedMaintenanceFenceError{cause: maintenanceDecision.err}
	}
	return result, nil
}

func (r *CiscoDeviceReconciler) validateSharedWorkerIdentityPolicy(policy *topologyrollout.ParsedAdminPolicy) error {
	if policy == nil {
		return fmt.Errorf("managed topology policy is unavailable")
	}
	configuredApp := r.appHostingServiceAccountName()
	configuredNetwork := r.networkManagementServiceAccountName()
	if policy.Config.AppHostingServiceAccountName != configuredApp {
		return fmt.Errorf("configured app-hosting ServiceAccount %q differs from topology policy identity lock %q",
			configuredApp, policy.Config.AppHostingServiceAccountName)
	}
	if policy.Config.NetworkManagementServiceAccountName != configuredNetwork {
		return fmt.Errorf("configured network-management ServiceAccount %q differs from topology policy identity lock %q",
			configuredNetwork, policy.Config.NetworkManagementServiceAccountName)
	}
	if policy.Config.ConfigLeaseNamespace != r.LeaseNamespace {
		return fmt.Errorf("configured config Lease namespace %q differs from topology policy identity lock %q",
			r.LeaseNamespace, policy.Config.ConfigLeaseNamespace)
	}
	return nil
}

// failManagedTopology makes the scheduling guard the first invariant on every
// managed-path failure. Status is diagnostic; it must never be the only fence.
// Join preserves a guard write/CAS failure alongside the primary condition so
// reconciliation retries until both the taint and status are durable.
func (r *CiscoDeviceReconciler) failManagedTopology(
	ctx context.Context,
	device *ciskov1.CiscoDevice,
	result managedTopologyResult,
	conditionType, reason, message string,
) (managedTopologyResult, error) {
	guardErr := r.guardBoundNode(ctx, device)
	statusErr := r.patchTopologyFailure(ctx, device, conditionType, reason, message)
	return result, errors.Join(guardErr, statusErr)
}

func resolvedNodeName(device *ciskov1.CiscoDevice) string {
	if name := strings.TrimSpace(device.Spec.NodeName); name != "" {
		return name
	}
	return device.Name
}

// validateTopologyWorkerNodeName preserves an exact, lookup-free admission
// binding between a shared app worker's bound Pod identity and the Node it may
// update. spec.nodeName already has the 63-byte boundary and DNS-subdomain
// grammar. The explicit check covers the legacy compatibility case where an
// omitted spec.nodeName inherits a CiscoDevice metadata.name of up to 253
// bytes, which cannot be losslessly embedded alongside protocol and
// incarnation identity in managed object names of the same maximum size.
func validateTopologyWorkerNodeName(device *ciskov1.CiscoDevice) error {
	name := resolvedNodeName(device)
	if len(name) > 63 {
		return fmt.Errorf("managed topology requires resolved Node name %q to be a DNS subdomain of at most 63 bytes; recreate the CiscoDevice with an explicit spec.nodeName", name)
	}
	if problems := validation.IsDNS1123Subdomain(name); len(problems) != 0 {
		return fmt.Errorf("managed topology requires resolved Node name %q to be a DNS subdomain of at most 63 bytes: %s; recreate the CiscoDevice with an explicit spec.nodeName", name, strings.Join(problems, "; "))
	}
	return nil
}

func managedProjectionLabels(device *ciskov1.CiscoDevice, policy *topologyrollout.ParsedAdminPolicy) (map[string]string, error) {
	for _, key := range policy.Config.RequiredTopologyKeys {
		value, ok := device.Labels[key]
		if !ok || strings.TrimSpace(value) == "" {
			return nil, fmt.Errorf("required topology label %q is missing", key)
		}
	}

	projectedKeys := make(map[string]struct{}, len(policy.Config.ProjectedTopologyKeys))
	for _, key := range policy.Config.ProjectedTopologyKeys {
		projectedKeys[key] = struct{}{}
	}

	// Preserve ordinary legacy spec.labels for one compatibility period. Stable
	// topology is different: it may be projected only through the administrator
	// allowlist and metadata labels remain the required authority.
	source := make(map[string]string, len(device.Spec.Labels)+len(projectedKeys))
	legacyTopology := map[string]string{}
	for key, value := range device.Spec.Labels {
		isTopology := key == corev1.LabelTopologyRegion || key == corev1.LabelTopologyZone ||
			strings.HasPrefix(key, topology.CiscoTopologyLabelPrefix)
		if !isTopology {
			source[key] = value
			continue
		}
		if _, allowed := projectedKeys[key]; !allowed {
			return nil, fmt.Errorf("legacy spec.labels[%q] is scheduling topology but is not in projectedTopologyKeys", key)
		}
		legacyTopology[key] = value
	}
	for key, value := range map[string]string{
		corev1.LabelTopologyRegion: device.Spec.Region,
		corev1.LabelTopologyZone:   device.Spec.Zone,
	} {
		if value == "" {
			continue
		}
		if _, allowed := projectedKeys[key]; !allowed {
			return nil, fmt.Errorf("legacy %s is set but that key is not in projectedTopologyKeys", key)
		}
		if prior := legacyTopology[key]; prior != "" && prior != value {
			return nil, fmt.Errorf("legacy %s sources conflict: %q and %q", key, prior, value)
		}
		legacyTopology[key] = value
	}

	for _, key := range policy.Config.ProjectedTopologyKeys {
		value := device.Labels[key]
		if problems := validation.IsValidLabelValue(value); len(problems) > 0 {
			return nil, fmt.Errorf("topology label %q is invalid: %s", key, strings.Join(problems, "; "))
		}
		if oldValue := legacyTopology[key]; oldValue != "" && oldValue != value {
			return nil, fmt.Errorf("legacy topology %s value %q conflicts with authoritative metadata label %q", key, oldValue, value)
		}
		source[key] = value
	}
	return source, nil
}

func topologyProjectionHash(projected map[string]string) (string, error) {
	data, err := json.Marshal(projected)
	if err != nil {
		return "", fmt.Errorf("encode topology projection: %w", err)
	}
	digest := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(digest[:]), nil
}

func (r *CiscoDeviceReconciler) reserveManagedNode(
	ctx context.Context,
	device *ciskov1.CiscoDevice,
	projected map[string]string,
	projectionHash string,
) (*corev1.Node, error) {
	name := resolvedNodeName(device)
	workerUsername := fmt.Sprintf("system:serviceaccount:%s:%s", device.Namespace, r.appHostingServiceAccountName())
	networkWorkerUsername := fmt.Sprintf("system:serviceaccount:%s:%s", device.Namespace, r.networkManagementServiceAccountName())
	binding := map[string]string{
		managedprotocol.AnnotationManaged:               "true",
		managedprotocol.AnnotationDeviceNamespace:       device.Namespace,
		managedprotocol.AnnotationDeviceName:            device.Name,
		managedprotocol.AnnotationDeviceUID:             string(device.UID),
		managedprotocol.AnnotationWorkerUsername:        workerUsername,
		managedprotocol.AnnotationAppWorkerUsername:     workerUsername,
		managedprotocol.AnnotationNetworkWorkerUsername: networkWorkerUsername,
		managedprotocol.AnnotationWorkerProtocol:        managedprotocol.Version,
		managedprotocol.AnnotationProjectedKeys:         encodeStringSet(mapKeys(projected)),
		managedprotocol.AnnotationProjectionHash:        projectionHash,
	}
	desiredTaints := append([]corev1.Taint(nil), device.Spec.Taints...)
	desiredTaints = upsertTaint(desiredTaints, topologyInitializationTaint())
	binding[managedprotocol.AnnotationManagedTaints] = encodeManagedTaints(desiredTaints)

	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: cloneLabels(projected), Annotations: binding}}
	node.Spec.Taints = desiredTaints
	if err := r.Create(ctx, node); err == nil {
		return r.bindCreatedNodeUID(ctx, node)
	} else if !apierrors.IsAlreadyExists(err) {
		return nil, fmt.Errorf("reserve managed Node %q: %w", name, err)
	}

	if err := r.Get(ctx, types.NamespacedName{Name: name}, node); err != nil {
		return nil, fmt.Errorf("read existing Node %q: %w", name, err)
	}
	if managedNodeMatchesDevice(node, device) {
		if boundUID := node.Annotations[managedprotocol.AnnotationNodeUID]; boundUID != "" && boundUID != string(node.UID) {
			return nil, fmt.Errorf("Node %q binding names stale UID %q (current %q)", name, boundUID, node.UID)
		}
		if node.Annotations[managedprotocol.AnnotationNodeUID] == "" {
			return r.bindCreatedNodeUID(ctx, node)
		}
		return node, nil
	}
	handoffAdoption := completedLegacyHandoffMatchesNode(device, node)
	if device.Annotations[managedprotocol.AnnotationAdoptNodeUID] != string(node.UID) && !handoffAdoption {
		return nil, fmt.Errorf("Node %q already exists without this device binding; set %s=%s only after reviewing that exact legacy Node", name, managedprotocol.AnnotationAdoptNodeUID, node.UID)
	}
	if node.Labels[topology.LabelType] != topology.TypeVirtualKubelet {
		return nil, fmt.Errorf("Node %q is not an adoptable Cisco virtual-kubelet Node", name)
	}
	before := node.DeepCopy()
	if node.Annotations == nil {
		node.Annotations = map[string]string{}
	}
	for key, value := range binding {
		node.Annotations[key] = value
	}
	node.Annotations[managedprotocol.AnnotationNodeUID] = string(node.UID)
	if err := r.Patch(ctx, node, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
		return nil, fmt.Errorf("adopt legacy Node %q: %w", name, err)
	}
	return node, nil
}

func (r *CiscoDeviceReconciler) bindCreatedNodeUID(ctx context.Context, node *corev1.Node) (*corev1.Node, error) {
	before := node.DeepCopy()
	if node.Annotations == nil {
		node.Annotations = map[string]string{}
	}
	node.Annotations[managedprotocol.AnnotationNodeUID] = string(node.UID)
	if err := r.Patch(ctx, node, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
		return nil, fmt.Errorf("bind managed Node %q UID: %w", node.Name, err)
	}
	return node, nil
}

func managedNodeMatchesDevice(node *corev1.Node, device *ciskov1.CiscoDevice) bool {
	return node.Annotations[managedprotocol.AnnotationManaged] == "true" &&
		node.Annotations[managedprotocol.AnnotationDeviceNamespace] == device.Namespace &&
		node.Annotations[managedprotocol.AnnotationDeviceName] == device.Name &&
		node.Annotations[managedprotocol.AnnotationDeviceUID] == string(device.UID)
}

func (r *CiscoDeviceReconciler) reconcileManagedNodeMetadata(
	ctx context.Context,
	device *ciskov1.CiscoDevice,
	node *corev1.Node,
	desiredLabels map[string]string,
	policy *topologyrollout.ParsedAdminPolicy,
	projectionHash string,
	maintenance managedMaintenanceDecision,
) error {
	before := node.DeepCopy()
	if node.Labels == nil {
		node.Labels = map[string]string{}
	}
	ownedKeys := decodeStringSet(node.Annotations[managedprotocol.AnnotationProjectedKeys])
	for _, key := range policy.Config.ProjectedTopologyKeys {
		ownedKeys[key] = struct{}{}
	}
	for _, key := range []string{corev1.LabelHostname, topology.LabelPlatform, topology.LabelProvider, topology.LabelType} {
		ownedKeys[key] = struct{}{}
	}
	for key := range ownedKeys {
		if _, keep := desiredLabels[key]; !keep {
			delete(node.Labels, key)
		}
	}
	for key, value := range desiredLabels {
		node.Labels[key] = value
	}

	priorManagedTaints := decodeManagedTaints(node.Annotations[managedprotocol.AnnotationManagedTaints])
	// The initialization guard is manager-reserved. Older failure handling
	// could add it without recording the ownership marker, so consume that
	// exact legacy state before rebuilding the desired managed taints. Never
	// remove an unrelated operator taint.
	node.Spec.Taints = deleteTaint(node.Spec.Taints, taintIdentity(topologyInitializationTaint()))
	for identity := range priorManagedTaints {
		// A PDB-drain maintenance taint has its own session-bound ownership
		// marker. Defer that identity to reconcileManagedDrainTaint so a lost
		// marker or a late operator taint can never be adopted and removed via
		// the broader projection-owned set.
		if maintenance.drain != nil && identity == taintIdentity(maintenanceGuardTaint()) {
			continue
		}
		node.Spec.Taints = deleteTaint(node.Spec.Taints, identity)
	}
	managedTaints := append([]corev1.Taint(nil), device.Spec.Taints...)
	projectionChanged := device.Status.TopologyProjection == nil || device.Status.TopologyProjection.EffectiveLabelHash != projectionHash
	physicalIdentity := managedPhysicalIdentityState(device, node)
	if projectionChanged || !managedWorkerReadyForProjection(node, device.Status.TopologyProjection) || !physicalIdentity.ready {
		managedTaints = upsertTaint(managedTaints, topologyInitializationTaint())
	}
	if maintenance.drain != nil {
		var err error
		managedTaints, err = reconcileManagedDrainTaint(node, priorManagedTaints, managedTaints, maintenance)
		if err != nil {
			return err
		}
	} else if maintenance.guard {
		// The legacy software-mutation path retains its established projection
		// ownership behavior.
		managedTaints = upsertTaint(managedTaints, maintenanceGuardTaint())
	}
	for _, taint := range managedTaints {
		node.Spec.Taints = upsertTaint(node.Spec.Taints, taint)
	}

	if node.Annotations == nil {
		node.Annotations = map[string]string{}
	}
	if err := sanitizeVirtualKubeletLastAppliedMetadata(node); err != nil {
		return fmt.Errorf("sanitize legacy Virtual Kubelet metadata for Node %q: %w", node.Name, err)
	}
	node.Annotations[managedprotocol.AnnotationManaged] = "true"
	node.Annotations[managedprotocol.AnnotationDeviceNamespace] = device.Namespace
	node.Annotations[managedprotocol.AnnotationDeviceName] = device.Name
	node.Annotations[managedprotocol.AnnotationDeviceUID] = string(device.UID)
	node.Annotations[managedprotocol.AnnotationNodeUID] = string(node.UID)
	appWorkerUsername := fmt.Sprintf("system:serviceaccount:%s:%s", device.Namespace, r.appHostingServiceAccountName())
	networkWorkerUsername := fmt.Sprintf("system:serviceaccount:%s:%s", device.Namespace, r.networkManagementServiceAccountName())
	node.Annotations[managedprotocol.AnnotationWorkerUsername] = appWorkerUsername
	node.Annotations[managedprotocol.AnnotationAppWorkerUsername] = appWorkerUsername
	node.Annotations[managedprotocol.AnnotationNetworkWorkerUsername] = networkWorkerUsername
	node.Annotations[managedprotocol.AnnotationWorkerProtocol] = managedprotocol.Version
	node.Annotations[managedprotocol.AnnotationProjectedKeys] = encodeStringSet(mapKeys(desiredLabels))
	node.Annotations[managedprotocol.AnnotationProjectionHash] = projectionHash
	node.Annotations[managedprotocol.AnnotationManagedTaints] = encodeManagedTaints(managedTaints)
	if err := reconcileManagedDrainCordon(node, maintenance); err != nil {
		return err
	}
	if equalitySemanticNodeMetadata(before, node) {
		return nil
	}
	if err := r.Patch(ctx, node, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("project managed Node %q metadata: %w", node.Name, err)
	}
	return nil
}

// sanitizeVirtualKubeletLastAppliedMetadata completes the managed writer
// handoff. Upstream Virtual Kubelet uses this annotation as the old side of a
// three-way status patch; retaining labels from a legacy worker would make the
// new status-only worker attempt to delete the manager's projection.
func sanitizeVirtualKubeletLastAppliedMetadata(node *corev1.Node) error {
	if node == nil || node.Annotations == nil {
		return nil
	}
	if _, exists := node.Annotations[managedprotocol.VirtualKubeletLastAppliedObjectMeta]; !exists {
		return nil
	}
	safe := metav1.ObjectMeta{
		Namespace:   node.Namespace,
		Name:        node.Name,
		UID:         node.UID,
		Labels:      map[string]string{},
		Annotations: map[string]string{},
	}
	encoded, err := json.Marshal(safe)
	if err != nil {
		return err
	}
	node.Annotations[managedprotocol.VirtualKubeletLastAppliedObjectMeta] = string(encoded)
	return nil
}

func equalitySemanticNodeMetadata(a, b *corev1.Node) bool {
	return mapsEqual(a.Labels, b.Labels) && mapsEqual(a.Annotations, b.Annotations) &&
		taintsEqual(a.Spec.Taints, b.Spec.Taints) && a.Spec.Unschedulable == b.Spec.Unschedulable
}

func (r *CiscoDeviceReconciler) patchManagedTopologyStatus(
	ctx context.Context,
	device *ciskov1.CiscoDevice,
	node *corev1.Node,
	hash string,
	maintenance managedMaintenanceDecision,
) error {
	if device == nil || node == nil {
		return fmt.Errorf("managed topology status requires a device and Node")
	}
	deviceKey := client.ObjectKeyFromObject(device)
	nodeKey := client.ObjectKeyFromObject(node)
	attempt := 0
	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		current := device.DeepCopy()
		currentNode := node.DeepCopy()
		if attempt > 0 {
			if err := r.reader().Get(ctx, deviceKey, current); err != nil {
				return err
			}
			if err := r.reader().Get(ctx, nodeKey, currentNode); err != nil {
				return err
			}
		}
		attempt++
		if err := r.patchManagedTopologyStatusOnce(ctx, current, currentNode, hash, maintenance); err != nil {
			return err
		}
		*device = *current
		*node = *currentNode
		return nil
	})
}

func (r *CiscoDeviceReconciler) patchManagedTopologyStatusOnce(
	ctx context.Context,
	device *ciskov1.CiscoDevice,
	node *corev1.Node,
	hash string,
	maintenance managedMaintenanceDecision,
) error {
	before := device.DeepCopy()
	physicalObservation := managedPhysicalIdentityState(device, node)
	physicalIdentity, err := topology.CanonicalPhysicalIdentity(device.Spec.PhysicalIdentity)
	if err != nil {
		return fmt.Errorf("bind managed physical identity: %w", err)
	}
	applyManagedMaintenanceStatus(device, maintenance)
	sourceVersion := device.ResourceVersion
	lastSuccessful := metav1.NewTime(r.now())
	if current := device.Status.TopologyProjection; current != nil && current.EffectiveLabelHash == hash {
		sourceVersion = current.SourceResourceVersion
		lastSuccessful = current.LastSuccessfulTime
	}
	device.Status.NodeIdentity = &ciskov1.DeviceNodeIdentityStatus{
		NodeName:         node.Name,
		NodeUID:          string(node.UID),
		DeviceUID:        string(device.UID),
		PhysicalIdentity: physicalIdentity,
	}
	device.Status.TopologyProjection = &ciskov1.DeviceTopologyProjectionStatus{
		EffectiveLabelHash:    hash,
		SourceResourceVersion: sourceVersion,
		LastSuccessfulTime:    lastSuccessful,
	}
	// A new managed binding completes the forward handoff from an isolated
	// legacy worker. Never erase an in-flight reverse protocol: configuration
	// rollback must finish that protocol before a fresh forward enrollment.
	if device.Status.LegacyHandoff != nil {
		if device.Status.LegacyHandoff.Phase != ciskov1.DeviceLegacyHandoffComplete {
			return fmt.Errorf("cannot replace legacy handoff in phase %q with a managed binding", device.Status.LegacyHandoff.Phase)
		}
		device.Status.LegacyHandoff = nil
	}
	meta.SetStatusCondition(&device.Status.Conditions, metav1.Condition{
		Type: ciskov1.CiscoDeviceConditionNodeIdentityReady, Status: metav1.ConditionTrue,
		Reason: "UIDBound", Message: "Node name and UID are bound to this CiscoDevice incarnation",
		ObservedGeneration: device.Generation,
	})
	projectionCurrent := before.Status.TopologyProjection != nil &&
		before.Status.TopologyProjection.EffectiveLabelHash == hash
	workerReady := projectionCurrent && managedWorkerReadyForProjection(node, before.Status.TopologyProjection)
	initializationGuardActive := hasTaintIdentity(node.Spec.Taints, taintIdentity(topologyInitializationTaint()))
	topologyReady := workerReady && physicalObservation.ready && !initializationGuardActive
	topologyReadyStatus := metav1.ConditionFalse
	topologyReadyReason := "ManagedWriterHandoffPending"
	topologyReadyMessage := "managed worker has not acknowledged the current topology projection"
	if topologyReady {
		topologyReadyStatus = metav1.ConditionTrue
		topologyReadyReason = "ProjectionComplete"
		topologyReadyMessage = "required topology is projected and the live physical identity is verified"
	} else if workerReady && physicalObservation.ready && initializationGuardActive {
		topologyReadyReason = "InitializationGuardActive"
		topologyReadyMessage = "the manager-reserved initialization guard still prevents scheduling"
	} else if workerReady {
		topologyReadyReason = physicalObservation.reason
		topologyReadyMessage = physicalObservation.message
	}
	meta.SetStatusCondition(&device.Status.Conditions, metav1.Condition{
		Type: ciskov1.CiscoDeviceConditionTopologyReady, Status: topologyReadyStatus,
		Reason: topologyReadyReason, Message: truncateTopologyMessage(topologyReadyMessage),
		ObservedGeneration: device.Generation,
	})
	meta.SetStatusCondition(&device.Status.Conditions, metav1.Condition{
		Type: ciskov1.CiscoDeviceConditionTopologyIncomplete, Status: metav1.ConditionFalse,
		Reason: "ProjectionComplete", Message: "all required topology labels are present",
		ObservedGeneration: device.Generation,
	})
	conflictStatus := metav1.ConditionFalse
	conflictReason := "ProjectionComplete"
	conflictMessage := "no topology ownership conflict is present"
	if physicalObservation.conflict {
		conflictStatus = metav1.ConditionTrue
		conflictReason = physicalObservation.reason
		conflictMessage = physicalObservation.message
	}
	meta.SetStatusCondition(&device.Status.Conditions, metav1.Condition{
		Type: ciskov1.CiscoDeviceConditionTopologyConflict, Status: conflictStatus,
		Reason: conflictReason, Message: truncateTopologyMessage(conflictMessage),
		ObservedGeneration: device.Generation,
	})
	newBinding := before.Status.NodeIdentity == nil ||
		before.Status.NodeIdentity.DeviceUID != string(device.UID) ||
		before.Status.NodeIdentity.NodeUID != string(node.UID)
	if newBinding {
		// Status is not manager-only until NodeIdentity is established. Never
		// adopt pre-binding health or worker-revision evidence supplied through
		// that compatibility window, even if its source fields happen to match.
		// A later reconciliation must observe the now manager-owned sources before
		// rollout admission can use them.
		device.Status.HealthObservation = nil
		device.Status.WorkerRevision = nil
		device.Status.NetworkWorkerRevision = nil
	} else {
		if err := refreshManagedHealthObservation(device, node, r.now(),
			ciskov1.CiscoDeviceConditionNodeIdentityReady,
			ciskov1.CiscoDeviceConditionTopologyReady,
		); err != nil {
			return fmt.Errorf("record managed health observation: %w", err)
		}
	}
	if statusesEqual(before.Status, device.Status) {
		return nil
	}
	if err := r.Status().Patch(ctx, device,
		client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("record managed topology status: %w", err)
	}
	return nil
}

type deviceHealthDigest struct {
	Phase      string             `json:"phase"`
	Conditions []metav1.Condition `json:"conditions"`
}

func deviceConditionsHash(device *ciskov1.CiscoDevice) (string, error) {
	if device == nil {
		return "", fmt.Errorf("CiscoDevice is nil")
	}
	conditions := append([]metav1.Condition(nil), device.Status.Conditions...)
	sort.Slice(conditions, func(i, j int) bool { return conditions[i].Type < conditions[j].Type })
	encoded, err := json.Marshal(deviceHealthDigest{Phase: device.Status.Phase, Conditions: conditions})
	if err != nil {
		return "", fmt.Errorf("encode device health conditions: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(digest[:]), nil
}

func refreshManagedHealthObservation(
	device *ciskov1.CiscoDevice,
	node *corev1.Node,
	now time.Time,
	observedConditionTypes ...string,
) error {
	ready := managedNodeReadyCondition(node)
	if ready == nil || ready.LastHeartbeatTime.IsZero() {
		device.Status.HealthObservation = nil
		return nil
	}
	conditionsHash, err := deviceConditionsHash(device)
	if err != nil {
		return err
	}
	current := device.Status.HealthObservation
	if current == nil {
		current = &ciskov1.DeviceHealthObservationStatus{}
		device.Status.HealthObservation = current
	}
	changed := current.DeviceConditionsHash != conditionsHash ||
		!current.NodeReadyHeartbeatTime.Time.Equal(ready.LastHeartbeatTime.Time)
	if changed {
		current.NodeReadyHeartbeatTime = ready.LastHeartbeatTime
		current.DeviceConditionsHash = conditionsHash
	}
	if observeManagedDeviceConditions(device, now, observedConditionTypes...) {
		changed = true
	}
	if changed || current.ObservedAt.IsZero() {
		current.ObservedAt = metav1.NewTime(now)
	}
	return nil
}

const managedConditionProbeInterval = 30 * time.Second

func observeManagedDeviceConditions(device *ciskov1.CiscoDevice, now time.Time, conditionTypes ...string) bool {
	if device == nil || device.Status.HealthObservation == nil {
		return false
	}
	changed := false
	observations := device.Status.HealthObservation.ConditionObservations
	for _, conditionType := range conditionTypes {
		condition := meta.FindStatusCondition(device.Status.Conditions, conditionType)
		index := -1
		for i := range observations {
			if observations[i].Type == conditionType {
				index = i
				break
			}
		}
		if condition == nil {
			if index >= 0 {
				observations = append(observations[:index], observations[index+1:]...)
				changed = true
			}
			continue
		}
		desired := ciskov1.DeviceConditionObservationStatus{
			Type: condition.Type, Status: condition.Status,
			ObservedGeneration: condition.ObservedGeneration,
			ObservedAt:         metav1.NewTime(now),
		}
		if index >= 0 {
			existing := observations[index]
			sourceUnchanged := existing.Status == desired.Status &&
				existing.ObservedGeneration == desired.ObservedGeneration
			if sourceUnchanged && !existing.ObservedAt.IsZero() && !now.Before(existing.ObservedAt.Time) &&
				now.Sub(existing.ObservedAt.Time) < managedConditionProbeInterval {
				continue
			}
			observations[index] = desired
		} else {
			observations = append(observations, desired)
		}
		changed = true
	}
	if changed {
		sort.Slice(observations, func(i, j int) bool { return observations[i].Type < observations[j].Type })
		device.Status.HealthObservation.ConditionObservations = observations
	}
	return changed
}

func managedNodeReadyCondition(node *corev1.Node) *corev1.NodeCondition {
	if node == nil {
		return nil
	}
	for i := range node.Status.Conditions {
		if node.Status.Conditions[i].Type == corev1.NodeReady {
			return &node.Status.Conditions[i]
		}
	}
	return nil
}

func statusesEqual(a, b ciskov1.DeviceStatus) bool {
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return string(left) == string(right)
}

func (r *CiscoDeviceReconciler) patchTopologyFailure(
	ctx context.Context,
	device *ciskov1.CiscoDevice,
	conditionType, reason, message string,
) error {
	if err := r.recordTopologyFailure(ctx, device, conditionType, reason, message); err != nil {
		return err
	}
	return fmt.Errorf("%s: %s", reason, message)
}

func (r *CiscoDeviceReconciler) recordTopologyFailure(
	ctx context.Context,
	device *ciskov1.CiscoDevice,
	conditionType, reason, message string,
) error {
	if err := r.updateManagedDeviceStatusWithRetry(ctx, device, func(current *ciskov1.CiscoDevice) error {
		meta.SetStatusCondition(&current.Status.Conditions, metav1.Condition{
			Type: conditionType, Status: metav1.ConditionTrue, Reason: reason,
			Message: truncateTopologyMessage(message), ObservedGeneration: current.Generation,
		})
		meta.SetStatusCondition(&current.Status.Conditions, metav1.Condition{
			Type: ciskov1.CiscoDeviceConditionTopologyReady, Status: metav1.ConditionFalse,
			Reason: reason, Message: truncateTopologyMessage(message), ObservedGeneration: current.Generation,
		})
		return nil
	}); err != nil {
		return fmt.Errorf("record managed topology failure: %w", err)
	}
	return nil
}

func (r *CiscoDeviceReconciler) guardBoundNode(ctx context.Context, device *ciskov1.CiscoDevice) error {
	if device.Status.NodeIdentity == nil {
		return nil
	}
	var node corev1.Node
	if err := r.reader().Get(ctx, types.NamespacedName{Name: device.Status.NodeIdentity.NodeName}, &node); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !managedNodeMatchesDevice(&node, device) || string(node.UID) != device.Status.NodeIdentity.NodeUID {
		return fmt.Errorf("cannot guard Node %q: its current UID or managed device binding differs from status", node.Name)
	}
	before := node.DeepCopy()
	guard := topologyInitializationTaint()
	node.Spec.Taints = upsertTaint(node.Spec.Taints, guard)
	if node.Annotations == nil {
		node.Annotations = map[string]string{}
	}
	managedTaints := decodeManagedTaints(node.Annotations[managedprotocol.AnnotationManagedTaints])
	managedTaints[taintIdentity(guard)] = struct{}{}
	managedTaintIDs := make([]string, 0, len(managedTaints))
	for identity := range managedTaints {
		managedTaintIDs = append(managedTaintIDs, identity)
	}
	sort.Strings(managedTaintIDs)
	node.Annotations[managedprotocol.AnnotationManagedTaints] = strings.Join(managedTaintIDs, ",")
	if equalitySemanticNodeMetadata(before, &node) {
		return nil
	}
	return r.Patch(ctx, &node, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
}

func topologyInitializationTaint() corev1.Taint {
	return corev1.Taint{Key: managedprotocol.TopologyInitializingTaint, Value: "true", Effect: corev1.TaintEffectNoSchedule}
}

func nodeReady(node *corev1.Node) bool {
	for _, condition := range node.Status.Conditions {
		if condition.Type == corev1.NodeReady {
			return condition.Status == corev1.ConditionTrue
		}
	}
	return false
}

// managedWorkerReadyForProjection is the versioned writer-handoff proof. An
// adopted legacy Node may already be Ready, so readiness alone cannot permit
// scheduling. The protocol condition can be written only by the Node's bound
// status-only ServiceAccount, and its heartbeat must post-date establishment
// of the current projection to reject a stale condition after reclassification.
func managedWorkerReadyForProjection(node *corev1.Node, projection *ciskov1.DeviceTopologyProjectionStatus) bool {
	if node == nil || projection == nil || projection.LastSuccessfulTime.IsZero() || !nodeReady(node) {
		return false
	}
	for i := range node.Status.Conditions {
		condition := &node.Status.Conditions[i]
		if condition.Type != corev1.NodeConditionType(managedprotocol.ManagedWorkerReadyCondition) {
			continue
		}
		return condition.Status == corev1.ConditionTrue &&
			condition.Reason == managedprotocol.ManagedWorkerReadyReason &&
			!condition.LastHeartbeatTime.IsZero() &&
			!condition.LastHeartbeatTime.Time.Before(projection.LastSuccessfulTime.Time)
	}
	return false
}

func managedWorkerServiceAccountName(device *ciskov1.CiscoDevice) string {
	// Encode the resolved virtual Node name so native Pod-status admission can
	// bind this authenticated worker to oldObject.spec.nodeName without an API
	// lookup or a per-device admission object. Managed projection accepts only
	// DNS label values (at most 63 bytes), keeping the ServiceAccount name below
	// Kubernetes' DNS-subdomain limit. The final digest binds the identity to
	// this CiscoDevice incarnation, invalidating tokens after delete/recreate.
	nodeName := resolvedNodeName(device)
	if bound := device.Status.NodeIdentity; bound != nil &&
		bound.DeviceUID == string(device.UID) && bound.NodeName != "" {
		nodeName = bound.NodeName
	}
	digest := sha256.Sum256([]byte(string(device.UID)))
	return "cisco-vk-managed-" + nodeName + "-" + hex.EncodeToString(digest[:4])
}

func topologyLegacyWorkerServiceAccountName(device *ciskov1.CiscoDevice) string {
	nodeName := resolvedNodeName(device)
	digest := sha256.Sum256([]byte(string(device.UID)))
	return "cisco-vk-legacy-" + nodeName + "-" + hex.EncodeToString(digest[:4])
}

func encodeStringSet(keys []string) string {
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

func decodeStringSet(encoded string) map[string]struct{} {
	out := map[string]struct{}{}
	for _, item := range strings.Split(encoded, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out[item] = struct{}{}
		}
	}
	return out
}

func mapKeys(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	return keys
}

func cloneLabels(values map[string]string) map[string]string {
	out := make(map[string]string, len(values))
	for key, value := range values {
		out[key] = value
	}
	return out
}

func encodeManagedTaints(taints []corev1.Taint) string {
	ids := make([]string, 0, len(taints))
	for _, taint := range taints {
		ids = append(ids, taintIdentity(taint))
	}
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

func decodeManagedTaints(encoded string) map[string]struct{} {
	return decodeStringSet(encoded)
}

func taintIdentity(taint corev1.Taint) string {
	return taint.Key + "|" + string(taint.Effect)
}

func upsertTaint(taints []corev1.Taint, desired corev1.Taint) []corev1.Taint {
	identity := taintIdentity(desired)
	out := make([]corev1.Taint, 0, len(taints)+1)
	for _, taint := range taints {
		if taintIdentity(taint) != identity {
			out = append(out, taint)
		}
	}
	return append(out, desired)
}

func deleteTaint(taints []corev1.Taint, identity string) []corev1.Taint {
	out := taints[:0]
	for _, taint := range taints {
		if taintIdentity(taint) != identity {
			out = append(out, taint)
		}
	}
	return out
}

func hasTaintIdentity(taints []corev1.Taint, identity string) bool {
	for _, taint := range taints {
		if taintIdentity(taint) == identity {
			return true
		}
	}
	return false
}

func taintsEqual(a, b []corev1.Taint) bool {
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return string(left) == string(right)
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func truncateTopologyMessage(message string) string {
	const max = 512
	if len(message) <= max {
		return message
	}
	return message[:max]
}

// topologyRequeueInterval bounds retry pressure for invalid policy or
// migration inputs while still reacting promptly to a corrected object.
const topologyRequeueInterval = 15 * time.Second
