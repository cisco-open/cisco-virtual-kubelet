// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0
package iosxe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
	"github.com/google/uuid"
	"github.com/virtual-kubelet/virtual-kubelet/log"
	"k8s.io/apimachinery/pkg/labels"
)

const standardFilesystemPath = "/restconf/data/Cisco-IOS-XE-platform-software-oper:cisco-platform-software/q-filesystem"

var standardStageName = regexp.MustCompile(`^cvk-stage-[a-f0-9]{32}\.tar$`)

// Receipts are minted only after a fresh, random destination is observed absent.
// They are not reconstructed from filenames. An old file or a replacement worker
// without its receipt must preserve the file, even when its name looks managed.
// All file mutations run inside the existing complete device mutation guard.
type standardStageReceipt struct {
	appID, path, statPath               string
	copied, safe, deleting, quarantined bool
	owner                               *standardStageOperation
}

// An operation owns its fresh receipts until its config/install handoff has
// finished. A concurrent status or cleanup pass must not consume those files.
// Capture inactive receipts before observing native state so a delayed RUNNING
// or teardown observation cannot authorize cleanup of a newer installation.
type standardStageOperation struct {
	appID        string
	observed     map[*standardStageReceipt]struct{}
	observedUses []*standardStageOperation
}

func (d *XEDriver) beginStandardStageOperation(appID string) *standardStageOperation {
	operation := &standardStageOperation{appID: appID, observed: make(map[*standardStageReceipt]struct{})}
	d.standardStagingMu.Lock()
	defer d.standardStagingMu.Unlock()
	for _, receipt := range d.standardStaging {
		if receipt.appID == appID && receipt.owner == nil {
			operation.observed[receipt] = struct{}{}
		}
	}
	for owner, use := range d.standardPathUses {
		if owner.appID == appID && use.finished {
			operation.observedUses = append(operation.observedUses, owner)
		}
	}
	return operation
}

func (d *XEDriver) finishStandardStageOperation(operation *standardStageOperation) {
	d.standardStagingMu.Lock()
	defer d.standardStagingMu.Unlock()
	if use, ok := d.standardPathUses[operation]; ok {
		if use.pending {
			use.finished = true
			d.standardPathUses[operation] = use
		} else {
			delete(d.standardPathUses, operation)
		}
	}
	for _, receipt := range d.standardStaging {
		if receipt.owner == operation {
			receipt.owner = nil
		}
	}
}

// Caller files never acquire a cleanup receipt. A write must exclude other
// copies and local readers until the device consumes the file. An async
// install keeps its reservation across status passes.
type standardPathUse struct {
	key                      string
	write, pending, finished bool
}

func standardPathKey(source string) string {
	ref, _, _ := standardPackageReference(source)
	// Some platforms expose flash under both names.
	ref = strings.ToLower(ref)
	if strings.HasPrefix(ref, "bootflash:") {
		return "flash:" + strings.TrimPrefix(ref, "bootflash:")
	}
	return ref
}

func (d *XEDriver) checkStandardDestination(appID, source string) error {
	if source == "" || d.podLister == nil {
		return nil
	}
	key := standardPathKey(source)
	// Check the node's desired paths too. This covers an offline source
	// or another Pod's explicit destination across worker restarts.
	pods, err := d.podLister.List(labels.Everything())
	if err != nil {
		return fmt.Errorf("check package destination: %w", err)
	}
	for _, pod := range pods {
		dest, _ := getPackageDest(pod)
		ids := common.GenerateContainerAppIDs(pod)
		for _, c := range pod.Spec.Containers {
			id := ids[c.Name]
			if id == appID {
				continue
			}
			other := c.Image
			if _, remote, _ := standardPackageReference(other); remote {
				other = standardAppDestination(dest, id, pod)
			}
			if other != "" && standardPathKey(other) == key {
				return fmt.Errorf("package destination belongs to another app; use automatic staging")
			}
		}
	}
	return nil
}

func (d *XEDriver) reserveStandardPath(op *standardStageOperation, source string, write bool) error {
	key := standardPathKey(source)
	if key == "" || op == nil {
		return fmt.Errorf("unrecognized Standard package path or missing operation")
	}
	if write {
		if err := d.checkStandardDestination(op.appID, source); err != nil {
			return err
		}
	}
	d.standardStagingMu.Lock()
	defer d.standardStagingMu.Unlock()
	for _, use := range d.standardPathUses {
		if use.key == key && (write || use.write) {
			return fmt.Errorf("package path is in use; retry after installation completes")
		}
	}
	if d.standardPathUses == nil {
		d.standardPathUses = make(map[*standardStageOperation]standardPathUse)
	}
	d.standardPathUses[op] = standardPathUse{key: key, write: write}
	return nil
}

