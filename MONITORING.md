# Worker monitoring and security

Rasul now includes host monitoring, container health, port inventories, security alerts, scan correlation, and optional passive Suricata sensors. Open **Monitoring** for resources and containers and **Security** for listeners, connections, events, alerts, and sensor installation.

## Activate on workers

1. Build and publish the updated Rasul image before installing agents: `docker build -t yemudah/rasul:latest .` followed by `docker push yemudah/rasul:latest`.
2. Restart the control application with `docker compose -f docker-compose.yml up -d --pull always`. Source builds can use `docker compose -f compose.yaml up -d --build`.
3. In Monitoring settings, confirm the reporting address is `https://system-cicd-workflow.it.com` and the agent image is your published image. Workers must reach this address over HTTPS; forward API requests through your tunnel without interactive access challenges. Dashboard authentication still applies to administrator endpoints; reports use individual worker credentials.
4. New worker onboarding attempts agent installation automatically. For existing workers, choose Install / retry in Monitoring and provide their SSH credentials. Credentials are used for installation and are not stored. An installation failure leaves application services running and appears in the dashboard.
5. Select a worker in Security, then Install / update / remove under Suricata. Supply its actual capture interface, HOME_NET CIDR, and SSH credentials. Review these values for your network before installing.

Monitoring runs as a Swarm service pinned to the selected worker. Agents report outbound every 15 seconds, with no inbound agent port. Tokens are generated per worker, hashed in the control state, and revoked on worker removal. Reinstall after changing the reporting URL or agent image. Probe settings arrive with subsequent reports.

## Phases and behavior

- **1–3:** CPU, RAM, swap, storage and inode counts, disk and network rates, sampled history, container state/health/restarts, optional HTTP probes, and bounded on-demand container logs. History retains 24 hours and charts show sampled values. Reports older than 60 seconds are stale.
- **4:** TCP/UDP listeners, available process owners, connection snapshots, Docker published bindings, and Swarm published ports. A listening socket does not establish internet exposure; firewall, routing mesh, and tunnel configuration also matter.
- **5:** Available host authentication, firewall and Docker daemon logs, resource/container/heartbeat alerts, acknowledgement and resolution, maintenance suppression, allowlists, and optional public HTTPS webhook notifications. Source coverage reports missing logs explicitly. Webhook delivery retries are bounded; failed alerts can be retried from the dashboard.
- **6:** Correlation of failed SSH logins and firewall events across five-minute windows, plus newly observed listeners against a worker baseline. Thresholds and signature exclusions are configurable. Suspicious activity indicates evidence to investigate, not proof of compromise.
- **7:** Optional passive Suricata capture, EVE alerts and flow events, rule updates and local alert rules. Installation stages the rules and runs Suricata configuration validation before replacing an existing owned sensor. Sensors have resource limits and log rotation. Removal stops the managed sensor; an unreachable worker requires later cleanup on that host.

Suricata does not block packets or modify firewall policy. Choose the correct interface to capture relevant traffic. Encrypted HTTPS and Cloudflare Tunnel contents are not decrypted; use Cloudflare and application logs for request-level investigations. Port/connection snapshots and bounded event collection do not constitute complete packet or request history.

## Operational considerations

Agents read host `/proc`, mounted host logs, and the Docker socket. They run with root access for collection. A read-only socket mount does not restrict Docker API capabilities: only deploy a trusted agent image and protect worker installation access. The installer pins pulled image digests. Suricata uses host networking and explicit capture capabilities rather than a privileged container.

Security events retain up to seven days and 5,000 events. Collection and logs are bounded to protect worker/control resources, so high-volume activity may be sampled or omitted. Keep a separate logging/SIEM system when comprehensive audit retention is required. Webhook addresses and persisted monitoring state should be protected and backed up with the Rasul state volume. Container logs are fetched on demand and expire from memory.

Unavailable logs, stopped sensors, and stale agents are shown as unavailable rather than treated as clean security results. Verify reporting and EVE events after installation. This implementation's automated checks cover parsers, authentication, correlation, retries, and staged installation; validate capture and resource limits on your own worker before relying on production coverage.
