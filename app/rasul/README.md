# Rasul dashboard

React, TypeScript and Tailwind CSS frontend in `app/rasul`. Uses the existing Vite project, with Lucide icons and a responsive workspace layout.

## Run with the Go server

From this folder:

```bash
npm install
npm run build
```

From the repository root, keep `RASUL_API_TOKEN` and `RASUL_WEBHOOK_TOKEN` configured and run:

```bash
go run .
```

Open http://localhost:8080. The Go control process serves `app/rasul/dist` and the dashboard API on the same origin.

Username: **root**. A random 64-character password is stored in the repository-root `root-password.txt` (excluded from Git). Read it locally with `cat root-password.txt`. Alternatively set `RASUL_ROOT_PASSWORD` to your own 32+ character secret. If neither is present, Rasul creates the password file on control startup. Sessions expire after eight hours, are revoked on logout, and reset when the server restarts. The login limiter permits ten attempts per minute globally, suitable for this single-root console.

## Frontend development

Run Go on port 8080, then run `npm run dev` here. Vite proxies `/api` to the Go server. Open the Vite URL printed in the terminal. No backend credentials are placed in browser storage or bundled JavaScript.

The API proxy is also enabled for `npm run preview`. Override its destination with `RASUL_BACKEND_URL` in `app/rasul/.env.local`, then restart Vite. For example, use `RASUL_BACKEND_URL=http://localhost:8787` if Go runs with `go run . -listen :8787`.

On this Windows machine, Apache occupies IPv4 port 8080 while Go can listen on IPv6 port 8080. The local `.env.local` therefore targets `http://[::1]:8080`. An HTML 404 after Sign in means the proxy reached the wrong web server; a direct `GET /healthz` on the Go listener should return 200. Use a dedicated port for Go if you want to avoid the IPv4/IPv6 distinction.

The overview, service inventory, configuration, and route table use live backend data. Logs fetch the latest 200 lines on demand. Traffic weights must total 100%, and the server checks positive-weight service readiness before saving. The deploy dialog explains the image-push webhook workflow; it does not trigger an arbitrary deployment. Configuration is read-only; change `rasul.json` and restart the control process.

An unreachable manager shows an explicit error, rather than fabricated service status. Log filtering works on the fetched snapshot. Application/service data refreshes on page load or with Refresh. Routes are desired control state, not confirmed traffic metrics.

## Production

Serve through HTTPS. Set `RASUL_SECURE_COOKIES=true` when TLS terminates at a trusted reverse proxy. Preserve the browser's Host and Origin headers; cookie-authenticated writes require matching origins. Do not expose service logs publicly. Configure image logging to exclude secrets. Mount root-password.txt as a read-only secret or provide RASUL_ROOT_PASSWORD, and retain the existing persistent route volume and SSH secret mounts. The Docker image includes the built frontend; run from `/data` with a writable persistent directory and a mounted rasul.json.

## Checks

```bash
npm run build
npm run lint
```

Go authentication tests verify cookie flags, login limits, rejected cross-origin writes, and logout revocation.

## Release channels

Configured stable/latest/testing channels use the 80/15/5 preset. Traffic cards show the intended worker and let you choose a recorded digest revision for each channel, including old revisions for rollback. The stable-first policy is enforced in both the dashboard and control API. New image pushes retain old services and do not move traffic. Deploy active channels before applying the preset; standby channels may have zero weight. Restart the Go control process after configuration/code changes.

