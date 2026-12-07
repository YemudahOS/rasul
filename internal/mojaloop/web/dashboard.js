const form = document.querySelector("#adapter");
const operation = document.querySelector("#operation");
const operationLogs = document.querySelector("#operation-logs");
const logOutput = document.querySelector("#log-output");
const logLimit = document.querySelector("#log-limit");
const message = document.querySelector("#inventory-message");
const table = document.querySelector("#release-table");
const rows = document.querySelector("#release-rows");
const refresh = document.querySelector("#refresh");
const dfspSelect = form.querySelector("#dfsp");
const dfspHelp = form.querySelector("#dfsp-help");
const adapterButton = form.querySelector("button");
const realAdapterButton = document.querySelector("#connect-real-adapter");
const adapterTable = document.querySelector("#adapter-table");
const adapterRows = document.querySelector("#adapter-rows");
const adapterMessage = document.querySelector("#adapter-message");
const environmentButton = document.querySelector("#environment-setup");
const configureHubButton = document.querySelector("#configure-hub");
const environmentDialog = document.querySelector("#environment-dialog");
const environmentForm = document.querySelector("#environment-form");
const environmentError = document.querySelector("#environment-error");
const financeLink = document.querySelector("#finance-link");
const financeStatus = document.querySelector("#finance-status");
const setupHelp = document.querySelector("#setup-help");
const repairMCMButton = document.querySelector("#repair-mcm");
const mcmDBButton = document.querySelector("#open-mcm-db");
const mcmDBDialog = document.querySelector("#mcm-db-dialog");
const mcmDBForm = document.querySelector("#mcm-db-form");
const mcmDBSource = document.querySelector("#mcm-db-source");
const mcmDBPassword = document.querySelector("#mcm-db-password");
const vaultInstallButton = document.querySelector("#open-vault-install");
const vaultOperatorButton = document.querySelector("#open-vault-operator");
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
let dfspInventoryHelp = dfspHelp.textContent;
let adapterInventoryError = "";
let backendDeployed = false;
let switchDeployed = false;
let hubInventoryChecked = false;
let mcmRepairAvailable = false;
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
    if (response.status === 401) throw new Error(`AMDTK sign-in required (${status}). Reload the dashboard and sign in.`);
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
  repairMCMButton.disabled = active || !mcmRepairAvailable;
  mcmDBButton.disabled = active;
  vaultInstallButton.disabled = active || vaultInstalled;
  vaultOperatorButton.disabled = active;
  vaultConfigButton.disabled = active;
  for (const button of adapterRows.querySelectorAll("button")) button.disabled = active;
  updateAdapterForm();
  window.dispatchEvent(new CustomEvent("rasul:busy", { detail: active }));
}

let hubConfiguration;
let hubNeedsResume = false;
let resumeManagedVault = false;
const hubStages = document.querySelector("#hub-stages");
const vaultRecoveryButton = document.querySelector("#open-vault-recovery");

function updateHubButtons() {
  const unavailable = running || !hubConfiguration || !hubInventoryChecked;
  environmentButton.disabled = unavailable || switchDeployed || hubNeedsResume;
  environmentButton.textContent = switchDeployed ? "Hub deployed" : "Deploy Hub";
  configureHubButton.hidden = !switchDeployed && !hubNeedsResume;
  configureHubButton.disabled = unavailable;
  configureHubButton.textContent = hubNeedsResume ? "Resume Hub deployment" : "Configure Hub";
  configureHubButton.classList.toggle("primary", resumeManagedVault);
  configureHubButton.classList.toggle("secondary", !resumeManagedVault);
  if (hubConfiguration) {
    setupHelp.textContent = resumeManagedVault ? "Resume deployment to let AMDTK initialize and unseal the sandbox Vault." :
      hubNeedsResume ? "Review the deployment steps and resume when ready." :
      switchDeployed ? "The Hub switch is deployed. Configure optional components or browser access." :
      "Deploy a sandbox on Ubuntu or complete setup on an existing Hub.";
  }
  vaultOperatorButton.disabled = running;
  vaultRecoveryButton.disabled = running;
}
function allowMCMRepair(available) {
  mcmRepairAvailable = available;
  repairMCMButton.hidden = !available;
  repairMCMButton.disabled = running || !available;
}

