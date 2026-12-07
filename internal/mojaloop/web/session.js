{
  const navigation = [...document.querySelectorAll('.navigation a[href^="#"]')];
  if (navigation.length) {
    const highlightSection = () => {
      const current = navigation.find(link => link.hash === window.location.hash) || navigation[0];
      for (const link of navigation) {
        if (link === current) link.setAttribute("aria-current", "location");
        else link.removeAttribute("aria-current");
      }
    };
    highlightSection();
    window.addEventListener("hashchange", highlightSection);
  }
  const header = document.querySelector(".top-inner");
  fetch("/auth/session")
    .then(response => response.ok ? response.json() : {})
    .then(({keycloak}) => {
      if (!keycloak || !header) return;
      const button = document.createElement("button");
      button.type = "button";
      button.className = "session-sign-out secondary";
      button.textContent = "Sign out";
      button.addEventListener("click", async () => {
        button.disabled = true;
        try {
          const response = await fetch("/auth/logout", {method: "POST"});
          if (response.status === 401) window.location.assign("/");
          else if (response.ok) window.location.assign((await response.json()).redirect);
          else throw new Error("Sign-out failed");
        } catch {
          button.textContent = "Retry sign out";
          button.disabled = false;
        }
      });
      header.append(button);
    })
    .catch(() => {});
}
