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

package iosxe

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cisco/virtual-kubelet-cisco/internal/appartifact"
	"github.com/cisco/virtual-kubelet-cisco/internal/devicecoordination"
	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
	"github.com/cisco/virtual-kubelet-cisco/internal/telemetry/correlation"
	"github.com/google/uuid"
	"github.com/virtual-kubelet/virtual-kubelet/log"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	oteltrace "go.opentelemetry.io/otel/trace"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	corev1listers "k8s.io/client-go/listers/core/v1"

	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity"
)

// DeployPod creates and deploys all containers in a pod to the device
func (d *XEDriver) DeployPod(ctx context.Context, pod *v1.Pod, secretLister corev1listers.SecretNamespaceLister, configMapLister corev1listers.ConfigMapNamespaceLister) error {
	if err := workloadidentity.RejectSelection(pod); err != nil {
		return err
	}
	if d.verifiedMode() {
		return d.deployVerified(ctx, pod, secretLister, configMapLister)
	}
	d.rememberPodResourceListers(pod.Namespace, secretLister, configMapLister)
	return d.reconcileStandardPod(ctx, pod)
}

// UpdatePod handles pod update requests.
// Apps that are already RUNNING are left untouched unless their image changed.
// Transitional apps are observed before retrying; failed apps are redeployed.
func (d *XEDriver) UpdatePod(ctx context.Context, pod *v1.Pod) error {
	if pod.DeletionTimestamp != nil {
		log.G(ctx).Infof("UpdatePod: pod %s/%s is deleting; driving cleanup instead of redeploy", pod.Namespace, pod.Name)
		return d.DeletePod(ctx, pod)
	}
	if err := workloadidentity.RejectSelection(pod); err != nil {
		return err
	}
	if d.verifiedMode() {
		return d.deployVerified(ctx, pod, nil, nil)
	}
	return d.reconcileStandardPod(ctx, pod)
}

