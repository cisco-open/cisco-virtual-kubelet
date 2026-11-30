// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0
package iosxe

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
	v1 "k8s.io/api/core/v1"
)

// Pause the ordinary create callback after copy, while its configuration POST
// is in flight. Standard status reconciliation is allowed to run concurrently
// when maintenance coordination is disabled, including on failed observations.
func TestStandardConcurrentReconcilePreservesPreInstallCopy(t *testing.T) {
	for _, observation := range []string{"unavailable", "running", "deleted"} {
		t.Run(observation, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			client := &fakeNetworkClient{}
			d := newTestDriver(client)
			cfg := minimalAppConfig("https://origin/new.tar", v1.PullAlways, time.Second)
			configuration := make(chan string, 1)
			release, resume := standardStageTestBarrier(t)
			var destination, state string
			observationFailed := false
			client.getHook = func(_ string, out any) error {
				client.mu.Lock()
				defer client.mu.Unlock()
				if observationFailed {
					return errors.New("transient status observation failure")
				}
				if state != "" {
					*out.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData) = *operResponse(cfg.AppName(), state)
				}
				return nil
			}
			client.postHook = func(path string, payload any) error {
				switch {
				case strings.HasSuffix(path, ":copy"):
					destination = payload.(map[string]any)["Cisco-IOS-XE-rpc:copy"].(map[string]string)["destination-drop-node-name"]
				case strings.Contains(path, "app-hosting-cfg"):
					configuration <- destination
					select {
					case <-release:
					case <-ctx.Done():
						return ctx.Err()
					}
				case path == appHostingRPCPath:
					client.mu.Lock()
					defer client.mu.Unlock()
					if !client.stageFiles[pathBase(destination)] {
						return fmt.Errorf("fresh package disappeared before install")
					}
					state = "RUNNING"
				}
				return nil
			}
			done := make(chan error, 1)
			go func() { done <- d.CreateAppHostingApp(ctx, cfg) }()
			var file string
			select {
			case file = <-configuration:
			case <-ctx.Done():
				t.Fatal("create did not reach configuration")
			}
			client.mu.Lock()
			observationFailed = observation == "unavailable"
			if observation == "running" {
				state = "RUNNING"
			}
			client.mu.Unlock()
			observer := *cfg
			observer.Spec.DesiredState = AppDesiredStateRunning
			if observation == "deleted" {
				observer.Spec.DesiredState = AppDesiredStateDeleted
			}
			d.reconcileStatusApp(ctx, &observer)
			assertStandardStageExists(t, client, file, true)
			client.mu.Lock()
			observationFailed, state = false, ""
			client.mu.Unlock()
			resume()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("create did not finish")
			}
			assertStandardStageExists(t, client, file, false)
		})
	}
}

func TestStandardConcurrentFailureReleasesOnlyItsOwnCopy(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := &fakeNetworkClient{}
	d := newTestDriver(client)
	configuration := make(chan struct{}, 1)
	release, resume := standardStageTestBarrier(t)
	var destinations []string
	configurations := 0
	client.postHook = func(path string, payload any) error {
		if strings.HasSuffix(path, ":copy") {
			client.mu.Lock()
			destinations = append(destinations, payload.(map[string]any)["Cisco-IOS-XE-rpc:copy"].(map[string]string)["destination-drop-node-name"])
			client.mu.Unlock()
		}
		if strings.Contains(path, "app-hosting-cfg") {
			client.mu.Lock()
			configurations++
			first := configurations == 1
			client.mu.Unlock()
			if !first {
				return &common.RESTCONFError{StatusCode: 400}
			}
			configuration <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	client.getHook = func(_ string, out any) error {
		*out.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData) = *operResponse("test-app", "RUNNING")
		return nil
	}
	done := make(chan error, 1)
	go func() {
		done <- d.CreateAppHostingApp(ctx, minimalAppConfig("https://origin/first.tar", v1.PullAlways, time.Second))
	}()
	select {
	case <-configuration:
	case <-ctx.Done():
		t.Fatal("first create did not reach configuration")
	}
	if err := d.CreateAppHostingApp(ctx, minimalAppConfig("https://origin/second.tar", v1.PullAlways, time.Second)); err == nil {
		t.Fatal("expected second configuration failure")
	}
	client.mu.Lock()
	files := append([]string(nil), destinations...)
	client.mu.Unlock()
	if len(files) != 2 || files[0] == files[1] {
		t.Fatalf("expected two independent copies: %v", files)
	}
	assertStandardStageExists(t, client, files[0], true)
	assertStandardStageExists(t, client, files[1], false)
	resume()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("first create did not finish")
	}
	assertStandardStageExists(t, client, files[0], false)
}

