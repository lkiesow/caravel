// What the app shows when it cannot start (issue #34).
//
// Every failure of the first request used to end at the login form, so a short
// outage looked like a logout. Only a 401 may do that now.
import { test, expect } from "@playwright/test";
import { login, VIEWPORTS } from "./helpers/scenarios.js";

const ME = "**/api/auth/me";
const MIN_TAP_TARGET_PX = 44;

const FAILURES = {
  "a 502": (route) => route.fulfill({ status: 502, body: "bad gateway" }),
  "a lost connection": (route) => route.abort(),
  "a 200 that is not JSON": (route) => route.fulfill({ status: 200, contentType: "text/html", body: "<p>portal</p>" }),
};

test.describe("startup failure", () => {
  for (const [name, handler] of Object.entries(FAILURES)) {
    test(`${name} offers a retry, not the login form`, async ({ page }) => {
      await login(page);
      await page.route(ME, handler);
      // A route other than the default, so the retry has a URL to lose.
      await page.goto("/settings");

      const error = page.locator(".boot-error");
      await expect(error).toBeVisible();
      await expect(page.locator(".auth-form")).toHaveCount(0);

      // Still failing: the error comes back rather than a stuck loader.
      const again = page.waitForRequest(ME);
      await error.locator("button").click();
      await again;
      await expect(error).toBeVisible();

      await page.unroute(ME);
      await error.locator("button").click();
      await expect(page.locator(".app-header")).toBeVisible();
      await expect(error).toHaveCount(0);
      await expect(page).toHaveURL(/\/settings$/);
    });
  }

  test("a 401 still shows the login form", async ({ page }) => {
    await login(page);
    await page.route(ME, (route) => route.fulfill({ status: 401, contentType: "application/json", body: '{"error":"unauthorized"}' }));
    await page.goto("/settings");
    await expect(page.locator(".auth-form")).toBeVisible();
    await expect(page.locator(".boot-error")).toHaveCount(0);
  });

  for (const locale of ["en", "de"]) {
    for (const viewport of VIEWPORTS) {
      test(`the error page fits (${locale}, ${viewport.name})`, async ({ browser }) => {
        const context = await browser.newContext({ locale, viewport: { width: viewport.width, height: viewport.height } });
        const page = await context.newPage();
        await page.route(ME, FAILURES["a 502"]);
        await page.goto("/");

        await expect(page.locator(".boot-error")).toBeVisible();
        await expect(page.locator("h1")).toHaveCount(1);
        await expect(page.locator("h1")).not.toHaveText(/^$|bootError/);
        const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
        expect(overflow).toBeLessThanOrEqual(0);
        if (viewport.name !== "desktop") {
          const box = await page.locator(".boot-error button").boundingBox();
          expect(box.height, "retry button height").toBeGreaterThanOrEqual(MIN_TAP_TARGET_PX);
        }
        await context.close();
      });
    }
  }
});
