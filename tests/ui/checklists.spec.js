// Checklists, end to end: the mutations.
//
// Two specs already look at this tab and neither writes. menu.spec.js asserts
// the visibility *grouping* and exactly which moves each card's menu offers,
// read-only, against the shared seed; sharing.spec.js asserts what a viewer is
// not offered. So what was missing is every action those menus lead to - and
// the one behaviour with no assertion anywhere, that a duplicated list starts
// unticked (Stage 15 Milestone 1).
//
// Owns its trips, files.spec.js's shape, because the seeded `full` trip's three
// lists are what menu.spec.js counts.
import { test, expect } from "@playwright/test";
import { login, openAs, OTHER_AUTH_STATE_FILE } from "./helpers/scenarios.js";
import { holdRoute } from "./helpers/gate.js";

const MOBILE = { width: 324, height: 756 };

test.describe("checklists, end to end", () => {
  test.use({ viewport: MOBILE });

  let tripId;

  test.beforeEach(async ({ page }) => {
    await login(page);
    const res = await page.request.post("/api/trips", { data: { title: "UI suite: checklists spec" } });
    expect(res.status(), "create the spec's own trip").toBe(201);
    tripId = (await res.json()).id;
  });

  test.afterEach(async ({ page }) => {
    if (tripId) await page.request.delete(`/api/trips/${tripId}`);
    tripId = null;
  });

  test("creates a list, adds items, ticks one, rewords it and removes it", async ({ page }) => {
    await page.goto(`/trips/${tripId}/checklists`);

    const empty = page.locator(".checklists-empty");
    await expect(empty).toBeVisible();

    // On a solo trip there is no visibility choice to make, so the form should
    // not offer one - a control that cannot mean anything yet.
    await expect(page.locator(".checklist-new__visibility")).toHaveCount(0);

    const newForm = page.locator(".checklist-new-form");
    await newForm.locator('input[name="title"]').fill("Packing");
    await newForm.locator('button[type="submit"]').click();

    const card = page.locator(".checklist-card");
    await expect(card).toHaveCount(1);
    await expect(card.locator("h2")).toHaveText("Packing");
    await expect(empty).toBeHidden();

    // The item form refocuses itself after each add, which is what makes
    // typing a list in one go work; two in a row is the cheap way to assert it
    // without a focus check that would pass on a re-rendered blank form.
    const itemForm = card.locator(".checklist-item-form");
    for (const text of ["Passport", "Adapter"]) {
      await itemForm.locator('input[name="text"]').fill(text);
      await itemForm.locator('button[type="submit"]').click();
    }

    const items = page.locator(".checklist-item");
    await expect(items).toHaveCount(2);

    // Ticking updates the row's class in place rather than re-rendering, so
    // both halves matter: the box, and the struck-through text.
    const passport = items.filter({ hasText: "Passport" });
    const box = passport.locator('input[type="checkbox"]');
    await expect(box).not.toBeChecked();
    await box.check();
    await expect(box).toBeChecked();
    await expect(passport.locator(".checklist-item__text--done")).toHaveCount(1);

    await page.reload();
    await expect(page.locator(".checklist-item").filter({ hasText: "Passport" }).locator('input[type="checkbox"]')).toBeChecked();

    // ⋮ → Edit, which is a prompt dialog prefilled with the current text.
    await passport.locator(".menu__trigger").click();
    await passport.getByRole("menuitem", { name: "Edit" }).click();
    const promptInput = page.locator(".dialog__input");
    await expect(promptInput).toHaveValue("Passport");
    await promptInput.fill("Passport and visa");
    await page.locator(".dialog__actions button", { hasText: "Save" }).click();

    await expect(page.locator(".checklist-item").filter({ hasText: "Passport and visa" })).toHaveCount(1);
    // Rewording must not clear the tick: text and checked are separate
    // endpoints precisely so that one cannot quietly overwrite the other.
    await expect(
      page.locator(".checklist-item").filter({ hasText: "Passport and visa" }).locator('input[type="checkbox"]'),
      "rewording an item should leave it ticked"
    ).toBeChecked();

    // ⋮ → Remove, which has no confirmation by design.
    const adapter = page.locator(".checklist-item").filter({ hasText: "Adapter" });
    await adapter.locator(".menu__trigger").click();
    await adapter.getByRole("menuitem", { name: "Remove" }).click();
    await expect(page.locator(".checklist-item")).toHaveCount(1);

    await page.reload();
    await expect(page.locator(".checklist-item")).toHaveCount(1);
  });

  test("duplicates a list, and the copy starts unticked", async ({ page }) => {
    const list = await page.request.post(`/api/trips/${tripId}/checklists`, { data: { title: "Packing" } });
    expect(list.status()).toBe(201);
    const listId = (await list.json()).id;
    for (const text of ["Passport", "Adapter"]) {
      const created = await page.request.post(`/api/checklists/${listId}/items`, { data: { text } });
      expect(created.status()).toBe(201);
      const itemId = (await created.json()).id;
      const ticked = await page.request.patch(`/api/checklists/${listId}/items/${itemId}`, { data: { checked: true } });
      expect(ticked.status()).toBe(200);
    }

    await page.goto(`/trips/${tripId}/checklists`);
    const cards = page.locator(".checklist-card");
    await expect(cards).toHaveCount(1);
    await expect(cards.first().locator('input[type="checkbox"]:checked')).toHaveCount(2);

    // ⋮ → Duplicate. One click, no dialog. Scoped to the card's own menu:
    // every item row carries a .menu__trigger too.
    await cards.first().locator(".checklist-card__actions .menu__trigger").click();
    await page.getByRole("menuitem", { name: "Duplicate" }).click();

    await expect(cards).toHaveCount(2);
    const copy = cards.filter({ hasText: "Packing (copy)" });
    await expect(copy).toHaveCount(1);

    // The point of the whole feature: same items, none of them ticked, and the
    // original untouched.
    await expect(copy.locator(".checklist-item")).toHaveCount(2);
    await expect(
      copy.locator('input[type="checkbox"]:checked'),
      "a duplicated list should start with nothing ticked"
    ).toHaveCount(0);
    await expect(cards.first().locator('input[type="checkbox"]:checked')).toHaveCount(2);

    await page.reload();
    await expect(page.locator(".checklist-card")).toHaveCount(2);
    await expect(
      page.locator(".checklist-card").filter({ hasText: "Packing (copy)" }).locator('input[type="checkbox"]:checked')
    ).toHaveCount(0);
  });

  // A long item used to keep its one-line width and push its menu onto a line
  // of its own below it - both kinds of long: words that wrap, and a single
  // compound wider than the text column. The text wraps now, and the box, the
  // first line and the menu share one centre line.
  test("a long item wraps its text and keeps its menu beside the first line", async ({ page }) => {
    const list = await page.request.post(`/api/trips/${tripId}/checklists`, { data: { title: "Japan" } });
    const listId = (await list.json()).id;
    for (const text of ["Visit Japan Web – Vorabregistrierung", "Auslandskrankenversicherung", "Akku"]) {
      await page.request.post(`/api/checklists/${listId}/items`, { data: { text } });
    }

    await page.goto(`/trips/${tripId}/checklists`);
    await expect(page.locator(".checklist-item__trigger")).toHaveCount(3);

    const rows = await page.locator(".checklist-item").evaluateAll((items) =>
      items.map((li) => {
        const row = li.getBoundingClientRect();
        const centre = (r) => r.top + r.height / 2 - row.top;
        const text = document.createRange();
        text.selectNodeContents(li.querySelector("label span"));
        const lines = [...text.getClientRects()];
        const menu = li.querySelector(".checklist-item__trigger").getBoundingClientRect();
        return {
          lines: new Set(lines.map((l) => Math.round(l.top))).size,
          box: centre(li.querySelector("input").getBoundingClientRect()),
          firstLine: centre(lines[0]),
          menu: centre(menu),
          menuRightGap: row.right - menu.right,
          textRight: Math.max(...lines.map((l) => l.right)),
          menuLeft: menu.left,
        };
      })
    );

    expect(rows.map((r) => r.lines), "the two long items wrap, the short one does not").toEqual([2, 2, 1]);
    // 3px of slack: a text range measures the font's glyph box, not its line
    // box, and Firefox puts the two 1.5px apart. The bug is a whole line off.
    for (const r of rows) {
      expect(Math.abs(r.box - r.firstLine), "box level with the first line").toBeLessThan(3);
      expect(Math.abs(r.menu - r.firstLine), "menu level with the first line").toBeLessThan(3);
      expect(r.menuRightGap, "menu at the row's right edge").toBeLessThan(1);
      expect(r.textRight, "text stays clear of the menu").toBeLessThanOrEqual(r.menuLeft);
    }
  });

  test("renames a list, then deletes it behind its confirmation", async ({ page }) => {
    const list = await page.request.post(`/api/trips/${tripId}/checklists`, { data: { title: "Route plan" } });
    expect(list.status()).toBe(201);

    await page.goto(`/trips/${tripId}/checklists`);
    const card = page.locator(".checklist-card");
    const menu = () => card.locator(".checklist-card__actions .menu__trigger");

    await menu().click();
    await page.getByRole("menuitem", { name: "Rename" }).click();
    const promptInput = page.locator(".dialog__input");
    await expect(promptInput).toHaveValue("Route plan");
    await promptInput.fill("Ferry plan");
    await page.locator(".dialog__actions button", { hasText: "Save" }).click();
    await expect(card.locator("h2")).toHaveText("Ferry plan");

    // Cancel first: a destructive action that fires anyway is the bug worth
    // catching here.
    await menu().click();
    await page.getByRole("menuitem", { name: "Delete" }).click();
    await page.locator(".dialog__actions button", { hasText: "Cancel" }).click();
    await expect(card).toHaveCount(1);

    await menu().click();
    await page.getByRole("menuitem", { name: "Delete" }).click();
    await page.locator(".dialog__actions button", { hasText: "Delete" }).click();

    await expect(card).toHaveCount(0);
    await expect(page.locator(".checklists-empty")).toBeVisible();
  });

  test("on a shared trip, a list can be moved between visibilities", async ({ page, browser }) => {
    const added = await page.request.post(`/api/trips/${tripId}/members`, {
      data: { username: "other", role: "editor" },
    });
    expect(added.status(), "add the second member").toBe(201);

    await page.goto(`/trips/${tripId}/checklists`);

    // Now that somebody else is on the trip, the choice exists and defaults to
    // "everyone can tick".
    const visibility = page.locator(".checklist-new__visibility");
    await expect(visibility).toHaveCount(1);
    await expect(visibility.locator('input[value="shared"]')).toBeChecked();

    const newForm = page.locator(".checklist-new-form");
    await newForm.locator('input[name="title"]').fill("Shopping");
    await newForm.locator('button[type="submit"]').click();

    const card = page.locator(".checklist-card");
    await expect(card).toHaveCount(1);
    await expect(page.locator('.checklist-section[data-visibility="shared"] .checklist-card')).toHaveCount(1);

    // The other editor can see it and tick it, because "shared" is the one
    // visibility that is not author-only.
    const { context: theirContext, page: theirPage } = await openAs(browser, OTHER_AUTH_STATE_FILE, MOBILE);
    try {
      await theirPage.goto(`/trips/${tripId}/checklists`);
      await expect(theirPage.locator(".checklist-card")).toHaveCount(1);
      await expect(theirPage.locator(".checklist-item-form")).toHaveCount(1);

      // ⋮ → Make private. There is no badge on a card: the section it sits in
      // is the whole of the state, which is why the assertion is on the group.
      await card.locator(".checklist-card__actions .menu__trigger").click();
      await page.getByRole("menuitem", { name: "Make private" }).click();
      await expect(page.locator('.checklist-section[data-visibility="personal"] .checklist-card')).toHaveCount(1);
      await expect(page.locator('.checklist-section[data-visibility="shared"]')).toHaveCount(0);

      // And it disappears for the other editor entirely - private means unseen,
      // not merely uneditable.
      await theirPage.reload();
      await expect(
        theirPage.locator(".checklist-card"),
        "a personal list should be invisible to everyone else"
      ).toHaveCount(0);
      await expect(theirPage.locator(".checklists-empty")).toBeVisible();
    } finally {
      await theirContext.close();
    }
  });
});

