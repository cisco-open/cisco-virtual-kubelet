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
type standardEntry struct {
	Name string `json:"full-path"`
	Type string `json:"type"`
}
type standardFileInfo struct {
	Entries []standardEntry `json:"Cisco-IOS-XE-platform-software-oper:partition-content"`
}

func (d *XEDriver) standardC8000V() bool {
	return d.deviceInfo != nil && strings.EqualFold(strings.TrimSpace(d.deviceInfo.ProductID), "C8000V")
}

// On C8000V, overlapping installs of different apps can leave a RUNNING
// guest with neither native package path. Serialize Standard installs per
// worker, from staging through startup. Do not hold the staging mutex over
// network I/O or block observation and teardown behind a long download.
func (d *XEDriver) acquireStandardInstall(ctx context.Context, missingApp string) (func(), error) {
	if !d.standardC8000V() {
		return func() {}, nil
	}
	d.standardStagingMu.Lock()
	if d.routerInstall == nil {
		d.routerInstall = make(chan struct{}, 1)
	}
	gate := d.routerInstall
	d.standardStagingMu.Unlock()

	select {
	case gate <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	release := func() { <-gate }
	if err := d.checkRouterInstall(ctx, missingApp); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func (d *XEDriver) checkRouterInstall(ctx context.Context, missingApp string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// A single status pass or a timed-out callback can return before the
	// device finishes. Only a fresh RUNNING or deletion observation consumes
	// the pending path use. Those passes do not need the install slot.
	d.standardStagingMu.Lock()
	for op, use := range d.standardPathUses {
		if use.pending {
			d.standardStagingMu.Unlock()
			return fmt.Errorf("C8000V install for %s is still pending; retry after observation", op.appID)
		}
	}
	d.standardStagingMu.Unlock()
	// A replacement worker has no in-memory reservations. Check the device
	// too, including installations started outside this worker.
	apps, err := d.GetAppOperationalData(ctx)
	if err != nil {
		return fmt.Errorf("check C8000V install state: %w", err)
	}
	// A recovery observation made before queuing may now be stale.
	// Reconcile the new state before touching the destination file.
	if _, present := apps[missingApp]; missingApp != "" && present {
		return fmt.Errorf("C8000V app %s appeared before recovery; observe again", missingApp)
	}
	for id, app := range apps {
		if app != nil && app.Details != nil && app.Details.State != nil && *app.Details.State == "INSTALLING" {
			return fmt.Errorf("C8000V app %s is installing; retry after observation", id)
		}
	}
	return nil
}

// Only an observed C8000V with one primary bootflash and no distinct
// flash partition can use this mapping. Never infer identity from a
// filename, a platform supplied by a Pod or the collision key.
func (inv *standardFilesystemInventory) routerBootflash(writable bool) (string, error) {
	var result string
	for _, loc := range inv.Locations {
		for _, part := range loc.Partitions {
			if part.Name == "" || (part.Primary && part.Name != "bootflash:") || strings.TrimSpace(strings.ToLower(part.Name)) != part.Name {
				return "", fmt.Errorf("ambiguous C8000V partition inventory")
			}
			switch part.Name {
			case "flash:":
				return "", fmt.Errorf("distinct flash partition prevents C8000V alias resolution")
			case "bootflash:":
				if result != "" || !part.Primary || loc.FRU == "" || loc.Slot == nil || loc.Bay == nil || loc.Chassis == nil || (writable && (part.Writable == nil || !*part.Writable)) {
					return "", fmt.Errorf("cannot identify one suitable primary C8000V bootflash")
				}
				result = standardPartitionPath(loc.FRU, *loc.Slot, *loc.Bay, *loc.Chassis, part.Name)
			}
		}
	}
	if result == "" {
		return "", fmt.Errorf("C8000V primary bootflash is unavailable")
	}
	return result, nil
}

func standardPartitionPath(fru string, slot, bay, chassis int, filesystem string) string {
	key := url.PathEscape(fru) + "," + strconv.Itoa(slot) + "," + strconv.Itoa(bay) + "," + strconv.Itoa(chassis)
	return standardFilesystemPath + "=" + key + "/partitions=" + strings.ReplaceAll(url.PathEscape(filesystem), ":", "%3A")
}

func (d *XEDriver) standardFlashPartition(ctx context.Context) (string, error) {
	return d.standardPartition(ctx, "flash:", true)
}

// Offline packages may reside on a read-only partition. A writable flash
// partition remains mandatory for file ownership and staging cleanup.
func (d *XEDriver) standardPartition(ctx context.Context, filesystem string, writable bool) (string, error) {
	var inventory standardFilesystemInventory
	// Do not retrieve the recursive filesystem inventory: it can exceed the
	// response bound. Inspect files only after selecting the partition.
	query := url.Values{"fields": {"fru;slot;bay;chassis;partitions(name;is-writable;is-primary)"}}
	if err := d.client.Get(ctx, standardFilesystemPath+"?"+query.Encode(), &inventory, json.Unmarshal); err != nil {
		return "", fmt.Errorf("read Standard staging filesystem: %w", err)
	}
	if d.standardC8000V() {
		if filesystem != "flash:" && filesystem != "bootflash:" {
			return "", fmt.Errorf("unsupported C8000V offline filesystem")
		}
		return inventory.routerBootflash(writable)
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
			candidate := standardPartitionPath(loc.FRU, *loc.Slot, *loc.Bay, *loc.Chassis, filesystem)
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

func (d *XEDriver) standardFileQuery(partition, name string) string {
	if d.standardC8000V() {
		// Avoid keyed queries for absent files on C8000V. Request only the
		// selected partition's names and types. RESTCONF bounds the reply.
		return partition + "?" + url.Values{"fields": {"name;is-primary;partition-content(full-path;type)"}}.Encode()
	}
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
	exists, regular, err := d.standardStageFile(ctx, d.standardFileQuery(partition, name), name)
	if err != nil {
		return err
	}
	if !exists || !regular {
		return fmt.Errorf("offline replacement package is missing or is not a regular file")
	}
	return nil
}

// The projected collection uses absolute native paths. A malformed,
// empty, ambiguous or unreadable listing cannot establish absence.
func (d *XEDriver) standardBootflashFile(ctx context.Context, statPath, name string) (bool, bool, error) {
	var reply struct {
		Partitions []struct {
			Name    string          `json:"name"`
			Primary bool            `json:"is-primary"`
			Entries []standardEntry `json:"partition-content"`
		} `json:"Cisco-IOS-XE-platform-software-oper:partitions"`
	}
	if err := d.client.Get(ctx, statPath, &reply, json.Unmarshal); err != nil {
		return false, false, fmt.Errorf("read C8000V bootflash inventory: %w", err)
	}
	if len(reply.Partitions) != 1 || reply.Partitions[0].Name != "bootflash:" || !reply.Partitions[0].Primary || len(reply.Partitions[0].Entries) == 0 {
		return false, false, fmt.Errorf("unconfirmed C8000V bootflash inventory")
	}
	const root = "/bootflash/"
	seen := make(map[string]string, len(reply.Partitions[0].Entries))
	for _, entry := range reply.Partitions[0].Entries {
		if !strings.HasPrefix(entry.Name, root) || path.Clean(entry.Name) != entry.Name || (entry.Type != "file" && entry.Type != "directory") || seen[entry.Name] != "" {
			return false, false, fmt.Errorf("invalid C8000V bootflash entry")
		}
		seen[entry.Name] = entry.Type
	}
	typ, exists := seen[root+name]
	return exists, typ == "file", nil
}

func (d *XEDriver) standardStageFile(ctx context.Context, statPath, name string) (exists bool, regular bool, err error) {
	if d.standardC8000V() {
		return d.standardBootflashFile(ctx, statPath, name)
	}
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
		statPath := d.standardFileQuery(partition, name)
		exists, _, err := d.standardStageFile(ctx, statPath, name)
		if err != nil {
			return d.unownedStandardStage(ctx, err)
		}
		if exists {
			continue
		}
		receipt := &standardStageReceipt{appID: operation.appID, path: d.standardStageRoot() + name, statPath: statPath, owner: operation}
		// Track router-generated paths across asynchronous install passes,
		// just like explicit destinations and offline sources.
		if d.standardC8000V() {
			if err := d.reserveStandardPath(operation, receipt.path, true); err != nil {
				return "", err
			}
		}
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

func (d *XEDriver) standardStageRoot() string {
	if d.standardC8000V() {
		return "bootflash:/"
	}
	return "flash:/"
}

func (d *XEDriver) unownedStandardStage(ctx context.Context, cause error) (string, error) {
	// On C8000V even the choice of filesystem depends on the observation.
	// Do not guess where a copy will go when that observation fails.
	if d.standardC8000V() {
		return "", fmt.Errorf("cannot safely stage on C8000V: %w", cause)
	}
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
	if !standardStageName.MatchString(name) || r.path != d.standardStageRoot()+name {
		return fmt.Errorf("refusing non-owned Standard staging path")
	}
	if d.standardC8000V() {
		partition, err := d.standardFlashPartition(ctx)
		if err != nil {
			return err
		}
		if d.standardFileQuery(partition, name) != r.statPath {
			return fmt.Errorf("C8000V staging partition changed")
		}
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
