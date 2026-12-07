const form = document.querySelector("#adapter");
const operation = document.querySelector("#operation");
const operationLogs = document.querySelector("#operation-logs");
const logOutput = document.querySelector("#log-output");
const logLimit = document.querySelector("#log-limit");
const message = document.querySelector("#inventory-message");
const table = document.querySelector("#release-table");
const rows = document.querySelector("#release-rows");
const refresh = document.querySelector("#refresh");
const hubButtons = [...document.querySelectorAll("[data-component]")];
const dfspSelect = form.querySelector("#dfsp");
const dfspHelp = form.querySelector("#dfsp-help");
const adapterButton = form.querySelector("button");
const adapterTable = document.querySelector("#adapter-table");
const adapterRows = document.querySelector("#adapter-rows");
const adapterMessage = document.querySelector("#adapter-message");
const setupButton = document.querySelector("#setup");
const environmentButton = document.querySelector("#environment-setup");
const environmentDialog = document.querySelector("#environment-dialog");
const environmentForm = document.querySelector("#environment-form");
const environmentError = document.querySelector("#environment-error");
const financeButton = document.querySelector("#install-finance");
const financeLink = document.querySelector("#finance-link");
const financeStatus = document.querySelector("#finance-status");
const setupHelp = document.querySelector("#setup-help");
const installMCMButton = document.querySelector("#install-mcm");
const repairMCMButton = document.querySelector("#repair-mcm");
const mcmConfig = document.querySelector("#mcm-config");
const mcmValuesInput = document.querySelector("#mcm-values-input");
const configureToolkitButton = document.querySelector("#configure-toolkit");
const mcmDBButton = document.querySelector("#open-mcm-db");
const mcmDBDialog = document.querySelector("#mcm-db-dialog");
const mcmDBForm = document.querySelector("#mcm-db-form");
const mcmDBSource = document.querySelector("#mcm-db-source");
const mcmDBPassword = document.querySelector("#mcm-db-password");
const vaultInstallButton = document.querySelector("#open-vault-install");
const vaultSetupButton = document.querySelector("#setup-vault-k3s");
const vaultMCMSetupButton = document.querySelector("#open-vault-mcm-setup");
const vaultOperatorButton = document.querySelector("#open-vault-operator");
const vaultPrepareTLSButton = document.querySelector("#prepare-vault-tls");
const vaultConfigButton = document.querySelector("#open-vault-config");
const vaultInstallDialog = document.querySelector("#vault-install-dialog");
const vaultConfigDialog = document.querySelector("#vault-config-dialog");
const vaultForm = document.querySelector("#vault-config-form");
const vaultHealth = document.querySelector("#vault-health");
const vaultCheckButton = document.querySelector("#check-vault");
const backendNames = { simulator: "Simulator", real: "Real system", unknown: "Unclassified" };
let polling = false;
let submitting = false;
let running = true;
let participantsAvailable = false;
let setupAvailable = false;
let setupReason = "Checking whether server setup is available…";
let releaseCheckComplete = false;
let backendDeployed = false;
let switchDeployed = false;
let mcmInstallAvailable = false;
let mcmRepairAvailable = false;
let serverMCMValues = false;
let toolkitConfigurationAvailable = false;
let vaultInstalled = false;

async function request(path, options) {
  const headers = new Headers(options?.headers);
  headers.set("Accept", "application/json");
  const response = await fetch(path, { ...options, headers });
  const status = `HTTP ${response.status}`;
  if (response.headers.get("cf-mitigated") === "challenge") {
    const ray = response.headers.get("cf-ray");
    throw new Error(`Cloudflare challenged the dashboard request (${status}${ray ? `, Ray ID ${ray}` : ""}). Check Cloudflare Security Events.`);
  }
  const type = (response.headers.get("content-type") || "").split(";")[0].trim().toLowerCase();
  if (type !== "application/json" && !type.endsWith("+json")) {
    if (response.status === 401) throw new Error(`Rasul sign-in required (${status}). Reload the dashboard and sign in.`);
    const detail = response.redirected ? "redirected to a page" : type === "text/html" ? "returned an HTML page" : "returned a non-JSON response";
    throw new Error(`The dashboard request ${detail} (${status}). Check the response in the browser Network tab.`);
  }
  let data;
  try {
    data = await response.json();
  } catch {
    throw new Error(`The dashboard received an invalid JSON response (${status}).`);
  }
  if (!response.ok) {
    if (typeof data?.error === "string") throw new Error(data.error);
    if (typeof data?.title === "string" || typeof data?.detail === "string") {
      const heading = typeof data.title === "string" ? data.title : "Dashboard request failed";
      const detail = typeof data.detail === "string" ? ` ${data.detail}` : "";
      throw new Error(`${heading} (${status}).${detail}`);
    }
    throw new Error(`Dashboard request failed (${status}).`);
  }
  return data;
}

