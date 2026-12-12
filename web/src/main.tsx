import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { initTheme } from "./theme";
import "./styles/app.css";
import { App } from "./App";

initTheme();

const rootEl = document.getElementById("root");
if (rootEl) {
  createRoot(rootEl).render(
    <StrictMode>
      <App />
    </StrictMode>,
  );
}
