#!/usr/bin/env python3
"""Disposable integration fixtures and OTLP assertions; never contacts a device."""
import json
import sys

PREFIX = "telemetry.cisco.vk/"


def worker(name, mode, namespace="cvk-devices", node="", manager="fixture", ready=True):
    annotations = {PREFIX + "device-" + k: v for k, v in {
        "name": name, "namespace": namespace, "uid": name + "-device-uid"
    }.items()}
    container_name = "cisco-vk"
    if mode == "controller-adapter":
        container_name = "controller-worker"
        annotations = {PREFIX + "controller-" + k: v for k, v in {
            "name": name, "namespace": namespace, "uid": name + "-controller-uid"
        }.items()}
    if node:
        annotations[PREFIX + "virtual-node-name"] = node
    ports = [{"name": "health", "containerPort": 8081}]
    if mode != "app-hosting":
        ports.append({"name": "metrics", "containerPort": 8080})
    if node:
        ports.append({"name": "kubelet", "containerPort": 10250})
    container = {
        "name": container_name, "image": sys.argv[2], "imagePullPolicy": "Never",
        "args": ["--worker-mode=" + mode, "--node-name=" + node,
                 "--ready=" + str(ready).lower()],
        "ports": ports,
        "volumeMounts": [{"name": "tls", "mountPath": "/tls", "readOnly": True}],
        "readinessProbe": {"httpGet": {"path": "/readyz", "port": "health"}, "periodSeconds": 2},
    }
    containers = [container]
    if name == "combined":
        # Duplicate port declarations must not add targets for unrelated containers.
        containers.append({"name": "sidecar", "image": sys.argv[2], "imagePullPolicy": "Never",
                           "args": ["--mode=idle"],
                           "ports": [{"name": "metrics", "containerPort": 8080},
                                     {"name": "kubelet", "containerPort": 10250}]})
    return {"apiVersion": "v1", "kind": "Pod", "metadata": {
        "name": name, "namespace": namespace, "annotations": annotations,
        "labels": {PREFIX + "worker": "true", PREFIX + "worker-mode": mode,
                   PREFIX + "manager-namespace": "cvk-system", PREFIX + "manager-name": manager},
    }, "spec": {"serviceAccountName": "worker", "containers": containers,
                "securityContext": {"runAsNonRoot": True, "runAsUser": 65532},
                "volumes": [{"name": "tls", "secret": {"secretName": "fixture-tls"}}]}}


