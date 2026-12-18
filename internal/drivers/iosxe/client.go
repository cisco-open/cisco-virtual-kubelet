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
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/cisco/virtual-kubelet-cisco/internal/drivers"
	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity"
	"github.com/virtual-kubelet/virtual-kubelet/log"
	v1 "k8s.io/api/core/v1"
)

// emitEvent records a Kubernetes event on the pod if an event recorder is wired in.
func (d *XEDriver) emitEvent(appConfig *AppHostingConfig, eventType, reason, messageFmt string, args ...interface{}) {
	if d.eventRecorder == nil || appConfig.Metadata.Pod == nil {
		return
	}
	d.eventRecorder.Eventf(appConfig.Metadata.Pod, eventType, reason, messageFmt, args...)
}

// CreateAppHostingApp deploys Standard apps. Remote packages are copied to an
// explicit device path before app configuration or installation. IOS-XE may
// report a URL install as DEPLOYED after a failed download and reuse stale
// package data, so operational state alone cannot establish transfer success.
func (d *XEDriver) CreateAppHostingApp(ctx context.Context, appConfig *AppHostingConfig) error {
	if err := workloadidentity.RejectSelection(appConfig.Metadata.Pod); err != nil {
		return err
	}
	if err := common.RequireStandardAppArtifacts(d.config); err != nil {
		return err
	}
	release, err := d.acquireStandardInstall(ctx, appConfig.AppName())
	if err != nil {
		return err
	}
	defer release()
	if err := d.checkRecoveryPod(appConfig.Metadata.Pod); err != nil {
		return err
	}
	return d.createStandardApp(ctx, appConfig)
}

// The caller owns the router install slot, including any wait for RUNNING.
func (d *XEDriver) createStandardApp(ctx context.Context, appConfig *AppHostingConfig) (outcome error) {
	operation := d.beginStandardStageOperation(appConfig.AppName())
	defer func() {
		d.finishStandardStageOperation(operation)
		outcome = errors.Join(outcome, d.cleanupStandardStages(ctx, appConfig.AppName()))
	}()
	packagePath, err := d.stageStandardPackage(ctx, appConfig, operation)
	if err != nil {
		return err
	}
	if err := addStandardImageIdentity(appConfig, packagePath); err != nil {
		return err
	}
	if err := d.installStandardPackage(ctx, appConfig, packagePath, operation); err != nil {
		return err
	}
	if d.standardC8000V() && appConfig.Metadata.Pod != nil {
		return d.confirmStandardInstall(ctx, appConfig, packagePath)
	}
	return nil
}

func (d *XEDriver) installStandardPackage(ctx context.Context, appConfig *AppHostingConfig, packagePath string, operation *standardStageOperation) (outcome error) {
	timeout := appConfig.PackageTimeout()
	if timeout == 0 {
		timeout = defaultPackageTimeout
	}
	if err := d.checkRecoveryPod(appConfig.Metadata.Pod); err != nil {
		return err
	}
	// If deletion wins immediately after an acknowledged write, finish cleanup
	// while this callback still owns the lifecycle slot. An uncertain install
	// retains its fence and staging receipt for normal recovery.
	configured, installDispatched, settled := false, false, false
	defer func() {
		if configured && (!installDispatched || settled) && errors.Is(d.checkRecoveryPod(appConfig.Metadata.Pod), drivers.ErrPodTerminating) {
			outcome = errors.Join(outcome, drivers.ErrPodTerminating, d.DeleteApp(ctx, appConfig.AppName()))
		}
	}()
	cfgPath := "/restconf/data/Cisco-IOS-XE-app-hosting-cfg:app-hosting-cfg-data/apps"
	if err := d.client.Post(ctx, cfgPath, appConfig.Spec.DeviceConfig, d.marshaller); err != nil {
		if !isRESTCONFDataExists(err) {
			return fmt.Errorf("AppHosting config failed for app %s: %w", appConfig.AppName(), err)
		}
		if handled, convergeErr := d.convergeExistingApp(ctx, appConfig, timeout); handled {
			return convergeErr
		}
		// Existing config without an installed app needs the same durable
		// source/path binding as a fresh deployment before recovery installs.
		if err := d.checkRecoveryPod(appConfig.Metadata.Pod); err != nil {
			return err
		}
		if err := d.recordStandardRecoveryImage(ctx, appConfig, packagePath); err != nil {
			return err
		}
	}
	configured = true
	if err := d.checkRecoveryPod(appConfig.Metadata.Pod); err != nil {
		return err
	}
	d.standardStageInstallPending(packagePath)
	installDispatched = true
	if err := d.InstallApp(ctx, appConfig.AppName(), packagePath); !acceptedOrAmbiguousAppHostingRPC(ctx, appConfig.AppName(), "install", err) {
		return fmt.Errorf("failed to install app %s: %w", appConfig.AppName(), err)
	}
	// The active operation already holds the path during the RPC.
	// Only accepted or uncertain installs need it after this callback.
	d.markStandardPathPending(operation)
	if appConfig.Spec.RequiresTwoPhaseStart {
		if err := d.WaitForAppStatus(ctx, appConfig.AppName(), "DEPLOYED", timeout); err != nil {
			return fmt.Errorf("app %s did not reach DEPLOYED state: %w", appConfig.AppName(), err)
		}
		if err := d.activateAndStart(ctx, appConfig, timeout); err != nil {
			settled = errors.Is(err, drivers.ErrPodTerminating)
			return err
		}
	} else if err := d.WaitForAppStatus(ctx, appConfig.AppName(), "RUNNING", timeout); err != nil {
		return fmt.Errorf("app %s did not reach RUNNING after local install: %w", appConfig.AppName(), err)
	}
	settled = true
	d.standardStagesConsumed(operation)
	log.G(ctx).Infof("Successfully installed app %s from device-local package", appConfig.AppName())
	return nil
}

