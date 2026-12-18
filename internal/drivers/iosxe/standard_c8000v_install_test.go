// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0
package iosxe

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
	v1 "k8s.io/api/core/v1"
)

func routerInstallConfig(name string) *AppHostingConfig {
	cfg := standardIdentityTestConfig("https://packages.example.test/" + name + ".tar")
	cfg.Spec.ImagePullPolicy = v1.PullAlways
	cfg.Spec.PackageDest = "flash:/" + name + ".tar"
	apps := cfg.Spec.DeviceConfig.App
	entry := apps[cfg.AppName()]
	delete(apps, cfg.AppName())
	cfg.Metadata.AppName = name
	entry.ApplicationName = &name
	apps[name] = entry
	return cfg
}

func TestStandardC8000VConcurrentInstalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := routerTestDriver(t, routerPartition, nil)
		fc := d.client.(*fakeNetworkClient)
		first, second := routerInstallConfig("alpha"), routerInstallConfig("beta")
		configs := map[string]*AppHostingConfig{"alpha": first, "beta": second}
		var installed string
		var mutations []string
		confirm := make(chan struct{})
		fc.postHook = func(path string, payload any) error {
			if strings.HasSuffix(path, ":copy") {
				mutations = append(mutations, "copy")
			}
			if path == appHostingRPCPath {
				installed = payload.(map[string]any)["install"].(map[string]string)["appid"]
				mutations = append(mutations, installed)
				// An uncertain response requires observation, never a second install.
				return common.NewRESTCONFMutationAmbiguousError(errors.New("response lost"))
			}
			return nil
		}
		fc.getHook = func(_ string, result any) error {
			if installed == "" {
				return nil
			}
			switch out := result.(type) {
			case *Cisco_IOS_XEAppHostingOper_AppHostingOperData:
				*out = *operResponse(installed, "RUNNING")
				out.App[installed].Details.PackageInformation = standardIdentityNative("bootflash:/" + installed + ".tar").Details.PackageInformation
			case *Cisco_IOS_XEAppHostingCfg_AppHostingCfgData:
				if installed == "alpha" {
					<-confirm
				}
				out.Apps = configs[installed].Spec.DeviceConfig
			}
			return nil
		}
		run := func(ctx context.Context, cfg *AppHostingConfig) <-chan error {
			done := make(chan error, 1)
			go func() { done <- d.CreateAppHostingApp(ctx, cfg) }()
			synctest.Wait()
			return done
		}
		a := run(t.Context(), first)
		ctx, cancel := context.WithCancel(t.Context())
		canceled := run(ctx, routerInstallConfig("canceled"))
		cancel()
		if err := <-canceled; !errors.Is(err, context.Canceled) {
			t.Fatalf("queue cancellation: %v", err)
		}
		b := run(t.Context(), second)
		if got := strings.Join(mutations, ","); got != "copy,alpha" {
			t.Errorf("before native confirmation: %s", got)
		}
		close(confirm)
		if err := <-a; err != nil {
			t.Fatal(err)
		}
		if err := <-b; err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(mutations, ","); got != "copy,alpha,copy,beta" {
			t.Errorf("unexpected install sequence: %s", got)
		}
	})
}

func TestStandardC8000VInstallObservation(t *testing.T) {
	d := routerTestDriver(t, routerPartition, func() string { return `{"full-path":"/bootflash/other.tar","type":"file"}` })
	fc := d.client.(*fakeNetworkClient)
	fc.postHook = func(path string, _ any) error { t.Fatalf("unexpected mutation %s", path); return nil }
	fc.getHook = func(_ string, result any) error {
		*result.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData) = *operResponse("other", "INSTALLING")
		return nil
	}
	if err := d.CreateAppHostingApp(t.Context(), routerInstallConfig("alpha")); err == nil || !strings.Contains(err.Error(), "installing") {
		t.Fatalf("device preflight: %v", err)
	}
	fc.getHook = func(_ string, result any) error {
		*result.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData) = *operResponse("alpha", "RUNNING")
		return nil
	}
	if err := d.CreateAppHostingApp(t.Context(), routerInstallConfig("alpha")); err == nil || !strings.Contains(err.Error(), "appeared") {
		t.Fatalf("stale recovery: %v", err)
	}
	fc.getHook = nil
	stale := d.beginStandardStageOperation("other")
	op := d.beginStandardStageOperation("other")
	if _, err := d.allocateStandardStage(t.Context(), op); err != nil {
		t.Fatal(err)
	}
	d.markStandardPathPending(op)
	d.finishStandardStageOperation(op)
	d.standardStagesConsumed(stale)
	d.finishStandardStageOperation(stale)
	if err := d.CreateAppHostingApp(t.Context(), routerInstallConfig("alpha")); err == nil || !strings.Contains(err.Error(), "pending") {
		t.Fatalf("pending install: %v", err)
	}
	fresh := d.beginStandardStageOperation("other")
	d.standardStagesConsumed(fresh)
	d.finishStandardStageOperation(fresh)
	release, err := d.acquireStandardInstall(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	// A busy router must not serialize work on another device.
	other := routerTestDriver(t, routerPartition, nil)
	done, err := other.acquireStandardInstall(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	done()
}

func TestStandardC8000VUnconfirmedNativePath(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := routerTestDriver(t, routerPartition, nil)
		cfg := routerInstallConfig("alpha")
		fc := d.client.(*fakeNetworkClient)
		installs := 0
		fc.postHook = func(path string, _ any) error {
			if path == appHostingRPCPath {
				installs++
			}
			return nil
		}
		fc.getHook = func(_ string, result any) error {
			switch out := result.(type) {
			case *Cisco_IOS_XEAppHostingOper_AppHostingOperData:
				if installs > 0 {
					*out = *operResponse("alpha", "RUNNING")
				}
			case *Cisco_IOS_XEAppHostingCfg_AppHostingCfgData:
				out.Apps = cfg.Spec.DeviceConfig
			}
			return nil
		}
		if err := d.CreateAppHostingApp(t.Context(), cfg); err == nil || !strings.Contains(err.Error(), "path not confirmed") || installs != 1 {
			t.Fatalf("blank path with %d installs: %v", installs, err)
		}
	})
}
