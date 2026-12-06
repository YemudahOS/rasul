# Deploy Mojaloop with Rasul

Rasul invokes Helm against an existing Kubernetes cluster using the
[official Mojaloop charts](https://github.com/mojaloop/helm). Run the command
from an operator workstation or CI runner with Helm on its PATH and access
to the cluster. Build the Rasul binary with `go build -o bin/rasul .` or
`go build -o bin/rasul.exe .` on Windows.

## Prepare the target

1. Choose a chart version compatible with your Kubernetes and Helm versions.
   Check the [upstream deployment guide](https://docs.mojaloop.io/technical/technical/deployment-guide/)
   for the release prerequisites and required ingress configuration.
2. Prepare a kubeconfig and identify the exact target context. The Kubernetes
   credentials need permission to manage the chart's resources and create the
   target namespace if it is absent.
3. Prepare the data services required by your chosen chart and values. For a
   sandbox, you can deploy the upstream example backend first by running the
   command below with `-mojaloop-component example-backend`, a separate release
   name, the backend chart's own version, and its own values file. For a
   production environment, provision and operate the data services separately
   according to the [production infrastructure guide](https://docs.mojaloop.io/technical/technical/deployment-guide/Production_Infrastructure_Guide.html).
4. Create a local YAML values file based on the exact chart version. Configure
   the data service endpoints and credentials, ingress hosts, and storage
   settings for that environment. Keep credential files out of version control.

## Install or upgrade the switch

Replace each example value for your environment. In PowerShell use
`./bin/rasul.exe` and enter the command on a single line.

```sh
./bin/rasul -mode mojaloop -mojaloop-component core \
  -kubeconfig /path/to/kubeconfig -kube-context sandbox \
  -namespace mojaloop -helm-release switch \
  -chart-version YOUR_CHART_VERSION -helm-values /path/to/switch-values.yaml \
  -helm-timeout 15m
```

Rasul runs Helm upgrade with install enabled, creates the namespace if
needed, and waits for chart resources and jobs. Run the command again with
the same release name and namespace to upgrade the release. Review Helm's
output and Kubernetes job status after a failed upgrade, especially when
jobs run database migrations.

Use `helm status` with the same kubeconfig, context, namespace, and release
to inspect the release. Then verify ingress and run the upstream Mojaloop
Testing Toolkit checks for discovery, quoting, and transfers. Helm readiness
alone does not establish that a transfer completes.

This integration runs from the Rasul CLI. Kubernetes handles scheduling,
ingress, and release state. The packaged Rasul dashboard container is built
for Swarm control and does not bundle Helm.