// stageStandardPackage reuses the synchronous RESTCONF copy RPC. A new remote
// install (Always or IfNotPresent) must complete a copy; installing an unchecked
// cache filename is unsafe because IOS-XE can reuse stale data even if it is
// missing. Existing running apps remain handled by lifecycle reconciliation.
// Local paths, including Never, retain their existing offline workflow.
func (d *XEDriver) stageStandardPackage(ctx context.Context, appConfig *AppHostingConfig, operation *standardStageOperation) (string, error) {
	source := appConfig.ImagePath()
	remote, err := validateStandardPackageSource(appConfig)
	if err != nil {
		return "", err
	}
	if !remote {
		if err := d.reserveStandardPath(operation, source, false); err != nil {
			return "", err
		}
		if err := d.preserveStandardPath(source); err != nil {
			return "", err
		}
		return source, nil
	}

	authenticated := source
	if isHTTPURL(source) {
		authenticated, err = d.maybeAddAuthToURL(ctx, source, appConfig.Metadata.PodNamespace, appConfig.ImagePullSecrets())
	}
	if err != nil {
		return "", fmt.Errorf("cannot resolve image credentials for app %s", appConfig.AppName())
	}
	dest := appConfig.PackageDest()
	if dest == "" {
		dest, err = d.allocateStandardStage(ctx, operation)
		if err != nil {
			return "", err
		}
	} else {
		if err := d.reserveStandardPath(operation, dest, true); err != nil {
			return "", err
		}
		if err := d.preserveStandardPath(dest); err != nil {
			return "", err
		}
	}
	d.emitEvent(appConfig, v1.EventTypeNormal, "Pulling", "Pulling image %s", imageReferenceForLog(source))
	err = d.copyRPC(ctx, authenticated, dest)
	d.standardStageCopyResult(dest, err)
	if err != nil {
		return "", fmt.Errorf("copy failed for app %s: %w", appConfig.AppName(), err)
	}
	d.emitEvent(appConfig, v1.EventTypeNormal, "Pulled", "Image copied to %s", dest)
	return dest, nil
}

// validateStandardPackageSource performs the deterministic source/policy checks
// before an image update removes a healthy app. Transfer/authentication still
// run in stageStandardPackage under the normal deployment mutation guard.
func validateStandardPackageSource(appConfig *AppHostingConfig) (bool, error) {
	_, remote, valid := standardPackageReference(appConfig.ImagePath())
	if !valid {
		return false, fmt.Errorf("unsupported package location for app %s", appConfig.AppName())
	}

	if remote && appConfig.ImagePullPolicy() == v1.PullNever {
		return false, fmt.Errorf("app %s: imagePullPolicy is Never but image is a remote URL — image must be pre-loaded on flash", appConfig.AppName())
	}
	return remote, nil
}

// activateAndStart performs the activate → wait ACTIVATED → start → wait RUNNING sequence
// required for all DockerResource (two-phase) apps.
func (d *XEDriver) activateAndStart(ctx context.Context, appConfig *AppHostingConfig, timeout time.Duration) error {
	if err := d.checkRecoveryPod(appConfig.Metadata.Pod); err != nil {
		return err
	}
	if err := d.ActivateApp(ctx, appConfig.AppName()); !acceptedOrAmbiguousAppHostingRPC(ctx, appConfig.AppName(), "activate", err) {
		return fmt.Errorf("failed to activate app %s: %w", appConfig.AppName(), err)
	}
	if err := d.waitForAppStatuses(ctx, appConfig.AppName(), timeout, "ACTIVATED", "STOPPED"); err != nil {
		return fmt.Errorf("app %s did not reach ACTIVATED or STOPPED after activate: %w", appConfig.AppName(), err)
	}
	if err := d.checkRecoveryPod(appConfig.Metadata.Pod); err != nil {
		return err
	}
	if err := d.StartApp(ctx, appConfig.AppName()); !acceptedOrAmbiguousAppHostingRPC(ctx, appConfig.AppName(), "start", err) {
		return fmt.Errorf("failed to start app %s: %w", appConfig.AppName(), err)
	}
	if err := d.WaitForAppStatus(ctx, appConfig.AppName(), "RUNNING", timeout); err != nil {
		return fmt.Errorf("app %s did not reach RUNNING: %w", appConfig.AppName(), err)
	}
	return nil
}

func (d *XEDriver) startAndWait(ctx context.Context, appConfig *AppHostingConfig, timeout time.Duration) error {
	if err := d.checkRecoveryPod(appConfig.Metadata.Pod); err != nil {
		return err
	}
	if err := d.StartApp(ctx, appConfig.AppName()); !acceptedOrAmbiguousAppHostingRPC(ctx, appConfig.AppName(), "start", err) {
		return fmt.Errorf("failed to start app %s: %w", appConfig.AppName(), err)
	}
	if err := d.WaitForAppStatus(ctx, appConfig.AppName(), "RUNNING", timeout); err != nil {
		return fmt.Errorf("app %s did not reach RUNNING after start: %w", appConfig.AppName(), err)
	}
	return nil
}