func (d *XEDriver) reconcileStandardPod(ctx context.Context, pod *v1.Pod) (outcome error) {
	deviceWorkStarted := false
	defer func() {
		if outcome != nil && !deviceWorkStarted {
			outcome = devicecoordination.NoDeviceMutation(outcome)
		}
	}()
	if err := common.RequireStandardAppArtifacts(d.config); err != nil {
		return err
	}
	appIDs := common.GenerateContainerAppIDs(pod)
	release, err := d.reservePodApps(appIDs)
	if err != nil {
		return err
	}
	defer release()
	if err := d.checkRecoveryPod(pod); err != nil {
		return err
	}
	for _, appID := range appIDs {
		if d.hasPendingStatusOperation(appID) {
			return fmt.Errorf("UpdatePod: app %s has an accepted lifecycle operation; retry after it completes", appID)
		}
	}
	configuredApps, err := d.ListAppHostingApps(ctx)
	if err != nil {
		return fmt.Errorf("UpdatePod: cannot observe image bindings: %w", err)
	}

	allOperData, err := d.GetAppOperationalData(ctx)
	if err != nil {
		return fmt.Errorf("UpdatePod: cannot observe installed images: %w", err)
	}
	byAppID := make(map[string]*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App, len(configuredApps))
	for _, app := range configuredApps {
		if app != nil && app.ApplicationName != nil {
			byAppID[*app.ApplicationName] = app
		}
	}

	needsInstall := make(map[string]bool)
	needsTeardown := make(map[string]bool)
	discovered, err := mapPodContainers(ctx, pod, configuredApps)
	if err != nil && !errors.Is(err, errIncompleteAppInventory) {
		return err
	}
	expectedIDs := make(map[string]bool, len(appIDs))
	for _, id := range appIDs {
		expectedIDs[id] = true
	}
	for _, id := range discovered {
		if !expectedIDs[id] {
			return fmt.Errorf("UpdatePod: observed unexpected app identity %s; cannot determine replacement targets", id)
		}
	}
	for containerName, appID := range appIDs {
		_, installed := allOperData[appID]
		if !installed && byAppID[appID] == nil {
			needsInstall[appID] = true
			continue
		}

		operData := allOperData[appID]
		if operData == nil || operData.Details == nil || operData.Details.State == nil || *operData.Details.State == "INSTALLING" {
			// Returning an error keeps the image edit retryable. Reporting
			// success here could lose an edit while an older install finishes.
			return fmt.Errorf("UpdatePod: app %s has no settled package observation; retry after installation completes", appID)
		}
		switch state := *operData.Details.State; state {
		case "RUNNING", "ACTIVATED", "DEPLOYED":
			changed, err := d.standardAppImageChanged(ctx, containerImagePath(pod, containerName), byAppID[appID], operData)
			if err != nil {
				return fmt.Errorf("UpdatePod: cannot establish installed image for app %s: %w", appID, err)
			}
			if !changed {
				continue
			}
			log.G(ctx).Infof("UpdatePod: app %s image changed; scheduling redeploy", appID)
		default:
			log.G(ctx).Infof("UpdatePod: app %s is in state %q, scheduling redeploy", appID, state)
		}
		needsTeardown[appID] = true
		needsInstall[appID] = true
	}

	if len(needsInstall) == 0 {
		log.G(ctx).Debugf("UpdatePod: all apps RUNNING for pod %s/%s, skipping redeploy", pod.Namespace, pod.Name)
		return nil
	}

	// Resolve configuration before removing any working app. Conversion can
	// fail on environment or annotations; reject invalid source policy too.
	appConfigs, err := d.ConvertPodToAppConfigs(pod)
	if err != nil {
		return fmt.Errorf("failed to convert pod to app configs: %w", err)
	}
	for i := range appConfigs {
		if needsInstall[appConfigs[i].AppName()] {
			remote, err := validateStandardPackageSource(&appConfigs[i])
			if err != nil {
				return err
			}
			if !remote && needsTeardown[appConfigs[i].AppName()] {
				if err := d.checkStandardLocalPackage(ctx, appConfigs[i].ImagePath()); err != nil {
					return fmt.Errorf("preflight app %s: %w", appConfigs[i].AppName(), err)
				}
			}
			if remote && needsTeardown[appConfigs[i].AppName()] && appConfigs[i].PackageDest() != "" {
				return fmt.Errorf("remove %s before an in-place remote image replacement so CVK can use an owned staging file", annotationPackageDest)
			}
			if remote {
				if err := d.checkStandardDestination(appConfigs[i].AppName(), appConfigs[i].PackageDest()); err != nil {
					return err
				}
			}
			if isHTTPURL(appConfigs[i].ImagePath()) {
				// Resolve credentials from this Pod's namespace before teardown.
				// This only reads informer data; staging still performs the copy.
				if _, err := d.maybeAddAuthToURL(ctx, appConfigs[i].ImagePath(), appConfigs[i].Metadata.PodNamespace, appConfigs[i].ImagePullSecrets()); err != nil {
					return fmt.Errorf("cannot resolve image credentials for app %s", appConfigs[i].AppName())
				}
			}
			// Check the fixed-size binding's RunOpts capacity before teardown.
			// This placeholder is never written; staging supplies the real path.
			if _, _, err := standardImageIdentityOption(appConfigs[i].Spec.DeviceConfig.App[appConfigs[i].AppName()], appConfigs[i].ImagePath(), "flash:/image-preflight.tar"); err != nil {
				return err
			}
		}
	}
	// Queue only work that actually needs an install. Take the slot before
	// copying or removing any existing app, once for the whole Pod.
	releaseInstall, err := d.acquireStandardInstall(ctx, "")
	if err != nil {
		return err
	}
	defer releaseInstall()

	// Stage all affected packages while the current apps are still serving.
	// Keep receipts owned across teardown so cleanup cannot remove a new file.
	type stagedApp struct {
		config    *AppHostingConfig
		path      string
		operation *standardStageOperation
	}
	var staged []stagedApp
	defer func() {
		for _, app := range staged {
			d.finishStandardStageOperation(app.operation)
			if err := d.cleanupStandardStages(ctx, app.config.AppName()); err != nil {
				outcome = errors.Join(outcome, err)
			}
		}
	}()
	for i := range appConfigs {
		cfg := &appConfigs[i]
		id := cfg.AppName()
		if !needsTeardown[id] {
			continue
		}
		if err := d.checkRecoveryPod(pod); err != nil {
			return err
		}
		operation := d.beginStandardStageOperation(id)
		staged = append(staged, stagedApp{config: cfg, operation: operation})
		// Copy and cleanup RPCs may mutate the filesystem even before teardown.
		deviceWorkStarted = true
		pkg, err := d.stageStandardPackage(ctx, cfg, operation)
		if err != nil {
			return fmt.Errorf("stage replacement for app %s: %w", id, err)
		}
		staged[len(staged)-1].path = pkg
		if err := addStandardImageIdentity(cfg, pkg); err != nil {
			return err
		}
	}

	for _, app := range staged {
		if err := d.checkRecoveryPod(pod); err != nil {
			return err
		}
		id := app.config.AppName()
		// Other packages may have taken minutes to transfer since preflight.
		if _, remote, _ := standardPackageReference(app.config.ImagePath()); !remote {
			if err := d.checkStandardLocalPackage(ctx, app.path); err != nil {
				return fmt.Errorf("recheck app %s: %w", id, err)
			}
		}
		if err := d.DeleteApp(ctx, id); err != nil {
			return fmt.Errorf("remove app %s before replacement: %w", id, err)
		}
		if err := d.installStandardPackage(ctx, app.config, app.path, app.operation); err != nil {
			return fmt.Errorf("install app %s: %w", id, err)
		}
		if err := d.confirmStandardInstall(ctx, app.config, app.path); err != nil {
			return fmt.Errorf("confirm replacement of app %s: %w", id, err)
		}
	}

	for i := range appConfigs {
		cfg := &appConfigs[i]
		id := cfg.AppName()
		if !needsInstall[id] || needsTeardown[id] {
			continue
		}
		if err := d.checkRecoveryPod(pod); err != nil {
			return err
		}
		deviceWorkStarted = true
		if err := d.createStandardApp(ctx, cfg); err != nil {
			return fmt.Errorf("install missing app %s: %w", id, err)
		}
	}

	return nil
}

// GetPodContainers retrieves all containers belonging to a specific pod from the device.
// It queries all apps on the device, filters them by pod UID and labels, and verifies
// that all expected containers are found.
// Returns a map of containerName -> appID and an error if verification fails.
func (d *XEDriver) GetPodContainers(ctx context.Context, pod *v1.Pod) (map[string]string, error) {
	log.G(ctx).Debugf("Getting containers for pod: %s/%s", pod.Namespace, pod.Name)

	// Get all apps from the device (config endpoint)
	apps, err := d.ListAppHostingApps(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list apps: %w", err)
	}

	// Clean the pod UID (remove hyphens) as that's how it appears in app names
	cleanUID := strings.ReplaceAll(string(pod.UID), "-", "")

	// If no config-endpoint apps match our UID, check oper data as well.
	// Apps in DEPLOYED state may not appear in the config endpoint but
	// are still visible in oper data.
	hasMatch := false
	for _, app := range apps {
		if app != nil && app.ApplicationName != nil && strings.Contains(*app.ApplicationName, cleanUID) {
			hasMatch = true
			break
		}
	}
	if !hasMatch {
		allAppOperData, operErr := d.GetAppOperationalData(ctx)
		if operErr == nil {
			for appName := range allAppOperData {
				if strings.Contains(appName, cleanUID) && common.IsCVKManagedApp(appName) {
					log.G(ctx).Infof("GetPodContainers: app %s found in oper data but not config; adding for cleanup", appName)
					name := appName
					apps = append(apps, &Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App{
						ApplicationName: &name,
					})
				}
			}
		}
	}

	return mapPodContainers(ctx, pod, apps)
}

