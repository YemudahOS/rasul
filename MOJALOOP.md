# Mojaloop development sandbox

Rasul can preview, check, install, and inspect the upstream Mojaloop and example backend charts at version 17.2.0. The example profile targets `docker-desktop/mojaloop`. It retains the upstream simulator and testing toolkit stack, disables ingress, and requests four 5 GiB volumes for MySQL, Kafka, and the two MongoDB instances. The selected cluster context and chart values are operator-owned. Values paths are relative to the profile.

The upstream test matrix used Kubernetes 1.33. The installer prints the target version and renders for it. Kubernetes admission, storage binding, workload readiness, provisioning, and golden-path results are checked during the actual installation. [Mojaloop 17.2.0 release notes](https://github.com/mojaloop/helm/releases/tag/v17.2.0)

## Preview and check

Use an explicit kubeconfig context. Set `RASUL_HELM_BINARY` to a verified Helm 3 executable if it is outside PATH. The development installer is limited to Helm 3. Use `-chart-dir` with a directory containing trusted upstream `example-mojaloop-backend-17.2.0.tgz` and `mojaloop-17.2.0.tgz` packages, or omit the flag to use the Mojaloop Helm repository.

```powershell
go run . mojaloop plan
go run . mojaloop diff
go run . mojaloop check
go run . mojaloop images
go run . mojaloop status
```

The plan reports resource identities, hooks, images, container requests and limits, replicas, and claim templates. The comparison shows added and removed identities from Helm’s recorded manifests and hooks. It covers identity changes only. Treat absent requests as unknown resource demand. Compare the workload requests and claims with the node allocation, quotas, and storage available in the target. Node usage requires a working Metrics API. Image inspection verifies access to registry manifests from the control host. Node-specific platform selection and successful pulls become visible in Kubernetes.

For dashboard inspection, set `RASUL_MOJALOOP_PROFILE` to the profile path before starting the control server. Set `RASUL_MOJALOOP_CHART_DIR` if using local archives. The authenticated Mojaloop page shows the preview, cluster observations, workload status, warning events, and recorded Helm hook results. The server must have access to the selected kubeconfig, Helm, and kubectl.

To refresh a source-built Docker Compose dashboard, run `docker compose up -d --build --wait` and reload it on port 9080. The rebuild updates the dashboard and control API together and reuses the Compose state volume.

### Docker Desktop dashboard access

The opt-in `compose.mojaloop.yaml` overlay mounts the profile, Linux tools, chart archives, and a scoped Kubernetes configuration. It uses the read-only `rasul-mojaloop-dashboard` service account defined in `mojaloop.dashboard-access.yaml`. Helm needs read access to release Secrets in `mojaloop`. Cluster permissions cover nodes and storage classes. Run installation preflight from the Windows CLI with your deployment identity. The dashboard uses its own read-only permissions when reporting access.

On this Windows checkout, the local Compose `.env` selects both Compose files. The sandbox profile mounts directly from the workspace. Tools and credentials live under the ignored `state/mojaloop-dashboard` directory. Renew the 24-hour dashboard token from PowerShell before it expires. The running container reads the renewed token from its mounted directory.

```powershell
$dashboardToken = kubectl --context docker-desktop -n mojaloop create token rasul-mojaloop-dashboard --duration=24h
if ($LASTEXITCODE -eq 0 -and $dashboardToken) {
  Set-Content -LiteralPath state/mojaloop-dashboard/credentials/token -Value $dashboardToken -NoNewline
}
```

## Install and verify

In a deployment-enabled dashboard, open **Mojaloop**, enter a fresh Kubernetes namespace, and select **Deploy sandbox**. Rasul uses the server’s configured context and Helm values, installs the backend and switch in order, and shows progress through provisioning and the golden-path test. **View deployment releases** opens the workload and test results for that namespace. A failed install leaves its resources available for inspection.

The Windows deployment dashboard opens directly at `http://127.0.0.1:9081/#mojaloop`. On port 9080, **Mojaloop → Deploy sandbox** takes you there. Port 9080 uses the read-only Compose identity. To start the deployment dashboard yourself from the repository root, build the frontend first, then run the control server with a Kubernetes identity authorized to install the charts:

```powershell
$env:RASUL_MOJALOOP_PROFILE = (Resolve-Path mojaloop.sandbox.example.json).Path
$env:RASUL_MOJALOOP_DEPLOY = 'true'
# Set RASUL_HELM_BINARY to your verified Windows Helm 3 executable if needed.
$env:RASUL_ROOT_PASSWORD_FILE = 'state/mojaloop-deployer/root-password.txt'
go run . -listen 127.0.0.1:9081 -config rasul.example.json -state state/mojaloop-deployer/routes.json -auto-tokens -token-file state/mojaloop-deployer/tokens.json
```

Use a private state directory. The dashboard tracks one deployment per control process, and its progress lasts for that process’s lifetime. Helm retains the releases and recorded test results across restarts. Keep the deployment server private to operators who can use its configured Kubernetes identity.

For the CLI workflow:

```powershell
go run . mojaloop install -confirm docker-desktop/mojaloop
```

The installer requires a fresh namespace. It checks the rendered scope, internal service routing, expected test hooks, resource creation permissions, storage classes, and image manifests before creating it. Helm runs the backend and then core with workload and job waits. Once the releases and rollouts pass, Rasul runs the upstream provisioning and golden-path hooks in order. Helm must record success for both hooks. Keep the command output if you need a transcript across control-server restarts.

## Recover an interrupted sandbox

Run `go run . mojaloop status`. Helm release and hook records, Kubernetes warning events, and job or pod logs provide the evidence needed to diagnose an interruption. Inspect failing workloads before changing values or deleting a release. Failed and partial releases are left in place.

If both 17.2.0 releases reached `deployed` and the validation command stopped before a test ran, resume with `go run . mojaloop validate -confirm docker-desktop/mojaloop`. It rechecks rollouts, reuses successful hook records, and stops on a previously failed or incomplete test. Repeating provisioning can modify switch state. Review the test artifacts and sandbox data before choosing a manual retry or a fresh isolated namespace.

Production deployments require separately managed durable dependencies, secret management, access controls, network isolation, high availability, observability, audit, tested backups and restores, a capacity model, and rehearsed upgrades and rollback. The example backend and Helm 3 workflow are for development.

Keep development secrets out of the example files. Helm can retain supplied values and rendered secrets in release storage, which requires appropriate Kubernetes RBAC.