func acceptedOrAmbiguousAppHostingRPC(ctx context.Context, appID, operation string, err error) bool {
	if err == nil {
		return true
	}
	if !common.IsRESTCONFMutationAmbiguous(err) {
		return false
	}
	log.G(ctx).Warnf("App %s: %s RPC completion uncertain; reconciling from operational state", appID, operation)
	return true
}

func (d *XEDriver) convergeExistingApp(ctx context.Context, appConfig *AppHostingConfig, timeout time.Duration) (bool, error) {
	obs := d.getAppObservation(ctx, appConfig.AppName())
	if !obs.Valid {
		return true, fmt.Errorf("cannot reconcile existing app %s without a valid device-state observation", appConfig.AppName())
	}
	if obs.Present && appConfig.Metadata.Pod != nil {
		configs, err := d.ListAppHostingApps(ctx)
		if err != nil {
			return true, err
		}
		oper, err := d.GetAppOperationalData(ctx)
		if err != nil {
			return true, err
		}
		var configured *Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App
		for _, app := range configs {
			if app != nil && app.ApplicationName != nil && *app.ApplicationName == appConfig.AppName() {
				configured = app
				break
			}
		}
		changed, err := d.standardAppImageChanged(ctx, appConfig.ImagePath(), configured, oper[appConfig.AppName()])
		if err != nil || changed {
			return true, fmt.Errorf("existing app %s does not have a confirmed matching image", appConfig.AppName())
		}
	}
	switch obs.State {
	case "RUNNING":
		return true, nil
	case "ACTIVATED", "STOPPED":
		return true, d.startAndWait(ctx, appConfig, timeout)
	case "DEPLOYED":
		return true, d.activateAndStart(ctx, appConfig, timeout)
	case "INSTALLING":
		if err := d.WaitForAppStatus(ctx, appConfig.AppName(), "DEPLOYED", timeout); err != nil {
			return true, fmt.Errorf("app %s did not reach DEPLOYED while reconciling existing config: %w", appConfig.AppName(), err)
		}
		return true, d.activateAndStart(ctx, appConfig, timeout)
	default:
		if obs.Present {
			return true, fmt.Errorf("cannot reconcile existing app %s in an unsupported device state", appConfig.AppName())
		}
		return false, nil
	}
}

func isRESTCONFDataExists(err error) bool {
	if err == nil {
		return false
	}
	if common.IsRESTCONFStatus(err, http.StatusConflict) && common.HasRESTCONFErrorTag(err, "data-exists") {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "409 Conflict") && strings.Contains(msg, "data-exists")
}

const appHostingRPCPath = "/restconf/operations/Cisco-IOS-XE-rpc:app-hosting"

type postWithResultClient interface {
	PostWithResult(context.Context, string, any, any, func(any) ([]byte, error), func([]byte, any) error) error
}

type appHostingRPCOutput struct {
	Result  string
	Present bool
}