function busy(active) {
  running = active;
  updateHubButtons();
  installMCMButton.disabled = active || !mcmInstallAvailable;
  repairMCMButton.disabled = active || !mcmRepairAvailable;
  configureToolkitButton.disabled = active || !toolkitConfigurationAvailable;
  mcmDBButton.disabled = active;
  vaultInstallButton.disabled = active || vaultInstalled;
  vaultSetupButton.disabled = active || vaultInstalled;
  vaultPrepareTLSButton.disabled = active;
  vaultMCMSetupButton.disabled = active;
  vaultOperatorButton.disabled = active;
  vaultConfigButton.disabled = active;
  for (const button of adapterRows.querySelectorAll("button")) button.disabled = active;
  updateAdapterForm();
  window.dispatchEvent(new CustomEvent("rasul:busy", { detail: active }));
}

function updateHubButtons() {
  const complete = backendDeployed && switchDeployed;
  const disabled = running || !releaseCheckComplete;
  setupButton.disabled = disabled || complete || !setupAvailable;
  environmentButton.disabled = running;
  setupButton.textContent = complete ? "Mojaloop already set up" : "Set up Mojaloop";
  setupHelp.textContent = complete ? "The example backend and Hub switch are deployed." : setupReason;
  for (const button of hubButtons) {
    const backend = button.dataset.component === "example-backend";
    const deployed = backend ? backendDeployed : switchDeployed;
    button.disabled = disabled || deployed;
    button.textContent = backend ? (deployed ? "Backend deployed" : "Deploy backend") :
      (deployed ? "Switch deployed" : "Deploy switch");
  }
  financeButton.disabled = disabled || !switchDeployed;
}

function allowMCMInstall(available, hasServerValues) {
  mcmInstallAvailable = available;
  serverMCMValues = hasServerValues;
  installMCMButton.disabled = running || !available;
  installMCMButton.textContent = available && !hasServerValues ? "Configure Connection Manager" : "Install Connection Manager";
}

function allowMCMRepair(available) {
  mcmRepairAvailable = available;
  repairMCMButton.hidden = !available;
  repairMCMButton.disabled = running || !available;
}

function allowToolkitConfiguration(available) {
  toolkitConfigurationAvailable = available;
  configureToolkitButton.hidden = !available;
  configureToolkitButton.disabled = running || !available;
}

async function loadSetup() {
  try {
    const data = await request("/api/setup");
    setupAvailable = data.available;
    setupReason = setupAvailable ?
      "Install K3s and Helm, prepare Kubernetes access, and deploy the Hub with the Testing Toolkit." : data.reason;
  } catch (error) {
    setupReason = error.message;
  }
  updateHubButtons();
}

function updateAdapterForm() {
  dfspSelect.disabled = running || !participantsAvailable;
  const selected = dfspSelect.selectedOptions[0];
  const real = selected?.dataset.real === "true";
  adapterButton.disabled = dfspSelect.disabled || !dfspSelect.value || real;
  document.querySelector("#real-adapter-help").hidden = !real;
  document.querySelector("#simulator-adapter-controls").hidden = real;
  document.querySelector("#connect-real-adapter").hidden = !real;
  document.querySelector("#connect-real-adapter").disabled = !real || running || selected.dataset.active !== "true";
}

function showOperation(state, text) {
  operation.hidden = !text;
  operation.dataset.state = state;
  operation.textContent = text;
}

function showLogs(text, truncated) {
  operationLogs.hidden = !text;
  logLimit.hidden = !truncated;
  if (logOutput.textContent !== text) {
    const atBottom = logOutput.scrollHeight - logOutput.clientHeight - logOutput.scrollTop < 24;
    logOutput.textContent = text;
    if (atBottom) logOutput.scrollTop = logOutput.scrollHeight;
  }
}

