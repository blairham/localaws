import type { Page } from "@playwright/test";

import { expect, modal, open, test } from "./fixtures";

// The list pages are ResourceTables; these drive one (SQS queues) through
// what the component adds: the property filter, sorting, the preferences
// and the Actions menu.

async function createQueues(page: Page, ...names: string[]) {
  await open(page, "/sqs/queues");
  for (const name of names) {
    await page.getByRole("button", { name: "Create queue" }).click();
    await modal(page).getByLabel("Name").fill(name);
    await modal(page).getByRole("button", { name: "Create queue" }).click();
    await expect(rows(page).getByRole("link", { name, exact: true })).toBeVisible();
  }
}

/** rows is the table body: the queue names in it, in the order shown. */
function rows(page: Page) {
  return page.locator("tbody");
}

async function shownNames(page: Page) {
  return rows(page).getByRole("link").allTextContents();
}

test("the property filter narrows the rows", async ({ console: page }) => {
  await createQueues(page, "alpha", "bravo", "charlie");
  await expect(rows(page).getByRole("link")).toHaveCount(3);

  const find = page.getByPlaceholder("Find queues");
  await find.fill("bravo");
  await find.press("Enter");

  await expect(page.getByText("1 match", { exact: true }).filter({ visible: true })).toBeVisible();
  await expect(rows(page).getByRole("link")).toHaveText(["bravo"]);
  // The header still counts every queue, not the matches.
  await expect(page.getByRole("heading", { level: 1, name: /Queues/ })).toContainText("(3)");
});

test("sorting by name descending reverses the order", async ({ console: page }) => {
  await createQueues(page, "bravo", "alpha", "charlie");

  // The sticky copy of the header row is what is on top to click; the
  // table itself carries the sort state.
  const click = page.locator("table").first().getByText("Name", { exact: true });
  const name = page.getByRole("table", { name: "Queues" }).getByRole("columnheader", { name: "Name" });
  await click.click();
  await expect(name).toHaveAttribute("aria-sort", "ascending");
  expect(await shownNames(page)).toEqual(["alpha", "bravo", "charlie"]);

  await click.click();
  await expect(name).toHaveAttribute("aria-sort", "descending");
  expect(await shownNames(page)).toEqual(["charlie", "bravo", "alpha"]);
});

test("a column hidden in the preferences stays hidden after a reload", async ({ console: page }) => {
  await createQueues(page, "alpha");
  await expect(page.getByRole("columnheader", { name: "Type" })).toBeVisible();

  await page.getByRole("button", { name: "Preferences" }).click();
  const prefs = modal(page);
  await prefs.getByLabel("Type", { exact: true }).uncheck();
  await prefs.getByRole("button", { name: "Confirm" }).click();
  await expect(page.getByRole("columnheader", { name: "Type" })).toHaveCount(0);
  await expect(page.getByRole("columnheader", { name: "Created" })).toBeVisible();

  await page.reload();
  await expect(rows(page).getByRole("link", { name: "alpha", exact: true })).toBeVisible();
  await expect(page.getByRole("columnheader", { name: "Created" })).toBeVisible();
  await expect(page.getByRole("columnheader", { name: "Type" })).toHaveCount(0);
});

test("Actions > Delete is disabled until a queue is selected, then deletes it", async ({ console: page }) => {
  await createQueues(page, "alpha", "bravo");

  await page.getByRole("button", { name: "Actions" }).click();
  await expect(page.getByRole("menuitem", { name: "Delete" })).toHaveAttribute("aria-disabled", "true");
  await page.keyboard.press("Escape");

  await page.getByRole("radio", { name: "Select bravo" }).check();
  await expect(page.getByRole("heading", { level: 1, name: /Queues/ })).toContainText("(1/2)");
  await page.getByRole("button", { name: "Actions" }).click();
  const del = page.getByRole("menuitem", { name: "Delete" });
  await expect(del).not.toHaveAttribute("aria-disabled", "true");
  await del.click();
  await modal(page).getByRole("button", { name: "Delete", exact: true }).click();

  await expect(rows(page).getByRole("link", { name: "bravo", exact: true })).toHaveCount(0);
  await expect(rows(page).getByRole("link")).toHaveText(["alpha"]);
});