func decodeAppHostingRPCOutput(data []byte, destination any) error {
	output, ok := destination.(*appHostingRPCOutput)
	if !ok || output == nil {
		return fmt.Errorf("invalid app-hosting RPC output destination")
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil {
		return fmt.Errorf("invalid app-hosting RPC JSON")
	}
	if len(document) != 1 {
		return fmt.Errorf("invalid app-hosting RPC document")
	}
	rawOutput, ok := document["Cisco-IOS-XE-rpc:output"]
	if !ok {
		return fmt.Errorf("missing app-hosting RPC output envelope")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rawOutput, &fields); err != nil {
		return fmt.Errorf("invalid app-hosting RPC output envelope")
	}
	rawResult, ok := fields["result"]
	if !ok {
		return fmt.Errorf("missing app-hosting RPC result")
	}
	var result string
	if err := json.Unmarshal(rawResult, &result); err != nil || strings.TrimSpace(result) == "" {
		return fmt.Errorf("invalid app-hosting RPC result")
	}
	output.Result = strings.TrimSpace(result)
	output.Present = true
	return nil
}

// postAppHostingRPC executes the IOS-XE app-hosting RPC using the namespaced
// root required by the 17.18 OpenAPI contract. IOS-XE reports some command
// rejections inside a successful HTTP response, so the YANG output is decoded
// and explicit failures are rejected without copying device text into logs.
func (d *XEDriver) postAppHostingRPC(ctx context.Context, input map[string]any) (string, error) {
	client, ok := d.client.(postWithResultClient)
	if !ok {
		return "", fmt.Errorf("RESTCONF client does not support RPC response decoding")
	}
	payload := map[string]any{
		"Cisco-IOS-XE-rpc:app-hosting": input,
	}
	jsonMarshaller := func(v any) ([]byte, error) { return json.Marshal(v) }
	var response appHostingRPCOutput
	if err := client.PostWithResult(ctx, appHostingRPCPath, payload, &response, jsonMarshaller, decodeAppHostingRPCOutput); err != nil {
		return "", err
	}
	if !response.Present {
		return "", nil
	}
	return response.Result, nil
}

func canonicalAppHostingRPCResult(result string) string {
	normalized := strings.Join(strings.Fields(result), " ")
	return strings.ReplaceAll(normalized, "successfullyCurrent state is:", "successfully Current state is:")
}

func appHostingPackagePathVariants(packagePath string) []string {
	variants := []string{packagePath}
	for _, prefix := range []string{"flash:", "bootflash:", "harddisk:", "usb:", "usbflash0:", "usbflash1:", "nvram:"} {
		if strings.HasPrefix(packagePath, prefix+"/") {
			variants = append(variants, prefix+strings.TrimPrefix(packagePath[len(prefix):], "/"))
			break
		}
		if strings.HasPrefix(packagePath, prefix) && len(packagePath) > len(prefix) {
			variants = append(variants, prefix+"/"+packagePath[len(prefix):])
			break
		}
	}
	return variants
}

// appHostingLifecycleResultMatches accepts only complete, operation-specific
// IOS-XE success responses. The YANG result is arbitrary text, so treating
// every response except a short error blacklist as success is unsafe.
func appHostingLifecycleResultMatches(operation, appID, packagePath, result string) bool {
	result = canonicalAppHostingRPCResult(result)
	switch operation {
	case "install":
		if result == fmt.Sprintf("%s installed successfully Current state is: DEPLOYED", appID) {
			return true
		}
		for _, candidate := range appHostingPackagePathVariants(packagePath) {
			if result == fmt.Sprintf("Installing package '%s' for '%s'. Use 'show app-hosting list' for progress.", candidate, appID) {
				return true
			}
		}
		return false
	case "activate":
		return result == fmt.Sprintf("%s activated successfully Current state is: ACTIVATED", appID) ||
			result == fmt.Sprintf("%s activated successfully Current state is: STOPPED", appID)
	case "start":
		return result == fmt.Sprintf("%s started successfully Current state is: RUNNING", appID)
	case "stop":
		return result == fmt.Sprintf("%s stopped successfully Current state is: STOPPED", appID)
	case "deactivate":
		return result == fmt.Sprintf("%s deactivated successfully Current state is: DEPLOYED", appID)
	case "uninstall":
		return result == fmt.Sprintf("Uninstalling '%s'. Use 'show app-hosting list' for progress.", appID)
	default:
		return false
	}
}

func appHostingRPCResultIsDefinitiveRejection(result string) bool {
	normalized := strings.ToLower(strings.TrimSpace(result))
	return strings.HasPrefix(normalized, "%") ||
		normalized == "error" || strings.HasPrefix(normalized, "error:") || strings.HasPrefix(normalized, "error ") ||
		normalized == "failed" || strings.HasPrefix(normalized, "failed:") || strings.HasPrefix(normalized, "failed ") ||
		normalized == "no action is taken" || normalized == "no action is taken."
}

func appHostingVerificationResultMatches(result string, enabled bool) bool {
	normalized := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(result)), ".")
	state := "disabled"
	if enabled {
		state = "enabled"
	}
	return normalized == "application signature verification "+state ||
		normalized == "application signature verification is "+state
}

// appHostingRPC executes a lifecycle operation on the device.
func (d *XEDriver) appHostingRPC(ctx context.Context, operation string, appID string, extraParams map[string]string) error {
	switch operation {
	case "install", "activate", "start":
		if err := common.RequireStandardAppArtifacts(d.config); err != nil {
			return err
		}
	}
	params := map[string]string{"appid": appID}
	maps.Copy(params, extraParams)
	result, err := d.postAppHostingRPC(ctx, map[string]any{operation: params})
	if err != nil {
		return fmt.Errorf("%s operation failed for app %s: %w", operation, appID, err)
	}
	if strings.TrimSpace(result) == "" {
		return common.NewRESTCONFMutationAmbiguousError(
			fmt.Errorf("%s operation returned no result for app %s", operation, appID),
		)
	}
	if appHostingLifecycleResultMatches(operation, appID, params["package"], result) {
		return nil
	}
	if appHostingRPCResultIsDefinitiveRejection(result) {
		return fmt.Errorf("%s operation result was not recognized as success for app %s; response omitted", operation, appID)
	}
	return common.NewRESTCONFMutationAmbiguousError(
		fmt.Errorf("%s operation returned an unrecognized result for app %s; response omitted", operation, appID),
	)
}

func (d *XEDriver) configureRuntimeSignVerification(ctx context.Context, enabled bool) error {
	action := "disable"
	if enabled {
		action = "enable"
	}
	result, err := d.postAppHostingRPC(ctx, map[string]any{
		"verification": map[string]any{action: []any{nil}},
	})
	if err != nil {
		return fmt.Errorf("verification %s RPC failed: %w", action, err)
	}
	if !appHostingVerificationResultMatches(result, enabled) {
		return fmt.Errorf("verification %s RPC was not accepted by device; response omitted", action)
	}
	return nil
}

// InstallApp installs an app package on the device
func (d *XEDriver) InstallApp(ctx context.Context, appID string, packagePath string) error {
	log.G(ctx).Infof("Installing app %s from package: %s", appID, imageReferenceForLog(packagePath))

	err := d.appHostingRPC(ctx, "install", appID, map[string]string{"package": packagePath})
	if err != nil {
		return err
	}

	log.G(ctx).Infof("Install RPC accepted for app %s", appID)
	return nil
}

