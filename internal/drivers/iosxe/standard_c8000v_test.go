// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0
package iosxe

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
	v1 "k8s.io/api/core/v1"
)

const routerPartition = `{"name":"bootflash:","is-primary":true,"is-writable":true}`

func routerTestDriver(t *testing.T, parts string, entries func() string) *XEDriver {
	t.Helper()
	client := &fakeNetworkClient{}
	client.filesystemHook = func(p string, result any) error {
		if _, ok := result.(*standardFilesystemInventory); ok {
			return json.Unmarshal([]byte(`{"Cisco-IOS-XE-platform-software-oper:q-filesystem":[{"fru":"fru-rp","slot":0,"bay":0,"chassis":-1,"partitions":[`+parts+`]}]}`), result)
		}
		if entries == nil || !strings.HasPrefix(p, standardFilesystemPath+"=fru-rp,0,0,-1/partitions=bootflash%3A?fields=") || !strings.Contains(p, "partition-content%28full-path%3Btype%29") {
			t.Fatalf("unexpected file probe: %s", p)
		}
		return json.Unmarshal([]byte(`{"Cisco-IOS-XE-platform-software-oper:partitions":[{"name":"bootflash:","is-primary":true,"partition-content":[`+entries()+`]}]}`), result)
	}
	d := newTestDriver(client)
	d.deviceInfo = &common.DeviceInfo{ProductID: "C8000V"}
	return d
}

func TestStandardC8000VFlashBinding(t *testing.T) {
	ctx := t.Context()
	const source = "https://packages.example.test/release.tar"
	const stage = "cvk-stage-0123456789abcdef0123456789abcdef.tar"
	cfg := standardIdentityTestConfig(source)
	if err := addStandardImageIdentity(cfg, "flash:/"+stage); err != nil {
		t.Fatal(err)
	}
	binding := cfg.Spec.DeviceConfig.App[cfg.AppName()]
	native := standardIdentityNative("bootflash:/" + stage)
	for _, tc := range []struct {
		name, parts string
		valid       bool
	}{
		{"only-primary", routerPartition, true},
		{"distinct", routerPartition + `,{"name":"flash:","is-writable":false}`, false},
		{"duplicate", routerPartition + "," + routerPartition, false},
		{"not-primary", strings.Replace(routerPartition, "true", "false", 1), false},
		{"absent", "", false},
		{"two primary partitions", routerPartition + `,{"name":"webui:","is-primary":true}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := routerTestDriver(t, tc.parts, nil)
			changed, err := d.standardAppImageChanged(ctx, source, binding, native)
			if changed || (err == nil) != tc.valid {
				t.Fatalf("binding changed=%v err=%v", changed, err)
			}
			changed, err = d.standardAppImageChanged(ctx, "flash:/dir/A.tar", nil, standardIdentityNative("bootflash:dir/A.tar"))
			if changed || (err == nil) != tc.valid {
				t.Fatalf("legacy changed=%v err=%v", changed, err)
			}
			pod := &v1.Pod{Status: v1.PodStatus{ContainerStatuses: []v1.ContainerStatus{{Name: "alpha", Image: source}}}}
			d.setStandardImageStatus(ctx, pod, map[string]string{"alpha": cfg.AppName()}, []*Cisco_IOS_XEAppHostingCfg_AppHostingCfgData_Apps_App{binding}, map[string]*Cisco_IOS_XEAppHostingOper_AppHostingOperData_App{cfg.AppName(): native})
			if !tc.valid {
				if file, err := d.allocateStandardStage(ctx, d.beginStandardStageOperation("app")); err == nil || file != "" {
					t.Fatal("staged with ambiguous inventory")
				}
			}
			want := v1.ConditionUnknown
			if tc.valid {
				want = v1.ConditionTrue
			}
			if got := pod.Status.Conditions[0].Status; got != want {
				t.Fatalf("condition %s want %s", got, want)
			}
		})
	}
	d := routerTestDriver(t, routerPartition, nil)
	if changed, err := d.standardAppImageChanged(ctx, source+"?v=2", binding, native); !changed || err != nil {
		t.Fatalf("new source %v %v", changed, err)
	}
	for _, other := range []string{"bootflash:/Other.tar", "bootflash:/sub/" + stage, "usbflash1:/" + stage, "bootflash:/../" + stage} {
		if _, err := d.standardAppImageChanged(ctx, source, binding, standardIdentityNative(other)); err == nil {
			t.Errorf("accepted wrong package %s", other)
		}
	}
	d.deviceInfo.ProductID = "C9300-24P"
	if _, err := d.standardAppImageChanged(ctx, source, binding, native); err == nil {
		t.Error("wrong platform accepted an alias")
	}
}

func TestStandardC8000VFileInventory(t *testing.T) {
	const file = `{"full-path":"/bootflash/dir/A.tar","type":"file"}`
	for _, tc := range []struct {
		name, entry string
		ok          bool
	}{
		{"regular", file, true}, {"unrelated", strings.Replace(file, "dir/", "another/", 1), false},
		{"case", strings.Replace(file, "A.tar", "a.tar", 1), false},
		{"directory", strings.Replace(file, `"file"`, `"directory"`, 1), false},
		{"bad-root", strings.Replace(file, "bootflash", "flash", 1), false},
		{"empty", "", false}, {"duplicate", file + "," + file, false}, {"missing-type", file + `,{"full-path":"/bootflash/other"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := routerTestDriver(t, routerPartition, func() string { return tc.entry })
			for _, prefix := range []string{"flash:", "bootflash:"} {
				if err := d.checkStandardLocalPackage(t.Context(), prefix+"/dir/A.tar"); (err == nil) != tc.ok {
					t.Fatalf("offline %s error=%v", prefix, err)
				}
			}
		})
	}
}

