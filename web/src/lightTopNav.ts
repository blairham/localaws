/**
 * lightTopNavigation makes Cloudscape's top navigation light, as the AWS
 * console's is, instead of always dark. The top navigation draws in a
 * visual context: a class that sets Cloudscape's color variables to dark
 * values. Setting each of those variables back to `inherit` gives it the
 * page's own colors, so it follows light and dark mode with the rest of the
 * console. The variable names are read from the loaded stylesheets (rules
 * nested in @media and @layer blocks included), so a Cloudscape upgrade
 * that renames them still works. The footer is painted with the page's
 * container color the same way.
 */
export function lightTopNavigation() {
  const context = "awsui-context-top-navigation";
  const names = new Set<string>();
  let container: string | undefined;
  const walk = (rules: CSSRuleList) => {
    for (const rule of Array.from(rules)) {
      if (rule instanceof CSSStyleRule) {
        const inContext = rule.selectorText.includes(context);
        for (const name of Array.from(rule.style)) {
          if (!name.startsWith("--")) continue;
          if (inContext) names.add(name);
          if (!container && name.startsWith("--color-background-container-content-")) container = name;
        }
      }
      if ("cssRules" in rule) walk((rule as CSSGroupingRule).cssRules);
    }
  };
  for (const sheet of Array.from(document.styleSheets)) {
    try {
      walk(sheet.cssRules);
    } catch {
      // a cross-origin sheet
    }
  }
  const style = document.createElement("style");
  style.dataset.localaws = "light-top-navigation";
  style.textContent =
    (container ? `#footer { background: var(${container}); } ` : "") +
    (names.size ? `.${context}.${context}.${context} { ${[...names].map((n) => `${n}: inherit !important;`).join(" ")} }` : "");
  document.head.appendChild(style);
}