// ActivateApp activates an installed app
func (d *XEDriver) ActivateApp(ctx context.Context, appID string) error {
	log.G(ctx).Infof("Activating app %s", appID)

	err := d.appHostingRPC(ctx, "activate", appID, nil)
	if err != nil {
		return err
	}

	log.G(ctx).Infof("Activate RPC accepted for app %s", appID)
	return nil
}

// StartApp starts an activated app
func (d *XEDriver) StartApp(ctx context.Context, appID string) error {
	log.G(ctx).Infof("Starting app %s", appID)

	err := d.appHostingRPC(ctx, "start", appID, nil)
	if err != nil {
		return err
	}

	log.G(ctx).Infof("Start RPC accepted for app %s", appID)
	return nil
}

// StopApp stops a running app
func (d *XEDriver) StopApp(ctx context.Context, appID string) error {
	log.G(ctx).Infof("Stopping app %s", appID)

	err := d.appHostingRPC(ctx, "stop", appID, nil)
	if err != nil {
		return err
	}

	log.G(ctx).Infof("Stop RPC accepted for app %s", appID)
	return nil
}

// DeactivateApp deactivates an activated app
func (d *XEDriver) DeactivateApp(ctx context.Context, appID string) error {
	log.G(ctx).Infof("Deactivating app %s", appID)

	err := d.appHostingRPC(ctx, "deactivate", appID, nil)
	if err != nil {
		return err
	}

	log.G(ctx).Infof("Deactivate RPC accepted for app %s", appID)
	return nil
}

// UninstallApp uninstalls an app from the device
func (d *XEDriver) UninstallApp(ctx context.Context, appID string) error {
	log.G(ctx).Infof("Uninstalling app %s", appID)

	err := d.appHostingRPC(ctx, "uninstall", appID, nil)
	if err != nil {
		return err
	}

	log.G(ctx).Infof("Uninstall RPC accepted for app %s", appID)
	return nil
}

// WaitForAppStatus polls the device until the app reaches the expected status or times out.
func (d *XEDriver) WaitForAppStatus(ctx context.Context, appID string, expectedStatus string, maxWaitTime time.Duration) error {
	return d.waitForAppStatuses(ctx, appID, maxWaitTime, expectedStatus)
}

func (d *XEDriver) waitForAppStatuses(ctx context.Context, appID string, maxWaitTime time.Duration, expectedStatuses ...string) error {
	expected := strings.Join(expectedStatuses, " or ")
	log.G(ctx).Debugf("Waiting for app %s to reach status: %s", appID, expected)

	pollInterval := 2 * time.Second
	deadline := time.Now().Add(maxWaitTime)

	for time.Now().Before(deadline) {
		path := "/restconf/data/Cisco-IOS-XE-app-hosting-oper:app-hosting-oper-data"

		root := &Cisco_IOS_XEAppHostingOper_AppHostingOperData{}
		err := d.client.Get(ctx, path, root, d.getRestconfUnmarshaller())
		if err != nil {
			log.G(ctx).Debugf("Failed to fetch oper data: %v", err)
			time.Sleep(pollInterval)
			continue
		}

		for _, app := range root.App {
			if app.Name == nil || *app.Name != appID {
				continue
			}

			if app.Details != nil && app.Details.State != nil {
				currentState := *app.Details.State
				log.G(ctx).Debugf("App %s current state: %s (waiting for: %s)", appID, currentState, expected)

				for _, expectedStatus := range expectedStatuses {
					if currentState == expectedStatus {
						log.G(ctx).Infof("App %s reached expected status: %s", appID, currentState)
						return nil
					}
				}
			}
			break
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("context cancelled while waiting for app %s status", appID)
		case <-time.After(pollInterval):
		}
	}

	return fmt.Errorf("timeout waiting for app %s to reach status %s after %v", appID, expected, maxWaitTime)
}

// WaitForAppNotPresent polls the device until the app is no longer in operational data
func (d *XEDriver) WaitForAppNotPresent(ctx context.Context, appID string, maxWaitTime time.Duration) error {
	log.G(ctx).Infof("Waiting for app %s to be removed from oper data", appID)

	pollInterval := 2 * time.Second
	deadline := time.Now().Add(maxWaitTime)

	for time.Now().Before(deadline) {
		path := "/restconf/data/Cisco-IOS-XE-app-hosting-oper:app-hosting-oper-data"

		root := &Cisco_IOS_XEAppHostingOper_AppHostingOperData{}
		err := d.client.Get(ctx, path, root, d.getRestconfUnmarshaller())
		if err != nil {
			log.G(ctx).Debugf("Failed to fetch oper data: %v", err)
			time.Sleep(pollInterval)
			continue
		}

		found := false
		for _, app := range root.App {
			if app.Name != nil && *app.Name == appID {
				found = true
				break
			}
		}

		if !found {
			log.G(ctx).Infof("App %s no longer present in oper data", appID)
			return nil
		}

		log.G(ctx).Debugf("App %s still present in oper data, waiting...", appID)

		select {
		case <-ctx.Done():
			return fmt.Errorf("context cancelled while waiting for app %s to be removed", appID)
		case <-time.After(pollInterval):
		}
	}

	return fmt.Errorf("timeout waiting for app %s to be removed from oper data after %v", appID, maxWaitTime)
}

