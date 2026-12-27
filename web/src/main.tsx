import "@cloudscape-design/global-styles/index.css";

import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { HashRouter } from "react-router-dom";

import { App } from "./App";
import { ConsoleProvider } from "./context";
import { lightTopNavigation } from "./lightTopNav";

lightTopNavigation();

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <HashRouter>
      <ConsoleProvider>
        <App />
      </ConsoleProvider>
    </HashRouter>
  </StrictMode>,
);