async function loadHubConfiguration() {
  try {
    hubConfiguration = await request("/api/environment-setup");
    const stages = hubConfiguration.deployment?.stages || [];
    const vault = stages.find(stage => stage.name === "Vault and certificate authority");
    hubNeedsResume = stages.some(stage => stage.state !== "complete");
    const legacyVaultPause = vault?.state === "needs input" && !vault.action && vault.message?.includes("Needs initialization");
    resumeManagedVault = Boolean(hubConfiguration.managedVaultSetup && hubConfiguration.deployment?.sandboxMCM && legacyVaultPause);
    vaultOperatorButton.hidden = vault?.state !== "needs input" ||
      !(vault.action === "vault-recovery" || (!vault.action && !resumeManagedVault && vault.message?.includes("Initialize or unseal")));
    hubStages.replaceChildren();
    for (const { name, state, message } of stages) {
      const item = document.createElement("li");
      item.dataset.state = state;
      const label = document.createElement("strong");
      label.textContent = name;
      const detail = document.createElement("span");
      detail.textContent = resumeManagedVault && name === "Vault and certificate authority" ?
        "Ready to resume · AMDTK can initialize this sandbox Vault." : message ? `${state} · ${message}` : state;
      item.append(label, detail);
      hubStages.append(item);
    }
    hubStages.hidden = !stages.length;
  } catch (error) {
    hubConfiguration = undefined;
    setupHelp.textContent = error.message;
  } finally {
    updateHubButtons();
  }
}
function updateAdapterForm() {
  dfspSelect.disabled = running || !participantsAvailable;
  const selected = dfspSelect.selectedOptions[0];
  const real = selected?.dataset.real === "true";
  const existing = selected?.dataset.adapterStatus;
  const unavailable = dfspSelect.disabled || Boolean(existing || adapterInventoryError);
  adapterButton.disabled = unavailable || !dfspSelect.value || real;
  adapterButton.textContent = existing ? "Adapter already deployed" : "Set up simulator";
  dfspHelp.textContent = existing || (dfspSelect.value && adapterInventoryError) || dfspInventoryHelp;
  document.querySelector("#real-adapter-help").hidden = !real || Boolean(existing);
  document.querySelector("#simulator-adapter-controls").hidden = real;
  realAdapterButton.hidden = !real;
  realAdapterButton.disabled = !real || unavailable || selected.dataset.active !== "true";
  realAdapterButton.textContent = existing ? (selected.dataset.connected === "true" ? "Adapter already connected" : "Adapter already deployed") : "Connect real adapter";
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

function updateOverview(id, text, state) {
  const value = document.getElementById(id);
  value.textContent = text;
  value.dataset.state = state;
}

async function loadReleases() {
  try {
    const data = await request("/api/deployments");
    backendDeployed = data.backendDeployed;
    switchDeployed = data.switchDeployed;
    updateOverview("overview-switch", switchDeployed ? "Deployed" : "Not deployed", switchDeployed ? "ready" : "pending");
    updateOverview("overview-backend", backendDeployed ? "Deployed" : "Not deployed", backendDeployed ? "ready" : "pending");
    financeLink.hidden = !data.financeDeployed;
    financeStatus.textContent = data.financeDeployed ? "Deployed" : (switchDeployed ? "Ready to deploy" : "Hub switch required");
    financeStatus.dataset.state = data.financeDeployed ? "ready" : "pending";
    vaultInstalled = data.releases.some(release => release.namespace === "vault" && release.name === "vault" && release.chart.startsWith("vault-") && release.status === "deployed");
    vaultInstallButton.disabled = running || vaultInstalled;
    vaultInstallButton.textContent = vaultInstalled ? "Vault installed" : "Install Vault";
    document.querySelector("#target").textContent = data.context + " / " + data.namespace;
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
    updateOverview("overview-switch", "Unavailable", "failed");
    updateOverview("overview-backend", "Unavailable", "failed");
    document.querySelector("#target").textContent = "Kubernetes unavailable";
    financeLink.hidden = true;
    financeStatus.textContent = "Status unavailable";
    financeStatus.dataset.state = "failed";
    table.hidden = true;
    message.hidden = false;
    message.textContent = error.message;
  } finally {
    hubInventoryChecked = true;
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
  adapterInventoryError = data.adapterError || "";
  const ready = adapters.filter(adapter => adapter.desired > 0 && adapter.ready >= adapter.desired).length;
  updateOverview("overview-adapters", data.adapterError ? "Unavailable" : `${ready} of ${adapters.length} ready`,
    data.adapterError ? "failed" : ready > 0 && ready === adapters.length ? "ready" : "pending");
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
    const backends = backendsByDFSP.get(participant.id);
    const details = [...(backends || [])];
    if (!participant.active) details.push("Inactive");
    if (participant.connection) details.push("Callbacks registered");
    else if (backends) details.push("Already deployed");
    else if (participant.real) details.push("Connect real adapter");
    else if (!participant.deployable && !participant.real) details.push("Unsupported ID for deployment");
    const label = details.length ? participant.id + " — " + details.join(", ") : participant.id;
    const option = new Option(label, participant.id);
    option.disabled = !participant.deployable && !participant.real;
    option.dataset.real = Boolean(participant.real);
    option.dataset.active = Boolean(participant.active);
    option.dataset.connected = Boolean(participant.connection);
    if (participant.connection) option.dataset.adapterStatus = "This DFSP already has an adapter connected to the Hub.";
    else if (backends) option.dataset.adapterStatus = "This DFSP already has an adapter workload. See DFSP adapters for its status.";
    dfspSelect.add(option);
  }
  if (participants.some(p => p.id === selected && (p.deployable || p.real))) dfspSelect.value = selected;
  dfspInventoryHelp = data.participantError || (participants.length ?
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
      if (job.component === "environment") await loadHubConfiguration();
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
const vaultOperatorDialog = document.querySelector("#vault-operator-dialog");
const vaultInitForm = document.querySelector("#vault-init-form");
const vaultUnsealForm = document.querySelector("#vault-unseal-form");
const vaultRecovery = document.querySelector("#vault-recovery");
async function openVaultOperator() {
  if (vaultOperatorDialog.open) return;
  vaultRecovery.hidden = true;
  vaultOperatorDialog.showModal();
  try {
    vaultRecovery.hidden = !(await fetch("/api/vault/recovery", { method: "HEAD" })).ok;
  } catch {
    vaultRecovery.hidden = true;
  }
}
vaultOperatorButton.addEventListener("click", openVaultOperator);
vaultRecoveryButton.addEventListener("click", openVaultOperator);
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
const vaultInstallStatus = document.querySelector("#vault-install-status");
vaultInstallDialog.addEventListener("close", () => {
  vaultInstallDialog.querySelector("form").reset();
  vaultInstallStatus.textContent = "";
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
function updateHubForm() {
  const f = environmentForm.elements;
  const hasMCM = f.installMCM.checked;
  document.querySelector("#environment-connection-manager").hidden = !hasMCM;
  document.querySelector("#environment-mcm-values").hidden = !hasMCM;
  document.querySelector("#environment-grafana").hidden = !f.monitoring.checked;
  f.mcmURL.required = hasMCM && f.sandboxMCM.checked;
  f.operatorGuard.required = hasMCM && Boolean(f.mcmURL.value);
  f.mcmValues.disabled = !hasMCM || f.sandboxMCM.checked;
  const vault = hubConfiguration?.deployment?.stages?.find(stage => stage.name === "Vault and certificate authority");
  const database = hubConfiguration?.deployment?.stages?.find(stage => stage.name === "Connection Manager database");
  const manualVaultToken = vault?.state === "needs input" &&
    (vault.action === "vault-token" || (!vault.action && vault.message?.includes("administrator token")));
  document.querySelector("#environment-sandbox-vault").hidden = !hasMCM || !f.sandboxMCM.checked;
  document.querySelector("#environment-pki-settings").hidden = !hasMCM || !f.sandboxMCM.checked;
  document.querySelector("#environment-db-credentials").hidden = !hasMCM || !f.sandboxMCM.checked || database?.state !== "failed";
  document.querySelector("#environment-vault-credentials").hidden =
    !hasMCM || !f.sandboxMCM.checked || !manualVaultToken;
  if ((manualVaultToken || vault?.action === "vault-domain") && hasMCM && f.sandboxMCM.checked) {
    document.querySelector("#environment-advanced").open = true;
  }
}

async function openHubConfiguration(event) {
  const button = event.currentTarget;
  if (environmentDialog.open || button.disabled) return;
  await loadHubConfiguration();
  if (!hubConfiguration || button.disabled) return;
  environmentError.hidden = true;
  environmentForm.reset();
  const saved = hubConfiguration;
  const plan = saved.deployment || {};
  const hasPlan = Boolean(plan.stages?.length);
  const f = environmentForm.elements;
  f.profile.options[0].disabled = !saved.canInstallHub || switchDeployed;
  const sandbox = !f.profile.options[0].disabled && (hubNeedsResume ? plan.installHub : true);
  f.profile.value = sandbox ? "sandbox" : "existing";
  f.installMCM.checked = hasPlan ? plan.installMCM : sandbox;
  f.sandboxMCM.checked = hasPlan ? plan.sandboxMCM : sandbox;
  f.monitoring.checked = hasPlan ? plan.monitoring : sandbox;
  for (const key of ["toolkitURL", "mcmURL", "grafanaURL"]) f[key].value = hubNeedsResume ? plan[key] || "" : saved[key] || "";
  f.pkiDomain.value = plan.pkiDomain || "";
  f.operatorGuard.checked = Boolean(hasPlan && plan.operatorGuard);
  f.keepForward.checked = hasPlan ? plan.keepForward : saved.keepForward || sandbox || Boolean(saved.toolkitURL || saved.mcmURL);
  updateHubForm();
  const title = hubNeedsResume ? "Resume Hub deployment" : switchDeployed ? "Configure Hub" : "Deploy Hub";
  document.querySelector("#environment-title").textContent = title;
  environmentForm.querySelector('[type="submit"]').textContent = title;
  environmentDialog.showModal();
}
environmentButton.addEventListener("click", openHubConfiguration);
configureHubButton.addEventListener("click", openHubConfiguration);
document.querySelector("#cancel-environment").addEventListener("click", () => environmentDialog.close());
environmentDialog.addEventListener("close", () => {
  environmentForm.elements.mcmValues.value = "";
  environmentForm.elements.vaultToken.value = "";
  environmentForm.elements.mcmDBPassword.value = "";
});
environmentForm.addEventListener("input", updateHubForm);
environmentForm.elements.profile.addEventListener("change", () => {
  const f = environmentForm.elements;
  f.sandboxMCM.checked = f.profile.value === "sandbox";
  if (f.sandboxMCM.checked) f.installMCM.checked = true;
  updateHubForm();
});
environmentForm.addEventListener("submit", event => {
  event.preventDefault();
  const fields = new FormData(environmentForm);
  const installMCM = fields.has("installMCM");
  const mcmURL = fields.get("mcmURL") || "";
  const monitoring = fields.has("monitoring");
  const toolkitURL = fields.get("toolkitURL") || "";
  const mcmRoute = Boolean(installMCM && mcmURL);
  const payload = {
    toolkitURL, mcmURL, installHub: fields.get("profile") === "sandbox",
    installMCM, sandboxMCM: installMCM && fields.has("sandboxMCM"),
    mcmValues: installMCM ? fields.get("mcmValues") || "" : "", mcmRoute,
    operatorGuard: fields.has("operatorGuard"), keepForward: fields.has("keepForward"),
    monitoring, grafanaURL: monitoring ? fields.get("grafanaURL") || "" : "",
    vaultToken: document.querySelector("#environment-vault-credentials").hidden ? "" : fields.get("vaultToken") || "",
    pkiDomain: fields.get("pkiDomain") || "",
    mcmDBPassword: document.querySelector("#environment-db-credentials").hidden ? "" : fields.get("mcmDBPassword") || ""
  };
  environmentDialog.close();
  submitOperation("/api/environment-setup", payload);
});repairMCMButton.addEventListener("click", () => {
  if (window.confirm("Confirm that no Helm install, upgrade, or rollback is still running for Connection Manager. AMDTK will retry the release with its saved values and may restart the MCM workloads.")) {
    submitOperation("/api/mcm/repair", { confirmed: true });
  }
});
form.addEventListener("submit", event => {
  event.preventDefault();
  if (adapterButton.disabled) return;
  window.dispatchEvent(new CustomEvent("rasul:select-simulator", { detail: dfspSelect.value }));
  document.querySelector("#dfsp-certificates-title").scrollIntoView();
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
realAdapterButton.addEventListener("click", () => {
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
  if (realAdapterButton.disabled) return;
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
loadHubConfiguration();
loadInventory();
watchOperation(false);