// A tick that could not be saved (Stage 22 Milestone 7).
//
// The failure mode this closes: the PATCH had no catch, so a failed request
// left the box showing the state the click gave it while the server held the
// other one, and nothing said so. An item you believed was packed was not.
test.describe("a checklist tick that fails", () => {
  test.use({ viewport: MOBILE });

  let tripId;
  let checklistId;

  test.beforeEach(async ({ page }) => {
    await login(page);
    const trip = await page.request.post("/api/trips", {
      data: { title: "UI suite: failed tick" },
    });
    expect(trip.status(), "create the spec's own trip").toBe(201);
    tripId = (await trip.json()).id;

    const list = await page.request.post(`/api/trips/${tripId}/checklists`, {
      data: { title: "Packing" },
    });
    expect(list.status()).toBe(201);
    checklistId = (await list.json()).id;
    expect(
      (await page.request.post(`/api/checklists/${checklistId}/items`, { data: { text: "Passport" } })).status(),
    ).toBe(201);
  });

  test.afterEach(async ({ page }) => {
    if (tripId) await page.request.delete(`/api/trips/${tripId}`);
    tripId = null;
  });

  test("puts the box back and says so", async ({ page }) => {
    await page.route(`**/api/checklists/${checklistId}/items/*`, async (route) => {
      if (route.request().method() !== "PATCH") return route.continue();
      await route.fulfill({
        status: 503,
        contentType: "application/json",
        body: JSON.stringify({ error: "nope" }),
      });
    });

    await page.goto(`/trips/${tripId}/checklists`);
    const box = page.locator(".checklist-item input[type=checkbox]");
    const text = page.locator(".checklist-item__text--done");
    await expect(box).not.toBeChecked();

    // click(), not check(): check() reads the box back after its click and
    // throws if it is unticked, which races the app putting it back.
    await box.click();

    // The box goes back to what the server holds, rather than staying where the
    // click put it.
    await expect(box, "a failed tick must not leave the box ticked").not.toBeChecked();
    await expect(page.locator(".checklist-item__error")).toBeVisible();
    await expect(page.locator(".checklist-item__error")).toHaveText(/could not be saved/);
    // And the strikethrough never moved: it describes the stored state, which
    // is the state the box has been returned to.
    await expect(text).toHaveCount(0);

    // The server agrees with what is on screen -- which is the whole claim.
    const stored = await (await page.request.get(`/api/trips/${tripId}/checklists`)).json();
    expect(stored[0].items[0].checked).toBe(false);
  });

  test("clears the message once a tick succeeds", async ({ page }) => {
    let failNext = true;
    await page.route(`**/api/checklists/${checklistId}/items/*`, async (route) => {
      if (route.request().method() !== "PATCH") return route.continue();
      if (!failNext) return route.continue();
      failNext = false;
      await route.fulfill({ status: 503, contentType: "application/json", body: "{}" });
    });

    await page.goto(`/trips/${tripId}/checklists`);
    const box = page.locator(".checklist-item input[type=checkbox]");
    // click(), not check(), for the failing tick: see "puts the box back".
    await box.click();
    await expect(page.locator(".checklist-item__error")).toBeVisible();

    // A message that outlived the problem would be its own kind of lie.
    await box.check();
    await expect(box).toBeChecked();
    await expect(page.locator(".checklist-item__error")).toBeHidden();
    await expect(page.locator(".checklist-item__text--done")).toBeVisible();
  });
});