def manifests():
    objects = [{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole",
                "metadata": {"name": "fixture-worker-review"}, "rules": [
                    {"apiGroups": ["authentication.k8s.io"], "resources": ["tokenreviews"], "verbs": ["create"]},
                    {"apiGroups": ["authorization.k8s.io"], "resources": ["subjectaccessreviews"], "verbs": ["create"]},
                ]}]
    for namespace in ("cvk-devices", "cvk-adapters", "cvk-other"):
        objects.extend([
            {"apiVersion": "v1", "kind": "ServiceAccount", "metadata": {"name": "worker", "namespace": namespace}},
            {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding",
             "metadata": {"name": "fixture-review-" + namespace},
             "roleRef": {"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "fixture-worker-review"},
             "subjects": [{"kind": "ServiceAccount", "name": "worker", "namespace": namespace}]},
        ])
    objects.extend([
        worker("combined", "combined", node="edge.a"),
        worker("app", "app-hosting", node="edge.b"),
        worker("network", "network-management", ready=False),
        worker("adapter", "controller-adapter", namespace="cvk-adapters"),
        worker("foreign-manager", "combined", node="edge.a", manager="another"),
        worker("foreign-namespace", "combined", namespace="cvk-other", node="edge.a"),
        worker("regex-neighbor", "app-hosting", node="edgexa"),
        {"apiVersion": "v1", "kind": "Pod", "metadata": {"name": "sink", "namespace": "cvk-observability", "labels": {"app": "sink"}},
         "spec": {"automountServiceAccountToken": False, "containers": [{
             "name": "sink", "image": sys.argv[2], "imagePullPolicy": "Never", "args": ["--mode=sink"],
             "ports": [{"name": "otlp", "containerPort": 8443}],
             "env": [{"name": "SINK_AUTHORIZATION", "value": "Bearer fixture-sink-token"}],
             "volumeMounts": [{"name": "tls", "mountPath": "/tls", "readOnly": True}],
             "readinessProbe": {"httpGet": {"path": "/readyz", "port": 8081}},
         }], "volumes": [{"name": "tls", "secret": {"secretName": "fixture-tls"}}]}},
        {"apiVersion": "v1", "kind": "Service", "metadata": {"name": "sink", "namespace": "cvk-observability"},
         "spec": {"selector": {"app": "sink"}, "ports": [{"port": 8443, "targetPort": "otlp"}]}},
    ])
    print(json.dumps({"apiVersion": "v1", "kind": "List", "items": objects}))


def verify():
    with open(sys.argv[2]) as stream:
        records = json.load(stream)
    with open(sys.argv[3]) as stream:
        pods = {(p["metadata"]["namespace"], p["metadata"]["name"]): p for p in json.load(stream)["items"]}
    expected = {("combined", "process"), ("combined", "kubelet"), ("app", "kubelet"),
                ("network", "process"), ("adapter", "process")}
    if len(sys.argv) > 4:
        expected.add(("added", "process"))
    received = set()
    successes = set()
    for sample in records:
        resource, attributes = sample["resource"], sample["attributes"]
        assert "unexpected_resource_identity" not in resource and "host_name" not in resource, ("target_info promoted", sample)
        pod_name = resource.get("k8s.pod.name")
        job = resource.get("service.name")
        endpoint = {"cvk-worker-process": "process", "cvk-device-resources": "kubelet"}.get(job)
        target = (pod_name, endpoint)
        assert target in expected, ("unexpected target", target, sample)
        if sample["metric"] == "up":
            assert sample["value"] == 1, ("scrape failed", sample)
            successes.add(target)
            continue
        assert target not in received, ("duplicate target", target)
        received.add(target)
        assert sample["value"] == 1 and attributes["endpoint"] == endpoint
        namespace = "cvk-adapters" if pod_name == "adapter" else "cvk-devices"
        pod = pods[namespace, pod_name]
        assert resource["k8s.namespace.name"] == namespace
        assert resource["k8s.pod.uid"] == pod["metadata"]["uid"]
        assert resource["k8s.container.name"] == ("controller-worker" if pod_name == "adapter" else "cisco-vk")
        address = pod["status"]["podIP"]
        if ":" in address:
            address = "[" + address + "]"
        assert resource["service.instance.id"] == address + (":8080" if endpoint == "process" else ":10250")
        assert resource["k8s.node.name"] == pod["spec"]["nodeName"]
        assert resource["host.name"] == pod["spec"]["nodeName"]
        assert resource["cvk.manager.namespace"] == "cvk-system"
        assert resource["cvk.manager.name"] == "fixture"
        assert resource["cvk.worker.mode"] == attributes["mode"]
        assert not any(key.startswith("cvk_") for key in attributes), ("identity leaked to points", sample)
        if pod_name == "adapter":
            assert resource["cisco.controller.name"] == pod_name
            assert resource["cisco.controller.namespace"] == namespace
            assert resource["cisco.controller.uid"] == pod_name + "-controller-uid"
            assert "cisco.device.name" not in resource and "cvk.virtual_node.name" not in resource
        else:
            assert resource["cisco.device.name"] == pod_name
            assert resource["cisco.device.namespace"] == namespace
            assert resource["cisco.device.uid"] == pod_name + "-device-uid"
            if pod_name in ("combined", "app"):
                assert resource["cvk.virtual_node.name"] == {"combined": "edge.a", "app": "edge.b"}[pod_name]
            else:
                assert "cvk.virtual_node.name" not in resource
    assert received == expected, ("waiting for fixture metrics", received, expected)
    assert successes == expected, ("waiting for successful scrapes", successes, expected)
    assert any(c["type"] == "Ready" and c["status"] == "False" for c in pods["cvk-devices", "network"]["status"]["conditions"])
    print("Verified", len(expected), "authenticated targets and OTLP resource identities, including an unready Running worker")


if sys.argv[1] == "manifests":
    manifests()
elif sys.argv[1] == "added":
    print(json.dumps(worker("added", "network-management")))
elif sys.argv[1] == "verify":
    verify()
else:
    raise SystemExit("unknown fixture operation")