// ListAppHostingApps queries the device for all configured AppHosting apps.
// Returns a slice of all app configurations found on the device.
func (d *XEDriver) ListAppHostingApps(ctx context.Context) ([]*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App, error) {
	path := "/restconf/data/Cisco-IOS-XE-app-hosting-cfg:app-hosting-cfg-data"

	appsContainer := &Cisco_IOS_XEAppHostingCfg_AppHostingCfgData{}

	err := d.client.Get(ctx, path, appsContainer, d.getRestconfUnmarshaller())
	if err != nil {
		return nil, fmt.Errorf("failed to fetch app configs: %w", err)
	}

	if appsContainer.Apps == nil || len(appsContainer.Apps.App) == 0 {
		log.G(ctx).Debug("No apps found on device")
		return []*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App{}, nil
	}

	// Convert map to slice for easier iteration
	appsList := make([]*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App, 0, len(appsContainer.Apps.App))
	for _, app := range appsContainer.Apps.App {
		appsList = append(appsList, app)
	}

	log.G(ctx).Debugf("Found %d apps on device", len(appsList))
	return appsList, nil
}

// GetAppOperationalData queries the device for operational data of all AppHosting apps.
// Returns a map of appName -> operational data.
func (d *XEDriver) GetAppOperationalData(ctx context.Context) (map[string]*Cisco_IOS_XEAppHostingOper_AppHostingOperData_App, error) {
	path := "/restconf/data/Cisco-IOS-XE-app-hosting-oper:app-hosting-oper-data?fields=app"

	root := &Cisco_IOS_XEAppHostingOper_AppHostingOperData{}
	err := d.client.Get(ctx, path, root, d.getRestconfUnmarshaller())
	if err != nil {
		return nil, fmt.Errorf("failed to fetch app operational data: %w", err)
	}

	if root.App == nil {
		log.G(ctx).Debug("No operational data found on device")
		return make(map[string]*Cisco_IOS_XEAppHostingOper_AppHostingOperData_App), nil
	}

	log.G(ctx).Debugf("Fetched operational data for %d apps", len(root.App))
	return root.App, nil
}

// DiscoverAppDHCPIP queries the device for the app's IP address from app-hosting-oper-data.
// The NetworkInterface struct contains the IPv4 address directly, so no ARP lookup is needed.
// Returns the discovered IP address, or an error if not found.
// --- REQUIRES VERIFICATION IN NEW CODE, not working in current c8kv router code - "c9300 running 26.01 dev image seems to work for ipv4" ---
func (d *XEDriver) DiscoverAppDHCPIP(ctx context.Context, appName string) (string, error) {
	log.G(ctx).Debugf("Discovering DHCP IP for app: %s", appName)

	// Query app-hosting-oper-data for the app's network interfaces
	appOperPath := "/restconf/data/Cisco-IOS-XE-app-hosting-oper:app-hosting-oper-data"

	root := &Cisco_IOS_XEAppHostingOper_AppHostingOperData{}
	err := d.client.Get(ctx, appOperPath, root, d.getRestconfUnmarshaller())
	if err != nil {
		return "", fmt.Errorf("failed to fetch app oper data: %w", err)
	}

	// Find the specific app in the operational data
	var appOperData *Cisco_IOS_XEAppHostingOper_AppHostingOperData_App
	for _, app := range root.App {
		if app.Name != nil && *app.Name == appName {
			appOperData = app
			break
		}
	}

	if appOperData == nil {
		return "", fmt.Errorf("app %s not found in operational data", appName)
	}

	// Extract IPv4 address from network interfaces
	if appOperData.NetworkInterfaces != nil {
		for macAddr, netIf := range appOperData.NetworkInterfaces.NetworkInterface {
			if netIf.Ipv4Address != nil && *netIf.Ipv4Address != "" {
				ipAddress := *netIf.Ipv4Address
				log.G(ctx).Infof("Discovered DHCP IP for app %s (MAC: %s): %s", appName, macAddr, ipAddress)
				return ipAddress, nil
			}
		}
	}

	return "", fmt.Errorf("no IPv4 address found for app %s", appName)
}

// GetHostedApps returns a lightweight summary of all app-hosting containers
// on the device, suitable for topology emission.  It merges config (RunOpts
// labels) and oper data (state, network interfaces) into common.HostedApp
// structs.
func (d *XEDriver) GetHostedApps(ctx context.Context) ([]common.HostedApp, error) {
	operMap, err := d.GetAppOperationalData(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch oper data for hosted apps: %w", err)
	}

	var apps []common.HostedApp
	for appName, oper := range operMap {
		ha := common.HostedApp{AppID: appName}

		// State
		if oper.Details != nil && oper.Details.State != nil {
			ha.State = *oper.Details.State
		}

		// K8s metadata from RunOpts labels (oper data mirrors the configured RunOpts)
		if oper.Details != nil && oper.Details.DockerRunOpts != nil {
			line := *oper.Details.DockerRunOpts
			ha.PodName = common.ExtractLabelValue(line, common.LabelPodName)
			ha.PodNamespace = common.ExtractLabelValue(line, common.LabelPodNamespace)
			ha.PodUID = common.ExtractLabelValue(line, common.LabelPodUID)
			ha.ContainerName = common.ExtractContainerNameFromLabels(line)
		}

		// Fallback: derive metadata from CVK naming convention
		if ha.PodUID == "" || ha.ContainerName == "" {
			if idx, uid, ok := common.ParseCVKAppName(appName); ok {
				if ha.PodUID == "" {
					ha.PodUID = uid
				}
				if ha.ContainerName == "" {
					ha.ContainerName = fmt.Sprintf("container-%d", idx)
				}
				if ha.PodName == "" {
					ha.PodName = appName
				}
				if ha.PodNamespace == "" {
					ha.PodNamespace = "default"
				}
			}
		}

		// Network info from the first interface with an IP
		if oper.NetworkInterfaces != nil {
			for mac, netIf := range oper.NetworkInterfaces.NetworkInterface {
				if netIf == nil {
					continue
				}
				ha.MACAddress = mac
				if netIf.AttachedInterface != nil {
					ha.AttachedInterface = *netIf.AttachedInterface
				}
				if netIf.Ipv4Address != nil && *netIf.Ipv4Address != "" {
					ha.IPv4Address = *netIf.Ipv4Address
					break // prefer the interface that has an IP
				}
			}
		}

		apps = append(apps, ha)
	}

	log.G(ctx).Debugf("GetHostedApps: found %d hosted apps", len(apps))
	return apps, nil
}

