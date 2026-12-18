// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0
package iosxe

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
)

const standardImageIdentityLabel = "io.cisco.vk.standard-image"

type standardImageIdentity struct {
	source, installed string
	line              uint16
}

func standardImageDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// Package identity survives staging-file cleanup. It describes the installation
// reference reported by IOS-XE, not authority to reuse or remove a stage file.
func standardPackageReference(value string) (reference string, remote, ok bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", false, false
	}
	u, err := url.Parse(value)
	if err != nil {
		return "", false, false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "ftp", "tftp", "scp":
		return value, true, u.Host != ""
	case "flash", "bootflash", "harddisk", "nvram", "usb", "usbflash0", "usbflash1":
		if u.Host != "" || u.RawQuery != "" || u.Fragment != "" {
			return "", false, false
		}
		rest := value[len(u.Scheme)+1:]
		return strings.ToLower(u.Scheme) + ":" + strings.TrimPrefix(rest, "/"), false, rest != ""
	case "":
		// Absolute unpacked paths are not necessarily the install reference.
		if strings.HasPrefix(value, "/") || u.RawQuery != "" || u.Fragment != "" {
			return "", false, false
		}
		return value, false, true
	default:
		return "", false, false
	}
}

func standardNativePackageReference(app *Cisco_IOS_XEAppHostingOper_AppHostingOperData_App) (string, bool, error) {
	if app == nil || app.Details == nil || app.Details.PackageInformation == nil {
		return "", false, fmt.Errorf("installed package identity is unavailable")
	}
	info := app.Details.PackageInformation
	// url-path names the original install reference; path may instead name the
	// unpacked package directory, so prefer a recognizable url-path.
	for _, candidate := range []*string{info.UrlPath, info.Path} {
		if candidate != nil {
			if reference, remote, ok := standardPackageReference(*candidate); ok {
				return reference, remote, nil
			}
		}
	}
	return "", false, fmt.Errorf("installed package identity is unavailable")
}

func readStandardImageIdentity(app *Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App) (*standardImageIdentity, error) {
	if app == nil || app.RunOptss == nil {
		return nil, nil
	}
	var found *standardImageIdentity
	for index, option := range app.RunOptss.RunOpts {
		if option == nil || option.LineRunOpts == nil || !strings.Contains(*option.LineRunOpts, standardImageIdentityLabel) {
			continue
		}
		line := *option.LineRunOpts
		prefix := "--label " + standardImageIdentityLabel + "=v1."
		if found != nil || !strings.HasPrefix(line, prefix) || index == 0 || index > MaxRunOptsLines || option.LineIndex == nil || *option.LineIndex != index {
			return nil, fmt.Errorf("app has duplicate or malformed Standard image identity")
		}
		parts := strings.Split(strings.TrimPrefix(line, prefix), ".")
		if len(parts) != 2 {
			return nil, fmt.Errorf("app has malformed Standard image identity")
		}
		for _, part := range parts {
			decoded, err := hex.DecodeString(part)
			if err != nil || len(decoded) != sha256.Size || part != strings.ToLower(part) {
				return nil, fmt.Errorf("app has malformed Standard image identity")
			}
		}
		found = &standardImageIdentity{source: parts[0], installed: parts[1], line: index}
	}
	return found, nil
}

func standardImageIdentityOption(app *Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App, source, packagePath string) (uint16, *Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App_RunOptss_RunOpts, error) {
	if app == nil || source == "" {
		return 0, nil, fmt.Errorf("cannot bind an app without its source image and configuration")
	}
	installed, _, ok := standardPackageReference(packagePath)
	if !ok {
		return 0, nil, fmt.Errorf("cannot bind an unrecognized installed package reference")
	}
	identity, err := readStandardImageIdentity(app)
	if err != nil {
		return 0, nil, err
	}
	var index uint16
	if identity != nil {
		index = identity.line
	} else {
		for candidate := uint16(1); candidate <= MaxRunOptsLines; candidate++ {
			if app.RunOptss == nil || app.RunOptss.RunOpts[candidate] == nil {
				index = candidate
				break
			}
		}
	}
	if index == 0 {
		return 0, nil, fmt.Errorf("no RunOpts line available for Standard image identity")
	}
	line := "--label " + standardImageIdentityLabel + "=v1." + standardImageDigest(source) + "." + standardImageDigest(installed)
	if len(line) > MaxRunOptsLineLength {
		return 0, nil, fmt.Errorf("Standard image identity exceeds the RunOpts line limit")
	}
	return index, &Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App_RunOptss_RunOpts{LineIndex: &index, LineRunOpts: &line}, nil
}

