# Rasul

## Mojaloop deployment

Run Rasul in `-mode mojaloop` to install or upgrade an official Mojaloop Helm
release on Kubernetes. See the [Mojaloop deployment guide for Rasul](MOJALOOP.md).

## Workers in the dashboard

Open **Configuration → Worker configuration** after connecting the manager. **Add worker** accepts a worker's IP/hostname, SSH account, port and password. Docker must already be installed, the account must have Docker access, and the worker must be able to reach the manager's advertised Swarm address. Rasul retrieves the worker join token privately from the manager, joins the server as a worker, and discards its SSH password afterward. Remembered worker host identities persist; joins to servers already in another Swarm or acting as managers are rejected. Repeating a join for a worker already in this cluster is safe. Refresh node inventory after a join if the worker is still starting.

Between trusted Swarm hosts, permit TCP 2377 for manager communication, TCP/UDP 7946 for discovery, UDP 4789 (or the configured data-path port), and IP protocol 50 (ESP) for Rasul's encrypted overlay. Restrict overlay traffic to trusted node addresses. See [Docker's Swarm network requirements](https://docs.docker.com/engine/swarm/swarm-tutorial/#open-protocols-and-ports-between-the-hosts). Docker installation, firewall changes, and leaving another cluster are not performed automatically. Worker onboarding remembers the first server identity; submit credentials through HTTPS or a localhost SSH forward on a trusted initial connection.

Assign each application to an exact hostname from the Ready, Active worker dropdown and click **Save assignment**. The dashboard lists all nodes, including managers and unavailable workers, but only eligible workers can be assigned. Assignments take effect for deployment management immediately and persist in `/data/state/worker-settings.json`; application services retain hard node constraints. Changes to applications with recorded deployed revisions are rejected because moving old and new revisions requires a separate migration plan. Worker assignment changes do not restart services or change traffic weights. Swarm join tokens and worker passwords are not returned by these endpoints or exposed in control logs.

Worker APIs require administrator authentication: `GET /api/v1/workers`, `POST /api/v1/workers/join`, and `PUT /api/v1/workers/{app}` with `{"node_hostname":"actual-worker-hostname"}`. Cookie writes use the existing same-origin checks. Worker settings and application deployment state should be backed up with the persistent volume.


### Install Docker
```bash
# Add Docker's official GPG key:
sudo apt-get update
sudo apt-get install ca-certificates curl
sudo install -m 0755 -d /etc/apt/keyrings
sudo curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
sudo chmod a+r /etc/apt/keyrings/docker.asc

# Add the repository to Apt sources:
echo \
  "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu \
  $(. /etc/os-release && echo "${UBUNTU_CODENAME:-$VERSION_CODENAME}") stable" | \
  sudo tee /etc/apt/sources.list.d/docker.list > /dev/null
sudo apt-get update


VERSION_STRING=5:28.4.0-1~ubuntu.24.04~noble
sudo apt-get install docker-ce=$VERSION_STRING docker-ce-cli=$VERSION_STRING containerd.io docker-buildx-plugin docker-compose-plugin


sudo apt-get install docker-compose-plugin
```

### Find IP or Hostname
```bash
ip addr
hostname -I
```


### Init docker swarm for manager
```bash
docker swarm init --advertise-addr
```


```bash
Swarm initialized: current node (ouz6k1wop3praak7zmvtoua2t) is now a manager.

To add a worker to this swarm, run the following command:

    docker swarm join --token SWMTKN-1-3gcyz153doduou1zyw7m4dilcoshsqqzssuvlq9foscom7vwyx-bdu6oc3bjid423wjdowhm5132 165.22.124.181:2377

To add a manager to this swarm, run 'docker swarm join-token manager' and follow the instructions.
```


---

Rasul runs two separate processes: `control` deploys versioned Swarm services through SSH; `proxy` routes HTTP requests using Swarm service DNS names. The original controllers and local edits remain in the repository, but main no longer exposes their unauthenticated endpoints.

## Configuration and startup

### Connect a manager from the dashboard

Open **Configuration → Manager connection** (also reachable from the overview's cluster card). Enter the manager hostname/IP, SSH username, port, and account password. For the current manager, use `165.22.124.181`, username `root`, and the configured SSH port (normally 22). No private-key or known_hosts upload is required. The account must permit SSH password login and have Docker Swarm permissions; Rasul does not change the manager's SSH settings.

**Test connection** verifies SSH and Docker Swarm manager status without changing the active connection. **Save and connect** repeats the check, persists the settings, and applies them immediately. Failed tests leave the previous connection active. Deployments and connection updates cannot run concurrently. The password is stored in a private file beneath the state directory and is not returned by the API or placed in command arguments or logs. Submit credentials through HTTPS or a localhost SSH forward. A blank password preserves existing saved authentication, including legacy key-based connections.

Rasul automatically remembers host keys on the first successful saved connection using SSH's `accept-new` policy. Subsequent changes to a remembered host key are rejected. This trusts the first connection rather than independently verifying its fingerprint; make the initial connection on a trusted network. Updating the password retains remembered host keys. A test with new credentials uses temporary storage and does not commit its host identity; Save and connect performs a fresh check.
The connection API is `GET /api/v1/manager`, `POST /api/v1/manager/test`, and `POST /api/v1/manager/connect`. These endpoints require existing administrator authentication; cookie writes retain same-origin checks. Public responses contain only the address, port, username, and credential-presence status. A saved connection overrides the SSH settings in rasul.json for control operations; the overlay network comes from that configuration and application definitions are managed through the dashboard. Do not switch to another cluster without planning how existing deployment state and proxies will be handled.

`make run-prod` and `make run-backend` automatically generate missing API and webhook tokens using cryptographic randomness (64 hexadecimal characters each). Tokens persist in `state/tokens.json`, excluded from Git and image builds, and are never printed in logs. Existing environment tokens take precedence. Keep the token file private and backed up; deleting it changes generated credentials and requires updating webhook senders and proxy credentials. Proxy mode requires the control API token explicitly and does not generate its own token.

The container creates configuration, API/webhook tokens, and a root password in its persistent `/data/state` volume on first startup. No host configuration, password file, or environment file is required. Existing files in the volume are preserved. Local Makefile startup still copies the production configuration template when missing.

Copy `rasul.example.json` to `rasul.json` for a local run, then configure the manager, applications, and worker placement through the dashboard. Ordinary release tags are immutable identifiers: pushing a replacement under an existing release tag does not redeploy it. The special channels `stable`, `latest`, and `testing` resolve to registry digests on each push; changed digests create new services and retain old ones. Authenticate the manager's Docker CLI to private registries beforehand. Channel resolution uses `docker pull` on the manager, which requires enough disk space and image support for the manager's architecture.

Set two independent random secrets (at least 32 characters): `RASUL_API_TOKEN` and `RASUL_WEBHOOK_TOKEN`. Supply an SSH identity and a known_hosts file verified out of band. Key-based SSH uses batch mode and strict host-key checking; dashboard password connections remember the host identity on first use and reject changed keys. The deployment account's Docker access is privileged; isolate it and restrict incoming SSH to the control host.

```sh
go run . -mode control -config rasul.json -state /data/routes.json -listen :8080
# Run this process as a Swarm service on the configured overlay:
rasul -mode proxy -config /etc/rasul.json -control-url https://control.example.com/api/v1/routes -listen :8080
```

Run **one control replica**, with a persistent writable state directory. It creates and validates an encrypted overlay on the first deployment. After that, create the proxy service attached to this network and publish only its frontend port. Application services have no published ports. SSH targets a Linux manager; encrypted overlays require compatible Linux workers. Mount configuration and secrets read-only. The proxy needs only the API token, not the SSH identity or webhook secret.

Place the control API behind TLS and an access-controlled reverse proxy. The server itself listens on HTTP for this deployment topology. Route polling strictly requires HTTPS, checks system trust, and must use a private trusted control endpoint. Publish the proxy through a TLS ingress. Do not publish the control listener directly to the Internet.

## Cloudflare Tunnel ingress

For applications published through Cloudflare Tunnel, use this request path:

```text
Public hostname -> Cloudflare -> cloudflared -> Rasul proxy -> versioned Swarm service
```

Run `cloudflared` as a separate Swarm service attached to `rasul-network`, alongside a service named `rasul-proxy` running Rasul in `-mode proxy`. The local Docker Compose service runs control/dashboard mode; it is not the application traffic proxy. With tunnel ingress, the proxy and application services do not need published host ports. The connector requires outbound connectivity to Cloudflare.

For a remotely managed tunnel, set each application's service URL in Cloudflare to `http://rasul-proxy:8080`. Set its HTTP Host Header to the matching application's `host` in `rasul.json`, such as `orange.example.com`. For a locally managed tunnel, adapt `cloudflared.example.yml`; mount its configuration read-only and supply the tunnel credentials JSON through a Docker secret named `cloudflared_credentials`. Keep credentials out of Git, images, and application configuration. Configure DNS/public hostname routes through Cloudflare separately. Remove example hostname entries for applications that do not use the tunnel.

All connector replicas serving a given public hostname must target Rasul's proxy. Connecting directly to `stable`, `latest`, `testing`, or a specific revision bypasses Rasul's traffic selection. Keep connector lifecycle separate from application releases: retaining old revisions must not create additional tunnel connectors inside those revisions. Existing tunnels are not changed or managed automatically by Rasul.

Disable Cloudflare caching for API routes and deployment traffic experiments when each request must reach the router. Weight changes apply to new requests after the proxy refreshes its route snapshot (normally once per second); existing WebSocket connections stay on their selected revision. Protect any separately exposed dashboard/control hostname with Cloudflare Access and retain Rasul's authentication. Raw SMSC/SMPP traffic requires a separate transport design because Rasul's router handles HTTP/WebSocket traffic.

This configuration publishes incoming requests. If an application needs outbound internet access, specify that requirement separately; a published Cloudflare Tunnel hostname does not configure a general outbound gateway.

References: [Tunnel routing](https://developers.cloudflare.com/tunnel/concepts/routing/), [origin parameters](https://developers.cloudflare.com/tunnel/reference/origin-parameters/), and [local configuration](https://developers.cloudflare.com/tunnel/features/locally-managed-tunnels/configuration-file/).

### Migrating the caresentra Compose example

The reference `caresentra-tunnel` is a remotely managed, token-authenticated tunnel. Its public hostname routing lives in Cloudflare, rather than in the Compose file. `cloudflared.swarm.example.yml` retains the HTTP/2 transport setting and loads the replacement token from an external Swarm secret. Pin the connector image to a tested version or digest before production rollout; the example uses `latest` to match the reference.

Rotate any token previously pasted into chat or committed in Compose. On the Swarm manager, securely create `caresentra_tunnel_token` from the replacement token using `docker secret create caresentra_tunnel_token -` with standard input. Do not put the token in shell command arguments. Subsequent rotations require a new secret name and a service update because Swarm secrets are immutable.

Use the app entry in `rasul.caresentra.example.json` as a template to merge into your existing configuration; replace its placeholder hostname with the actual public hostname. Port 3000 comes from the reference and must match the image's listener. Publish `stable` and `testing` image tags alongside `latest` before deploying those channels. The original reference only establishes that `latest` exists. Deploy the application through Rasul, bring up the separate `rasul-proxy` service on the overlay, and then deploy the connector:

```sh
docker stack config -c cloudflared.swarm.example.yml
docker stack deploy -c cloudflared.swarm.example.yml rasul-edge
```

In the Cloudflare tunnel route, change the service URL from `http://caresentra:3000` (if that is the current origin) to `http://rasul-proxy:8080` and set HTTP Host Header to the actual configured public hostname. Verify the new route before removing the old Compose connector; every connector for this tunnel must be able to reach the same proxy origin. Do not deploy a standalone caresentra service from the connector stack: Rasul owns the versioned application services. Swarm uses `deploy.restart_policy`; this example intentionally omits Compose's `container_name` and `depends_on`. Startup ordering alone does not establish readiness; check connector logs, proxy route synchronization, and the public endpoint.

Applications still make outbound HTTP requests over the workers' ordinary network/NAT path. The `cloudflared` connector's outbound HTTP/2 connection carries incoming tunnel traffic and its responses; it does not redirect arbitrary application requests to external APIs. The reference does not configure an outbound proxy or fixed egress IP.

## Deployment webhook

Send a Docker Hub-shaped push payload to `POST /api/v1/docker-webhook` with `Authorization: Bearer <RASUL_WEBHOOK_TOKEN>`:

```json
{"repository":{"repo_name":"yemudah/funds-orange"},"push_data":{"tag":"v1.1.0"}}
```

For registries that cannot attach Authorization headers, use a trusted webhook gateway that authenticates the registry event and adds the secret. Do not embed secrets in query strings. Payload callback URLs are ignored. Unknown repositories and tags are rejected. Bodies are limited to 1 MiB. Duplicate pushes of the same digest reuse the existing service without updating or restarting it. One push can target multiple configured applications sharing a repository. All configured workers are checked before creating services; channels resolve once per event so targets use the same digest. Each application waits up to two minutes for its expected replicas; image resolution can take another two minutes. HTTP 204 confirms all targets completed. Busy requests receive 503, worker preflight failures 409, deployment failures 502; senders must retry with backoff. Partial completion is retained and retries reuse completed services. There is no durable job queue: interrupted requests are recovered by retry. Configure ingress/webhook timeouts for the total fanout duration.

## Canary, blue/green and rollback

A deployment never changes traffic. Send `PUT /api/v1/routes/funds-orange` with the API bearer token and the entire desired weight map (ordinary release example):

```json
{"v1.0.0":90,"v1.1.0":10}
```

Canary: start 99/1 or 90/10, observe errors and latency, increase manually. Blue/green: deploy the second version at zero traffic, then switch to `{"v1.0.0":0,"v1.1.0":100}`. Rollback: set `{"v1.0.0":100,"v1.1.0":0}`. All old services remain running. There is no automatic deletion, promotion or rollback.

Weights must sum to 100; only configured versions are accepted. Positive-weight services must have the expected running replica count and Rasul ownership/image labels. Running replicas are **not proof of application readiness**: perform application smoke tests from inside the overlay before promotion and define image HEALTHCHECKs. No application-specific probe or metrics-driven gate is implemented yet.

Routing is randomly sampled per request (percentages converge over many requests; no session affinity). Swarm DNS resolves each version's service VIP, and Swarm distributes traffic among its replicas. Worker IPs are never stored. Forwarded headers supplied by clients are stripped and regenerated. Failed upstream requests return 502 without replaying requests to another version.

Routes are atomically persisted before becoming visible to the control API. Proxies atomically replace validated snapshots every second and keep the last good snapshot if the control process is unavailable. Rollback affects new requests without restarting any containers; existing requests and WebSocket connections continue to their original version. **Propagation is bounded by polling and network latency, not globally instantaneous** (normally about one second, longer during control outages). GET `/api/v1/routes` returns desired state, not acknowledgment from every proxy. Strong multi-proxy cutover acknowledgment, durable jobs, application readiness probes, metrics, distributed locking and route history are future production work. Treat this as a production-oriented foundation, not a fully hardened highly available platform.

The network is ownership-checked and never deleted. Resource limits default to one CPU and 512 MiB per replica; tune these in code for your workload before rollout. Keep frontend connection/request limits at ingress. Back up routes.json; the file uses temporary-file fsync and atomic rename, with a single writer. Deployment and traffic operations have separate locks, so a long image pull does not block traffic rollback. Route updates serialize with one another and last successful update wins.

## Verification

```sh
go test ./...
go test -race ./internal/platform
go vet ./...
```

Tests cover weighted routing, zero-weight rollback, concurrent snapshots, persistence failure safety, webhook authentication, duplicate deployment behavior and version-name collision resistance. Integration testing requires your Swarm, registry and pinned SSH keys. No live Swarm changes are made by the tests.

Networking reference: https://docs.docker.com/engine/swarm/networking/
Reverse-proxy reference: https://pkg.go.dev/net/http/httputil

## Dashboard

The React and Tailwind workspace is in app/rasul. Build it with npm run build in that folder, then run the Go control server and open http://localhost:8080. Login as root using the generated root-password.txt or RASUL_ROOT_PASSWORD. See app/rasul/README.md for development and HTTPS configuration.

## Applications and worker placement

New installations start with no applications. In **Configuration → Applications**, click **Add application** and enter its name, image repository (without a tag), public hostname, container HTTP port, and replica count. Then select an exact Ready, Active worker under **Application placement** and click **Save assignment**. Deployments are rejected until a worker is assigned. Manager nodes cannot be selected.

Application definitions are saved in `applications.json` beside the route state, inside the persistent state volume. Dashboard changes apply immediately; proxies receive host definitions together with their route snapshots. Once this file exists, it is authoritative, including an empty application list. Custom applications from an existing host configuration are imported on first startup. Unused shipped Orange, MTN, and SMSC placeholders are removed during this upgrade; definitions with saved traffic or deployment history are retained.

You can remove an application before it has traffic or deployed revisions. Existing deployments need a planned retirement or migration before removing their definitions or changing their worker. No running Swarm service is deleted by removing an unused definition.

New dashboard applications allow `stable`, `latest`, and `testing`, with a suggested 80/15/5 traffic split. Stable must receive more traffic than latest, and latest more than testing when these channels are active. The preset is a draft; deployment does not activate traffic. Set up public DNS or Cloudflare Tunnel separately and confirm the actual HTTP port.

Moving a channel tag creates a new digest-named revision, adds it to persistent release history, and leaves both running containers and traffic selections unchanged. In Traffic routing, select **newest builds** to promote, or choose an older revision in the channel selector to roll back. Click Apply traffic to save the selection. Proxies fetch weights and selected service names together as one atomic snapshot. No containers restart when routes change.

For API-based revision selection, send:

```json
{"weights":{"stable":80,"latest":15,"testing":5},"revisions":{"stable":"<known-stable-service>","latest":"<known-latest-service>","testing":"<known-testing-service>"}}
```

Only recorded revisions belonging to that application and tag are accepted. Omitting `revisions` selects the newest deployed revisions when you explicitly apply the weights. `GET /api/v1/dashboard` includes release history and selected targets. The state file stores routes, targets, latest releases, and history together; old routes-only state files are read and migrated on the next write. Restart control and proxy processes together when upgrading to channel support.

The router handles HTTP/WebSocket applications. It does not route raw SMPP/TCP sessions; confirm whether SMSC exposes an HTTP API before using HTTP traffic splitting. Container environment variables and secret injection are not configured yet; supply the required names and non-secret settings before production rollout.

Placement reference: https://docs.docker.com/reference/cli/docker/service/create/

## Makefile and Docker

The Dockerfile invokes `make build-app` and `make build-backend` in separate build stages, then starts the production container with `make run-prod`. The runtime image contains the compiled backend, built dashboard, Makefile, SSH client, and Tini. It does not install dependencies or compile code at startup.

```sh
# Local builds (Git Bash or a POSIX shell)
make build
make run-prod
# Backend arguments can be supplied to Make:
make run-prod RASUL_ARGS='-config rasul.json -listen :8080'
# Optional frontend development server, with the backend running separately:
make run-app

# Container image
docker build -t rasul:local .
```

Production uses one Go listener on port 8080 for both the dashboard and API. The development frontend uses Vite and its configured API proxy. Tini forwards container stop signals to the Make/backend process group.

## Packaged Compose startup

From a source checkout:

```sh
docker compose up -d --build --wait
```

For a remote server, copy only `docker-compose.yml`, then run:

```sh
docker compose -f docker-compose.yml up -d --pull always --wait
```

The updated image must first be built and published as `yemudah/rasul:latest`; pulling an older release will not contain this startup behavior. The image contains the compiled dashboard/backend, Makefile and configuration template. First startup generates missing files in the `rasul-state` named volume:

- `/data/state/rasul.json`: base network/SSH configuration, initially using a placeholder manager.
- `/data/state/applications.json`: application definitions managed through the dashboard.
- `/data/state/root-password.txt`: randomly generated root login password.
- `/data/state/tokens.json`: independent API and webhook credentials.
- `/data/state/routes.json`: route and release history, written when state changes.

Open http://localhost:9080 and sign in as `root`. Retrieve the password privately in your terminal:

```sh
docker compose exec rasul cat /data/state/root-password.txt
```

The port is bound to localhost by default. On a remote server, use an SSH forward such as `ssh -L 9080:127.0.0.1:9080 root@your-server`, or configure your authenticated HTTPS ingress/tunnel. The dashboard/control listener is separate from the application traffic proxy. Set `RASUL_SECURE_COOKIES=true` when using HTTPS.

Configuration placeholders allow the dashboard to start, but are not usable deployment destinations. Export, edit, and import configuration before deploying (the Config screen is currently read-only):

```sh
docker compose cp rasul:/data/state/rasul.json ./rasul.json
# Edit manager, workers, ports, repositories and public hostnames in rasul.json.
docker compose exec -T rasul sh -c 'cat > /data/state/rasul.json' < rasul.json
docker compose restart rasul
```

Mount your verified SSH identity and known_hosts read-only at the configured paths for actual Swarm deployment. Application environments/secrets still require separate configuration. A packaged control/dashboard does not provision Swarm workers, SSH credentials, Cloudflare routes, or the separate proxy service.

If the dashboard shows **Manager unavailable**, replace the placeholder `manager` with the actual `username@manager-address` in `/data/state/rasul.json`. Copy `compose.ssh.example.yaml` to `compose.ssh.yaml`, set its absolute host file paths, and start with `docker compose -f docker-compose.yml -f compose.ssh.yaml up -d`. The SSH identity must authorize that account on the manager, the known_hosts fingerprint must be verified out of band, and both mounts must be readable by container UID 10001. The manager account must be able to run Docker Swarm commands without an interactive sudo prompt. Connectivity errors are logged by the control service; placeholder and missing-file errors are also shown in the dashboard. Verify with `docker compose logs --tail 50 rasul` and confirm `docker info` reports an active manager on the target host.

When upgrading from the old host bind mounts, import your existing rasul.json and root-password.txt into these state paths before relying on the new installation. Existing API/webhook environment values can be passed explicitly; source Compose also accepts the optional `.env.rasul`. Back up the state volume. `docker compose down` retains it; `docker compose down -v` deletes persisted credentials and deployment state. With both Compose filenames present, use `-f docker-compose.yml` for the published image or `-f compose.yaml` for source builds.

Manual dashboard deployments use POST /api/v1/applications/{app}/deploy with an allowed tag in the JSON body. This endpoint uses administrator session or API bearer authentication, deploys only the selected application, records its revision, and leaves traffic unchanged. Registry webhooks still deploy every configured application matching the pushed repository and tag.

In Services, Remove service stops an unused version after confirmation. DELETE /api/v1/services/{service} requires administrator authentication and verifies service ownership, repository, tag, and revision name. Services receiving traffic cannot be removed; first route traffic to another ready revision. Successful removal clears deployment history for that service and retains the application definition, overlay network, and other versions.

Worker management: Configuration → Worker configuration refreshes node health every 15 seconds and highlights workers whose status is not Ready, availability is not Active, or whose configured node is missing. Remove worker requires confirmation and rejects manager nodes, application assignments, and scheduled tasks. A reachable worker leaves over SSH after its Swarm node ID is verified; its temporary password is discarded. A Down worker can have its manager-side record removed without SSH. This does not delete the server or prove that containers on an unreachable server have stopped. No forced node removal or automatic workload migration is performed. The authenticated API is DELETE /api/v1/workers/{node-id}, with confirm=true in the JSON body and SSH host, username, port, password for reachable workers.

## Monitoring and security

See [worker monitoring and security](MONITORING.md) for dashboard setup, automatic agent installation, alert configuration, and passive Suricata deployment.