// The tab is redrawn when a save is answered, which on a slow connection is
// while the next item is being typed. That used to wipe the field.
test.describe("typing while a checklist item is being saved", () => {
  test.use({ viewport: MOBILE });

  let tripId;
  let itemInput;
  let titleInput;
  const ITEMS = "**/api/checklists/*/items";

  test.beforeEach(async ({ page }) => {
    await login(page);
    const res = await page.request.post("/api/trips", { data: { title: "UI suite: checklist typing" } });
    expect(res.status(), "create the spec's own trip").toBe(201);
    tripId = (await res.json()).id;
    const list = await page.request.post(`/api/trips/${tripId}/checklists`, { data: { title: "Packing" } });
    expect(list.status()).toBe(201);

    await page.goto(`/trips/${tripId}/checklists`);
    itemInput = page.locator('.checklist-item-form input[name="text"]');
    titleInput = page.locator('.checklist-new-form input[name="title"]');
  });

  test.afterEach(async ({ page }) => {
    if (tripId) await page.request.delete(`/api/trips/${tripId}`);
    tripId = null;
  });

  test("keeps the next item, and the cursor in it", async ({ page }) => {
    const gate = await holdRoute(page, ITEMS);
    await itemInput.fill("Passport");
    await itemInput.press("Enter");
    await gate.arrived(1);

    await expect(itemInput, "the field is free for the next item").toHaveValue("");
    await page.keyboard.type("Adapter");
    gate.release();

    await expect(page.locator(".checklist-item label span")).toHaveText(["Passport"]);
    await expect(itemInput).toHaveValue("Adapter");
    await expect(itemInput).toBeFocused();

    await page.keyboard.type("s");
    await page.keyboard.press("Enter");
    await expect(page.locator(".checklist-item label span")).toHaveText(["Passport", "Adapters"]);
    await expect(itemInput).toHaveValue("");
  });

  test("leaves another field alone", async ({ page }) => {
    const gate = await holdRoute(page, ITEMS);
    await itemInput.fill("Passport");
    await itemInput.press("Enter");
    await gate.arrived(1);

    await titleInput.fill("Groceries");
    gate.release();

    await expect(page.locator(".checklist-item")).toHaveCount(1);
    await expect(titleInput).toHaveValue("Groceries");
    await expect(titleInput).toBeFocused();
  });

  test("puts the text back if saving fails", async ({ page }) => {
    const gate = await holdRoute(page, ITEMS, { status: 500 });
    await itemInput.fill("Passport");
    await itemInput.press("Enter");
    await gate.arrived(1);

    await page.keyboard.type("Adapter");
    gate.release();

    await expect(itemInput).toHaveValue("Passport Adapter");
    await expect(page.locator(".checklist-item")).toHaveCount(0);
  });
});