var errIncompleteAppInventory = errors.New("incomplete app inventory")

func mapPodContainers(ctx context.Context, pod *v1.Pod, apps []*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App) (map[string]string, error) {
	cleanUID := strings.ReplaceAll(string(pod.UID), "-", "")
	expected := make(map[string]string, len(pod.Spec.Containers))
	for name, id := range common.GenerateContainerAppIDs(pod) {
		expected[id] = name
	}

	containerToAppID := make(map[string]string)

	// Filter apps by pod UID and extract container names
	for _, app := range apps {
		if app == nil || app.ApplicationName == nil || strings.TrimSpace(*app.ApplicationName) == "" {
			continue
		}

		appName := *app.ApplicationName

		// Check if app name contains the cleaned pod UID
		if !strings.Contains(appName, cleanUID) {
			continue
		}

		log.G(ctx).Debugf("Found app %s with matching pod UID", appName)

		// Extract pod identity by accumulating labels across every RunOpts
		// line — distributeRunOpts may split labels across lines, so a
		// single-line check would silently drop the container.
		var containerName string
		var runOptsLines []string
		if app.RunOptss != nil {
			for _, opt := range app.RunOptss.RunOpts {
				if opt != nil && opt.LineRunOpts != nil {
					runOptsLines = append(runOptsLines, *opt.LineRunOpts)
				}
			}
		}
		if len(runOptsLines) > 0 {
			ns, name, uid, ctr := common.PodIdentityFromRunOpts(runOptsLines)
			if ns == pod.Namespace && name == pod.Name && uid == string(pod.UID) {
				containerName = ctr
				if containerName == "" {
					log.G(ctx).Warnf("App %s has pod labels but no container name label across %d RunOpts lines", appName, len(runOptsLines))
				}
			}
		}

		// If RunOpts labels are missing but the app name matches the CVK
		// naming convention with this pod's UID, use the container index
		// from the app name as a synthetic container name.  This handles
		// apps stuck in DEPLOYED/ACTIVATED states where RunOpts haven't
		// materialised yet.
		if containerName == "" {
			if name := expected[appName]; name != "" {
				containerName = name
			} else if idx, _, isCVK := common.ParseCVKAppName(appName); isCVK {
				containerName = fmt.Sprintf("container-%d", idx)
				log.G(ctx).Infof("App %s has no RunOpts labels; derived synthetic container name %s from CVK naming convention", appName, containerName)
			}
		}

		if containerName != "" {
			containerToAppID[containerName] = appName
			log.G(ctx).Infof("Found container %s -> app %s", containerName, appName)
		} else {
			log.G(ctx).Warnf("Found app %s with pod UID but couldn't extract container name from %d RunOpts lines",
				appName, len(runOptsLines))
		}
	}

	// Verify all expected containers are found
	expectedCount := len(pod.Spec.Containers)
	foundCount := len(containerToAppID)

	if foundCount != expectedCount {
		missingContainers := []string{}
		for _, container := range pod.Spec.Containers {
			if _, found := containerToAppID[container.Name]; !found {
				missingContainers = append(missingContainers, container.Name)
			}
		}

		if len(missingContainers) > 0 {
			log.G(ctx).Warnf("Container count mismatch for pod %s/%s: expected %d, found %d. Missing: %v",
				pod.Namespace, pod.Name, expectedCount, foundCount, missingContainers)
			return containerToAppID, fmt.Errorf("%w: missing containers: %v", errIncompleteAppInventory, missingContainers)
		}
	}

	log.G(ctx).Infof("Found all %d expected containers for pod %s/%s", foundCount, pod.Namespace, pod.Name)
	return containerToAppID, nil
}

