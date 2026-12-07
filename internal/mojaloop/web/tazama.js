{
  const panel = document.querySelector("#tazama");
  panel.innerHTML = `
    <div class="section-head">
      <h2 id="tazama-title">Fraud monitoring</h2>
      <span id="tazama-status" role="status">Checking Tazama…</span>
    </div>
    <p class="hint">Run an authenticated Tazama instance with sample rules. The synthetic test uses fictional payments.</p>
    <form id="tazama-packages">
      <label class="check"><input type="checkbox" name="extensions"> Connection Studio, Rule Studio and Case Management</label>
      <label class="check"><input type="checkbox" name="analytics"> Business intelligence and reporting (includes extensions and a PostgreSQL replica)</label>
      <button class="secondary" id="tazama-install" type="submit" disabled>Install Tazama</button>
      <button class="secondary" id="tazama-test" type="button" hidden disabled>Run synthetic risk test</button>
    </form>
    <p class="forward-error" id="tazama-error" role="alert" hidden></p>
  `;
  const form = panel.querySelector("form");
  const button = panel.querySelector("#tazama-install");
  const test = panel.querySelector("#tazama-test");
  const state = panel.querySelector("#tazama-status");
  const error = panel.querySelector("#tazama-error");
  let info;
  let operationBusy = false;
  let fetching = false;

  function render() {
    const extensions = form.elements.extensions;
    const analytics = form.elements.analytics;
    if (info?.extensions || analytics.checked) extensions.checked = true;
    if (info?.analytics) analytics.checked = true;
    extensions.disabled = operationBusy || Boolean(info?.extensions) || analytics.checked;
    analytics.disabled = operationBusy || Boolean(info?.analytics);
    const morePackages = (extensions.checked && !info?.extensions) || (analytics.checked && !info?.analytics);
    button.disabled = operationBusy || !info?.canInstall || (info.state === "ready" && !morePackages && !info.packagesPending);
    test.hidden = info?.state !== "ready" || !info.coreInstalled;
    test.disabled = operationBusy || test.hidden;
    button.textContent = info?.packagesPending || info?.state === "not ready" ? "Retry Tazama setup" :
      info?.state === "ready" ? (morePackages ? "Install selected packages" : "Tazama installed") : "Install Tazama";
    state.textContent = info?.state === "ready" ? `Tazama ${info.version} · TMS ready${info.packagesPending ? " · setup incomplete" : ""}` :
      info?.state === "not ready" ? "Tazama · TMS unavailable" : info ? "Tazama not installed" : "Tazama status unavailable";
  }

  async function refreshTazama() {
    if (fetching) return;
    fetching = true;
    try {
      info = await request("/api/tazama");
      error.textContent = info.canInstall ? "" : "Use an Ubuntu amd64 Rasul server to install Tazama.";
    } catch (failure) {
      info = undefined;
      error.textContent = failure.message;
    } finally {
      error.hidden = !error.textContent;
      fetching = false;
      render();
    }
  }

  form.addEventListener("change", render);
  test.addEventListener("click", () => submitOperation("/api/tazama/test", {}));
  form.addEventListener("submit", event => {
    event.preventDefault();
    submitOperation("/api/tazama/install", {
      extensions: form.elements.extensions.checked,
      analytics: form.elements.analytics.checked
    });
  });
  window.addEventListener("rasul:busy", event => {
    operationBusy = event.detail;
    render();
  });
  window.addEventListener("rasul:inventory", refreshTazama);
  refreshTazama();
}
