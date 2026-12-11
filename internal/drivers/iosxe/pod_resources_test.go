// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package iosxe

import (
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/common"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	corev1listers "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
)

func namespaceResourceFixtures(t *testing.T) (corev1listers.SecretLister, corev1listers.ConfigMapLister) {
	t.Helper()
	secrets := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	configs := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	for _, ns := range []string{"tenant-a", "tenant-b"} {
		for _, secret := range []*v1.Secret{
			{ObjectMeta: metav1.ObjectMeta{Name: "credentials", Namespace: ns}, Data: map[string][]byte{"password": []byte(ns + "-private")}},
			{ObjectMeta: metav1.ObjectMeta{Name: "pull", Namespace: ns}, Type: v1.SecretTypeDockerConfigJson, Data: map[string][]byte{v1.DockerConfigJsonKey: []byte(fmt.Sprintf(`{"auths":{"packages.example.test":{"username":%q,"password":%q}}}`, ns, ns+"-registry-private"))}},
		} {
			if err := secrets.Add(secret); err != nil {
				t.Fatal(err)
			}
		}
		if err := configs.Add(&v1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "settings", Namespace: ns}, Data: map[string]string{"setting": ns + "-config"}}); err != nil {
			t.Fatal(err)
		}
	}
	return corev1listers.NewSecretLister(secrets), corev1listers.NewConfigMapLister(configs)
}

func namespaceResourcePod(namespace string) *v1.Pod {
	pod := imageUpdatePod(1)
	pod.Namespace = namespace
	if namespace == "tenant-b" {
		pod.UID = types.UID("bbbbbbbb-bbbb-cccc-dddd-eeeeeeeeeeee")
	}
	pod.Spec.Containers[0].Image = "https://packages.example.test/alpha-v1.tar"
	pod.Spec.ImagePullSecrets = []v1.LocalObjectReference{{Name: "pull"}}
	pod.Spec.Containers[0].Env = []v1.EnvVar{
		{Name: "PASSWORD", ValueFrom: &v1.EnvVarSource{SecretKeyRef: &v1.SecretKeySelector{LocalObjectReference: v1.LocalObjectReference{Name: "credentials"}, Key: "password"}}},
		{Name: "SETTING", ValueFrom: &v1.EnvVarSource{ConfigMapKeyRef: &v1.ConfigMapKeySelector{LocalObjectReference: v1.LocalObjectReference{Name: "settings"}, Key: "setting"}}},
	}
	return pod
}

func assertNamespaceResources(t *testing.T, device *imageUpdateDevice, pod *v1.Pod) {
	t.Helper()
	device.mu.Lock()
	defer device.mu.Unlock()
	id := common.GenerateContainerAppIDs(pod)["alpha"]
	app := device.configs[id]
	if app == nil || app.RunOptss == nil {
		t.Fatal("Pod has no installed app configuration")
	}
	var options strings.Builder
	for _, option := range app.RunOptss.RunOpts {
		options.WriteString(*option.LineRunOpts)
	}
	for _, expected := range []string{pod.Namespace + "-private", pod.Namespace + "-config"} {
		if !strings.Contains(options.String(), expected) {
			t.Errorf("app configuration does not contain its own %q resource", expected)
		}
	}
	foreign := "tenant-b"
	if pod.Namespace == foreign {
		foreign = "tenant-a"
	}
	if strings.Contains(options.String(), foreign) {
		t.Fatal("app configuration contains another namespace's data")
	}
	source, err := url.Parse(device.installedSources[id])
	if err != nil || source.User == nil {
		t.Fatal("installed package was not staged with its namespace's pull credentials")
	}
	password, _ := source.User.Password()
	if source.User.Username() != pod.Namespace || password != pod.Namespace+"-registry-private" {
		t.Fatal("package staging used another namespace's pull credentials")
	}
}