// DeletePod removes all containers in a pod from the device
func (d *XEDriver) DeletePod(ctx context.Context, pod *v1.Pod) error {
	if d.verifiedMode() && d.verified != nil {
		d.verified.mu.Lock()
		defer d.verified.mu.Unlock()
		for _, appID := range common.GenerateContainerAppIDs(pod) {
			key := "app-" + appartifact.Digest([]byte(appID))[7:]
			record, version, err := d.verified.Journal.Load(ctx, key)
			if err != nil {
				return err
			}
			if record.Identity == "" {
				record.Identity = "deleted"
			}
			record.Phase = "deleted"
			if err = d.verified.Journal.Save(ctx, key, version, record); err != nil {
				return err
			}
		}
	}

	log.G(ctx).WithFields(log.Fields{
		"pod_namespace": pod.Namespace,
		"pod_name":      pod.Name,
		"pod_uid":       pod.UID,
	}).Debugf("DeletePod request received for pod: %s", pod.Name)

	// Get all containers for this pod
	discoveredContainers, err := d.GetPodContainers(ctx, pod)
	if err != nil {
		log.G(ctx).Warnf("Failed to get all containers for pod %s/%s: %v. Continuing with partial deletion.", pod.Namespace, pod.Name, err)
		// Don't return error here - we'll delete what we found
	}
	deletionTargets := podDeletionTargets(ctx, pod, discoveredContainers)

	if !d.verifiedMode() {
		targets := common.GenerateContainerAppIDs(pod)
		release, err := d.reservePodApps(targets, deletionTargets)
		if err != nil {
			return devicecoordination.NoDeviceMutation(err)
		}
		defer release()
	}

	deletionErrors := []string{}

	for containerName, appID := range deletionTargets {
		log.G(ctx).Infof("Deleting container %s (app: %s)", containerName, appID)

		err = d.DeleteApp(ctx, appID)
		if err != nil {
			errMsg := fmt.Sprintf("failed to delete container %s (app %s): %v", containerName, appID, err)
			log.G(ctx).Error(errMsg)
			deletionErrors = append(deletionErrors, errMsg)
			continue
		}

		d.clearPendingStatusOperation(appID)
		log.G(ctx).Infof("Successfully deleted container %s (app: %s)", containerName, appID)
	}

	if len(deletionErrors) > 0 {
		return fmt.Errorf("encountered %d errors during pod cleanup: %s",
			len(deletionErrors), strings.Join(deletionErrors, "; "))
	}

	// Confirm neither inventory still contains the deleted application. A
	// failed inventory read cannot establish successful deletion.
	oper, err := d.GetAppOperationalData(ctx)
	if err != nil {
		return fmt.Errorf("confirm app deletion: %w", err)
	}
	configs, err := d.ListAppHostingApps(ctx)
	if err != nil {
		return fmt.Errorf("confirm app configuration deletion: %w", err)
	}
	confirmedTargets, _ := mapPodContainers(ctx, pod, configs)
	if len(confirmedTargets) != 0 {
		return fmt.Errorf("Pod %s/%s still has app configuration after deletion", pod.Namespace, pod.Name)
	}
	cleanUID := strings.ReplaceAll(string(pod.UID), "-", "")
	for id := range oper {
		if _, uid, managed := common.ParseCVKAppName(id); managed && uid == cleanUID {
			return fmt.Errorf("app %s is still present after deletion", id)
		}
	}
	for _, id := range deletionTargets {
		if _, present := oper[id]; present {
			return fmt.Errorf("app %s is still present after deletion", id)
		}
		for _, app := range configs {
			if app != nil && app.ApplicationName != nil && *app.ApplicationName == id {
				return fmt.Errorf("app %s still has configuration after deletion", id)
			}
		}
	}

	log.G(ctx).Infof("Pod %s/%s cleanup successfully completed", pod.Namespace, pod.Name)
	return nil
}

// GetPodStatus retrieves the current status of a pod by querying the device
func (d *XEDriver) GetPodStatus(ctx context.Context, pod *v1.Pod) (*v1.Pod, error) {
	if pod == nil || pod.DeletionTimestamp == nil {
		if err := workloadidentity.RejectSelection(pod); err != nil {
			return nil, err
		}
		if pod != nil && d.verifiedMode() {
			return d.verifiedPodStatus(ctx, pod)
		}
	}
	log.G(ctx).Debug("GetPodStatus request received")

	// While copy-recovery is in progress, return a Waiting status so the VK
	// framework does not interpret the intermediate state as a missing pod and
	// trigger pod deletion.
	if d.isPodRecovering(string(pod.UID)) {
		statusPod := pod.DeepCopy()
		waiting := v1.ContainerState{
			Waiting: &v1.ContainerStateWaiting{
				Reason:  "PullingImage",
				Message: "Copying image to device flash; this may take several minutes",
			},
		}
		for i := range statusPod.Status.ContainerStatuses {
			statusPod.Status.ContainerStatuses[i].State = waiting
		}
		return statusPod, nil
	}

	// Get containers for this pod. GetPodContainers may return a partial map
	// alongside an error when some expected containers have not yet been
	// created on the device (e.g. multi-container pods mid-deployment, or the
	// two-phase DockerResource flow where alpha is in DEPLOYED while beta has
	// not been installed yet). The partial map is still useful — we surface
	// a Pending pod with the in-flight containers as ContainerCreating
	// instead of returning NotFound, which the VK framework would otherwise
	// interpret as a missing pod and try to recreate.
	configured, configErr := d.ListAppHostingApps(ctx)
	oper, operErr := d.GetAppOperationalData(ctx)
	if configErr != nil || operErr != nil {
		statusPod := pod.DeepCopy()
		_ = d.GetContainerStatus(ctx, statusPod, nil, nil)
		statusPod.Status.Reason = "DeviceInventoryUnavailable"
		return statusPod, nil
	}
	discoveredContainers, _ := mapPodContainers(ctx, pod, configured)
	for name, id := range common.GenerateContainerAppIDs(pod) {
		if _, exists := oper[id]; exists {
			if _, mapped := discoveredContainers[name]; !mapped {
				discoveredContainers[name] = id
			}
		}
	}
	if len(discoveredContainers) == 0 && (pod.DeletionTimestamp != nil || !d.hasPodResourceListers(pod.Namespace)) {
		return nil, fmt.Errorf("no containers found for pod %s/%s", pod.Namespace, pod.Name)
	}

	// Filter operational data to only the apps for this pod
	appOperDataMap := make(map[string]*Cisco_IOS_XEAppHostingOper_AppHostingOperData_App)
	for containerName, appID := range discoveredContainers {
		if operData, ok := oper[appID]; ok {
			appOperDataMap[appID] = operData
		} else {
			log.G(ctx).Warnf("App %s for container %s configured but no operational data found", appID, containerName)
		}
	}

	// ── Lifecycle reconciliation ────────────────────────────────────────
	// For each container, build an AppHostingConfig with DesiredState=Running
	// and run a single reconcile pass. This replaces the old ensureAppRunning
	// and can also advance apps stuck in DEPLOYED or ACTIVATED.
	//
	// Skip forward reconciliation when the pod is being deleted
	// (DeletionTimestamp is set). DeletePod is already driving the teardown
	// via its own reconcile loop; interfering here would race against it
	// and potentially re-install an app that was just uninstalled.
	if pod.DeletionTimestamp == nil {
		for containerName, appID := range discoveredContainers {
			if d.maintenanceMutationGuard != nil {
				if observed := appOperDataMap[appID]; observed != nil && observed.Details != nil && observed.Details.State != nil && *observed.Details.State == "RUNNING" && !d.hasStandardStageCleanup(appID) && !d.hasPendingStatusOperation(appID) {
					continue
				}
			}
			appCfg, configErr := statusAppConfig(pod, containerName, appID)
			if configErr != nil {
				log.G(ctx).WithError(configErr).Warnf("Skipping lifecycle recovery for container %s of pod %s/%s", containerName, pod.Namespace, pod.Name)
				continue
			}
			d.reconcileStatusApp(ctx, appCfg)
		}

		// Drive recovery for any spec containers that are missing from the
		// device. Without this, a container that failed to install or was
		// deleted out-of-band would stay in ContainerCreating indefinitely
		// because the loop above only iterates discoveredContainers.
		// Each missing container is installed in a background goroutine so
		// the status path stays non-blocking; tryMarkInstallInFlight prevents
		// duplicate installs from concurrent status cycles.
		d.recoverMissingContainers(ctx, pod, discoveredContainers)
	} else {
		log.G(ctx).Debugf("Pod %s/%s has DeletionTimestamp set; skipping forward reconciliation", pod.Namespace, pod.Name)
	}

	// Create a copy of the pod and update its status
	statusPod := pod.DeepCopy()

	if err := d.GetContainerStatus(ctx, statusPod, discoveredContainers, appOperDataMap); err != nil {
		return nil, fmt.Errorf("failed to get container status: %w", err)
	}
	d.setStandardImageStatus(ctx, statusPod, discoveredContainers, configured, oper)

	return statusPod, nil
}

