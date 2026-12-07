# Rasul

Rasul is an operator dashboard for Mojaloop on Kubernetes. Use it to deploy a
Hub or set up a standalone DFSP server that connects to an existing Hub.

## Build Rasul

Build with Go 1.24.5 or newer. You can build the Linux binary on another
machine and copy it to Ubuntu. A server running the compiled binary can
start Rasul before Kubernetes and Helm are installed.

```bash
CGO_ENABLED=0 go build -trimpath -o ./bin/rasul .
sudo install -m 755 ./bin/rasul /usr/local/bin/rasul
```

## Start the dashboard

```bash
read -rsp 'Dashboard password (at least 16 characters): ' RASUL_PASSWORD
echo
export RASUL_PASSWORD

rasul
```

Open http://127.0.0.1:9080 and sign in as `operator` with the password you set.
If Rasul runs on a remote server, start an SSH tunnel from the computer running
the browser and keep it open.

```bash
ssh -N -L 9080:127.0.0.1:9080 USER@SERVER
```

On a fresh Ubuntu server, Rasul asks which dashboard to run and remembers your
selection for subsequent launches. You can select the role from the command
line with `rasul -role hub` or `rasul -role dfsp`.

- **Hub operator** opens the Hub dashboard. **Set up Mojaloop** installs K3s,
  Helm, the example backend and the Hub with the Testing Toolkit.
- **DFSP operator** opens a dashboard for one participant. **Deploy adapter**
  prepares local K3s, deploys the SDK Scheme Adapter and Redis, and provides
  the HTTPS callback address for the Hub operator.

Startup keeps the Hub dashboard for existing Hub deployments and explicit Hub
configuration. Both roles can invoke `sudo -n` to prepare Ubuntu. If your
account requires an interactive sudo password, start Rasul as root. To manage an
existing Hub cluster, pass `-kubeconfig /path/to/config -kube-context CONTEXT`.
DFSP setup uses the local managed K3s configuration.

See the [Ubuntu sandbox setup](MOJALOOP.md) for the pinned versions, initial
deployment, and DFSP testing workflow.

## Access Rasul through Nginx

Use an existing HTTPS virtual host for Rasul on the same server. Set
`-public-url` to its browser address and leave the Rasul listener on loopback.
Use a hostname covered by the virtual host's TLS certificate.

```bash
rasul -public-url https://rasul.example.com
```

In that virtual host's existing TLS-enabled `server` block, point the root
location at Rasul and preserve the browser's host and Nginx's connection scheme.

```nginx
location / {
    proxy_pass http://127.0.0.1:9080;
    proxy_set_header Host $http_host;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header Authorization $http_authorization;
    proxy_cache off;
}
```

On Ubuntu, run `nginx -t && systemctl reload nginx` as root and open the
configured HTTPS address in your workstation's browser. Sign in as
`operator` with the Rasul password.
