// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0
package iosxe

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
	v1 "k8s.io/api/core/v1"
)

// Model the observed firmware behavior: any install would succeed from stale
// data, including an unchecked local cache path. A failed transfer must never
// reach configuration, install, activation, or start, under either pull policy.
func TestStandardFailedDownloadCannotLaunchStalePackage(t *testing.T) {
	for _, policy := range []v1.PullPolicy{v1.PullAlways, v1.PullIfNotPresent} {
		for _, twoPhase := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/twoPhase=%v", policy, twoPhase), func(t *testing.T) {
				copies, otherWrites := 0, 0
				client := &fakeNetworkClient{postHook: func(path string, _ any) error {
					if path == "/restconf/operations/Cisco-IOS-XE-rpc:copy" {
						copies++
						return errors.New("certificate revoked")
					}
					otherWrites++
					return nil
				}, getHook: func(_ string, result any) error {
					if root, ok := result.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData); ok {
						*root = *operResponse("test-app", "RUNNING")
					}
					return nil
				}}
				d := newTestDriver(client)
				cfg := minimalAppConfig("https://origin/new.tar", policy, time.Second)
				cfg.Spec.RequiresTwoPhaseStart = twoPhase
				if err := d.CreateAppHostingApp(context.Background(), cfg); err == nil {
					t.Fatal("failed copy reported success")
				}
				if copies != 1 || otherWrites != 0 {
					t.Fatalf("copies=%d app writes=%d", copies, otherWrites)
				}
			})
		}
	}
}

func TestStandardTransferPrecedesConfigurationAndInstallsOnlyLocalFile(t *testing.T) {
	order := []string{}
	state := ""
	dest := ""
	client := &fakeNetworkClient{postHook: func(path string, payload any) error {
		switch path {
		case "/restconf/operations/Cisco-IOS-XE-rpc:copy":
			order = append(order, "copy")
			input := payload.(map[string]any)["Cisco-IOS-XE-rpc:copy"].(map[string]string)
			dest = input["destination-drop-node-name"]
			if !standardStageName.MatchString(pathBase(dest)) {
				t.Fatal(input)
			}
		case "/restconf/operations/Cisco-IOS-XE-rpc:delete":
			order = append(order, "cleanup")
			if state != "RUNNING" {
				t.Fatal("cleanup before RUNNING")
			}
		case appHostingRPCPath:
			input := payload.(map[string]any)
			if v := input["install"]; v != nil {
				if v.(map[string]string)["package"] != dest {
					t.Fatalf("install used %v", v)
				}
				order = append(order, "install")
				state = "DEPLOYED"
			} else if input["activate"] != nil {
				order = append(order, "activate")
				state = "ACTIVATED"
			} else if input["start"] != nil {
				order = append(order, "start")
				state = "RUNNING"
			}
		default:
			order = append(order, "config")
		}
		return nil
	}, getHook: func(_ string, result any) error {
		if state != "" {
			*result.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData) = *operResponse("test-app", state)
		}
		return nil
	}}
	d := newTestDriver(client)
	cfg := minimalDockerResourceConfig("https://origin/new.tar", v1.PullIfNotPresent, time.Second)
	if err := d.CreateAppHostingApp(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(order, []string{"copy", "config", "install", "activate", "start", "cleanup"}) {
		t.Fatal(order)
	}
}

func TestStandardReconciliationCannotBypassFailedDownload(t *testing.T) {
	installs := 0
	client := &fakeNetworkClient{getHook: func(_ string, _ any) error { return nil }, postHook: func(path string, _ any) error {
		if path == "/restconf/operations/Cisco-IOS-XE-rpc:copy" {
			return errors.New("404 download failed")
		}
		installs++
		return nil
	}}
	d := newTestDriver(client)
	cfg := minimalDockerResourceConfig("https://origin/missing.tar", v1.PullAlways, time.Second)
	d.ReconcileApp(context.Background(), cfg)
	if cfg.Status.Phase != AppPhaseError || installs != 0 {
		t.Fatalf("phase=%s installs=%d", cfg.Status.Phase, installs)
	}
}

