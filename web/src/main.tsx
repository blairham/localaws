import "@cloudscape-design/global-styles/index.css";

import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { HashRouter } from "react-router-dom";
import { I18nProvider } from "@cloudscape-design/components/i18n";
import messages from "@cloudscape-design/components/i18n/messages/all.en";

import { App } from "./App";
import { ConsoleProvider } from "./context";
import { lightTopNavigation } from "./lightTopNav";

lightTopNavigation();

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <I18nProvider locale="en" messages={[messages]}>
      <HashRouter>
        <ConsoleProvider>
          <App />
        </ConsoleProvider>
      </HashRouter>
    </I18nProvider>
  </StrictMode>,
);