async function loadReleases() {
  try {
    const data = await request("/api/deployments");
    backendDeployed = data.backendDeployed;
    switchDeployed = data.switchDeployed;
    financeLink.hidden = !data.financeDeployed;
    financeButton.hidden = data.financeDeployed;
    financeStatus.textContent = data.financeDeployed ? "" : (switchDeployed ? "Ready to deploy" : "Deploy the Hub switch first");
    vaultInstalled = data.releases.some(release => release.namespace === "vault" && release.name === "vault" && release.chart.startsWith("vault-") && release.status === "deployed");
    vaultInstallButton.disabled = running || vaultInstalled;
    vaultSetupButton.disabled = running || vaultInstalled;
    vaultInstallButton.textContent = vaultInstalled ? "Vault installed" : "Install Vault";
    document.querySelector("#target").textContent = data.context + " / " + data.namespace;
    document.querySelector("#hub-version").textContent = data.hubVersion;
    document.querySelector("#adapter-version").textContent = data.adapterVersion;
    rows.replaceChildren();
    for (const release of data.releases) {
      const row = rows.insertRow();
      for (const field of ["name", "namespace", "chart", "status"]) {
        const cell = row.insertCell();
        cell.textContent = release[field];
        if (field === "status") {
          cell.className = "release-state";
          cell.dataset.state = release.status;
        }
      }
    }
    table.hidden = data.releases.length === 0;
    message.hidden = data.releases.length !== 0;
    message.textContent = "No Mojaloop releases found on this cluster.";
  } catch (error) {
    document.querySelector("#target").textContent = "Kubernetes unavailable";
    financeLink.hidden = true;
    financeStatus.textContent = "Could not check Finance Portal deployment.";
    table.hidden = true;
    message.hidden = false;
    message.textContent = error.message;
  } finally {
    releaseCheckComplete = true;
    updateHubButtons();
  }
}

async function loadDFSPs() {
  const selected = dfspSelect.value;
  let data;
  try {
    data = await request("/api/dfsps");
  } catch (error) {
    data = { participantError: error.message, adapterError: error.message };
  }
  const participants = data.participants || [];
  const adapters = data.adapters || [];
  participantsAvailable = !data.participantError && participants.length > 0;
  const empty = data.participantError ? "DFSP IDs unavailable" :
    participants.length ? "Select a DFSP ID" : "No DFSP IDs found";
  dfspSelect.replaceChildren(new Option(empty, ""));
  const backendsByDFSP = new Map();
  for (const adapter of adapters) {
    if (!backendsByDFSP.has(adapter.dfsp)) backendsByDFSP.set(adapter.dfsp, new Set());
    backendsByDFSP.get(adapter.dfsp).add(backendNames[adapter.backend]);
  }
  for (const participant of participants) {
    const details = [...(backendsByDFSP.get(participant.id) || [])];
    if (!participant.active) details.push("Inactive");
    if (participant.connection) details.push("Callbacks registered");
    else if (participant.real) details.push("Connect real adapter");
    else if (!participant.deployable && !participant.real) details.push("Unsupported ID for deployment");
    const label = details.length ? participant.id + " — " + details.join(", ") : participant.id;
    const option = new Option(label, participant.id);
    option.disabled = !participant.deployable && !participant.real;
    option.dataset.real = Boolean(participant.real);
    option.dataset.active = Boolean(participant.active);
    dfspSelect.add(option);
  }
  if (participants.some(p => p.id === selected && (p.deployable || p.real))) dfspSelect.value = selected;
  dfspHelp.textContent = data.participantError || (participants.length ?
    "Choose a participant from the Hub ledger." : "Set up a simulator from Connection Manager to register it in the Hub ledger.");
  updateAdapterForm();

  adapterRows.replaceChildren();
  for (const adapter of adapters) {
    const row = adapterRows.insertRow();
    for (const value of [adapter.dfsp, backendNames[adapter.backend], adapter.namespace, adapter.name,
      adapter.desired === 0 ? "Scaled down" : adapter.ready + "/" + adapter.desired + " ready"]) {
      row.insertCell().textContent = value;
    }
    const actions = row.insertCell();
    if (!adapter.removable) {
      actions.textContent = "—";
      continue;
    }
    const remove = document.createElement("button");
    remove.type = "button";
    remove.className = "danger small";
    remove.textContent = "Remove";
    remove.setAttribute("aria-label", "Remove adapter for " + adapter.dfsp);
    remove.disabled = running;
    remove.addEventListener("click", () => {
      if (window.confirm("Remove the adapter, simulator, and Redis for " + adapter.dfsp +
        " in " + adapter.namespace +
        "? This deletes simulator runtime data and interrupts transfers through this adapter. " +
        "Existing Hub callbacks will still point at it until you redeploy or update them.")) {
        submitOperation("/api/dfsps/remove", { dfsp: adapter.dfsp });
      }
    });
    actions.append(remove);
  }
  adapterTable.hidden = adapters.length === 0;
  adapterMessage.hidden = adapters.length > 0 && !data.adapterError;
  adapterMessage.textContent = data.adapterError || "No DFSP adapter workloads found in this cluster.";
}