// isHTTPURL reports whether s is an absolute HTTP(S) URL with a host.
func isHTTPURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Host != "" && (strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https"))
}

// copyRPC downloads a file from source to destination using the IOS-XE copy RESTCONF RPC.
// The call is synchronous and may block for several minutes while the device fetches the image.
func (d *XEDriver) copyRPC(ctx context.Context, source, destination string) error {
	safeSource := imageReferenceForLog(source)
	safeDestination := imageReferenceForLog(destination)
	log.G(ctx).Infof("Starting copy operation (may take several minutes): %s -> %s", safeSource, safeDestination)

	payload := map[string]interface{}{
		"Cisco-IOS-XE-rpc:copy": map[string]string{
			"source-drop-node-name":      source,
			"destination-drop-node-name": destination,
		},
	}

	path := "/restconf/operations/Cisco-IOS-XE-rpc:copy"
	jsonMarshaller := func(v any) ([]byte, error) { return json.Marshal(v) }

	client, ok := d.client.(postWithResultClient)
	if !ok {
		return fmt.Errorf("copy RPC requires response decoding")
	}
	var response appHostingRPCOutput
	if err := client.PostWithResult(ctx, path, payload, &response, jsonMarshaller, decodeAppHostingRPCOutput); err != nil {
		log.G(ctx).Errorf("Copy RPC failed - source: %s, destination: %s, error: %v", safeSource, safeDestination, err)
		return fmt.Errorf("copy RPC failed (%s -> %s): %w", safeSource, safeDestination, err)
	}
	// Qualified synchronous copy contract on IOS-XE 17.18. A 2xx envelope
	// alone, an empty reply, or arbitrary device text is not completion.
	if !response.Present || strings.TrimSpace(response.Result) != "RPC request successful" {
		return fmt.Errorf("copy RPC did not confirm completion (%s -> %s)", safeSource, safeDestination)
	}

	log.G(ctx).Infof("Copy operation completed successfully: %s -> %s", safeSource, safeDestination)
	return nil
}

// imageReferenceForLog removes URL credentials, query parameters, and
// fragments while retaining enough source information for operators. Local
// device paths are returned unchanged.
func imageReferenceForLog(raw string) string {
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return "<redacted-image-reference>"
		}
	}
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil {
		return "<redacted-image-reference>"
	}
	if u.Host == "" {
		if strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https") {
			return "<redacted-http-image>"
		}
		if u.Scheme != "" && !isIOSXEDeviceFilesystemScheme(u.Scheme) {
			return "<redacted-image-reference>"
		}
	}
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	return u.String()
}

func isIOSXEDeviceFilesystemScheme(scheme string) bool {
	switch strings.ToLower(scheme) {
	case "bootflash", "harddisk", "flash", "nvram", "usb":
		return true
	default:
		return false
	}
}

// registryAuth holds registry credentials resolved from an imagePullSecret.
type registryAuth struct {
	Username string
	Password string
	Token    string
}

// pullAuthScope matches a dockerconfig key to an HTTP package destination.
// Explicit schemes and ports constrain credentials; a scheme-less host key
// retains support for either HTTP or HTTPS. Path scopes never match siblings.
func pullAuthScope(key string, source *url.URL) (int, bool) {
	explicitScheme := strings.Contains(key, "://")
	if !explicitScheme {
		key = "https://" + key
	}
	scope, err := url.Parse(key)
	if err != nil || scope.Hostname() == "" || scope.User != nil || scope.RawQuery != "" || scope.ForceQuery || scope.Fragment != "" {
		return 0, false
	}
	if !strings.EqualFold(scope.Scheme, "http") && !strings.EqualFold(scope.Scheme, "https") {
		return 0, false
	}
	if explicitScheme && !strings.EqualFold(scope.Scheme, source.Scheme) {
		return 0, false
	}
	if !strings.EqualFold(scope.Hostname(), source.Hostname()) || scope.Port() != source.Port() || strings.HasSuffix(scope.Host, ":") || strings.HasSuffix(source.Host, ":") {
		return 0, false
	}
	if scope.Path == "" || scope.Path == "/" {
		return 0, true
	}
	// Do not guess how a device, proxy or server will normalize an escaped or
	// traversing path. Such paths cannot establish a restricted credential scope.
	for _, candidate := range []*url.URL{scope, source} {
		if candidate.RawPath != "" || strings.Contains(candidate.EscapedPath(), "%") || strings.Contains(candidate.Path, "\\") || strings.Contains(candidate.Path, "//") {
			return 0, false
		}
		for _, segment := range strings.Split(candidate.Path, "/") {
			if segment == "." || segment == ".." {
				return 0, false
			}
		}
	}
	prefix := strings.TrimSuffix(scope.Path, "/")
	if source.Path != prefix && !strings.HasPrefix(source.Path, prefix+"/") {
		return 0, false
	}
	return len(prefix), true
}

