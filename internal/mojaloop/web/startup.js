const choices = document.querySelectorAll("[data-role]");
const error = document.querySelector("#startup-error");
for (const button of choices) {
  button.addEventListener("click", async () => {
    for (const choice of choices) choice.disabled = true;
    error.hidden = true;
    try {
      const response = await fetch("/api/startup", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ role: button.dataset.role })
      });
      if (!response.ok) throw new Error((await response.json()).error);
      location.reload();
    } catch (failure) {
      error.textContent = failure.message;
      error.hidden = false;
      for (const choice of choices) choice.disabled = false;
    }
  });
}