// addStandardImageIdentity only augments freshly generated Standard config.
// The binding is installation intent until native oper data proves its path.
func addStandardImageIdentity(appConfig *AppHostingConfig, packagePath string) error {
	if appConfig == nil || appConfig.Metadata.Pod == nil {
		return nil
	}
	if appConfig.Spec.DeviceConfig == nil {
		return fmt.Errorf("app configuration is unavailable for Standard image identity")
	}
	app := appConfig.Spec.DeviceConfig.App[appConfig.AppName()]
	index, option, err := standardImageIdentityOption(app, appConfig.ImagePath(), packagePath)
	if err != nil {
		return err
	}
	if app.RunOptss == nil {
		app.RunOptss = &Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App_RunOptss{}
	}
	if app.RunOptss.RunOpts == nil {
		app.RunOptss.RunOpts = make(map[uint16]*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App_RunOptss_RunOpts)
	}
	app.RunOptss.RunOpts[index] = option
	return nil
}

// A v1 binding stores the digest of the installed path, so old workers
// may have recorded the other spelling. Compare the entire path, including
// case, before consulting the device. Source URL digests stay byte-exact.
func alternateStandardFlash(ref string) string {
	fs, name, ok := strings.Cut(ref, ":")
	if !ok || name == "" || path.Clean(name) != name || strings.HasPrefix(name, "/") {
		return ""
	}
	for _, segment := range strings.Split(name, "/") {
		if segment == "." || segment == ".." || !isSafeIOSXEPackagePathSegment(segment) {
			return ""
		}
	}
	switch fs {
	case "flash":
		return "bootflash:" + name
	case "bootflash":
		return "flash:" + name
	}
	return ""
}

func (d *XEDriver) standardInstalledMatch(ctx context.Context, native, expectedDigest string) (bool, error) {
	if standardImageDigest(native) == expectedDigest {
		return true, nil
	}
	if !d.standardC8000V() {
		return false, nil
	}
	alias := alternateStandardFlash(native)
	if alias == "" || standardImageDigest(alias) != expectedDigest {
		return false, nil
	}
	_, err := d.standardPartition(ctx, "bootflash:", false)
	return err == nil, err
}

func (d *XEDriver) standardAppImageChanged(ctx context.Context, desired string, configuredApp *Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App, operApp *Cisco_IOS_XEAppHostingOper_AppHostingOperData_App) (bool, error) {
	if desired == "" {
		return false, fmt.Errorf("desired package reference is empty")
	}
	identity, err := readStandardImageIdentity(configuredApp)
	if err != nil {
		return false, err
	}
	installed, installedRemote, err := standardNativePackageReference(operApp)
	if err != nil {
		return false, err
	}
	if identity != nil {
		matches, err := d.standardInstalledMatch(ctx, installed, identity.installed)
		if err != nil {
			return false, err
		}
		if !matches {
			return false, fmt.Errorf("Standard image identity does not match the installed package")
		}
		if identity.source == standardImageDigest(desired) {
			return false, nil
		}
		// A caller can use the other spelling of the same offline source.
		// Never infer an original remote URL from its installation path.
		if d.standardC8000V() && !installedRemote {
			ref, remote, valid := standardPackageReference(desired)
			alias := alternateStandardFlash(ref)
			if valid && !remote && alias != "" && (ref == installed || alias == installed) {
				for _, candidate := range []string{ref, alias} {
					if standardImageDigest(candidate) == identity.source || standardImageDigest(strings.Replace(candidate, ":", ":/", 1)) == identity.source {
						if _, err := d.standardPartition(ctx, "bootflash:", false); err != nil {
							return false, err
						}
						return false, nil
					}
				}
			}
		}
		return true, nil
	}
	desiredReference, desiredRemote, ok := standardPackageReference(desired)
	if !ok {
		return false, fmt.Errorf("desired package reference is unsupported")
	}
	match, err := d.standardInstalledMatch(ctx, installed, standardImageDigest(desiredReference))
	if err != nil {
		return false, err
	}
	if match {
		return false, nil
	}
	// An unbound local stage/destination cannot reveal the remote source used
	// by an earlier worker. Neither Pod status nor the filename can supply it.
	localName := installed
	if colon := strings.IndexByte(localName, ':'); colon >= 0 {
		localName = localName[colon+1:]
	}
	if !installedRemote && (desiredRemote || standardStageName.MatchString(path.Base(localName))) {
		return false, fmt.Errorf("legacy app has no source image identity; preserve it until an explicit replacement")
	}
	return true, nil
}

