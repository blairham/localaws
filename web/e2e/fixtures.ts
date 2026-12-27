import { test as base, expect, type Page } from "@playwright/test";

export const region = "us-east-1";
export const account = "000000000000";

/** Every test starts from an empty localaws. */
export const test = base.extend<{ console: Page }>({
  console: async ({ page, request }, use) => {
    const r = await request.post("/_localaws/reset");
    expect(r.ok()).toBeTruthy();
    // A page error (an uncaught exception, a failed render) fails the test.
    const errors: string[] = [];
    page.on("pageerror", (e) => errors.push(e.message));
    await use(page);
    expect(errors, "uncaught errors in the console").toEqual([]);
  },
});

export { expect };

/** open goes to a console route. */
export async function open(page: Page, route: string) {
  await page.goto(`/#${route}`);
}

/** modal is the open Cloudscape modal. */
export function modal(page: Page) {
  return page.locator('[role="dialog"]').filter({ visible: true });
}

/** flash is the success notification. */
export async function expectSuccess(page: Page, text: string | RegExp) {
  await expect(page.getByText(text).first()).toBeVisible();
}