// The observer starts before the next install and returns after that attempt
// has ended. Merely excluding currently active receipts would let its stale
// RUNNING or teardown result consume the newer installation's package.
func TestStandardDelayedObservationCannotConsumeNewInstall(t *testing.T) {
	for _, desired := range []AppDesiredState{AppDesiredStateRunning, AppDesiredStateDeleted} {
		t.Run(string(desired), func(t *testing.T) { testStandardDelayedObservation(t, desired) })
	}
}

func testStandardDelayedObservation(t *testing.T, desired AppDesiredState) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := &fakeNetworkClient{}
	d := newTestDriver(client)
	observing := make(chan struct{}, 1)
	release, resume := standardStageTestBarrier(t)
	var once sync.Once
	delayReply := func() {
		once.Do(func() {
			observing <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
	}
	client.getHook = func(_ string, out any) error {
		if desired == AppDesiredStateRunning {
			delayReply()
			*out.(*Cisco_IOS_XEAppHostingOper_AppHostingOperData) = *operResponse("test-app", "RUNNING")
		}
		return nil
	}
	client.deleteHook = func(_ string) error {
		// The old config deletion takes effect before the new install, but its
		// acknowledgement reaches reconciliation only after the new attempt.
		delayReply()
		return nil
	}
	var file string
	client.postHook = func(path string, payload any) error {
		if strings.HasSuffix(path, ":copy") {
			file = payload.(map[string]any)["Cisco-IOS-XE-rpc:copy"].(map[string]string)["destination-drop-node-name"]
		}
		if path == appHostingRPCPath {
			return errors.New("install outcome unavailable")
		}
		return nil
	}
	observer := minimalAppConfig("https://origin/old.tar", v1.PullAlways, time.Second)
	observer.Spec.DesiredState = desired
	done := make(chan struct{})
	go func() { d.reconcileStatusApp(ctx, observer); close(done) }()
	select {
	case <-observing:
	case <-ctx.Done():
		t.Fatal("status did not start observing")
	}
	if err := d.CreateAppHostingApp(ctx, minimalAppConfig("https://origin/new.tar", v1.PullAlways, time.Second)); err == nil {
		t.Fatal("expected unconfirmed install")
	}
	assertStandardStageExists(t, client, file, true)
	resume()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("delayed status did not finish")
	}
	assertStandardStageExists(t, client, file, true)
	// A new observation after the attempt has finished can establish consumption.
	d.reconcileStatusApp(ctx, observer)
	assertStandardStageExists(t, client, file, false)
}

func standardStageTestBarrier(t *testing.T) (<-chan struct{}, func()) {
	t.Helper()
	release := make(chan struct{})
	var once sync.Once
	resume := func() { once.Do(func() { close(release) }) }
	t.Cleanup(resume)
	return release, resume
}

func assertStandardStageExists(t *testing.T, client *fakeNetworkClient, file string, want bool) {
	t.Helper()
	client.mu.Lock()
	exists := client.stageFiles[pathBase(file)]
	client.mu.Unlock()
	if exists != want {
		t.Fatalf("staging file %s present=%v, want %v", file, exists, want)
	}
}
