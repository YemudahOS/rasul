{
  const dfsp = document.querySelector("#monitoring-title").dataset.scope === "dfsp";
  const install = document.querySelector("#install-monitoring");
  const state = document.querySelector("#monitoring-state");
  const health = document.querySelector("#monitoring-health");
  const targets = document.querySelector("#monitoring-targets");
  const address = document.querySelector("#grafana-address");
  const url = document.querySelector("#grafana-url");
  const open = document.querySelector("#open-grafana");
  const login = document.querySelector("#grafana-login");
  const forward = document.querySelector("#grafana-forward");
  const forwardStatus = document.querySelector("#grafana-forward-status");
  const error = document.querySelector("#monitoring-error");
  const credentials = document.querySelector("#grafana-credentials");
  const username = document.querySelector("#grafana-user");
  const password = document.querySelector("#grafana-password");
  const passwordToggle = document.querySelector("#grafana-password-toggle");
  const copyStatus = document.querySelector("#grafana-copy-status");
  let status;
  let access;
  let updating = false;
  let accessPending = false;
  let operationBusy = false;

  function showError(message = "") {
    error.textContent = message;
    error.hidden = !message;
  }

  function render() {
    const deployment = status?.state;
    const ready = status?.grafanaHealthy;
    const configured = deployment === "deployed";
    const readyTargets = (status?.targets || []).filter(target => target.health === "up").length;
    const canRetry = configured && (!ready || !readyTargets);
    install.hidden = deployment !== "failed" && !canRetry;
    install.disabled = operationBusy || !status?.canInstall ||
      !(["missing", "failed"].includes(deployment) || canRetry);
    install.textContent = deployment === "failed" || canRetry ? "Retry monitoring" : "Install monitoring";
    state.textContent = configured ? (ready && status.prometheusHealthy ? "Installed" : "Deployed · check health") :
      deployment === "missing" ? "Not installed" : deployment === "conflict" ? "Unexpected Helm release" : deployment || "Unavailable";
    health.textContent = configured ?
      `Grafana ${ready ? "ready" : "unavailable"} · Prometheus ${status.prometheusHealthy ? "ready" : "unavailable"} · ${readyTargets}/${status.targets?.length || 0} ${dfsp ? "adapter" : "Hub"} targets up` :
      (dfsp ? "Enable monitoring in Adapter configuration." : "Enable monitoring in Deploy Hub.");
    targets.replaceChildren(...(status?.targets || []).map(target => {
      const item = document.createElement("li");
      item.textContent = `${target.service} · ${target.health}`;
      return item;
    }));
    targets.hidden = !targets.childElementCount;
    address.hidden = !configured;
    login.hidden = !ready;
    forward.hidden = !configured;
    forward.disabled = accessPending || (!ready && access?.state !== "running") ||
      ["starting", "stopping"].includes(access?.state);
    forward.textContent = access?.state === "running" ? "Stop browser access" : "Start browser access";
    forwardStatus.textContent = configured && access ? access.error ||
      (access.state === "running" ? "Browser forward running on port 8300." : `Browser forward ${access.state}.`) : "";
    const origin = status?.url || (["localhost", "127.0.0.1", "[::1]"].includes(location.hostname) ? "http://127.0.0.1:8300" : "");
    open.hidden = !ready || access?.state !== "running" || !origin;
    if (origin) open.href = origin + (dfsp ? "/d/rasul-dfsp-adapter/dfsp-scheme-adapter" : "/d/rasul-mojaloop-hub/mojaloop-hub");
  }

  async function refreshMonitoring() {
    if (updating) return;
    updating = true;
    try {
      const result = await request("/api/monitoring");
      if (url.value === (status?.url || "")) url.value = result.url;
      status = result;
    } catch (failure) {
      status = undefined;
      showError(failure.message);
    } finally {
      updating = false;
      render();
    }
  }

  install.addEventListener("click", () => submitOperation("/api/monitoring/install", {}));
  forward.addEventListener("click", async () => {
    accessPending = true;
    render();
    showError();
    try {
      access = await request("/api/forwards/grafana", {
        method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ action: access?.state === "running" ? "stop" : "start" })
      });
    } catch (failure) {
      showError(failure.message);
    } finally {
      accessPending = false;
      render();
    }
  });
  address.addEventListener("submit", async event => {
    event.preventDefault();
    showError();
    const button = address.querySelector("button");
    button.disabled = true;
    try {
      const result = await request("/api/monitoring/access", {
        method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ url: url.value })
      });
      status.url = result.url;
      url.value = result.url;
      render();
    } catch (failure) {
      showError(failure.message);
    } finally {
      button.disabled = false;
    }
  });
  login.addEventListener("click", async () => {
    showError();
    login.disabled = true;
    try {
      const data = await request("/api/monitoring/credentials", {
        method: "POST", headers: { "Content-Type": "application/json" }, body: "{}"
      });
      username.value = data.username;
      password.value = data.password;
      setPasswordVisible(false);
      copyStatus.textContent = "";
      credentials.showModal();
    } catch (failure) {
      showError(failure.message);
    } finally {
      login.disabled = false;
    }
  });

  function setPasswordVisible(visible) {
    password.type = visible ? "text" : "password";
    passwordToggle.textContent = visible ? "Hide" : "Show";
    passwordToggle.setAttribute("aria-label", visible ? "Hide Grafana password" : "Show Grafana password");
  }

  passwordToggle.addEventListener("click", () => setPasswordVisible(password.type === "password"));
  for (const button of credentials.querySelectorAll("[data-copy-credential]")) {
    button.addEventListener("click", async () => {
      const field = document.getElementById(button.dataset.copyCredential);
      const copied = field === username ? "Username" : "Password";
      try {
        await navigator.clipboard.writeText(field.value);
        if (credentials.open) copyStatus.textContent = `${copied} copied.`;
      } catch {
        if (!credentials.open) return;
        if (field === password) setPasswordVisible(true);
        field.focus();
        field.select();
        copyStatus.textContent = `${copied} selected. Use your device’s copy shortcut.`;
      }
    });
  }
  credentials.addEventListener("close", () => {
    username.value = "";
    password.value = "";
    setPasswordVisible(false);
    copyStatus.textContent = "";
  });
  window.addEventListener("rasul:busy", event => {
    operationBusy = event.detail;
    render();
  });
  window.addEventListener("rasul:inventory", refreshMonitoring);
  function showAccess(states) {
    const next = states.find(item => item.id === "grafana");
    if (!accessPending && (next?.state !== access?.state || next?.error !== access?.error)) {
      access = next;
      render();
    }
  }
  window.addEventListener("rasul:forwards", event => showAccess(event.detail));
  if (dfsp) {
    const checkAccess = async () => {
      try {
        if (!document.hidden) showAccess(await request("/api/forwards"));
      } catch {
        showAccess([]);
      } finally {
        setTimeout(checkAccess, 2000);
      }
    };
    checkAccess();
  }
  refreshMonitoring();
  setInterval(() => { if (!document.hidden) refreshMonitoring(); }, 15000);
}