func TestImageUpdateScopesResourcesToPodNamespace(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("worker-restart=%t", restart), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				secrets, configs := namespaceResourceFixtures(t)
				device := newImageUpdateDevice(t)
				driver := device.driver()
				pod := namespaceResourcePod("tenant-a")
				other := namespaceResourcePod("tenant-b")
				for _, current := range []*v1.Pod{pod, other} {
					if err := driver.DeployPod(testCtx(), current, secrets.Secrets(current.Namespace), configs.ConfigMaps(current.Namespace)); err != nil {
						t.Fatal(err)
					}
				}
				if restart {
					driver = device.driver()
					driver.SetPodResourceListers(secrets, configs)
				}
				pod.Spec.Containers[0].Image = "https://packages.example.test/alpha-v2.tar"
				if err := driver.UpdatePod(testCtx(), pod); err != nil {
					t.Fatal(err)
				}
				assertNamespaceResources(t, device, pod)
				assertNamespaceResources(t, device, other)
			})
		})
	}
}

func TestImageRecoveryScopesResourcesAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		secrets, configs := namespaceResourceFixtures(t)
		device := newImageUpdateDevice(t)
		driver := device.driver()
		driver.SetPodResourceListers(secrets, configs)
		other := namespaceResourcePod("tenant-b")
		if err := driver.DeployPod(testCtx(), other, secrets.Secrets(other.Namespace), configs.ConfigMaps(other.Namespace)); err != nil {
			t.Fatal(err)
		}
		pod := namespaceResourcePod("tenant-a")
		if _, err := driver.GetPodStatus(testCtx(), pod); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		assertNamespaceResources(t, device, pod)
	})
}

func TestImageUpdateRejectsInvalidPullSecretBeforeTeardown(t *testing.T) {
	for _, failure := range []string{"foreign-namespace", "missing", "malformed"} {
		t.Run(failure, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				secrets, configs := namespaceResourceFixtures(t)
				device := newImageUpdateDevice(t)
				driver := device.driver()
				pod := namespaceResourcePod("tenant-a")
				if err := driver.DeployPod(testCtx(), pod, secrets.Secrets(pod.Namespace), configs.ConfigMaps(pod.Namespace)); err != nil {
					t.Fatal(err)
				}
				// Even a caller accidentally supplying another namespace's lister must
				// fail closed. Remove env refs so this specifically exercises pull auth.
				pod.Spec.Containers[0].Env = nil
				switch failure {
				case "foreign-namespace":
					driver.rememberPodResourceListers(pod.Namespace, secrets.Secrets("tenant-b"), nil)
				case "missing":
					driver.rememberPodResourceListers(pod.Namespace, secrets.Secrets("unregistered"), nil)
				case "malformed":
					driver.rememberPodResourceListers(pod.Namespace, &fakeSecretNamespaceLister{secrets: map[string]*v1.Secret{
						"pull": {ObjectMeta: metav1.ObjectMeta{Name: "pull", Namespace: pod.Namespace}, Data: map[string][]byte{v1.DockerConfigJsonKey: []byte("{")}},
					}}, nil)
				}
				pod.Spec.Containers[0].Image = "https://packages.example.test/alpha-v2.tar"
				device.resetWrites()
				if err := driver.UpdatePod(testCtx(), pod); err == nil {
					t.Fatal("image update accepted an invalid pull Secret")
				}
				if writes := device.recordedWrites(); len(writes) != 0 {
					t.Fatalf("credential rejection mutated healthy app: %v", writes)
				}
				assertNamespaceResources(t, device, pod)
			})
		})
	}
}

func TestImageUpdateDoesNotForwardPullCredentialsToAnotherHost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		secrets, configs := namespaceResourceFixtures(t)
		device := newImageUpdateDevice(t)
		driver := device.driver()
		pod := namespaceResourcePod("tenant-a")
		if err := driver.DeployPod(testCtx(), pod, secrets.Secrets(pod.Namespace), configs.ConfigMaps(pod.Namespace)); err != nil {
			t.Fatal(err)
		}
		pod.Spec.Containers[0].Image = "https://unrelated.example.test/alpha-v2.tar"
		if err := driver.UpdatePod(testCtx(), pod); err != nil {
			t.Fatal(err)
		}
		id := common.GenerateContainerAppIDs(pod)["alpha"]
		if source := device.installedSources[id]; source != pod.Spec.Containers[0].Image {
			t.Fatal("image update attached registry credentials to an unrelated package host")
		}
	})
}

