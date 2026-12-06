const forwardPanels = new Map([...document.querySelectorAll("[data-forward]")]
  .map(panel => [panel.dataset.forward, panel]));
const forwardPending = new Set();
const forwardStates = { stopped: "Stopped", starting: "Starting…", running: "Running", stopping: "Stopping…", failed: "Failed" };
let forwardPollVersion = 0;
let browserAccess;

function showForward(panel, state, error) {
  const busy = forwardPending.has(panel.dataset.forward);
  const message = panel.querySelector(".forward-error");
  const missingMCM = panel.dataset.forward === "mcm" && state === "failed" &&
    error?.includes('namespaces "mcm-test" not found');
  panel.querySelector(".forward-state").textContent = missingMCM ? "Not installed" : forwardStates[state] || "Unavailable";
  panel.querySelector("[data-action=start]").disabled = busy || !["stopped", "failed"].includes(state);
  panel.querySelector("[data-action=stop]").disabled = busy || !["starting", "running"].includes(state);
  for (const link of panel.querySelectorAll("[data-forward-link]")) {
    const available = browserAccess && (!browserAccess.proxied || (
      link.dataset.forwardLink === "toolkit" && browserAccess.toolkitURL
    ));
    link.hidden = state !== "running" || !available;
  }
  message.hidden = !error;
  message.textContent = missingMCM ? "Install Connection Manager before starting browser access." : error || "";
}

async function refreshForwards() {
  const version = forwardPollVersion;
  try {
    if (!browserAccess) {
      browserAccess = await request("/api/browser-access");
      if (browserAccess.toolkitURL) {
        document.querySelector("[data-forward-link=toolkit]").href = browserAccess.toolkitURL;
      }
      if (browserAccess.proxied) {
        document.querySelector("#browser-access-help").textContent = browserAccess.toolkitURL ?
          "The Testing Toolkit opens through its configured HTTPS route. View Hub participants directly in Rasul." :
          "View Hub participants directly in Rasul. Configure a Testing Toolkit HTTPS route and -toolkit-url to open it remotely.";
      }
    }
    const states = await request("/api/forwards");
    if (version !== forwardPollVersion) return;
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