// statusAppConfig carries the same package policy as initial deployment into
// status-triggered recovery. ReconcileApp may need to copy a missing package;
// an image URL alone cannot authorize ignoring Never, credentials or an
// explicit destination. Reuse the normal annotation parsers without requiring
// unrelated environment or network configuration to be rebuilt for observation.
func statusAppConfig(pod *v1.Pod, containerName, appID string) (*AppHostingConfig, error) {
	if err := workloadidentity.RejectSelection(pod); err != nil {
		return nil, err
	}
	packageDest, err := getPackageDest(pod)
	if err != nil {
		return nil, err
	}
	for _, container := range pod.Spec.Containers {
		if container.Name != containerName {
			continue
		}
		return &AppHostingConfig{
			Metadata: AppHostingMetadata{
				AppName:       appID,
				ContainerName: containerName,
				PodName:       pod.Name,
				PodNamespace:  pod.Namespace,
				PodUID:        string(pod.UID),
				Pod:           pod,
			},
			Spec: AppHostingSpec{
				ImagePath:        container.Image,
				DesiredState:     AppDesiredStateRunning,
				ImagePullPolicy:  container.ImagePullPolicy,
				PackageDest:      standardAppDestination(packageDest, appID, pod),
				PackageTimeout:   getPackageTimeout(pod),
				ImagePullSecrets: pod.Spec.ImagePullSecrets,
			},
			Status: AppHostingStatus{Phase: AppPhaseConverging},
		}, nil
	}
	return nil, fmt.Errorf("container %s is absent from the Pod spec", containerName)
}

func (d *XEDriver) checkRecoveryPackage(cfg *AppHostingConfig) error {
	remote, err := validateStandardPackageSource(cfg)
	if err != nil || !remote {
		return err
	}
	return d.checkStandardDestination(cfg.AppName(), cfg.PackageDest())
}

