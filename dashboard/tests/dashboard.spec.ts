import { expect, test } from "@playwright/test";
import { readFile } from "node:fs/promises";

test("local admin can manage keys, memberships, and role grants", async ({
  page,
}) => {
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  const code = await readFile("test-results/access.secret", "utf8");
  const key = await readFile("test-results/public-key.txt", "utf8");
  await page.goto("/");
  await expect(
    page.getByRole("heading", { name: "Welcome to swarm-fs" }),
  ).toBeVisible();
  await page.locator("#access-code").fill("wrong-code");
  await page.getByRole("button", { name: "Open dashboard" }).click();
  await expect(page.locator("#login-error")).toContainText("not valid");
  await page.locator("#access-code").fill(code);
  await page.getByRole("button", { name: "Open dashboard" }).click();
  await expect(
    page.getByRole("heading", { name: "Access, under control." }),
  ).toBeVisible();
  await page.screenshot({
    path: "test-results/overview-desktop.png",
    fullPage: true,
  });

  await page
    .getByRole("button", { name: "Access explorer", exact: true })
    .click();
  await page.getByLabel("Identity", { exact: true }).selectOption("bob");
  await page.getByLabel("Mounted path", { exact: true }).fill("/frontend/src");
  await page.getByLabel("Operation", { exact: true }).selectOption("write");
  await page.getByRole("button", { name: "Check access", exact: true }).click();
  await expect(
    page.getByRole("heading", { name: "Access denied", exact: true }),
  ).toBeVisible();

  await page
    .getByRole("button", { name: "Identities", exact: false })
    .first()
    .click();
  await page.getByRole("button", { name: "Add identity", exact: true }).click();
  await page.getByLabel("Identity name", { exact: true }).fill("review-agent");
  await page.getByLabel("SSH public keys", { exact: true }).fill(key);
  await page.getByLabel("frontend-developer", { exact: true }).check();
  await page.getByRole("button", { name: "Add to draft", exact: true }).click();
  await expect(page.locator("#draft-count")).toContainText(
    "1 unpublished change",
  );
  await page
    .getByRole("button", { name: "Review changes", exact: false })
    .click();
  await expect(
    page.getByRole("heading", { name: "Review access changes" }),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Apply changes", exact: false })
    .click();
  await expect(page.locator("#draft-bar")).toBeHidden();
  await expect(
    page.locator("#page-content").getByText("review-agent", { exact: true }),
  ).toBeVisible();
  await expect(page.locator("#toast")).toContainText("Policy saved");

  await page
    .getByRole("button", { name: "Roles & permissions", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit frontend-developer", exact: true })
    .click();
  await page.locator("[data-mode]").selectOption("read");
  await page
    .getByRole("button", { name: "Save to draft", exact: false })
    .click();
  await page
    .getByRole("button", { name: "Review changes", exact: false })
    .click();
  await page
    .getByRole("button", { name: "Apply changes", exact: false })
    .click();
  await expect(page.locator("#draft-bar")).toBeHidden();
  await page
    .getByRole("button", { name: "Access explorer", exact: true })
    .click();
  await page
    .getByLabel("Identity", { exact: true })
    .selectOption("review-agent");
  await page.getByLabel("Mounted path", { exact: true }).fill("/frontend");
  await page.getByLabel("Operation", { exact: true }).selectOption("write");
  await page.getByRole("button", { name: "Check access", exact: true }).click();
  await expect(
    page.getByRole("heading", { name: "Access denied", exact: true }),
  ).toBeVisible();
  await page.getByLabel("Operation", { exact: true }).selectOption("read");
  await page.getByRole("button", { name: "Check access", exact: true }).click();
  await expect(
    page.getByRole("heading", { name: "Access permitted", exact: true }),
  ).toBeVisible();

  await page
    .getByRole("button", { name: "Message board", exact: true })
    .click();
  await expect(page.getByText("A place to work together.")).toBeVisible();
  const message = '<script>alert("literal text")</script> Plan for the team';
  await page.getByLabel("New message", { exact: true }).fill(message);
  await page
    .getByRole("button", { name: "Post message", exact: false })
    .click();
  await expect(
    page.locator(".board-message-body").filter({ hasText: message }),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Reply in thread", exact: false })
    .click();
  await page
    .getByLabel("Reply to this thread")
    .fill("Acknowledged. Stop after this task.");
  await page.getByRole("button", { name: "Send reply", exact: false }).click();
  await expect(page.locator("#board-thread-messages")).toContainText(
    "Acknowledged.",
  );
  await page.getByRole("button", { name: "Close thread", exact: true }).click();
  await page
    .getByRole("button", { name: "Create channel", exact: true })
    .click();
  await page.getByLabel("Channel name", { exact: true }).fill("build-updates");
  await page
    .locator("#editor-dialog")
    .getByRole("button", { name: "Create channel", exact: true })
    .click();
  await expect(page.locator("#board-channel-title")).toHaveText(
    "# build-updates",
  );
  await page.locator('[data-channel="general"]').click();
  await expect(page.locator("#board-feed .board-message-body")).toContainText(
    "Plan for the team",
  );
  await page.screenshot({
    path: "test-results/message-board-desktop.png",
    fullPage: true,
  });

  await page
    .getByRole("button", { name: "Authentication", exact: true })
    .click();
  await expect(
    page.getByRole("heading", { name: "Approved public keys", exact: true }),
  ).toBeVisible();
  await expect(page.getByText("Browser SSO", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Overview", exact: true }).click();
  await page.setViewportSize({ width: 390, height: 844 });
  await page.screenshot({
    path: "test-results/overview-mobile.png",
    fullPage: true,
  });
  expect(
    await page.evaluate(() => ({
      width: innerWidth,
      scroll: document.documentElement.scrollWidth,
    })),
  ).toEqual({ width: 390, scroll: 390 });
  expect(errors).toEqual([]);
  await page.setViewportSize({ width: 1440, height: 1000 });
  await page.getByRole("button", { name: "Sign out", exact: true }).click();
  await expect(
    page.getByRole("heading", { name: "Welcome to swarm-fs" }),
  ).toBeVisible();
});