async function loadInventory() {
  refresh.disabled = true;
  try {
    await Promise.all([loadReleases(), loadDFSPs()]);
  } finally {
    refresh.disabled = false;
    window.dispatchEvent(new Event("rasul:inventory"));
  }
}

async function watchOperation(refreshWhenDone = true) {
  if (polling) return;
  polling = true;
  let watchingDeployment = false;
  try {
    while (true) {
      const job = await request("/api/operation");
      showOperation(job.state, job.message);
      showLogs(job.log || "", job.logTruncated);
      if (job.state !== "running") {
        if (watchingDeployment || (refreshWhenDone && job.state)) await loadInventory();
        busy(false);
        break;
      }
      busy(true);
      watchingDeployment = true;
      await new Promise(resolve => setTimeout(resolve, 2000));
    }
  } catch (error) {
    busy(false);
    showOperation("failed", error.message);
  } finally {
    polling = false;
  }
}

async function submitOperation(path, body, { onAccepted, onError } = {}) {
  if (polling || submitting) return;
  submitting = true;
  busy(true);
  try {
    const job = await request(path, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body)
    });
    onAccepted?.();
    showOperation(job.state, job.message);
    showLogs(job.log || "", job.logTruncated);
    await watchOperation();
  } catch (error) {
    busy(false);
    if (onError) onError(error.message);
    else showOperation("failed", error.message);
  } finally {
    submitting = false;
  }
}