// recoverMissingContainers kicks off a background install for any container
// in pod.Spec that is not present in discoveredContainers. This complements
// the synthesised ContainerCreating status emitted by GetContainerStatus —
// without an actual install the container would stay Waiting forever.
//
// Each install is dedup'd by appID via tryMarkInstallInFlight so concurrent
// GetPodStatus calls do not stack duplicate goroutines. CreateAppHostingApp
// is non-blocking from the caller's perspective (runs in its own goroutine
// with a fresh context); a failed install clears the in-flight flag so the
// next status cycle retries.
//
// If the secret/configmap listers haven't been populated yet (cvk just
// started up and DeployPod hasn't run for this pod), recovery is skipped —
// the necessary env-var resolution would fail. The next status cycle will
// retry once listers are wired up.
func (d *XEDriver) recoverMissingContainers(ctx context.Context, pod *v1.Pod, discoveredContainers map[string]string) {
	if pod.DeletionTimestamp != nil {
		log.G(ctx).Debugf("Recovery: pod %s/%s is deleting; skipping missing-container recovery", pod.Namespace, pod.Name)
		return
	}

	var missingNames []string
	for i := range pod.Spec.Containers {
		name := pod.Spec.Containers[i].Name
		if _, found := discoveredContainers[name]; !found {
			missingNames = append(missingNames, name)
		}
	}
	if len(missingNames) == 0 {
		return
	}

	if !d.hasPodResourceListers(pod.Namespace) {
		log.G(ctx).Warnf("Cannot drive recovery for missing containers in pod %s/%s: secret/configmap listers not yet initialised (will retry next status cycle)",
			pod.Namespace, pod.Name)
		return
	}

	appConfigs, err := d.ConvertPodToAppConfigs(pod)
	if err != nil {
		log.G(ctx).Warnf("Failed to build recovery app configs for pod %s/%s: %v", pod.Namespace, pod.Name, err)
		return
	}

	byContainer := make(map[string]*AppHostingConfig, len(appConfigs))
	for i := range appConfigs {
		byContainer[appConfigs[i].ContainerName()] = &appConfigs[i]
	}

	for _, name := range missingNames {
		cfg, ok := byContainer[name]
		if !ok {
			log.G(ctx).Warnf("Recovery: no app config produced for missing container %s of pod %s/%s",
				name, pod.Namespace, pod.Name)
			continue
		}
		// Copy the config — the slice it points into is local to this
		// function and the goroutine outlives the call.
		cfgCopy := *cfg
		if !d.tryMarkStatusRecoveryInFlight(&cfgCopy) {
			log.G(ctx).Debugf("Recovery: install already in flight for container %s (appID=%s)", name, cfg.AppName())
			continue
		}
		if cfgCopy.Status.PendingOperation != "" {
			// Configuration disappearance cannot turn an accepted operation into
			// permission for another copy/install. Observe its native progress first.
			d.launchStatusRecovery(ctx, cfgCopy)
			continue
		}
		// Reject deterministic policy errors before acquiring a mutation
		// Lease. A previously dispatched operation must still be observed.
		if err := d.checkRecoveryPackage(&cfgCopy); err != nil {
			d.clearInstallInFlight(cfgCopy.AppName())
			log.G(ctx).WithError(err).Warnf("Skipping invalid recovery for %s", cfgCopy.AppName())
			continue
		}
		detachedCtx := correlation.DetachedContext(ctx)
		podNamespace, podName, podUID := pod.Namespace, pod.Name, string(pod.UID)
		log.G(ctx).Infof("Recovery: spawning install for missing container %s (appID=%s) of pod %s/%s",
			name, cfgCopy.AppName(), pod.Namespace, pod.Name)
		go func(parentCtx context.Context) {
			bgCtx, cancel := context.WithTimeout(parentCtx, 30*time.Minute)
			defer cancel()
			defer d.clearInstallInFlight(cfgCopy.AppName())
			traceCtx, span := correlation.Start(bgCtx,
				otel.Tracer("cisco-virtual-kubelet/driver/iosxe"),
				"cvk.iosxe.pod.missing-container-recovery",
				oteltrace.WithSpanKind(oteltrace.SpanKindInternal),
				oteltrace.WithAttributes(
					attribute.String("k8s.namespace.name", podNamespace),
					attribute.String("k8s.pod.name", podName),
					attribute.String("k8s.pod.uid", podUID),
					attribute.String("k8s.container.name", cfgCopy.ContainerName()),
					attribute.String("app.id", cfgCopy.AppName()),
				),
			)
			defer span.End()
			if err := d.withMaintenanceMutation(traceCtx, func(writeCtx context.Context) error {
				if err := d.checkRecoveryPod(cfgCopy.Metadata.Pod); err != nil {
					return devicecoordination.NoDeviceMutation(err)
				}
				return d.CreateAppHostingApp(writeCtx, &cfgCopy)
			}); err != nil {
				span.SetAttributes(attribute.String("cisco.vk.recovery.outcome", "error"))
				span.RecordError(err)
				span.SetStatus(codes.Error, "install missing container")
				log.G(traceCtx).Warnf("Recovery: install failed for container %s of pod %s/%s: %v",
					cfgCopy.ContainerName(), podNamespace, podName, err)
				return
			}
			span.SetAttributes(attribute.String("cisco.vk.recovery.outcome", "succeeded"))
			span.SetStatus(codes.Ok, "")
			log.G(traceCtx).Infof("Recovery: install succeeded for container %s of pod %s/%s",
				cfgCopy.ContainerName(), podNamespace, podName)
		}(detachedCtx)
	}
}

// Status observation may request a lifecycle transition, but the mutation
// must remain fenced until the asynchronous app operation converges. Keep the
// status call non-blocking and use the same in-flight deduplication as missing
// container recovery: even one unguarded pass may copy a package for minutes.
// Without maintenance enabled, run only one pass and let later status cycles
// continue reconciliation; guarded recovery retains its full convergence fence.
func (d *XEDriver) reconcileStatusApp(ctx context.Context, cfg *AppHostingConfig) {
	copy := *cfg
	if !d.tryMarkStatusRecoveryInFlight(&copy) {
		return
	}
	d.launchStatusRecovery(ctx, copy)
}

// The caller owns the per-app in-flight slot and has restored pending evidence.
func (d *XEDriver) launchStatusRecovery(ctx context.Context, copy AppHostingConfig) {
	go func() {
		defer d.finishStatusRecovery(&copy)
		bgCtx, cancel := context.WithTimeout(correlation.DetachedContext(ctx), 30*time.Minute)
		defer cancel()
		if d.maintenanceMutationGuard == nil {
			if d.checkRecoveryPod(copy.Metadata.Pod) != nil {
				return
			}
			d.ReconcileApp(bgCtx, &copy)
			return
		}
		if copy.Status.PendingOperation == "" && !d.hasStandardStageCleanup(copy.AppName()) {
			if err := d.checkRecoveryPackage(&copy); err != nil {
				log.G(bgCtx).WithError(err).Warnf("Skipping invalid recovery for %s", copy.AppName())
				return
			}
		}
		err := d.withMaintenanceMutation(bgCtx, func(writeCtx context.Context) error {
			if err := d.checkRecoveryPod(copy.Metadata.Pod); err != nil {
				return devicecoordination.NoDeviceMutation(err)
			}
			return d.convergeStatusApp(writeCtx, &copy, 4*time.Second)
		})
		if err != nil {
			log.G(bgCtx).WithError(err).Debug("app status recovery deferred by maintenance or lifecycle failure")
		}
	}()
}

