# GitHub trace gateway (opt-in)

This Kustomization stages OpenTelemetry Collector Contrib `githubreceiver`
v0.157.0 for signed GitHub `workflow_run` and `workflow_job` webhooks. It is
not included by the `cvk-cicd` Argo CD application because the validation
network does not currently have an approved public HTTPS ingress.

Do not add this directory to the base application until all of the following
are true:

- an approved TLS hostname and ingress/WAF route exposes only `/events`;
- the ingress namespace is explicitly allowed by `NetworkPolicy`;
- Secret `virtual-kubelet-ci/github-trace-gateway-webhook` exists with key
  `webhook-secret`; and
- the GitHub repository webhook uses the same high-entropy secret and selects
  only the required workflow events.

Render and validate the staged component without deploying it:

```sh
kubectl kustomize environments/lab/cvk-cicd/github-trace-gateway

docker run --rm \
  -e GITHUB_WEBHOOK_SECRET=validation-only-not-a-real-secret \
  -v "$PWD/environments/lab/cvk-cicd/github-trace-gateway/collector.yaml:/conf/collector.yaml:ro" \
  otel/opentelemetry-collector-contrib:0.157.0@sha256:f2f01157055a9b2aab9df7118e1f1c9abf345e99b23bc7a2bc791db374a7d0f6 \
  validate --config=/conf/collector.yaml
```

The currently active private-network path is the trusted `workflow_run`
observer in the product repository. Both paths use
`service.name=cisco-virtual-kubelet-cicd` and `service.namespace=cisco-open`
and produce the same deterministic GitHub trace/span IDs. The receiver alone,
however, does not reproduce the observer's `cvk.lifecycle.id` enrichment or
cross-run lifecycle links. Before cutover, add an approved enrichment stage and
prove identity, ID, attribute, and link parity with a signed canary. Only then
disable the observer so the same deterministic GitHub spans are not ingested
twice.