for (const button of hubButtons) {
  button.addEventListener("click", () => submitOperation("/api/deployments", { component: button.dataset.component }));
}
financeButton.addEventListener("click", () => submitOperation("/api/finance/install", {}));
mcmDBButton.addEventListener("click", () => mcmDBDialog.showModal());
document.querySelector("#cancel-mcm-db").addEventListener("click", () => mcmDBDialog.close());
mcmDBDialog.addEventListener("close", () => { mcmDBPassword.value = ""; });
mcmDBSource.addEventListener("change", () => {
  const useHub = mcmDBSource.value === "hub";
  document.querySelector("#mcm-db-hub-help").hidden = !useHub;
  document.querySelector("#mcm-db-password-fields").hidden = useHub;
  mcmDBPassword.disabled = useHub;
  mcmDBPassword.required = !useHub;
  if (useHub) mcmDBPassword.value = "";
});
mcmDBForm.addEventListener("submit", event => {
  event.preventDefault();
  const useHub = mcmDBSource.value === "hub";
  const password = useHub ? "" : mcmDBPassword.value;
  mcmDBDialog.close();
  submitOperation("/api/mcm/database", { useHub, password });
});
vaultInstallButton.addEventListener("click", () => vaultInstallDialog.showModal());
vaultSetupButton.addEventListener("click", () => {
  if (window.confirm("Install private Vault on this K3s cluster with one replica, a 10 GiB local-path volume, and internal TLS?")) {
    submitOperation("/api/vault/setup-k3s", {});
  }
});
const vaultOperatorDialog = document.querySelector("#vault-operator-dialog");
const vaultInitForm = document.querySelector("#vault-init-form");
const vaultUnsealForm = document.querySelector("#vault-unseal-form");
const vaultRecovery = document.querySelector("#vault-recovery");
vaultOperatorButton.addEventListener("click", async () => {
  if (vaultOperatorDialog.open) return;
  vaultRecovery.hidden = true;
  vaultOperatorDialog.showModal();
  try {
    vaultRecovery.hidden = !(await fetch("/api/vault/recovery", { method: "HEAD" })).ok;
  } catch {
    vaultRecovery.hidden = true;
  }
});
vaultOperatorDialog.addEventListener("close", () => {
  vaultInitForm.reset();
  vaultUnsealForm.reset();
});
vaultInitForm.addEventListener("submit", event => {
  event.preventDefault();
  if (!window.confirm("Initialize this Vault with a two-of-three unseal threshold and PGP-encrypted recovery material?")) return;
  const values = new FormData(vaultInitForm);
  const settings = { shares: values.getAll("shares"), root: values.get("root") };
  vaultOperatorDialog.close();
  submitOperation("/api/vault/initialize", settings);
});
vaultUnsealForm.addEventListener("submit", event => {
  event.preventDefault();
  const key = new FormData(vaultUnsealForm).get("key").trim();
  vaultOperatorDialog.close();
  submitOperation("/api/vault/unseal", { key });
});
const vaultMCMSetupDialog = document.querySelector("#vault-mcm-setup-dialog");
const vaultMCMSetupForm = document.querySelector("#vault-mcm-setup-form");
vaultMCMSetupButton.addEventListener("click", () => vaultMCMSetupDialog.showModal());
vaultMCMSetupDialog.addEventListener("close", () => vaultMCMSetupForm.reset());
vaultMCMSetupForm.addEventListener("submit", event => {
  event.preventDefault();
  const settings = Object.fromEntries(new FormData(vaultMCMSetupForm));
  vaultMCMSetupDialog.close();
  submitOperation("/api/vault/setup-mcm", settings);
});
vaultPrepareTLSButton.addEventListener("click", () => {
  if (window.confirm("Prepare the internal Vault HTTPS certificate for this K3s cluster? Existing Secrets are reused if they match.")) {
    submitOperation("/api/vault/prepare-k3s-tls", {});
  }
});
vaultConfigButton.addEventListener("click", async () => {
  try {
    const config = await request("/api/vault/config");
    if (running || vaultConfigDialog.open) return;
    for (const [key, value] of Object.entries(config)) vaultForm.elements.namedItem(key).value = value;
    vaultHealth.textContent = "";
    vaultConfigDialog.showModal();
  } catch (error) {
    document.querySelector("#vault-summary").textContent = error.message;
  }
});
for (const button of document.querySelectorAll("[data-close-vault]")) {
  button.addEventListener("click", () => button.closest("dialog").close());
}
const vaultValues = document.querySelector("#vault-values");
const loadVaultExample = document.querySelector("#load-vault-k3s");
const vaultInstallStatus = document.querySelector("#vault-install-status");
vaultInstallDialog.addEventListener("close", () => {
  vaultInstallDialog.querySelector("form").reset();
  vaultInstallStatus.textContent = "";
});
loadVaultExample.addEventListener("click", async () => {
  if (vaultValues.value.trim() && !window.confirm("Replace the current Helm values with the K3s example?")) return;
  const previousValues = vaultValues.value;
  loadVaultExample.disabled = true;
  try {
    const response = await fetch("/vault-k3s.yaml");
    if (!response.ok) throw new Error("Could not load the K3s example.");
    const example = await response.text();
    if (vaultInstallDialog.open && vaultValues.value === previousValues) {
      vaultValues.value = example;
      vaultInstallStatus.textContent = "Review the values and confirm the Vault TLS Secret is available before installing.";
      vaultValues.focus();
    }
  } catch (error) {
    if (vaultInstallDialog.open) vaultInstallStatus.textContent = error.message;
  } finally {
    loadVaultExample.disabled = false;
  }
});
document.querySelector("#vault-install-form").addEventListener("submit", event => {
  event.preventDefault();
  const values = new FormData(event.currentTarget).get("values");
  vaultInstallDialog.close();
  submitOperation("/api/vault/install", { values });
});
vaultCheckButton.addEventListener("click", async () => {
  const address = vaultForm.elements.namedItem("address");
  if (!address.reportValidity()) return;
  vaultCheckButton.disabled = true;
  vaultHealth.textContent = "Checking Vault…";
  try {
    const { state, detail } = await request("/api/vault/health", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ address: address.value, caSecret: vaultForm.elements.namedItem("caSecret").value })
    });
    vaultHealth.textContent = detail ? `${state} · ${detail}` : state;
  } catch (error) {
    vaultHealth.textContent = error.message;
  } finally {
    vaultCheckButton.disabled = false;
  }
});
vaultForm.addEventListener("submit", event => {
  event.preventDefault();
  const config = Object.fromEntries(new FormData(vaultForm));
  vaultConfigDialog.close();
  submitOperation("/api/vault/connect", config);
});
setupButton.addEventListener("click", () => {
  if (window.confirm("Set up Mojaloop on the Ubuntu server running Rasul? This may install and start K3s, install Helm, and deploy the example backend, Hub and Testing Toolkit.")) {
    submitOperation("/api/setup", {});
  }
});
environmentButton.addEventListener("click", async () => {
  if (environmentDialog.open) return;
  environmentError.hidden = true;
  environmentForm.reset();
  try {
    const settings = await request("/api/environment-setup");
    environmentForm.elements.toolkitURL.value = settings.toolkitURL || "";
    environmentForm.elements.mcmURL.value = settings.mcmURL || "";
    environmentForm.elements.keepForward.checked = settings.keepForward;
    environmentForm.elements.installHub.disabled = !settings.canInstallHub;
  } catch (error) {
    showOperation("failed", error.message);
    return;
  }
  if (!environmentDialog.open) environmentDialog.showModal();
});
document.querySelector("#cancel-environment").addEventListener("click", () => environmentDialog.close());
environmentDialog.addEventListener("close", () => {
  environmentForm.elements.mcmValues.value = "";
  environmentForm.elements.mcmValues.disabled = false;
});
environmentForm.elements.sandboxMCM.addEventListener("change", event => {
  const sandbox = event.target.checked;
  environmentForm.elements.mcmValues.disabled = sandbox;
  if (sandbox) {
    environmentForm.elements.installMCM.checked = true;
    environmentForm.elements.mcmRoute.checked = true;
  }
});
environmentForm.addEventListener("submit", event => {
  event.preventDefault();
  const fields = new FormData(environmentForm);
  if (fields.has("mcmRoute") && (!fields.get("mcmURL") || !fields.has("operatorGuard"))) {
    environmentError.textContent = "Enter the MCM HTTPS address and confirm operator authentication before configuring its routes.";
    environmentError.hidden = false;
    return;
  }
  environmentDialog.close();
  submitOperation("/api/environment-setup", {
    toolkitURL: fields.get("toolkitURL"),
    mcmURL: fields.get("mcmURL"),
    installHub: fields.has("installHub"),
    installMCM: fields.has("installMCM"),
    sandboxMCM: fields.has("sandboxMCM"),
    mcmValues: fields.get("mcmValues") || "",
    mcmRoute: fields.has("mcmRoute"),
    operatorGuard: fields.has("operatorGuard"),
    keepForward: fields.has("keepForward")
  });
});
installMCMButton.addEventListener("click", () => {
  if (!serverMCMValues) {
    mcmConfig.showModal();
    return;
  }
  if (window.confirm("Install Connection Manager in mcm-test using the Helm values configured on this server?")) {
    submitOperation("/api/mcm/install", {});
  }
});
repairMCMButton.addEventListener("click", () => {
  if (window.confirm("Confirm that no Helm install, upgrade, or rollback is still running for Connection Manager. Rasul will retry the release with its saved values and may restart the MCM workloads.")) {
    submitOperation("/api/mcm/repair", { confirmed: true });
  }
});
document.querySelector("#cancel-mcm-config").addEventListener("click", () => mcmConfig.close());
mcmConfig.addEventListener("close", () => { mcmValuesInput.value = ""; });
document.querySelector("#mcm-config-form").addEventListener("submit", event => {
  event.preventDefault();
  const values = mcmValuesInput.value.trim();
  if (!values) return;
  mcmConfig.close();
  submitOperation("/api/mcm/install", { values });
});
configureToolkitButton.addEventListener("click", () => {
  if (window.confirm("Apply the configured HTTPS API address and roll the Testing Toolkit frontend if needed?")) {
    submitOperation("/api/toolkit/configure", {});
  }
});
form.addEventListener("submit", event => {
  event.preventDefault();
  if (adapterButton.disabled) return;
  const data = new FormData(form);
  submitOperation("/api/deployments", { component: "simulator", dfsp: data.get("dfsp"), callbacks: data.has("callbacks") });
});
dfspSelect.addEventListener("change", updateAdapterForm);