func (d *XEDriver) markStandardPathPending(op *standardStageOperation) {
	d.standardStagingMu.Lock()
	defer d.standardStagingMu.Unlock()
	if use, ok := d.standardPathUses[op]; ok {
		use.pending = true
		d.standardPathUses[op] = use
	}
}

type standardFilesystemInventory struct {
	Locations []struct {
		FRU        string `json:"fru"`
		Slot       *int   `json:"slot"`
		Bay        *int   `json:"bay"`
		Chassis    *int   `json:"chassis"`
		Partitions []struct {
			Name     string `json:"name"`
			Writable *bool  `json:"is-writable"`
			Primary  bool   `json:"is-primary"`
		} `json:"partitions"`
	} `json:"Cisco-IOS-XE-platform-software-oper:q-filesystem"`
}
type standardFileInfo struct {
	Entries []struct {
		Name string `json:"full-path"`
		Type string `json:"type"`
	} `json:"Cisco-IOS-XE-platform-software-oper:partition-content"`
}

func (d *XEDriver) standardFlashPartition(ctx context.Context) (string, error) {
	return d.standardPartition(ctx, "flash:", true)
}

// Offline packages may reside on a read-only partition. A writable flash
// partition remains mandatory for file ownership and staging cleanup.
func (d *XEDriver) standardPartition(ctx context.Context, filesystem string, writable bool) (string, error) {
	var inventory standardFilesystemInventory
	// Do not retrieve the recursive filesystem inventory: it can exceed the
	// response bound. The exact file key is queried separately below.
	query := url.Values{"fields": {"fru;slot;bay;chassis;partitions(name;is-writable;is-primary)"}}
	if err := d.client.Get(ctx, standardFilesystemPath+"?"+query.Encode(), &inventory, json.Unmarshal); err != nil {
		return "", fmt.Errorf("read Standard staging filesystem: %w", err)
	}
	var candidates, primary []string
	for _, loc := range inventory.Locations {
		if loc.FRU == "" || loc.Slot == nil || loc.Bay == nil || loc.Chassis == nil {
			continue
		}
		for _, part := range loc.Partitions {
			if part.Name != filesystem || writable && (part.Writable == nil || !*part.Writable) {
				continue
			}
			key := url.PathEscape(loc.FRU) + "," + strconv.Itoa(*loc.Slot) + "," + strconv.Itoa(*loc.Bay) + "," + strconv.Itoa(*loc.Chassis)
			candidate := standardFilesystemPath + "=" + key + "/partitions=" + strings.ReplaceAll(url.PathEscape(filesystem), ":", "%3A")
			candidates = append(candidates, candidate)
			if part.Primary {
				primary = append(primary, candidate)
			}
		}
	}
	if len(candidates) == 1 {
		return candidates[0], nil
	}
	if len(primary) == 1 {
		return primary[0], nil
	}
	return "", fmt.Errorf("cannot identify one suitable Standard partition for %s", filesystem)
}

func standardFileQuery(partition, name string) string {
	return partition + "/partition-content=" + url.PathEscape(name) + "?" + url.Values{"fields": {"full-path;type"}}.Encode()
}

// Check an exact regular file before replacing a healthy app. A missing
// model, ambiguous partition, directory or malformed response cannot prove
// availability. Never adopt or delete a preloaded file during this check.
func (d *XEDriver) checkStandardLocalPackage(ctx context.Context, source string) error {
	ref, remote, valid := standardPackageReference(source)
	fs, name, qualified := strings.Cut(ref, ":")
	if !valid || remote || !qualified || name == "" || path.Clean(name) != name || strings.HasPrefix(name, "/") {
		return fmt.Errorf("offline replacement requires a device filesystem and an exact file path")
	}
	for _, segment := range strings.Split(name, "/") {
		if segment == "." || segment == ".." || !isSafeIOSXEPackagePathSegment(segment) {
			return fmt.Errorf("invalid offline package path")
		}
	}
	partition, err := d.standardPartition(ctx, fs+":", false)
	if err != nil {
		return err
	}
	exists, regular, err := d.standardStageFile(ctx, standardFileQuery(partition, name), name)
	if err != nil {
		return err
	}
	if !exists || !regular {
		return fmt.Errorf("offline replacement package is missing or is not a regular file")
	}
	return nil
}

