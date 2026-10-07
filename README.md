# Rasul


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

`make run-prod` and `make run-backend` automatically generate missing API and webhook tokens using cryptographic randomness (64 hexadecimal characters each). Tokens persist in `state/tokens.json`, excluded from Git and image builds, and are never printed in logs. Existing environment tokens take precedence. Keep the token file private and backed up; deleting it changes generated credentials and requires updating webhook senders and proxy credentials. Proxy mode requires the control API token explicitly and does not generate its own token.

The Makefile copies `rasul.production.example.json` to `rasul.json` if missing. Edit the copied manager, worker, and hostname placeholders before deploying. When using Compose, run `make init-config` on the host before `docker compose up -d --build --wait`, because bind-mounted configuration must exist before the container starts. For the registry-image deployment file, explicitly run `docker compose -f docker-compose.yml up -d --build` to rebuild the changed startup code; plain Compose selects `compose.yaml` when both files exist. Both files require the existing `root-password.txt` on the host. `.env.rasul` is optional in `compose.yaml`; generated container tokens persist in the `rasul-state` volume at `/data/state/tokens.json`. Existing `.env.rasul` tokens remain supported. Root login credentials are separate and continue to use the existing password file or environment variable.

Copy `rasul.example.json` to `rasul.json`, configure repositories, exact allowed tags, domains, application ports and replica counts. Ordinary release tags are immutable identifiers: pushing a replacement under an existing release tag does not redeploy it. The special channels `stable`, `latest`, and `testing` resolve to registry digests on each push; changed digests create new services and retain old ones. Authenticate the manager's Docker CLI to private registries beforehand. Channel resolution uses `docker pull` on the manager, which requires enough disk space and image support for the manager's architecture.

Set two independent random secrets (at least 32 characters): `RASUL_API_TOKEN` and `RASUL_WEBHOOK_TOKEN`. Supply an SSH identity and a known_hosts file verified out of band. SSH uses batch mode and strict host-key checking. The deployment account's Docker access is privileged; isolate it and restrict incoming SSH to the control host.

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

## Orange, MTN and SMSC production channels

`rasul.production.example.json` contains the three applications:

| Application | Image repository | Intended worker | Placeholder domain |
| --- | --- | --- | --- |
| funds-orange | yemudah/funds-collection-service | Orange | orange.example.com |
| funds-mtn | yemudah/funds-collection-service | MTN | mtn.example.com |
| vas-smsc | yemudah/vas-smsc-service | SMSC | smsc.example.com |

Each application allows exactly `stable`, `latest`, and `testing`. Its `default_weights` preset is 80/15/5, with `traffic_policy: stable-first`. The server rejects active weights unless stable > latest > testing; zero-weight standby channels are allowed, including stable 100 / latest 0 / testing 0. The preset is a draft for Apply traffic, not automatic traffic activation.

Port 8080 is an assumed HTTP application port. Domains are placeholders. Default worker hostnames are `orange-worker`, `mtn-worker`, and `smsc-worker`. They must match the exact names shown by `docker node ls`; otherwise deployment is rejected. Confirm application ports before production deployment. A configured node must be a ready, active worker. Hard constraints prevent fallback onto another server if the intended worker becomes unavailable. A single pinned worker is not highly available.

Deploy all three channel tags for each repository through the authenticated webhook (three funds pushes produce one service for Orange and one for MTN per channel; three SMSC pushes produce its three services). Workers pull the pinned images when Swarm schedules their tasks. The current local configuration has these three application definitions, with default worker names; manager SSH settings still need your real server details.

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

Mount your configuration at `/data/rasul.json` and supply the existing API, webhook, and root-password environment variables or secret mounts. For persistent route state, mount a writable volume at `/data/state` and set `RASUL_ARGS=-state /data/state/routes.json`. Avoid mounting a volume over all of `/data`, which would hide the built binary, dashboard, and Makefile. Keep the SSH identity and known_hosts mounts read-only.

## Starting the configured container

Use Docker Compose from the repository root:

```sh
docker compose up -d --build --wait
```

Open **http://localhost:9080**. Compose mounts `rasul.json` at `/data/rasul.json`, mounts the existing `root-password.txt` read-only, loads `.env.rasul`, and stores routes/release history in the `rasul-state` named volume. The Go server listens on 8080 inside the container; the default host port is 9080 to coexist with a local Go process. Set `RASUL_HTTP_PORT` before starting Compose to choose another host port.

`.env.rasul` contains the API and webhook tokens. It was initialized locally using existing environment tokens when available, otherwise using cryptographic random values. It is excluded from Git and the Docker build context. The root username/password stay the same as your local root-password.txt. Existing tokens and passwords are not replaced by Compose startup.

On another machine, prepare rasul.json, root-password.txt and .env.rasul before starting. To generate missing credential files in Git Bash/Linux without replacing existing files:

```sh
if [ ! -f .env.rasul ]; then
  printf 'RASUL_API_TOKEN=%s\nRASUL_WEBHOOK_TOKEN=%s\n' "$(openssl rand -hex 32)" "$(openssl rand -hex 32)" > .env.rasul
fi
if [ ! -f root-password.txt ]; then
  openssl rand -base64 48 > root-password.txt
fi
```

```sh
docker compose logs -f rasul
docker compose stop
```

For actual Swarm deployments, replace the manager placeholders and add read-only SSH identity/known_hosts mounts matching the configured paths. When serving through an HTTPS reverse proxy, set RASUL_SECURE_COOKIES=true and preserve Host/Origin. Keep the state volume mounted at /data/state rather than all of /data so built assets stay visible.
