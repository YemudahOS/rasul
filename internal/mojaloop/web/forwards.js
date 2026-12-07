const forwardPanels = new Map([...document.querySelectorAll("[data-forward]")]
  .map(panel => [panel.dataset.forward, panel]));
const forwardPending = new Set();
const forwardStates = { stopped: "Stopped", starting: "Starting…", running: "Running", stopping: "Stopping…", failed: "Failed" };
let forwardPollVersion = 0;
let browserAccess;
let browserServices;
let serviceCheckDue = 0;
window.addEventListener("rasul:inventory", () => {
  serviceCheckDue = 0;
  browserAccess = undefined;
});

function showForward(panel, state, error) {
  const busy = forwardPending.has(panel.dataset.forward);
  const isMCM = panel.dataset.forward === "mcm";
  const message = panel.querySelector(".forward-error");
  const mcm = browserServices?.mcm;
  const missingMCM = isMCM && mcm === "missing";
  const installedMCM = isMCM && mcm === "installed";
  const retryMCM = isMCM && mcm === "failed";
  const pendingMCM = isMCM && mcm?.startsWith("pending-");
  const start = panel.querySelector("[data-action=start]");
  const stop = panel.querySelector("[data-action=stop]");
  panel.querySelector(".forward-state").textContent = missingMCM ? "Not installed" :
    installedMCM ? "Installed" : retryMCM ? "Install failed" : pendingMCM ? "Helm " + mcm : forwardStates[state] || "Unavailable";
  start.hidden = installedMCM;
  stop.hidden = installedMCM;
  start.disabled = busy || missingMCM || retryMCM || pendingMCM || !["stopped", "failed"].includes(state);
  stop.disabled = busy || !["starting", "running"].includes(state);
  for (const link of panel.querySelectorAll("[data-forward-link]")) {
    if (isMCM) {
      link.hidden = !((installedMCM || mcm === "legacy") && browserAccess?.mcmURL) &&
        !(mcm === "legacy" && !browserAccess?.proxied && state === "running");
    } else {
      const available = browserAccess && (!browserAccess.proxied || browserAccess.toolkitURL);
      link.hidden = state !== "running" || !available || browserServices?.toolkit === "missing";
    }
  }
  message.hidden = !error || missingMCM || installedMCM;
  message.textContent = message.hidden ? "" : error;
}

function showBrowserServices() {
  const toolkitHelp = document.querySelector("#toolkit-status");
  const mcmHelp = document.querySelector("#mcm-install-help");
  allowToolkitConfiguration(browserServices.toolkit === "installed" && Boolean(browserAccess.toolkitURL));
  if (browserServices.toolkit === "missing") {
    toolkitHelp.textContent = "Toolkit services are missing from the configured Hub namespace.";
  } else if (browserServices.toolkit === "installed") {
    toolkitHelp.textContent = browserAccess.proxied && !browserAccess.toolkitURL ?
      "Toolkit services found. Configure its HTTPS route and -toolkit-url to open it here." : "Toolkit services found.";
  } else {
    toolkitHelp.textContent = "Toolkit services could not be checked.";
  }
  const mcm = browserServices.mcm;
  const pendingMCM = mcm.startsWith("pending-");
  document.querySelector("#install-mcm").hidden = mcm === "installed" || mcm === "legacy" || pendingMCM;
  allowMCMInstall(mcm === "missing" || mcm === "failed", browserServices.mcmInstall);
  allowMCMRepair(browserServices.mcmRepair);
  if (pendingMCM) {
    mcmHelp.textContent = browserServices.mcmRepair ?
      "If the Helm operation was interrupted, retry it with its saved settings." :
      "Helm is still pending. Wait for the current operation to finish before retrying.";
    return;
  }
  switch (mcm) {
    case "missing":
      mcmHelp.textContent = browserServices.mcmInstall ? "Ready to install using the server's Helm values." :
        "Enter Helm values here to install Connection Manager.";
      break;
    case "installed":
      mcmHelp.textContent = browserAccess.mcmURL ? "Use the shared Traefik forward if the HTTPS route points to port 8080." :
        "Set -mcm-url to link to the configured Connection Manager HTTPS route.";
      break;
    case "legacy":
      mcmHelp.textContent = "MCM operator · Port 8181";
      break;
    case "incomplete":
      mcmHelp.textContent = "Only part of the Connection Manager service is present. Inspect its release in mcm-test.";
      break;
    case "failed":
      mcmHelp.textContent = browserServices.mcmRepair ?
        "Repair with the saved settings or provide updated Helm values." :
        "Inspect the failed release in mcm-test.";
      break;
    default:
      mcmHelp.textContent = "Connection Manager services could not be checked.";
  }
}

async function refreshForwards() {
  const version = forwardPollVersion;
  try {
    if (!browserAccess) {
      browserAccess = await request("/api/browser-access");
      if (browserAccess.toolkitURL) {
        document.querySelector("[data-forward-link=toolkit]").href = browserAccess.toolkitURL;
      }
      if (browserAccess.mcmURL) {
        document.querySelector("[data-forward-link=mcm]").href = browserAccess.mcmURL;
      }
      if (browserAccess.proxied) {
        document.querySelector("#browser-access-help").textContent = browserAccess.toolkitURL ?
          "The Testing Toolkit opens through its configured HTTPS route. View Hub participants directly in Rasul." :
          "View Hub participants directly in Rasul. Configure a Testing Toolkit HTTPS route and -toolkit-url to open it remotely.";
      }
    }
    if (Date.now() >= serviceCheckDue) {
      browserServices = await request("/api/browser-services");
      serviceCheckDue = Date.now() + 15000;
      showBrowserServices();
    }
    const states = await request("/api/forwards");
    if (version !== forwardPollVersion) return;
    window.dispatchEvent(new CustomEvent("rasul:forwards", { detail: states }));
    for (const status of states) {
      const panel = forwardPanels.get(status.id);
      if (panel && !forwardPending.has(status.id)) showForward(panel, status.state, status.error);
    }
  } catch (error) {
    if (version !== forwardPollVersion) return;
    for (const [id, panel] of forwardPanels) {
      if (!forwardPending.has(id)) showForward(panel, "", error.message);
    }
  } finally {
    setTimeout(refreshForwards, 2000);
  }
}

for (const [id, panel] of forwardPanels) {
  for (const button of panel.querySelectorAll("[data-action]")) {
    button.addEventListener("click", async () => {
      if (forwardPending.has(id)) return;
      forwardPending.add(id);
      forwardPollVersion++;
      const action = button.dataset.action;
      showForward(panel, action === "start" ? "starting" : "stopping");
      try {
        const status = await request("/api/forwards/" + id, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ action })
        });
        forwardPending.delete(id);
        forwardPollVersion++;
        showForward(panel, status.state, status.error);
      } catch (error) {
        forwardPending.delete(id);
        forwardPollVersion++;
        showForward(panel, "failed", error.message);
      }
    });
  }
}
refreshForwards();