func (d *XEDriver) standardStageFile(ctx context.Context, statPath, name string) (exists bool, regular bool, err error) {
	var info standardFileInfo
	if err := d.client.Get(ctx, statPath, &info, json.Unmarshal); err != nil {
		// Qualified exact-key response after validating the parent flash partition.
		// A missing root/parent or a malformed 2xx reply is never absence evidence.
		if common.IsRESTCONFStatus(err, http.StatusNotFound) && (common.HasRESTCONFErrorTag(err, "invalid-value") || common.HasRESTCONFErrorTag(err, "data-missing")) {
			return false, false, nil
		}
		return false, false, fmt.Errorf("observe Standard staging file: %w", err)
	}
	if len(info.Entries) != 1 || info.Entries[0].Name != name || info.Entries[0].Type == "" {
		return false, false, fmt.Errorf("unrecognized Standard staging file observation")
	}
	return true, info.Entries[0].Type == "file", nil
}

func (d *XEDriver) allocateStandardStage(ctx context.Context, operation *standardStageOperation) (string, error) {
	partition, err := d.standardFlashPartition(ctx)
	if err != nil {
		// Cleanup capability is optional. Firmware without this operational model
		// keeps the existing copy-first flow, using an unowned unique path.
		// No file may be deleted without the qualified absence observation.
		return d.unownedStandardStage(ctx, err)
	}
	for attempt := 0; attempt < 3; attempt++ {
		id, err := uuid.NewRandom()
		if err != nil {
			return "", fmt.Errorf("allocate Standard staging identity: %w", err)
		}
		name := "cvk-stage-" + strings.ReplaceAll(id.String(), "-", "") + ".tar"
		statPath := standardFileQuery(partition, name)
		exists, _, err := d.standardStageFile(ctx, statPath, name)
		if err != nil {
			return d.unownedStandardStage(ctx, err)
		}
		if exists {
			continue
		}
		receipt := &standardStageReceipt{appID: operation.appID, path: "flash:/" + name, statPath: statPath, owner: operation}
		d.standardStagingMu.Lock()
		if d.standardStaging == nil {
			d.standardStaging = make(map[string]*standardStageReceipt)
		}
		d.standardStaging[receipt.path] = receipt
		d.standardStagingMu.Unlock()
		return receipt.path, nil
	}
	return "", fmt.Errorf("could not allocate an unused Standard staging file")
}

func (d *XEDriver) unownedStandardStage(ctx context.Context, cause error) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	file := "flash:/cvk-stage-" + strings.ReplaceAll(id.String(), "-", "") + ".tar"
	log.G(ctx).WithError(cause).Warnf("Standard staging ownership could not be established; retaining %s after use", file)
	return file, nil
}

// A caller-specified destination or local source is persistent caller storage.
// Adoption relinquishes an idle receipt only after its current owner finishes.
// Match by basename to cover aliases of the device filesystem.
func (d *XEDriver) preserveStandardPath(source string) error {
	u, err := url.Parse(source)
	if err != nil {
		return err
	}
	name := path.Base(u.Path)
	if u.Opaque != "" {
		name = path.Base(u.Opaque)
	}
	if !standardStageName.MatchString(name) {
		return nil
	}
	d.standardStagingMu.Lock()
	defer d.standardStagingMu.Unlock()
	for file, r := range d.standardStaging {
		if path.Base(file) != name {
			continue
		}
		if r.owner != nil || r.deleting {
			return fmt.Errorf("Standard staging file is in use; retry local adoption")
		}
		delete(d.standardStaging, file)
	}
	return nil
}

