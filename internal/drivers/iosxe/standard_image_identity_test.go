// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0
package iosxe

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
	v1 "k8s.io/api/core/v1"
)

func standardIdentityTestConfig(source string) *AppHostingConfig {
	name, option, index := "test-app", "--hostname=alpha", uint16(1)
	return &AppHostingConfig{
		Metadata: AppHostingMetadata{AppName: name, ContainerName: "alpha", Pod: &v1.Pod{}},
		Spec: AppHostingSpec{ImagePath: source, DeviceConfig: &Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps{
			App: map[string]*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App{
				name: {ApplicationName: &name, RunOptss: &Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App_RunOptss{
					RunOpts: map[uint16]*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App_RunOptss_RunOpts{index: {LineIndex: &index, LineRunOpts: &option}},
				}},
			},
		}},
	}
}

func standardIdentityNative(reference string) *Cisco_IOS_XEAppHostingOper_AppHostingOperData_App {
	app := operDataWithState("RUNNING")
	app.Details.PackageInformation = &Cisco_IOS_XEAppHostingOper_AppHostingOperData_App_Details_PackageInformation{UrlPath: &reference}
	return app
}

func TestStandardImageIdentityBindsSourceToInstalledPath(t *testing.T) {
	source := "https://user:secret@example.test/pkg.tar?token=private"
	stage := "flash:/cvk-stage-0123456789abcdef0123456789abcdef.tar"
	cfg := standardIdentityTestConfig(source)
	if err := addStandardImageIdentity(cfg, stage); err != nil {
		t.Fatal(err)
	}
	app := cfg.Spec.DeviceConfig.App[cfg.AppName()]
	if got := *app.RunOptss.RunOpts[1].LineRunOpts; got != "--hostname=alpha" {
		t.Fatalf("existing option changed: %q", got)
	}
	for _, option := range app.RunOptss.RunOpts {
		for _, secret := range []string{"secret", "example.test", "private", "pkg.tar"} {
			if strings.Contains(*option.LineRunOpts, secret) {
				t.Fatalf("source leaked in RunOpts: %q", *option.LineRunOpts)
			}
		}
	}
	for _, test := range []struct {
		name, desired, installed string
		changed, fail            bool
	}{
		{"same-after-restart", source, stage, false, false},
		{"device-slash-alias", source, strings.Replace(stage, ":/", ":", 1), false, false},
		{"new-source", "https://example.test/v2.tar", stage, true, false},
		{"different-installed-path", source, "flash:/another.tar", false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			changed, err := (&XEDriver{}).standardAppImageChanged(t.Context(), test.desired, app, standardIdentityNative(test.installed))
			if changed != test.changed || (err != nil) != test.fail {
				t.Fatalf("changed=%v err=%v", changed, err)
			}
		})
	}
}

func TestStandardImageIdentityLegacyReferences(t *testing.T) {
	for _, test := range []struct {
		name, desired, installed string
		changed, fail            bool
	}{
		{"local-unchanged", "flash:/v1.tar", "flash:v1.tar", false, false},
		{"local-changed", "flash:/v2.tar", "flash:/v1.tar", true, false},
		{"remote-unchanged", "https://example.test/v1.tar", "https://example.test/v1.tar", false, false},
		{"remote-changed", "https://example.test/v2.tar", "https://example.test/v1.tar", true, false},
		{"remote-explicit-dest-unknown", "https://example.test/v1.tar", "flash:/staged.tar", false, true},
		{"remote-random-stage-unknown", "https://example.test/v1.tar", "flash:/cvk-stage-0123456789abcdef0123456789abcdef.tar", false, true},
		{"local-random-stage-unknown", "flash:/v1.tar", "flash:/cvk-stage-0123456789abcdef0123456789abcdef.tar", false, true},
		{"unknown-package", "flash:/v1.tar", "", false, true},
		{"unpacked-path-unknown", "flash:/v1.tar", "/iox_data/app/package", false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			changed, err := (&XEDriver{}).standardAppImageChanged(t.Context(), test.desired, nil, standardIdentityNative(test.installed))
			if changed != test.changed || (err != nil) != test.fail {
				t.Fatalf("changed=%v err=%v", changed, err)
			}
		})
	}
	app := standardIdentityNative("flash:/v1.tar")
	unpacked := "/iox_data/app/package"
	app.Details.PackageInformation.Path = &unpacked
	if changed, err := (&XEDriver{}).standardAppImageChanged(t.Context(), "flash:v1.tar", nil, app); err != nil || changed {
		t.Fatalf("url-path was not preferred: changed=%v err=%v", changed, err)
	}
	app.Details.PackageInformation.UrlPath = nil
	local := "flash:/v1.tar"
	app.Details.PackageInformation.Path = &local
	if changed, err := (&XEDriver{}).standardAppImageChanged(t.Context(), "flash:v1.tar", nil, app); err != nil || changed {
		t.Fatalf("recognizable path fallback failed: changed=%v err=%v", changed, err)
	}
}

