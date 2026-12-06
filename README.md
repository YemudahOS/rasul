# Rasul

Rasul is a local operator dashboard for a Mojaloop sandbox on Kubernetes. Use it
to install the Hub and its example backend, launch a DFSP SDK Scheme Adapter
with a simulator and Redis, and connect the adapter's callbacks to the Hub.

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

On a fresh Ubuntu server, use **Set up Mojaloop** to install K3s and Helm,
prepare cluster access, and deploy the example backend and Hub with the
Testing Toolkit. The setup can invoke `sudo -n` for system changes. Use a root
shell to start Rasul if your administrator account requires an interactive
sudo password. To manage an existing cluster with a different kubeconfig,
pass `-kubeconfig /path/to/config -kube-context CONTEXT`.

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
