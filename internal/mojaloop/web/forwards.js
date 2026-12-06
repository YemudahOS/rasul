const forwardPanels = new Map([...document.querySelectorAll("[data-forward]")]
  .map(panel => [panel.dataset.forward, panel]));
const forwardPending = new Set();
const forwardStates = { stopped: "Stopped", starting: "Starting…", running: "Running", stopping: "Stopping…", failed: "Failed" };
let forwardPollVersion = 0;

function showForward(panel, state, error) {
  const busy = forwardPending.has(panel.dataset.forward);
  const message = panel.querySelector(".forward-error");
  panel.querySelector(".forward-state").textContent = forwardStates[state] || "Unavailable";
  panel.querySelector("[data-action=start]").disabled = busy || !["stopped", "failed"].includes(state);
  panel.querySelector("[data-action=stop]").disabled = busy || !["starting", "running"].includes(state);
  for (const link of panel.querySelectorAll("a")) link.hidden = state !== "running";
  message.hidden = !error;
  message.textContent = error || "";
}

async function refreshForwards() {
  const version = forwardPollVersion;
  try {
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