const realAdapterDialog = document.querySelector("#real-adapter-dialog");
const realAdapterForm = document.querySelector("#real-adapter-form");
const realAdapterError = document.querySelector("#real-adapter-error");
const realAdapterSubmit = document.querySelector("#real-adapter-submit");
const realAdapterNamespace = realAdapterForm.elements.backendNamespace;
const realAdapterNamespaceHelp = document.querySelector("#real-adapter-namespace-help");
const realAdapterNamespaceHint = realAdapterNamespaceHelp.textContent;
let realAdapterNamespaceLookup;
async function loadRealAdapterNamespaces() {
  realAdapterNamespaceLookup?.abort();
  const lookup = new AbortController();
  realAdapterNamespaceLookup = lookup;
  const selected = realAdapterNamespace.value;
  realAdapterNamespace.length = 1;
  realAdapterNamespaceHelp.textContent = "Loading Kubernetes namespaces…";
  try {
    const names = await request("/api/dfsps/adapter-namespaces", { signal: lookup.signal });
    if (lookup.signal.aborted) return;
    for (const name of names) realAdapterNamespace.add(new Option(name, name));
    if (names.includes(selected)) realAdapterNamespace.value = selected;
    realAdapterNamespaceHelp.textContent = realAdapterNamespaceHint;
  } catch (error) {
    if (lookup.signal.aborted) return;
    realAdapterNamespaceHelp.textContent = "Could not load Kubernetes namespaces. You can leave this blank for an external backend.";
  }
}
function showRealAdapterError(message = "") {
  realAdapterError.textContent = message;
  realAdapterError.hidden = !message;
}
function updateRealAdapterForm() {
  const deploy = realAdapterForm.elements.mode.value === "deploy";
  document.querySelector("#existing-adapter-fields").hidden = deploy;
  document.querySelector("#deploy-adapter-fields").hidden = !deploy;
  realAdapterForm.elements.callbackURL.disabled = deploy;
  realAdapterForm.elements.callbackURL.required = !deploy;
  realAdapterForm.elements.backendURL.disabled = !deploy;
  realAdapterForm.elements.backendURL.required = deploy;
  realAdapterForm.elements.backendNamespace.disabled = !deploy;
  realAdapterSubmit.textContent = deploy ? "Deploy and connect" : "Verify and connect";
}
document.querySelector("#connect-real-adapter").addEventListener("click", () => {
  document.querySelector("#real-adapter-title").textContent = `Connect ${dfspSelect.value}'s adapter`;
  realAdapterForm.reset();
  showRealAdapterError();
  updateRealAdapterForm();
  realAdapterDialog.showModal();
});
document.querySelector("#cancel-real-adapter").addEventListener("click", () => realAdapterDialog.close());
realAdapterForm.elements.mode.addEventListener("change", () => {
  showRealAdapterError();
  updateRealAdapterForm();
  if (realAdapterForm.elements.mode.value === "deploy") loadRealAdapterNamespaces();
});
realAdapterForm.addEventListener("submit", async event => {
  event.preventDefault();
  const { confirmed, ...fields } = Object.fromEntries(new FormData(realAdapterForm));
  showRealAdapterError();
  realAdapterSubmit.disabled = true;
  try {
    await submitOperation("/api/dfsps/real-adapter", { ...fields, dfsp: dfspSelect.value, confirmed: Boolean(confirmed) }, {
      onAccepted: () => realAdapterDialog.close(),
      onError: showRealAdapterError
    });
  } finally {
    realAdapterSubmit.disabled = false;
  }
});
refresh.addEventListener("click", async () => {
  if (submitting) return;
  await Promise.all([loadInventory(), watchOperation(false)]);
});
busy(true);
loadSetup();
loadInventory();
watchOperation(false);
