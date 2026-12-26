import "@cloudscape-design/global-styles/index.css";

import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter } from "react-router-dom";

import { App } from "./App";
import { ConsoleProvider, base } from "./context";

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <BrowserRouter basename={base}>
      <ConsoleProvider>
        <App />
      </ConsoleProvider>
    </BrowserRouter>
  </StrictMode>,
);