// authFromSecret extracts credentials scoped to the requested package URL.
// Matching entries use the most specific path first, with stable key ordering
// for equivalent scopes. Returns nil, nil when no usable credentials match.
func authFromSecret(secret *v1.Secret, srcURL string) (*registryAuth, error) {
	if token, ok := secret.Data["token"]; ok && len(token) > 0 {
		return &registryAuth{Token: string(token)}, nil
	}

	dcj, ok := secret.Data[".dockerconfigjson"]
	if !ok {
		return nil, nil
	}
	source, err := url.Parse(srcURL)
	if err != nil || source.Hostname() == "" || (!strings.EqualFold(source.Scheme, "http") && !strings.EqualFold(source.Scheme, "https")) {
		return nil, fmt.Errorf("invalid package URL for imagePullSecrets")
	}

	var cfg struct {
		Auths map[string]struct {
			Username      string `json:"username"`
			Password      string `json:"password"`
			Auth          string `json:"auth"`
			IdentityToken string `json:"identitytoken"`
			RegistryToken string `json:"registrytoken"`
		} `json:"auths"`
	}
	if err := json.Unmarshal(dcj, &cfg); err != nil {
		return nil, fmt.Errorf("failed to parse .dockerconfigjson: %w", err)
	}

	type matchedScope struct {
		key    string
		length int
	}
	var matches []matchedScope
	for key := range cfg.Auths {
		if length, matchesSource := pullAuthScope(key, source); matchesSource {
			matches = append(matches, matchedScope{key: key, length: length})
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].length != matches[j].length {
			return matches[i].length > matches[j].length
		}
		return matches[i].key < matches[j].key
	})
	for _, match := range matches {
		entry := cfg.Auths[match.key]
		if entry.IdentityToken != "" {
			return &registryAuth{Token: entry.IdentityToken}, nil
		}
		if entry.RegistryToken != "" {
			return &registryAuth{Token: entry.RegistryToken}, nil
		}
		if entry.Username != "" {
			return &registryAuth{Username: entry.Username, Password: entry.Password}, nil
		}
		if entry.Auth != "" {
			decoded, err := base64.StdEncoding.DecodeString(entry.Auth)
			if err != nil {
				continue
			}
			parts := strings.SplitN(string(decoded), ":", 2)
			if len(parts) == 2 {
				return &registryAuth{Username: parts[0], Password: parts[1]}, nil
			}
		}
	}
	return nil, nil
}

// resolveAuthFromPullSecrets iterates pull secrets and returns the first usable auth.
func (d *XEDriver) resolveAuthFromPullSecrets(ctx context.Context, namespace, srcURL string, refs []v1.LocalObjectReference) (*registryAuth, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	if namespace == "" {
		return nil, fmt.Errorf("Pod namespace is required to resolve imagePullSecrets")
	}
	secretLister, _ := d.podResourceListers(namespace)
	if secretLister == nil {
		return nil, fmt.Errorf("secret lister not available for Pod namespace %s", namespace)
	}
	resolutionFailed := false
	for _, ref := range refs {
		secret, err := secretLister.Get(ref.Name)
		if err != nil {
			log.G(ctx).Warnf("Failed to get imagePullSecret %q: %v", ref.Name, err)
			resolutionFailed = true
			continue
		}
		if secret == nil || secret.Namespace != namespace {
			return nil, fmt.Errorf("imagePullSecret %s does not belong to Pod namespace %s", ref.Name, namespace)
		}
		auth, err := authFromSecret(secret, srcURL)
		if err != nil {
			log.G(ctx).Warnf("Failed to parse imagePullSecret %q: %v", ref.Name, err)
			resolutionFailed = true
			continue
		}
		if auth != nil {
			return auth, nil
		}
	}
	if resolutionFailed {
		return nil, fmt.Errorf("unable to resolve imagePullSecrets")
	}
	return nil, nil
}

// maybeAddAuthToURL embeds basic-auth credentials into srcURL if pull secrets provide them
// and the URL does not already carry credentials.
// Token auth is resolved but not applied (copy RPC payload does not support headers).
func (d *XEDriver) maybeAddAuthToURL(ctx context.Context, srcURL, namespace string, refs []v1.LocalObjectReference) (string, error) {
	u, parseErr := url.Parse(srcURL)
	if parseErr != nil {
		return srcURL, parseErr
	}
	if u.User != nil {
		return srcURL, nil // Explicit URL credentials do not use pull Secrets.
	}
	auth, err := d.resolveAuthFromPullSecrets(ctx, namespace, srcURL, refs)
	if err != nil || auth == nil {
		return srcURL, err
	}
	if auth.Username == "" {
		return srcURL, nil // token auth — cannot be embedded in URL
	}
	u.User = url.UserPassword(auth.Username, auth.Password)
	return u.String(), nil
}
