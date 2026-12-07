# Automated Mojaloop Deployment Toolkit (AMDTK)



```bash
cat /root/.config/rasul/mcm-operator-password
```

AMDTK is an operator dashboard for Mojaloop on Kubernetes. Use it to deploy a
Hub or set up a standalone DFSP server that connects to an existing Hub.

## Build AMDTK

Build with Go 1.24.5 or newer. You can build the Linux binary on another
machine and copy it to Ubuntu. A server running the compiled binary can
start AMDTK before Kubernetes and Helm are installed.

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
If AMDTK runs on a remote server, start an SSH tunnel from the computer running
the browser and keep it open.

```bash
ssh -N -L 9080:127.0.0.1:9080 USER@SERVER
```

On a fresh Ubuntu server, AMDTK asks which dashboard to run and remembers your
selection for subsequent launches. You can select the role from the command
line with `rasul -role hub` or `rasul -role dfsp`.

- **Hub operator** opens the Hub dashboard. **Deploy Hub** sets up a sandbox or completes an existing Hub. It also configures the selected Connection Manager, monitoring, and browser access in the same workflow.
- **DFSP operator** opens a dashboard for one participant. **Deploy adapter**
  prepares local K3s, deploys the SDK Scheme Adapter and Redis, and provides
  the HTTPS callback address for the Hub operator.

Startup keeps the Hub dashboard for existing Hub deployments and explicit Hub
configuration. Both roles can invoke `sudo -n` to prepare Ubuntu. If your
account requires an interactive sudo password, start AMDTK as root. To manage an
existing Hub cluster, pass `-kubeconfig /path/to/config -kube-context CONTEXT`.
DFSP setup uses the local managed K3s configuration.

See the [Ubuntu sandbox setup](MOJALOOP.md) for the pinned versions, initial
deployment, and DFSP testing workflow.

## Access AMDTK through Nginx

Use an existing HTTPS virtual host for AMDTK on the same server. Set
`-public-url` to its browser address and leave the AMDTK listener on loopback.
Use a hostname covered by the virtual host's TLS certificate.

```bash
rasul -public-url https://rasul.example.com
```

In that virtual host's existing TLS-enabled `server` block, point the root
location at AMDTK and preserve the browser's host and Nginx's connection scheme.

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
configured HTTPS address in your workstation's browser. With password mode,
sign in as `operator` with the AMDTK password.

## Sign in with Keycloak

AMDTK can use an existing Keycloak realm for either dashboard role. Use a
dedicated HTTPS address for each AMDTK instance and a separate Keycloak client
for each instance's credentials and redirect URLs.

1. In Keycloak, create an **OpenID Connect** client, for example `rasul`. Turn on
   **Client authentication** and **Standard flow**. Use **Client ID and Secret**
   with the default **RS256** ID token signing algorithm. Turn off **Direct
   access grants** and set **Proof Key for Code Exchange Code Challenge Method**
   to **S256**.
2. Set **Valid redirect URIs** to `https://rasul.example.com/auth/callback` and
   **Valid post logout redirect URIs** to `https://rasul.example.com/auth/signed-out`.
   Replace the example origin with the exact HTTPS address you pass to AMDTK.
3. Create a realm role named `rasul-operator` and assign it to the users who
   manage this instance. Under the client's **Client scopes**, open its dedicated
   scope and add a **User Realm Role** mapper. Use `rasul_roles` for **Token
   Claim Name**, choose **String** for **Claim JSON Type**, and enable
   **Multivalued** and **Add to ID token**. If you restrict the client's role
   scope, include the AMDTK operator role there as well.

Start AMDTK with the realm URL, the client ID, and its client secret. These
settings can also be supplied through the service's protected environment file.

```bash
export RASUL_KEYCLOAK_ISSUER='https://login.example.com/realms/mojaloop'
export RASUL_KEYCLOAK_CLIENT_ID='rasul'
read -rsp 'Keycloak client secret: ' RASUL_KEYCLOAK_CLIENT_SECRET
echo
export RASUL_KEYCLOAK_CLIENT_SECRET

rasul -public-url https://rasul.example.com
```

Open AMDTK and choose **Continue with Keycloak**. When Keycloak is enabled,
use the HTTPS dashboard address. AMDTK accepts operator sessions for up to 30
minutes and clears them on restart. **Sign out** revokes the local session and
opens Keycloak's sign-out flow. This configuration covers AMDTK's dashboard.
The separate Testing Toolkit and Connection Manager browser routes have their
own access settings.

If the Hub and a DFSP share a realm but have separate operators, give the
instances distinct realm roles and set `RASUL_KEYCLOAK_ROLE` on each instance.
To return to password mode, remove the `RASUL_KEYCLOAK_*` settings and start
AMDTK with `RASUL_PASSWORD`.