func TestStandardC8000VOwnedCleanup(t *testing.T) {
	ctx := t.Context()
	const caller = `{"full-path":"/bootflash/caller.tar","type":"file"}`
	var name string
	copied := false
	d := routerTestDriver(t, routerPartition, func() string {
		if !copied {
			return caller
		}
		return caller + fmt.Sprintf(`,{"full-path":"/bootflash/%s","type":"file"}`, name)
	})
	op := d.beginStandardStageOperation("app")
	file, err := d.allocateStandardStage(ctx, op)
	if err != nil || !strings.HasPrefix(file, "bootflash:/cvk-stage-") {
		t.Fatalf("stage %q err=%v", file, err)
	}
	name = pathBase(file)
	copied = true
	d.standardStageCopyResult(file, nil)
	d.finishStandardStageOperation(op)
	d.client.(*fakeNetworkClient).postHook = func(p string, body any) error {
		if !strings.HasSuffix(p, ":delete") || body.(map[string]any)["Cisco-IOS-XE-rpc:delete"].(map[string]string)["filename-drop-node-name"] != file {
			t.Fatalf("unexpected mutation %s", p)
		}
		copied = false
		return nil
	}
	if err := d.cleanupStandardStages(ctx, "app"); err != nil || copied || d.hasStandardStageCleanup("app") {
		t.Fatalf("owned cleanup failed %v", err)
	}
}

func TestStandardC8000VOfflineSourceSpelling(t *testing.T) {
	d := routerTestDriver(t, routerPartition, nil)
	cfg := standardIdentityTestConfig("flash:/image.tar")
	if err := addStandardImageIdentity(cfg, "flash:/image.tar"); err != nil {
		t.Fatal(err)
	}
	binding := cfg.Spec.DeviceConfig.App[cfg.AppName()]
	for _, desired := range []string{"flash:/image.tar", "bootflash:/image.tar", "bootflash:image.tar", "bootflash:/IMAGE.tar", "bootflash:/sub/image.tar", "https://example.test/image.tar"} {
		want := strings.Contains(desired, "IMAGE") || strings.Contains(desired, "sub/") || strings.HasPrefix(desired, "https:")
		changed, err := d.standardAppImageChanged(t.Context(), desired, binding, standardIdentityNative("bootflash:/image.tar"))
		if err != nil || changed != want {
			t.Errorf("%s changed=%v error=%v", desired, changed, err)
		}
	}
}