func (d *XEDriver) convergeStatusApp(ctx context.Context, cfg *AppHostingConfig, interval time.Duration) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := d.checkRecoveryPod(cfg.Metadata.Pod); err != nil {
			return err
		}
		d.ReconcileApp(ctx, cfg)
		switch cfg.Status.Phase {
		case AppPhaseReady:
			return nil
		case AppPhaseError:
			return fmt.Errorf("app recovery: %s", cfg.Status.Message)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

func (d *XEDriver) withMaintenanceMutation(ctx context.Context, mutate func(context.Context) error) (outcome error) {
	if d.maintenanceMutationGuard == nil {
		return mutate(ctx)
	}
	writeCtx, finish, err := d.maintenanceMutationGuard(ctx)
	if err != nil {
		return err
	}
	outcome = devicecoordination.ErrMutationIncomplete
	defer func() { finish(outcome) }()
	return mutate(writeCtx)
}

func podDeletionTargets(ctx context.Context, pod *v1.Pod, discoveredContainers map[string]string) map[string]string {
	targets := make(map[string]string, len(discoveredContainers)+len(pod.Spec.Containers))
	seenAppIDs := make(map[string]struct{}, len(discoveredContainers)+len(pod.Spec.Containers))

	for containerName, appID := range discoveredContainers {
		targets[containerName] = appID
		seenAppIDs[appID] = struct{}{}
	}

	for containerName, appID := range common.GenerateContainerAppIDs(pod) {
		if _, seen := seenAppIDs[appID]; seen {
			continue
		}
		log.G(ctx).Infof("DeletePod: adding deterministic cleanup target for container %s (app: %s)", containerName, appID)
		if _, present := targets[containerName]; present {
			containerName = appID
		}
		targets[containerName] = appID
		seenAppIDs[appID] = struct{}{}
	}

	return targets
}

// ListPods discovers all pods currently running on the device by analyzing app configurations.
// It reconstructs skeleton pods from the device state including namespace, name, UID, and container status.
func (d *XEDriver) ListPods(ctx context.Context) ([]*v1.Pod, error) {
	observed, err := d.listPods(ctx, false)
	if err != nil || d.podLister == nil || len(observed) == 0 {
		return observed, err
	}
	// VK orphan cleanup looks up names, while operational-only entries have
	// only the app ID. Resolve the UID without starting status recovery.
	live, err := d.podLister.List(labels.Everything())
	if err != nil {
		return nil, fmt.Errorf("resolve device inventory against Pod UIDs: %w", err)
	}
	byUID := make(map[types.UID]*v1.Pod, len(live))
	byName := make(map[types.NamespacedName]types.UID, len(live))
	for _, pod := range live {
		if pod.UID == "" || byUID[pod.UID] != nil {
			return nil, fmt.Errorf("cannot resolve ambiguous live Pod identity")
		}
		byUID[pod.UID] = pod
		byName[types.NamespacedName{Namespace: pod.Namespace, Name: pod.Name}] = pod.UID
	}
	for _, app := range observed {
		if current := byUID[app.UID]; current != nil {
			app.Namespace, app.Name = current.Namespace, current.Name
		} else if byName[types.NamespacedName{Namespace: app.Namespace, Name: app.Name}] != "" {
			// A replacement with the same name must not hide an orphan.
			// Keep the old UID as the sole device cleanup target.
			app.Name = "cvk-" + string(app.UID)
		}
	}
	return observed, nil
}

// ListPodsForDrain is the strict inventory capability used as destructive
// drain evidence. IOS XE can expose an app only through operational state while
// its configuration endpoint is empty, so both sources must succeed here.
func (d *XEDriver) ListPodsForDrain(ctx context.Context) ([]*v1.Pod, error) {
	return d.listPods(ctx, true)
}

func (d *XEDriver) listPods(ctx context.Context, requireComplete bool) ([]*v1.Pod, error) {
	log.G(ctx).Info("ListPods: discovering pods from device")

	// Get all apps from the device (config endpoint)
	apps, err := d.ListAppHostingApps(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list apps: %w", err)
	}

	// Fetch operational data for all apps
	allAppOperData, err := d.GetAppOperationalData(ctx)
	if err != nil {
		if requireComplete {
			return nil, fmt.Errorf("failed to list complete operational app inventory: %w", err)
		}
		log.G(ctx).Warnf("Failed to fetch app operational data: %v", err)
		// Continue without operational data
		allAppOperData = make(map[string]*Cisco_IOS_XEAppHostingOper_AppHostingOperData_App)
	}

	// Build a set of app names already known from the config endpoint
	configAppNames := make(map[string]bool, len(apps))
	for _, app := range apps {
		if app != nil && app.ApplicationName != nil && strings.TrimSpace(*app.ApplicationName) != "" {
			name := *app.ApplicationName
			if requireComplete && configAppNames[name] {
				return nil, fmt.Errorf("complete app inventory contains duplicate app name %q", name)
			}
			configAppNames[name] = true
		}
	}

	// Check for CVK-managed apps visible only in oper data (e.g. apps in
	// DEPLOYED state where the config endpoint returns an empty body).
	// These apps must still be discoverable so deleteDanglingPods can
	// clean them up.
	for appName := range allAppOperData {
		if configAppNames[appName] {
			continue // already discovered via config
		}
		if !common.IsCVKManagedApp(appName) {
			if requireComplete {
				return nil, fmt.Errorf("complete app inventory contains an app without CVK workload identity")
			}
			continue // not a CVK-managed app
		}
		log.G(ctx).Infof("App %s found in oper data but not config data; adding to discovery", appName)
		name := appName
		apps = append(apps, &Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App{
			ApplicationName: &name,
		})
	}

	if len(apps) == 0 {
		log.G(ctx).Debug("No apps found on device")
		return []*v1.Pod{}, nil
	}

	// Group apps by pod UID
	podGroups := make(map[string]*podDiscoveryInfo)

	for _, app := range apps {
		if app == nil || app.ApplicationName == nil || strings.TrimSpace(*app.ApplicationName) == "" {
			if requireComplete {
				return nil, fmt.Errorf("complete app inventory contains an app without a stable name")
			}
			continue
		}

		appName := *app.ApplicationName
		appIndex, appUID, appIsCVK := common.ParseCVKAppName(appName)
		if requireComplete && !appIsCVK {
			return nil, fmt.Errorf("complete app inventory contains an app without CVK workload identity")
		}
		canonicalAppUID := appUID
		if appIsCVK {
			parsed, err := uuid.Parse(appUID)
			if err != nil {
				return nil, fmt.Errorf("complete app inventory contains an invalid CVK workload UID")
			}
			canonicalAppUID = parsed.String()
		}

		// Extract pod metadata from RunOpts labels
		var podNamespace, podName, podUID, containerName string

		if app.RunOptss != nil {
			lines := make([]string, 0, len(app.RunOptss.RunOpts))
			for _, opt := range app.RunOptss.RunOpts {
				if opt != nil && opt.LineRunOpts != nil {
					lines = append(lines, *opt.LineRunOpts)
				}
			}
			podNamespace, podName, podUID, containerName = common.PodIdentityFromRunOpts(lines)
			log.G(ctx).Debugf("Discovery: App %s final extracted namespace=%s, name=%s, uid=%s, container=%s",
				appName, podNamespace, podName, podUID, containerName)
		} else {
			log.G(ctx).Debugf("Discovery: App %s has no RunOptss", appName)
		}
		if appIsCVK && podUID != "" && strings.ReplaceAll(podUID, "-", "") != appUID {
			return nil, fmt.Errorf("app inventory contains CVK app identity that disagrees with its workload labels")
		}
		if requireComplete {
			// The app name is the only IOS XE identity that survives every
			// lifecycle state. Reconstruct a stable Kubernetes-shaped identity
			// from it so a config-only/oper-only remnant cannot evade an exact
			// selected-UID comparison merely by losing its RunOpts labels.
			podUID = canonicalAppUID
			podNamespace = "default"
			podName = "cvk-" + appUID
		}

		// If RunOpts labels are missing (e.g. app is in DEPLOYED state and
		// runtime labels haven't materialised yet), fall back to parsing the
		// CVK naming convention to identify CVK-managed apps.  This ensures
		// orphaned apps stuck mid-lifecycle are still discovered and cleaned up.
		if podUID == "" || podName == "" || containerName == "" {
			if !appIsCVK {
				if requireComplete {
					return nil, fmt.Errorf("complete app inventory contains an app without CVK workload identity")
				}
				log.G(ctx).Debugf("Skipping app %s: not CVK-managed and missing pod metadata", appName)
				continue
			}
			log.G(ctx).Infof("App %s matches CVK naming convention but has no RunOpts labels; using app name to derive metadata", appName)
			podUID = canonicalAppUID
			if !requireComplete {
				podName = appName // preserve the compatibility discovery shape
			}
			if podNamespace == "" {
				podNamespace = "default"
			}
			containerName = fmt.Sprintf("container-%d", appIndex)
		}

		if appIsCVK {
			podUID = canonicalAppUID
		}
		// Group by pod UID
		if _, exists := podGroups[podUID]; !exists {
			podGroups[podUID] = &podDiscoveryInfo{
				namespace:  podNamespace,
				name:       podName,
				uid:        podUID,
				containers: make(map[string]string),
			}
		} else if requireComplete && (podGroups[podUID].namespace != podNamespace || podGroups[podUID].name != podName) {
			return nil, fmt.Errorf("complete app inventory contains conflicting metadata for one workload UID")
		}

		if prior, exists := podGroups[podUID].containers[containerName]; requireComplete && exists && prior != appName {
			return nil, fmt.Errorf("complete app inventory contains conflicting apps for one workload container")
		}
		podGroups[podUID].containers[containerName] = appName
	}

	log.G(ctx).Infof("Discovered %d pods from %d apps", len(podGroups), len(apps))

	// Build skeleton pods with container status
	pods := make([]*v1.Pod, 0, len(podGroups))

	for _, podInfo := range podGroups {
		// Create skeleton pod
		pod := &v1.Pod{}
		pod.Namespace = podInfo.namespace
		pod.Name = podInfo.name
		pod.UID = types.UID(podInfo.uid)

		// Populate Spec.Containers so that GetContainerStatus can match
		// discovered containers against the spec and produce ContainerStatuses.
		// Without this, ContainerStatuses stays empty and the upstream VK
		// considers the pod "not running", causing it to skip DeletePod and
		// force-remove the pod from the API server without cleaning up the
		// app on the device.
		for containerName := range podInfo.containers {
			pod.Spec.Containers = append(pod.Spec.Containers, v1.Container{
				Name: containerName,
			})
		}

		// Filter operational data for this pod's apps
		appOperDataMap := make(map[string]*Cisco_IOS_XEAppHostingOper_AppHostingOperData_App)
		for containerName, appID := range podInfo.containers {
			if operData, ok := allAppOperData[appID]; ok {
				appOperDataMap[appID] = operData
			} else {
				log.G(ctx).Debugf("App %s for container %s has no operational data", appID, containerName)
			}
		}

		// Update container status
		err = d.GetContainerStatus(ctx, pod, podInfo.containers, appOperDataMap)
		if err != nil {
			log.G(ctx).Warnf("Failed to get container status for pod %s/%s: %v", podInfo.namespace, podInfo.name, err)
		}

		pods = append(pods, pod)
	}

	log.G(ctx).Infof("Returning %d pods", len(pods))
	return pods, nil
}

// podDiscoveryInfo holds information about a discovered pod
type podDiscoveryInfo struct {
	namespace  string
	name       string
	uid        string
	containers map[string]string // containerName -> appID
}
