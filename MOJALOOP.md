# Mojaloop sandbox on Ubuntu

This setup reproduces the K3s, Helm, and Mojaloop versions used on TEST-SERVER.
Kubernetes 1.29 has reached end of life. Use this pinned combination for a
private sandbox.

## Set up from the dashboard

1. Copy the compiled Linux AMDTK binary to Ubuntu. The server needs Go only
   if you build AMDTK there. See [Build and open AMDTK](#3-build-and-open-rasul).

2. On the server, install and start AMDTK. Use a root shell for this example,
   or start it as a user authorized to run the installation commands with
   noninteractive sudo.

   ```bash
   sudo install -m 755 "$HOME/rasul-linux-amd64" /usr/local/bin/rasul
   sudo -i
   read -rsp 'Dashboard password (at least 16 characters): ' RASUL_PASSWORD
   echo
   export RASUL_PASSWORD
   rasul
   ```

3. From the workstation, open the [SSH tunnel](#open-and-close-browser-access)
   and sign in at `http://127.0.0.1:9080/` as `operator`.
4. Open **Deploy Hub** and choose **New sandbox Hub**. Enter any service HTTPS
   addresses. Select Connection Manager and Grafana if this server needs them.
   AMDTK installs K3s and Helm, prepares Kubernetes access, and deploys the
   backend, switch, Testing Toolkit, and Finance Portal. The operation log
   shows progress and the Hub deployment panel retains the individual stage
   results across restarts.
5. When using managed sandbox MCM, AMDTK initializes and unseals the single-node
   K3s Vault. It prepares Vault PKI, configures Hub MySQL, and waits for the MCM
   migration. The certificate domain defaults to the MCM hostname and can be
   overridden under **Advanced deployment settings**.
6. Open the services from **Browser access** after the deployment verifies the
   routes. Publish external HTTPS hostnames or configure external identity
   policies through your existing tunnel or reverse proxy.

AMDTK reuses an existing local K3s installation, installed Helm, and deployed
matching releases. A conflicting kubeconfig or failed Helm release is reported
for inspection. The default cluster access file is
`$HOME/.kube/rasul-k3s.yaml` with context `default`. A root operator with an
existing K3s installation can also use `rasul -kubeconfig /etc/rancher/k3s/k3s.yaml`.
The numbered sections below provide the manual procedure.

### Deploy or complete an existing Hub

Managed sandbox Vault recovery shares stay in a private file under
`~/.config/rasul` on the AMDTK host. AMDTK reuses the shares on **Resume Hub
deployment** and revokes its initial Vault token after configuration.
Externally managed Vault uses the custodian recovery workflow.

Choose **Use an existing Hub** in **Deploy Hub** to reuse the detected switch.
To install or verify Connection Manager, select it and enter its protected HTTPS
address. For managed sandbox dependencies, enable Hub MySQL and Vault under
**Advanced deployment settings**. For a custom installation, supply Helm values
for the database, operator identity provider and PKI. Reference Kubernetes
Secrets for credentials.

AMDTK sends the MCM API and UI traffic to separate services through Traefik. It
also sets the Testing Toolkit frontend API URL and verifies the configured route
locally. For an external tunnel, route the Toolkit and MCM hostnames to port
8080 on the AMDTK server. Route Grafana to port 8300.

Enable **Keep shared browser access running after AMDTK restarts** to persist
the shared forward. The saved deployment plan keeps component selections and
stage results. Vault tokens, database passwords and pasted Helm values are
supplied only to the current deployment request.

### Finance Portal

AMDTK installs the Mojaloop Business Operations Framework Finance Portal chart
`5.1.4` during **Deploy Hub** for both sandbox and existing Hubs.
Open **Financial Positions** from the same section to review participant
balances, positions, and Net Debit Caps.

The portal runs its shell and Financial Positions module as private services.
Its browser URL is `/finance/positions` on the AMDTK dashboard origin. It uses
AMDTK’s operator sign-in and does not need another Cloudflare route. Everyone
with the AMDTK operator credentials has access to the module's financial
actions, including Net Debit Cap changes. The chart's separate settlement and
reporting modules are outside this configuration.

## 1. Install K3s and Helm

Run these commands on the Ubuntu server. An existing cluster can skip the K3s
installation.

```bash
sudo apt-get update
sudo apt-get install -y curl ca-certificates

curl -fsSL https://get.k3s.io -o /tmp/install-k3s.sh &&
  INSTALL_K3S_VERSION='v1.29.15+k3s1' sh /tmp/install-k3s.sh
sudo k3s kubectl wait --for=condition=Ready nodes --all --timeout=180s
sudo k3s kubectl get nodes

curl -fsSL https://raw.githubusercontent.com/helm/helm/main/scripts/get-helm-3 \
  -o /tmp/get-helm-3.sh
bash /tmp/get-helm-3.sh --version v3.17.4
helm version --short
```

## 2. Prepare Kubernetes access

```bash
install -d -m 700 "$HOME/.kube"
sudo install -m 600 -o "$(id -u)" -g "$(id -g)" \
  /etc/rancher/k3s/k3s.yaml "$HOME/.kube/rasul-k3s.yaml"

export KUBECONFIG="$HOME/.kube/rasul-k3s.yaml"
context="$(kubectl config current-context)"
kubectl --context "$context" get nodes
helm list --kube-context "$context" --all-namespaces
```

The K3s admin kubeconfig is privileged. Keep it private and run the dashboard on
loopback. To use a distinct Kubernetes identity, grant it access to list Helm
releases, create sandbox namespaces, install the charts, and manage DFSP signing
secrets and network policies. For the DFSP inventory, grant list access to
deployments and statefulsets across namespaces and get access to the Hub
service proxy. The callback option also needs create access to that proxy.

## 3. Build and open AMDTK

Use Go 1.24.5 or newer. This optional installation installs the Go version used
in the original sandbox into a temporary build directory.

```bash
(
  set -e
  case "$(uname -m)" in
    x86_64) go_arch=amd64 ;;
    aarch64) go_arch=arm64 ;;
    *) echo "Unsupported architecture: $(uname -m)"; exit 1 ;;
  esac
  go_dir="$(mktemp -d)"
  curl -fsSL "https://go.dev/dl/go1.25.5.linux-${go_arch}.tar.gz" \
    -o "$go_dir/go.tar.gz"
  tar -xzf "$go_dir/go.tar.gz" -C "$go_dir"
  CGO_ENABLED=0 "$go_dir/go/bin/go" build -trimpath -o ./bin/rasul .
)
sudo install -m 755 ./bin/rasul /usr/local/bin/rasul
```

Run the build from the AMDTK checkout. Follow the [dashboard startup commands](README.md#start-the-dashboard)
to start the process and open it from your browser.

## 4. Deploy the Hub

1. Open **Deploy Hub** and choose **New sandbox Hub**.
2. Select any optional components and confirm **Deploy Hub**.
3. Check the stages and **Helm releases** for deployed status.
The dashboard uses the published `16.0.0` backend and switch charts. It uses
legacy Bitnami repositories for the backend database and broker images, an
available MongoDB client image for the switch init containers, and Traefik for
the switch ingress classes. Kubernetes pulls the images on deployment.

AMDTK detects already deployed releases using the configured names, so you can
point the dashboard at an existing sandbox without reapplying chart defaults.
The defaults are namespace `mojaloop`, Hub release `switch`, and backend release
`backend`. Use `-hub-namespace`, `-switch-release`, or `-backend-release` for a
different layout. Inspect a failed or pending Helm release before repairing it.
Use the CLI for intentional chart upgrades or operator-supplied values.

### Open and close browser access

In **Browser access**, click **Start** for **Hub and Testing Toolkit** or Connection
Manager. AMDTK runs the matching Kubernetes port-forward on the machine
hosting the dashboard.

| Dashboard control | Service | Server listener |
| --- | --- | --- |
| Hub and Testing Toolkit | `kube-system/svc/traefik` on port 80 | `127.0.0.1:8080` |
| Connection Manager | `mcm-test/svc/mcm-operator` on port 8080 | `127.0.0.1:8181` |

When AMDTK runs on Ubuntu, open one SSH tunnel from the workstation that runs
your browser. Replace an existing dashboard-only tunnel with this one if it
already uses port 9080 on your workstation.

```bash
ssh -N -L 9080:127.0.0.1:9080 -L 8080:127.0.0.1:8080 -L 8181:127.0.0.1:8181 USER@SERVER
```

For Traefik to route requests through the tunnel, add this line to the
workstation's hosts file.

```text
127.0.0.1 testing-toolkit.local testing-toolkit-specapi.local
```

**View Hub participants** displays participant IDs and active status through
AMDTK's own authenticated address. It works without a Traefik forward.
When the shared forward is running, **Open Testing Toolkit** opens
`http://testing-toolkit.local:8080/`. The separate Connection Manager UI,
when installed, opens at `http://127.0.0.1:8181/`.

For HTTPS access through Cloudflare, create a separate **Access-protected**
published route for the Testing Toolkit. For example, route
`toolkit.example.com` to `http://127.0.0.1:8080` on the machine running AMDTK
and set its HTTP Host Header to `testing-toolkit.local` so Traefik selects the
Toolkit ingress. Start the shared forward from AMDTK.

Enter the Testing Toolkit HTTPS address in **Deploy Hub**. AMDTK applies the
frontend API URL and configures the matching Traefik route. It updates the
frontend ConfigMap and waits for its rollout when needed.
If you maintain the existing Hub through Helm or GitOps, record the same
address in the release's Helm values to preserve it on subsequent upgrades.

```yaml
ml-testing-toolkit:
  ml-testing-toolkit-frontend:
    config:
      API_BASE_URL: https://toolkit.example.com
```

The dashboard distinguishes missing Toolkit services from installed services
awaiting an HTTPS route.

### Configure the Connection Manager database

Open **Connection Manager database → Configure MCM database** before installing
MCM. Choose **Hub MySQL** to use the example backend's `mysqldb-0`. AMDTK uses
the MySQL pod's root credential to create the dedicated `mcm` schema and
account, generates a password when needed, and checks that the account can
log in. An existing `mcm` account keeps its current MySQL password. If its
current password differs from the Kubernetes Secret, choose **Existing
database**, enter the current password, and retry **Hub MySQL**.

For a separately managed database, choose **Existing database** and enter the
account's current password. Supply the database host, user, port, schema, and
TLS settings in the MCM Helm values. AMDTK stores the password in
`mcm-test/mcm-db` and configures the chart to read it from the Secret. On an
existing MCM installation, AMDTK updates the API Deployment and requests a
rollout. MySQL passwords stay out of AMDTK's configuration and operation logs.

### Set up Vault for Connection Manager

You can use an existing Vault service or choose **Vault → Install Vault** to
install the pinned HashiCorp chart `0.34.1` as `vault` in the `vault` namespace.
Supply reviewed [HA Helm values](https://developer.hashicorp.com/vault/docs/deploy/kubernetes/helm/examples/ha-with-raft)
with persistent storage, a TLS listener, the mounted TLS certificate Secret,
and your seal configuration. The install uses an internal ClusterIP service.
AMDTK records Helm progress without waiting for a new Vault to be unsealed.

For one K3s node, the managed Vault option in **Deploy Hub** prepares TLS, installs the
[single-node Raft profile](internal/mojaloop/web/vault-k3s.yaml), and waits for
Vault to report its initialization and seal status. AMDTK creates the required
namespaces and `vault/vault-tls` if needed. The generated one-year certificate covers
`vault.vault.svc.cluster.local`. Only its public trust material goes in
`mcm-test/mcm-vault-ca`, which AMDTK detects in **Configure MCM Vault**.
AMDTK reuses matching Secrets. For an existing listener certificate, supply
`tls.crt`, `tls.key`, and `ca.crt` in `vault/vault-tls` with the same DNS SAN.
The example's single replica and `10Gi` `local-path` volume have no failover.

Use **Initialize or unseal Vault** to initialize with three distinct
base64-encoded binary public PGP exports and a public PGP export for the
administrator. Vault requires two shares to unseal in this profile. Download
the encrypted recovery material and distribute it to the custodians. Each
custodian decrypts their share privately and submits it through the dashboard.
Download and retain the recovery file in your approved backup location.

After Vault is unsealed, select **Resume Hub deployment** and supply the Vault
administrator token and the certificate DNS domain. AMDTK configures the
Kubernetes role, KV v1 and PKI mounts, and root and intermediate issuers when
needed. It reuses compatible issuers and keeps the token out of operation logs
and saved deployment settings.

For a separately managed Vault, prepare the PKI mounts and signing roles
approved for your Hub. Configure a
[Vault Kubernetes auth role](https://developer.hashicorp.com/vault/docs/auth/kubernetes)
bound to the MCM API service account (`connection-manager-api` in `mcm-test`
by default). Give it the policy needed for the configured PKI mounts and the
MCM KV v1 mount. Retain the Vault administrator token, recovery material and
private CA keys in your approved infrastructure.

1. Open **Advanced Vault settings and recovery → Configure MCM Vault**. Enter the Vault HTTPS address, the
   Kubernetes auth mount and role, the PKI and KV mounts, and the signing roles.
   If the Vault TLS certificate uses a private CA, reference a Kubernetes
   Secret in `mcm-test` with the public CA bundle under `ca.crt`.
2. Choose **Check Vault status**. Continue once it reports an unsealed Vault.
   For the in-cluster address the Vault pod needs to trust the listener's CA
   through `VAULT_CACERT` when the CA is private.
3. Choose **Connect MCM**. AMDTK saves the connection settings for future MCM
   installs. If the current chart's MCM API already exists, AMDTK updates its
   Deployment and waits for the API to respond. Check **Operation logs**.

An existing MCM API can be connected even if its Helm release is pending.
The deployment update leaves the Helm revision status as it was. If you
upgrade MCM outside AMDTK, keep the same Vault settings in your Helm values.

### Install Connection Manager

Prepare a server-side Helm values file for the official Connection Manager
chart `17.2.0`. Configure its database and credentials, operator authentication,
and PKI settings for your environment. If using HTTPS, set `api.url`,
`api.clientUrl`, and the ingress hostname to match the operator URL.

In **Deploy Hub**, select Connection Manager. Paste custom Helm values in
**Advanced deployment settings** when needed. You can also configure
`$HOME/mcm-values.yaml` or pass `-mcm-values` at startup. AMDTK installs the
pinned chart as release `mcm` in `mcm-test`, waits for the migration and
workloads, and reports progress in **Operation logs**.
If the pinned release fails or an interrupted Helm operation remains pending
past its timeout, click **Browser access → Repair Connection Manager**. First
check that the previous Helm operation has ended. AMDTK retries with the
release's saved values and keeps the existing database and Vault settings.
Each retry runs a new migration Job. If values need to change after a failed
installation, use **Configure Connection Manager** to supply them.

For an HTTPS link, configure a protected route to the chart's ingress. With
Traefik, the MCM route can use the same server port `8080` as the Toolkit if
its HTTP Host Header matches the MCM ingress host. AMDTK's `-mcm-url` setting
adds the link. The legacy **Start** control for port `8181` remains available
for deployments with a `mcm-test/svc/mcm-operator` service.

**Stop** closes the selected port-forward started by AMDTK. Installed
workloads continue running. If a previous terminal command already owns the
port, stop that command in its terminal before clicking **Start**. If the
forwarded pod restarts, click **Start** again. A custom Kubernetes identity
needs permission to read the Services and select Pods in those namespaces
and create `pods/portforward`.

## 5. Deploy a sandbox DFSP

In **DFSP certificates**, select the participant from Connection Manager and
choose **Simulator** or **Real DFSP**. If Connection Manager enforces API
authentication, enter an operator bearer token and refresh the list.

- **Simulator** offers a **AMDTK sandbox issuer** and a **Vault sandbox
  issuer**. The AMDTK issuer creates its own private CA on first use and
  stores it with the AMDTK server’s settings. Back up that CA file with the
  same protection as a private key. The Vault issuer uses the dedicated
  `rasul-dfsp-sandbox` PKI mount and requires a Vault administrator token.
  Confirm the participant runs on the sandbox Hub and sign its CSR. AMDTK
  reuses the enrollment, registers the public trust chain, and validates
  the client certificate through MCM. The certificate covers the adapter’s
  internal service name and expires after seven days.
- **Real DFSP** offers **Hub Vault CA for staging** and **Upload signed
  certificate**. Download the Vault CA trust chain to share with the DFSP
  and confirm they approve the issuer. Enter the Hub client DNS name if the
  CSR does not contain one. **Sign and validate with Vault** issues a seven-day
  client certificate from the existing CSR using Connection Manager’s Vault
  identity. Download the certificate, root CA, and intermediate chain after
  validation. For an external issuer, download the CSR and upload the signed
  certificate with its approved CA chain. AMDTK verifies the signature
  chain, validity dates, client usage, and CSR match in either flow.

For a new simulator, create its DFSP record and assign a currency in Connection
Manager. In **DFSP onboarding**, select the DFSP, choose **Simulator**, and
confirm it runs on the sandbox Hub. Click **Set up simulator**. AMDTK generates
or reuses its CSR, signs and validates the certificate, publishes its bundle
through MCM, prepares the Hub ledger, and deploys the adapter, simulator and
Redis. It connects the Hub callbacks and shows each step in **Operation logs**.

The Hub ID uses the lowercase form of the Connection Manager ID. AMDTK
creates missing Hub accounts and, when needed, a deferred net settlement
model scoped to the DFSP's currency. New participant accounts start with a
zero initial position and zero net debit cap. You can retry setup when a
step fails. AMDTK reuses active accounts, compatible settlement models, and
installed releases. It reports conflicts with existing callback URLs or
ledger settings for review.

For a real DFSP, select **Onboard DFSP** after validation to publish the
certificate bundle through MCM and register the participant's ledger accounts
under its Connection Manager ID and currency. The Hub must already have a
compatible settlement model and active Hub accounts for the currency. AMDTK
opens the participant's accounts with zero position and zero debit cap, and the
adapter area shows that it needs a real adapter. For an existing sandbox
participant with active accounts, **Deploy adapter** can install or
reconnect the simulator directly from the Hub participant list.

### Monitor the Hub with Grafana

In **Deploy Hub**, select **Set up monitoring with Grafana**. AMDTK installs the pinned `kube-prometheus-stack` chart in
`monitoring` and displays progress in **Operation logs**. Grafana retains its
settings on a 2 GiB volume. Prometheus has a 10 GiB volume with seven days of
retention and an 8 GB size limit.

The **Mojaloop Hub** Grafana dashboard shows scrape health for Central Ledger,
Account Lookup, Quoting, and ML API Adapter. It also charts the operation rates
and durations exposed by those services, process memory, and container
restarts. The bundled Kubernetes dashboards show node and workload metrics.
Counters initialize as the Hub processes traffic. Alert delivery and log
collection are separate from this installation.

**Start browser access** forwards only Grafana to port 8300 on the server's
loopback address. To use your existing Cloudflare Tunnel, create a dedicated
HTTPS hostname protected by Cloudflare Access and point it at
`http://127.0.0.1:8300`. Keep the origin Host header at its default. Save the
HTTPS address in AMDTK to enable **Open Grafana**. For an SSH tunnel, forward
local port 8300 to server port 8300 and open `http://127.0.0.1:8300/`.
**Initial Grafana login** shows the credentials supplied by Helm. Grafana keeps
its own sign-in and password changes.

In **DFSP operator** mode, select **Set up monitoring with Grafana** in **Adapter configuration**. AMDTK installs Helm
if needed and deploys an independent Grafana and Prometheus release in
`dfsp-monitoring`. The **DFSP Scheme Adapter** dashboard shows the local
adapter's scrape health, CPU, memory, outbound request rate, and response
duration. Prometheus scrapes the adapter's private metrics service on port
4004. This profile provisions only the DFSP dashboard and scrapes no Hub or
cluster-wide workloads. Configure the Grafana browser route against port 8300
on the DFSP server using the same browser-access controls.

### Connect a real DFSP adapter

#### Deploy on a separate DFSP server

1. Start AMDTK on the DFSP's Ubuntu server and select **DFSP operator**. An
   unattended installation can start it with `rasul -role dfsp`.
2. Enter the exact participant ID registered in the Hub. Enter the staging
   wallet or connector origin and its health path. When the wallet runs in
   local K3s, enter its namespace to let it initiate transactions through
   `scheme-adapter.rasul-dfsp-adapter.svc.cluster.local:4001`. The wallet must
   implement the SDK Scheme Adapter backend API.
3. Enter the Hub's HTTPS FSPIOP origins for party lookup, quotes, transfers,
   and transaction requests. Use the same origin in each field if the Hub
   provides one gateway for all four APIs. If the Hub requires an outbound
   client certificate, upload the Hub CA bundle and the DFSP client cert/key.
4. Point the adapter callback hostname at the DFSP server's Traefik HTTPS
   ingress on port 443. Provide a matching server certificate chain and private
   key. Use a certificate trusted by the Hub and enter the actual source IPs or
   CIDRs seen by Traefik for Hub callback requests. The direct ingress expects
   the Hub source address to be preserved. If there is an intermediate proxy,
   handle access control at the trusted edge before allowing its source IP.
5. Click **Deploy adapter** and check **Operation logs**. AMDTK prepares K3s
   and installs the adapter and persistent Redis. The dashboard saves the
   configuration, stores TLS credentials in Kubernetes Secrets, and lets you
   stop or start the adapter. Share the JWS public key with the Hub operator
   if the Hub requires it for message verification.
6. In **Hub AMDTK**, choose **Use an existing adapter** for that participant.
   Enter the callback HTTPS origin shown in the DFSP dashboard and use
   `/health`. Verify the callbacks and exercise staging transfers in both
   directions before using the connection.

#### Connect from the Hub dashboard

Select the onboarded participant and click **Connect real adapter**.

- **Use an existing adapter** takes its HTTPS callback origin and a health
  path. AMDTK checks that endpoint from the Hub before registering callbacks.
- **Deploy an SDK Scheme Adapter** creates a private adapter and persistent
  Redis cache in `dfsp-real-<id>` on the connected Hub cluster. Provide the
  staging wallet or core connector origin and a health path. The connector
  must implement the SDK Scheme Adapter's backend API. HTTPS uses the
  standard certificate trust store. Private in-cluster HTTP service addresses
  are also supported. To send outbound requests, the wallet or connector
  workload can call `scheme-adapter.dfsp-real-<id>.svc.cluster.local:4001`
  from the Kubernetes namespace selected in the form.

AMDTK preserves any existing callback that points to a different address and
reports the conflict. The managed deployment uses private cluster routing to
the Hub as a staging profile. A successful connection checks HTTP reachability
and stores callbacks. Validate your participant's message security and an
end-to-end transfer against the staging backend before relying on it.

**DFSP adapters** lists SDK Scheme Adapter workloads in the connected cluster,
including the switch's built-in simulators and standalone DFSP releases. It
shows the backend type, namespace, workload name, and adapter replica
readiness. A replica can be ready before callbacks and transfers are verified.

Click **Remove** on a AMDTK-managed adapter and confirm the DFSP ID to
uninstall its dedicated Helm release, including the simulator and Redis.
AMDTK leaves the namespace, signing key, and network policy available for
redeployment. The Hub keeps its participant, accounts, and callback URLs.
Transfers through a registered callback will fail until the adapter is
redeployed or the callback is updated. Hub-bundled and externally managed
adapters are removed through their owning deployment. For a custom
Kubernetes identity, this action also needs list and get access to namespaces
and the permissions Helm uses to uninstall the DFSP chart.

AMDTK recognizes the Mojaloop Simulator chart's default backend automatically.
For an adapter connected to a wallet, bank, or other real DFSP system, set
these labels on the adapter Deployment or StatefulSet in its deployment
manifests. The DFSP label is needed when the ID cannot be read from a literal
`DFSP_ID` environment value.

```yaml
metadata:
  labels:
    rasul.mojaloop.io/backend: real
    rasul.mojaloop.io/dfsp: examplefsp
```

An SDK Scheme Adapter with an identifiable DFSP and an unknown backend type
appears as **Unclassified**. AMDTK deploys sandbox adapters from the dashboard
and shows real-system adapters already deployed in the connected cluster.

AMDTK installs the `15.2.0` Mojaloop Simulator chart into a dedicated
`dfsp-<id>` namespace, including the SDK Scheme Adapter, simulator backend,
Redis, and a distinct signing key. The simulator uses the in-cluster Hub
services and has no public ingress. An existing namespace must belong to
AMDTK before the dashboard manages it. The previously manual `dfsp-smoke`
test release remains in its own namespace.

For an end-to-end test, register a sandbox party in the simulator and map the
party to the DFSP in Account Lookup. A sending DFSP also needs sandbox liquidity
and a net debit cap. The included
[`mcmsmoketest` test collection](ttk-smoke/mcmsmoketest-transfer.json) targets
the sample participant and test number already configured on TEST-SERVER.
Update both party identifiers and the payer simulator URL to test a different
configuration in the Testing Toolkit. The dashboard deploys sandbox adapters.
Connection Manager, certificates for live DFSPs, and party provisioning are
separate.

### Run a transfer in AMDTK

1. Open **DFSP testing** and select two ready AMDTK-managed simulators. Use a
   currency with active position and settlement accounts for both DFSPs.
2. Select **Check connections and accounts**. On a new sandbox Hub, choose
   **Set up private MSISDN oracle**. AMDTK installs the Mojaloop Oracle chart
   in the Hub namespace and gives it a dedicated database in Hub MySQL.
3. Choose **Register both test customers**. Use reserved synthetic numbers
   from `12025550100` through `12025550199`. AMDTK checks for an existing
   customer or incompatible routing before writing the mappings.
4. Select **Prepare payer sandbox funds** with an explicit target. Fund the
   other DFSP as payer when testing the reverse direction.
5. Select **Look up payee**, then **Request quote**. Review the resolved route,
   amount, currency, and quote expiry before confirming the sandbox transfer.
6. Review the final Hub state and the transfer ID. **Check transfer status**
   reconciles an ambiguous submission without sending the transfer again.
   **API logs** shows requests, responses, status codes, and elapsed time.
   **Recent test runs** lists saved transfer IDs and their latest states.

Use **Reverse direction** to swap both DFSPs and their test customer numbers.

### Export a Testing Toolkit collection

Set the participants, test numbers, currency, and amount on **DFSP testing**.
Under **Testing Toolkit collection**, choose a suggested name or select
**Custom name**. Choose whether to include the reverse direction, then select
**Download TTK collection**.
Import the JSON with **Test Runner → Collection Manager → Import File** in
the Testing Toolkit. Select the imported file and click **Run**.

The generated collection calls AMDTK’s HTTPS dashboard and reports the
verified payee, quote, and final transfer state. Each direction has its own
one-use, 24-hour permission for the selected sandbox test. Export a new
collection to repeat the tests. Prepare the test customers and sandbox funds
in AMDTK before running the collection.

## CLI deployments

The existing single-chart command remains available for operator-controlled
values files and upgrades. Component values are `core`, `example-backend`,
and `simulator`.

```bash
rasul -mode mojaloop -mojaloop-component core \
  -kubeconfig "$KUBECONFIG" -kube-context "$context" \
  -namespace mojaloop -helm-release switch \
  -chart-version 16.0.0 -helm-values /path/to/switch-values.yaml \
  -helm-timeout 15m
```

[Official Mojaloop charts](https://github.com/mojaloop/helm) ·
[K3s quick start](https://docs.k3s.io/quick-start) ·
[Helm Kubernetes version compatibility](https://helm.sh/docs/v3/topics/version_skew/)