func TestStandardImageIdentityRejectsMalformedAndDuplicateBindings(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App)
	}{
		{"malformed", func(app *Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App) {
			*app.RunOptss.RunOpts[2].LineRunOpts += ".extra"
		}},
		{"embedded", func(app *Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App) {
			*app.RunOptss.RunOpts[2].LineRunOpts = "--env FOO=" + *app.RunOptss.RunOpts[2].LineRunOpts
		}},
		{"duplicate", func(app *Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App) {
			index, line := uint16(3), *app.RunOptss.RunOpts[2].LineRunOpts
			app.RunOptss.RunOpts[index] = &Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App_RunOptss_RunOpts{LineIndex: &index, LineRunOpts: &line}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := standardIdentityTestConfig("flash:/v1.tar")
			if err := addStandardImageIdentity(cfg, "flash:/v1.tar"); err != nil {
				t.Fatal(err)
			}
			app := cfg.Spec.DeviceConfig.App[cfg.AppName()]
			test.edit(app)
			if _, err := (&XEDriver{}).standardAppImageChanged(t.Context(), cfg.ImagePath(), app, standardIdentityNative("flash:/v1.tar")); err == nil {
				t.Fatal("accepted malformed/duplicate identity")
			}
		})
	}
}

func TestStandardImageIdentityRunOptsCapacityAndReplacement(t *testing.T) {
	cfg := standardIdentityTestConfig("flash:/v1.tar")
	app := cfg.Spec.DeviceConfig.App[cfg.AppName()]
	for i := uint16(2); i <= MaxRunOptsLines; i++ {
		index, line := i, fmt.Sprintf("--env VALUE%d=value", i)
		app.RunOptss.RunOpts[index] = &Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App_RunOptss_RunOpts{LineIndex: &index, LineRunOpts: &line}
	}
	if err := addStandardImageIdentity(cfg, "flash:/v1.tar"); err == nil {
		t.Fatal("expected full RunOpts rejection")
	}
	delete(app.RunOptss.RunOpts, MaxRunOptsLines)
	if err := addStandardImageIdentity(cfg, "flash:/v1.tar"); err != nil {
		t.Fatal(err)
	}
	if err := addStandardImageIdentity(cfg, "flash:/v2.tar"); err != nil {
		t.Fatal(err)
	}
	if len(app.RunOptss.RunOpts) != MaxRunOptsLines {
		t.Fatal("binding replacement added another line")
	}
	cfg.Metadata.Pod = nil
	if err := addStandardImageIdentity(cfg, "unsupported://value"); err != nil {
		t.Fatalf("direct fixture compatibility changed: %v", err)
	}
}

func TestStandardRecoveryImageIdentityConfirmsPatchBeforeInstall(t *testing.T) {
	ambiguous := common.NewRESTCONFMutationAmbiguousError(errors.New("response lost"))
	for _, test := range []struct {
		name                  string
		patchErr              error
		apply, readFail, live bool
		wantError, wantPatch  bool
	}{
		{name: "accepted", apply: true, wantPatch: true},
		{name: "ambiguous-applied", patchErr: ambiguous, apply: true, wantPatch: true},
		{name: "ambiguous-unapplied", patchErr: ambiguous, wantError: true, wantPatch: true},
		{name: "explicit-error", patchErr: errors.New("rejected"), wantError: true, wantPatch: true},
		{name: "unconfirmed-success", wantError: true, wantPatch: true},
		{name: "readback-failed", apply: true, readFail: true, wantError: true, wantPatch: true},
		{name: "app-present", live: true, wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := standardIdentityTestConfig("https://user:secret@example.test/v1.tar")
			app := cfg.Spec.DeviceConfig.App[cfg.AppName()]
			patched, reads := false, 0
			driver := newTestDriver(&fakeNetworkClient{
				getHook: func(_ string, result any) error {
					switch root := result.(type) {
					case *Cisco_IOS_XEAppHostingCfg_AppHostingCfgData:
						reads++
						if reads > 1 && test.readFail {
							return errors.New("read failed")
						}
						root.Apps = &Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps{App: map[string]*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App{cfg.AppName(): app}}
					case *Cisco_IOS_XEAppHostingOper_AppHostingOperData:
						if test.live {
							root.App = map[string]*Cisco_IOS_XEAppHostingOper_AppHostingOperData_App{cfg.AppName(): operDataWithState("INSTALLING")}
						}
					default:
						t.Fatalf("unexpected GET %T", result)
					}
					return nil
				},
				patchHook: func(path string, payload any) error {
					patched = true
					if path != "/restconf/data/Cisco-IOS-XE-app-hosting-cfg:app-hosting-cfg-data/apps" {
						t.Fatalf("unexpected PATCH path %q", path)
					}
					patch := payload.(*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps).App[cfg.AppName()]
					if len(patch.RunOptss.RunOpts) != 1 || patch.RunOptss.RunOpts[1] != nil || patch.Start != nil {
						t.Fatalf("patch changed unrelated config: %#v", patch)
					}
					if test.apply {
						for index, option := range patch.RunOptss.RunOpts {
							app.RunOptss.RunOpts[index] = option
						}
					}
					return test.patchErr
				},
			})
			err := driver.recordStandardRecoveryImage(testCtx(), cfg, "flash:/staged.tar")
			if (err != nil) != test.wantError || patched != test.wantPatch {
				t.Fatalf("patched=%v err=%v", patched, err)
			}
			if test.patchErr == ambiguous && test.wantError && !common.IsRESTCONFMutationAmbiguous(err) {
				t.Fatalf("lost ambiguous mutation evidence: %v", err)
			}
			if got := *app.RunOptss.RunOpts[1].LineRunOpts; got != "--hostname=alpha" {
				t.Fatalf("changed user RunOpts: %q", got)
			}
		})
	}
}