// A successful install RPC and RUNNING can precede publication of the new
// native package path. Require both fresh inventories to describe this exact
// installation before interrupting the next serving app.
func (d *XEDriver) confirmStandardReplacement(ctx context.Context, cfg *AppHostingConfig, installed string) error {
	ref, _, valid := standardPackageReference(installed)
	if !valid {
		return fmt.Errorf("unrecognized replacement path")
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
		if err := d.checkRecoveryPod(cfg.Metadata.Pod); err != nil {
			return err
		}
		apps, err := d.ListAppHostingApps(ctx)
		if err != nil {
			lastErr = err
			continue
		}
		var configured *Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App
		for _, app := range apps {
			if app != nil && app.ApplicationName != nil && *app.ApplicationName == cfg.AppName() {
				if configured != nil {
					return fmt.Errorf("duplicate replacement configuration")
				}
				configured = app
			}
		}
		binding, err := readStandardImageIdentity(configured)
		if err != nil {
			return err
		}
		if binding == nil || binding.source != standardImageDigest(cfg.ImagePath()) || binding.installed != standardImageDigest(ref) {
			lastErr = fmt.Errorf("replacement image binding not confirmed")
			continue
		}
		oper, err := d.GetAppOperationalData(ctx)
		if err != nil {
			lastErr = err
			continue
		}
		app := oper[cfg.AppName()]
		native, _, err := standardNativePackageReference(app)
		if err == nil && app.Details.State != nil && *app.Details.State == "RUNNING" {
			match, matchErr := d.standardInstalledMatch(ctx, native, binding.installed)
			if matchErr != nil {
				return matchErr
			}
			if match {
				return nil
			}
		}
		lastErr = fmt.Errorf("running replacement package path not confirmed")
	}
	return lastErr
}

// recordStandardRecoveryImage binds a new recovery install without changing
// user options. It must not relabel an already installed or installing app.
func (d *XEDriver) recordStandardRecoveryImage(ctx context.Context, appConfig *AppHostingConfig, packagePath string) error {
	if appConfig == nil || appConfig.Metadata.Pod == nil {
		return nil
	}
	apps, err := d.ListAppHostingApps(ctx)
	if err != nil {
		return err
	}
	var configured *Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App
	for _, app := range apps {
		if app != nil && app.ApplicationName != nil && *app.ApplicationName == appConfig.AppName() {
			configured = app
			break
		}
	}
	index, option, err := standardImageIdentityOption(configured, appConfig.ImagePath(), packagePath)
	if err != nil {
		return err
	}
	obs := d.getAppObservation(ctx, appConfig.AppName())
	if !obs.Valid || obs.Present {
		return fmt.Errorf("cannot bind recovery image while app is present or its state is unknown")
	}
	name := appConfig.AppName()
	patch := &Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps{App: map[string]*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App{
		name: {ApplicationName: &name, RunOptss: &Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App_RunOptss{RunOpts: map[uint16]*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App_RunOptss_RunOpts{index: option}}},
	}}
	if err := d.checkRecoveryPod(appConfig.Metadata.Pod); err != nil {
		return err
	}
	patchErr := d.client.Patch(ctx, "/restconf/data/Cisco-IOS-XE-app-hosting-cfg:app-hosting-cfg-data/apps", patch, d.marshaller)
	if patchErr != nil && !common.IsRESTCONFMutationAmbiguous(patchErr) {
		return fmt.Errorf("record recovery image identity: %w", patchErr)
	}
	apps, err = d.ListAppHostingApps(ctx)
	if err != nil {
		return errors.Join(patchErr, fmt.Errorf("confirm recovery image identity: %w", err))
	}
	for _, app := range apps {
		if app == nil || app.ApplicationName == nil || *app.ApplicationName != name {
			continue
		}
		identity, parseErr := readStandardImageIdentity(app)
		installed, _, _ := standardPackageReference(packagePath)
		if parseErr == nil && identity != nil && identity.source == standardImageDigest(appConfig.ImagePath()) && identity.installed == standardImageDigest(installed) {
			obs = d.getAppObservation(ctx, name)
			if obs.Valid && !obs.Present {
				return nil
			}
			return fmt.Errorf("app appeared while recording recovery image identity")
		}
		return errors.Join(patchErr, parseErr, fmt.Errorf("recovery image identity was not confirmed"))
	}
	return errors.Join(patchErr, fmt.Errorf("app configuration disappeared while confirming recovery image identity"))
}
