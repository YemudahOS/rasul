const form = document.querySelector("#dfsp-config");
const deploy = document.querySelector("#dfsp-deploy");
const stop = document.querySelector("#dfsp-stop");
const error = document.querySelector("#dfsp-error");
const state = document.querySelector("#dfsp-state");
const logs = document.querySelector("#dfsp-log");
const clientTLS = document.querySelector("#dfsp-client-tls");
const splitGateway = document.querySelector("#dfsp-split-gateway");
const separateGateways = document.querySelector("#dfsp-separate-gateways");
const grafanaAddress = document.querySelector("#dfsp-grafana-address");
let status;
let busy = false;

async function request(path, options) {
  const response = await fetch(path, options);
  const data = await response.json();
  if (!response.ok) throw new Error(data.error || `Dashboard request failed (HTTP ${response.status}).`);
  return data;
}

function showError(message = "") {
  error.textContent = message;
  error.hidden = !message;
}

function controls() {
  deploy.disabled = busy || !status || Boolean(status.setupIssue);
  stop.disabled = busy || !["Ready locally", "Starting or unhealthy"].includes(status?.state);
  window.dispatchEvent(new CustomEvent("rasul:busy", { detail: busy }));
}

function showClientTLS() {
  clientTLS.hidden = !form.elements.mutualTLS.checked;
  for (const input of clientTLS.querySelectorAll("input")) input.disabled = clientTLS.hidden;
}

function showDeployOptions() {
  separateGateways.hidden = !splitGateway.checked;
  form.elements.gatewayURL.disabled = splitGateway.checked;
  form.elements.gatewayURL.closest("label").hidden = splitGateway.checked;
  for (const input of separateGateways.querySelectorAll("input")) input.disabled = !splitGateway.checked;
  grafanaAddress.hidden = !form.elements.monitoring.checked;
  form.elements.grafanaURL.disabled = grafanaAddress.hidden;
}

async function loadStatus(fill = false) {
  status = await request("/api/dfsp-operator");
  const settings = status.settings;
  if (fill && settings.dfsp) {
    for (const [name, value] of Object.entries(settings)) {
      const field = form.elements[name];
      if (!field) continue;
      if (field.type === "checkbox") field.checked = value;
      else field.value = Array.isArray(value) ? value.join(", ") : value;
    }
    splitGateway.checked = new Set([settings.als, settings.quotes, settings.transfers, settings.transactions]).size > 1;
    form.elements.gatewayURL.value = splitGateway.checked ? "" : settings.als || "";
    form.elements.grafanaURL.value = status.grafanaURL || "";
    showDeployOptions();
    showClientTLS();
  }
  form.elements.dfsp.readOnly = Boolean(settings.dfsp);
  state.textContent = status.state;
  document.querySelector("#dfsp-handoff").hidden = status.state !== "Ready locally";
  document.querySelector("#dfsp-key").hidden = !settings.dfsp;
  document.querySelector("#dfsp-callback").textContent = settings.callbackHost ? `https://${settings.callbackHost}` : "";
  deploy.textContent = settings.dfsp ? "Apply or start adapter" : "Deploy adapter";
  if (status.setupIssue) showError(status.setupIssue);
  controls();
  window.dispatchEvent(new Event("rasul:inventory"));
}

async function watchOperation() {
  let operation;
  do {
    operation = await request("/api/operation");
    if (operation.log) {
      document.querySelector("#dfsp-operation").hidden = false;
      logs.textContent = operation.log;
    }
    busy = operation.state === "running";
    controls();
    if (busy) await new Promise(resolve => setTimeout(resolve, 1500));
  } while (busy);
  if (operation.state === "failed") showError(operation.message);
}

async function submitOperation(path, payload) {
  if (busy) return;
  busy = true;
  showError();
  controls();
  try {
    await request(path, {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(payload)
    });
    if (path === "/api/dfsp-operator/deploy") {
      for (const file of form.querySelectorAll("input[type=file]")) file.value = "";
    }
    await watchOperation();
    await loadStatus();
  } catch (failure) {
    showError(failure.message);
  } finally {
    busy = false;
    controls();
  }
}

form.elements.mutualTLS.addEventListener("change", showClientTLS);
splitGateway.addEventListener("change", () => {
  if (splitGateway.checked) {
    for (const name of ["als", "quotes", "transfers", "transactions"]) {
      if (!form.elements[name].value) form.elements[name].value = form.elements.gatewayURL.value;
    }
  }
  showDeployOptions();
});
form.elements.monitoring.addEventListener("change", showDeployOptions);
form.addEventListener("submit", async event => {
  event.preventDefault();
  if (busy) return;
  const values = Object.fromEntries(new FormData(form));
  try {
    for (const [name, value] of Object.entries(values)) {
      if (value instanceof File) values[name] = await value.text();
      else if (typeof value === "string") values[name] = value.trim();
    }
  } catch {
    showError("Could not read the selected certificate files.");
    return;
  }
  values.callbackSources = values.callbackSources.split(",").map(value => value.trim()).filter(Boolean);
  values.mutualTLS = form.elements.mutualTLS.checked;
  values.monitoring = form.elements.monitoring.checked;
  await submitOperation("/api/dfsp-operator/deploy", values);
});
stop.addEventListener("click", () => submitOperation("/api/dfsp-operator/stop", {}));

showClientTLS();
showDeployOptions();
(async () => {
  await watchOperation();
  await loadStatus(true);
})().catch(failure => showError(failure.message));
