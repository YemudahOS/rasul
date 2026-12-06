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
