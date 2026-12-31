import { type Page } from "@playwright/test";
import { expect, test } from "./fixtures";

type Mock = {
  identities?: { provider: string; email: string; created_at: number }[];
  unlink?: { status: number; json?: Record<string, unknown> };
};

async function mockController(page: Page, mock: Mock = {}) {
  const seen = { unlinks: [] as string[] };
  let identities = mock.identities ?? [
    { provider: "google", email: "ada@example.com", created_at: 1_790_000_000 },
  ];
  await page.route("**/api/v1/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    if (path === "/api/v1/capabilities") {
      await route.fulfill({
        json: {
          mode: "cluster",
          teams: { enabled: true },
          auth: { providers: ["google", "github"] },
        },
      });
    } else if (path === "/api/v1/me") {
      const team = { slug: "ada", display_name: "Ada's space", role: "owner" };
      await route.fulfill({
        json: {
          user: { id: "u1", email: "ada@example.com", name: "Ada" },
          active_team: team,
          memberships: [team],
          invitations: [],
        },
      });
    } else if (path === "/api/v1/me/identities") {
      await route.fulfill({
        json: { identities, providers: ["google", "github"] },
      });
    } else if (
      path.startsWith("/api/v1/me/identities/") &&
      request.method() === "DELETE"
    ) {
      const provider = path.split("/").pop() ?? "";
      seen.unlinks.push(provider);
      if (mock.unlink) {
        await route.fulfill(mock.unlink);
        return;
      }
      identities = identities.filter((id) => id.provider !== provider);
      await route.fulfill({ status: 204 });
    } else if (path === "/api/v1/approvals") {
      await route.fulfill({ json: { approvals: [] } });
    } else {
      await route.fulfill({ json: {} });
    }
  });
  return seen;
}

test("the page lists each provider and explains how accounts work", async ({
  page,
  baseURL,
}) => {
  await page
    .context()
    .addCookies([
      { name: "__Host-sw_csrf", value: "session-csrf", domain: new URL(baseURL ?? "http://127.0.0.1").hostname, path: "/", secure: true },
    ]);
  await mockController(page);
  await page.goto("/account/sign-ins");

  await expect(
    page.getByRole("heading", { name: "Linked sign-ins" }),
  ).toBeVisible();
  await expect(page.getByText("Linked · ada@example.com")).toBeVisible();
  await expect(page.getByText("Not linked")).toBeVisible();
  const link = page.getByRole("button", { name: "Link GitHub" });
  await expect(link).toBeEnabled();
  await expect(
    page.locator("form:has(button:text('Link GitHub'))"),
  ).toHaveAttribute("action", "/auth/github/link");
  await expect(page.getByRole("button", { name: "Unlink" })).toBeDisabled();

  const explain = page.locator("#how-accounts-work");
  await expect(explain).toContainText(
    "Your account holds your sign-in methods and your team memberships.",
  );
  await expect(explain).toContainText(
    "Runs, secrets, credits and machines belong to teams, not to accounts.",
  );
  await expect(explain).toContainText(
    "It doesn't bring anything over from another Sparkwing account.",
  );
  await expect(explain).toContainText(
    "We don't currently offer combining accounts.",
  );
});

test("unlinking needs another method and asks first", async ({ page }) => {
  const seen = await mockController(page, {
    identities: [
      { provider: "google", email: "ada@example.com", created_at: 1 },
      { provider: "github", email: "octo@example.org", created_at: 2 },
    ],
  });
  await page.goto("/account/sign-ins");
  const github = page.locator("li", { hasText: "octo@example.org" });
  let asked = "";
  page.once("dialog", (dialog) => {
    asked = dialog.message();
    return dialog.accept();
  });
  await github.getByRole("button", { name: "Unlink" }).click();
  await expect(page.getByRole("button", { name: "Link GitHub" })).toBeVisible();
  expect(asked).toContain(
    "GitHub App installations you connected stay connected to their teams.",
  );
  expect(seen.unlinks).toEqual(["github"]);
  await expect(page.getByRole("button", { name: "Unlink" })).toBeDisabled();
});

test("an unlink from a stale sign-in asks for a fresh one", async ({
  page,
}) => {
  await mockController(page, {
    identities: [
      { provider: "google", email: "ada@example.com", created_at: 1 },
      { provider: "github", email: "octo@example.org", created_at: 2 },
    ],
    unlink: {
      status: 403,
      json: {
        error: {
          code: "forbidden",
          message: "sign in again",
          details: { reason: "reauth_required" },
        },
      },
    },
  });
  await page.goto("/account/sign-ins");
  page.once("dialog", (dialog) => dialog.accept());
  await page
    .locator("li", { hasText: "octo@example.org" })
    .getByRole("button", { name: "Unlink" })
    .click();
  await expect(page.getByRole("alert").filter({ hasText: /./ })).toContainText(
    "Linking and unlinking need a recent sign-in.",
  );
});

test("a refused link says what happened and what to do", async ({ page }) => {
  await mockController(page);
  await page.goto("/account/sign-ins?refused=identity_linked_elsewhere");
  await expect(
    page.getByText(
      "That sign-in belongs to another Sparkwing account, and accounts cannot be combined. Link a different sign-in.",
    ),
  ).toBeVisible();
  await expect(page).toHaveURL(/\/account\/sign-ins$/);

  await page.goto("/account/sign-ins?refused=%3Cb%3Emade-up%3C%2Fb%3E");
  await expect(
    page.getByText(
      "Linking failed on this server. Try again, and if it keeps failing, contact your Sparkwing administrator.",
    ),
  ).toBeVisible();
  await expect(page.getByText("made-up")).toHaveCount(0);
});

test("a refused invitation says what happened and what to do", async ({ page }) => {
  await page.route("**/api/v1/**", async (route) => {
    const path = new URL(route.request().url()).pathname;
    if (path === "/api/v1/capabilities") {
      await route.fulfill({ json: { mode: "cluster", teams: { enabled: true } } });
    } else if (path === "/api/v1/me") {
      const team = { slug: "ada", display_name: "Ada's space", role: "owner" };
      await route.fulfill({
        json: {
          user: { id: "u1", email: "ada@example.com", name: "Ada" },
          active_team: team,
          memberships: [team],
          invitations: [{ id: "inv-1", team_slug: "acme", team_display_name: "Acme", role: "editor" }],
        },
      });
    } else if (path === "/api/v1/invitations/inv-1/accept") {
      await route.fulfill({
        status: 409,
        json: { error: { code: "conflict", message: "this invitation has expired or was already used", details: { reason: "invitation_closed" } } },
      });
    } else if (path === "/api/v1/approvals") {
      await route.fulfill({ json: { approvals: [] } });
    } else {
      await route.fulfill({ json: {} });
    }
  });
  await page.goto("/invitations?id=inv-1");
  await page.getByRole("button", { name: "Accept" }).click();
  await expect(
    page.getByText("This invitation has expired or was already used. Ask a team owner to send a new one."),
  ).toBeVisible();
});