func TestPodResourceLookupsRejectForeignNamespace(t *testing.T) {
	secrets, configs := namespaceResourceFixtures(t)
	for _, namespace := range []string{"tenant-a", "unregistered", ""} {
		t.Run(namespace, func(t *testing.T) {
			driver := &XEDriver{}
			driver.rememberPodResourceListers("tenant-a", secrets.Secrets("tenant-b"), configs.ConfigMaps("tenant-b"))
			if value, err := driver.resolveSecretKeyRef(&v1.SecretKeySelector{LocalObjectReference: v1.LocalObjectReference{Name: "credentials"}, Key: "password"}, namespace); err == nil || value != "" {
				t.Fatal("Secret lookup accepted an unavailable or mismatched namespace")
			}
			if value, err := driver.resolveConfigMapKeyRef(&v1.ConfigMapKeySelector{LocalObjectReference: v1.LocalObjectReference{Name: "settings"}, Key: "setting"}, namespace); err == nil || value != "" {
				t.Fatal("ConfigMap lookup accepted an unavailable or mismatched namespace")
			}
			if auth, err := driver.resolveAuthFromPullSecrets(testCtx(), namespace, "https://packages.example.test/alpha.tar", []v1.LocalObjectReference{{Name: "pull"}}); err == nil || auth != nil {
				t.Fatal("pull Secret lookup accepted an unavailable or mismatched namespace")
			}
		})
	}
}

func TestPodResourceListersConcurrentNamespaces(t *testing.T) {
	secrets, configs := namespaceResourceFixtures(t)
	driver := newImageUpdateDevice(t).driver()
	var wg sync.WaitGroup
	for _, namespace := range []string{"tenant-a", "tenant-b"} {
		wg.Go(func() {
			for i := 0; i < 100; i++ {
				driver.rememberPodResourceListers(namespace, secrets.Secrets(namespace), configs.ConfigMaps(namespace))
				apps, err := driver.ConvertPodToAppConfigs(namespaceResourcePod(namespace))
				if err != nil || len(apps) != 1 {
					t.Errorf("namespace %s conversion failed: %v", namespace, err)
					return
				}
				var options strings.Builder
				for _, option := range apps[0].Spec.DeviceConfig.App[apps[0].AppName()].RunOptss.RunOpts {
					options.WriteString(*option.LineRunOpts)
				}
				if !strings.Contains(options.String(), namespace+"-private") || !strings.Contains(options.String(), namespace+"-config") {
					t.Errorf("namespace %s conversion did not use its own resources", namespace)
					return
				}
				auth, err := driver.resolveAuthFromPullSecrets(testCtx(), namespace, "https://packages.example.test/alpha.tar", []v1.LocalObjectReference{{Name: "pull"}})
				if err != nil || auth == nil || auth.Username != namespace {
					t.Errorf("namespace %s did not resolve its own pull credentials: %v", namespace, err)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestPodResourceListersPreferScopedInformerData(t *testing.T) {
	secrets, configs := namespaceResourceFixtures(t)
	driver := &XEDriver{}
	driver.rememberPodResourceListers("tenant-a", secrets.Secrets("tenant-b"), configs.ConfigMaps("tenant-b"))
	driver.SetPodResourceListers(secrets, configs)
	secret, err := driver.resolveSecretKeyRef(&v1.SecretKeySelector{LocalObjectReference: v1.LocalObjectReference{Name: "credentials"}, Key: "password"}, "tenant-a")
	if err != nil || secret != "tenant-a-private" {
		t.Fatalf("informer Secret lookup did not use Pod namespace: %v", err)
	}
	config, err := driver.resolveConfigMapKeyRef(&v1.ConfigMapKeySelector{LocalObjectReference: v1.LocalObjectReference{Name: "settings"}, Key: "setting"}, "tenant-a")
	if err != nil || config != "tenant-a-config" {
		t.Fatalf("informer ConfigMap lookup did not use Pod namespace: %v", err)
	}
}