func (d *XEDriver) standardStageCopyResult(file string, err error) {
	d.standardStagingMu.Lock()
	defer d.standardStagingMu.Unlock()
	r := d.standardStaging[file]
	if r == nil {
		return
	}
	if err == nil {
		r.copied = true
		r.safe = true
		return
	}
	// The qualified synchronous copy RPC has returned a definitive 4xx error.
	// Timeouts, lost replies, 5xx and unknown output retain the file for inspection.
	var response *common.RESTCONFError
	if !common.IsRESTCONFMutationAmbiguous(err) && errors.As(err, &response) && response.StatusCode >= 400 && response.StatusCode < 500 {
		r.safe = true
		return
	}
	r.quarantined = true
}
func (d *XEDriver) standardStageInstallPending(file string) {
	d.standardStagingMu.Lock()
	defer d.standardStagingMu.Unlock()
	if r := d.standardStaging[file]; r != nil {
		r.safe = false
	}
}
func (d *XEDriver) standardStagesConsumed(operation *standardStageOperation) {
	d.standardStagingMu.Lock()
	defer d.standardStagingMu.Unlock()
	delete(d.standardPathUses, operation)
	for _, prior := range operation.observedUses {
		delete(d.standardPathUses, prior)
	}
	for _, r := range d.standardStaging {
		_, observed := operation.observed[r]
		if r.appID == operation.appID && r.copied && !r.quarantined &&
			(r.owner == operation || (r.owner == nil && observed)) {
			r.safe = true
		}
	}
}
func (d *XEDriver) hasStandardStageCleanup(appID string) bool {
	d.standardStagingMu.Lock()
	defer d.standardStagingMu.Unlock()
	for op, use := range d.standardPathUses {
		if op.appID == appID && use.finished {
			return true
		}
	}
	for _, r := range d.standardStaging {
		if r.appID == appID && !r.quarantined {
			return true
		}
	}
	return false
}

func (d *XEDriver) cleanupStandardStages(ctx context.Context, appID string) error {
	if d.verifiedMode() {
		return nil
	}
	d.standardStagingMu.Lock()
	var pending []*standardStageReceipt
	for _, r := range d.standardStaging {
		if r.appID == appID && r.owner == nil && r.safe && !r.deleting && !r.quarantined {
			r.deleting = true
			pending = append(pending, r)
		}
	}
	d.standardStagingMu.Unlock()
	var result error
	for _, r := range pending {
		err := d.removeStandardStage(ctx, r)
		d.standardStagingMu.Lock()
		r.deleting = false
		if err == nil {
			delete(d.standardStaging, r.path)
		} else if common.IsRESTCONFMutationAmbiguous(err) {
			r.quarantined = true
		}
		d.standardStagingMu.Unlock()
		if err != nil {
			result = errors.Join(result, err)
			log.G(ctx).WithError(err).Warnf("Standard staging cleanup retained %s", r.path)
		} else {
			log.G(ctx).Infof("Standard staging cleanup confirmed absent: %s (app %s)", r.path, r.appID)
		}
	}
	return result
}

func (d *XEDriver) removeStandardStage(ctx context.Context, r *standardStageReceipt) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	name := path.Base(r.path)
	if !standardStageName.MatchString(name) || r.path != "flash:/"+name {
		return fmt.Errorf("refusing non-owned Standard staging path")
	}
	exists, regular, err := d.standardStageFile(ctx, r.statPath, name)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	if !regular {
		return fmt.Errorf("refusing Standard staging cleanup of non-regular file")
	}
	client, ok := d.client.(postWithResultClient)
	if !ok {
		return fmt.Errorf("Standard cleanup requires RPC response decoding")
	}
	var response appHostingRPCOutput
	payload := map[string]any{"Cisco-IOS-XE-rpc:delete": map[string]string{"filename-drop-node-name": r.path}}
	if err = client.PostWithResult(ctx, "/restconf/operations/Cisco-IOS-XE-rpc:delete", payload, &response, json.Marshal, decodeAppHostingRPCOutput); err != nil {
		deleteErr := fmt.Errorf("delete Standard staging file: %w", err)
		var rejection *common.RESTCONFError
		if !common.IsRESTCONFMutationAmbiguous(err) && errors.As(err, &rejection) && rejection.StatusCode >= 400 && rejection.StatusCode < 500 {
			return deleteErr
		}
		// A failed dispatch response, including a plain RESTCONF 5xx, does not
		// prove deletion was rejected. Quarantine its receipt rather than retrying
		// a write whose outcome may already have taken effect on the device.
		return common.NewRESTCONFMutationAmbiguousError(deleteErr)
	}
	if !response.Present || strings.TrimSpace(response.Result) != "RPC request successful" {
		return common.NewRESTCONFMutationAmbiguousError(fmt.Errorf("Standard file delete completion unconfirmed"))
	}
	exists, _, err = d.standardStageFile(ctx, r.statPath, name)
	if err != nil {
		return common.NewRESTCONFMutationAmbiguousError(err)
	}
	if exists {
		return common.NewRESTCONFMutationAmbiguousError(fmt.Errorf("Standard staging file still present after delete"))
	}
	return nil
}