func TestStandardCopyRequiresQualifiedCompletionResponse(t *testing.T) {
	for _, result := range []string{"", "%Error opening source", "Copy operation failed", "queued", "RPC request successful"} {
		t.Run(result, func(t *testing.T) {
			d := newTestDriver(&fakeNetworkClient{postWithResultHook: func(_ string, _ any, out any) error {
				response := out.(*appHostingRPCOutput)
				response.Present = result != ""
				response.Result = result
				return nil
			}})
			err := d.copyRPC(context.Background(), "https://origin/source.tar", "flash:/target.tar")
			if (err == nil) != (result == "RPC request successful") {
				t.Fatalf("result %q error %v", result, err)
			}
		})
	}
}

func TestStandardCannotPassMalformedRemoteLocationsToNativeInstall(t *testing.T) {
	for _, source := range []string{"https:missing-host", "https://origin/%bad%", "//origin/path", "unknown://origin/path"} {
		t.Run(source, func(t *testing.T) {
			writes := 0
			d := newTestDriver(&fakeNetworkClient{postHook: func(_ string, _ any) error { writes++; return nil }})
			if err := d.CreateAppHostingApp(context.Background(), minimalAppConfig(source, v1.PullAlways, time.Second)); err == nil || writes != 0 {
				t.Fatalf("error=%v writes=%d", err, writes)
			}
		})
	}
}

func TestStandardCopyDoesNotFallBackToUndecodedPost(t *testing.T) {
	posts := 0
	client := &fakeNetworkClient{postHook: func(_ string, _ any) error {
		posts++
		return nil
	}}
	// Expose only the original interface, without PostWithResult. A transport
	// unable to decode completion must never turn a 2xx POST into success.
	d := &XEDriver{client: struct{ common.NetworkClient }{client}}
	if err := d.copyRPC(context.Background(), "https://origin/new.tar", "flash:/target.tar"); err == nil || posts != 0 {
		t.Fatalf("error=%v unqualified POSTs=%d", err, posts)
	}
}

func TestStandardPendingInstallKeepsPackageWithoutRepeatingTransfer(t *testing.T) {
	for _, outcome := range []string{"accepted", "ambiguous"} {
		t.Run(outcome, func(t *testing.T) {
			copies, installs, deletes := 0, 0, 0
			var state, file string
			client := &fakeNetworkClient{
				getHook: func(_ string, out any) error {
					if state != "" {
						*out.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData) = *operResponse("test-app", state)
					}
					return nil
				},
				postHook: func(path string, payload any) error {
					switch path {
					case "/restconf/operations/Cisco-IOS-XE-rpc:copy":
						copies++
						file = payload.(map[string]any)["Cisco-IOS-XE-rpc:copy"].(map[string]string)["destination-drop-node-name"]
					case "/restconf/operations/Cisco-IOS-XE-rpc:delete":
						deletes++
					case appHostingRPCPath:
						installs++
						install, ok := payload.(map[string]any)["install"].(map[string]string)
						if !ok || install["package"] != file {
							t.Fatalf("expected install from completed copy %q, got %#v", file, payload)
						}
						if outcome == "ambiguous" {
							return common.NewRESTCONFMutationAmbiguousError(errors.New("lost install reply"))
						}
					}
					return nil
				},
			}
			d := newTestDriver(client)
			cfg := minimalAppConfig("https://origin/new.tar", v1.PullIfNotPresent, time.Second)
			for range 3 {
				d.ReconcileApp(context.Background(), cfg)
				if copies != 1 || installs != 1 || deletes != 0 || cfg.Status.PendingOperation != "install" {
					t.Fatalf("copies=%d installs=%d deletes=%d status=%+v", copies, installs, deletes, cfg.Status)
				}
				assertStandardStageExists(t, client, file, true)
			}
			state = "RUNNING"
			d.ReconcileApp(context.Background(), cfg)
			if cfg.Status.Phase != AppPhaseReady || copies != 1 || installs != 1 || deletes != 1 {
				t.Fatalf("copies=%d installs=%d deletes=%d status=%+v", copies, installs, deletes, cfg.Status)
			}
			assertStandardStageExists(t, client, file, false)
		})
	}
}
