import { test, expect } from "@playwright/test";
for (const width of [1440, 390])
  test("console " + width, async ({ page }) => {
    await page.setViewportSize({ width, height: 850 });
    await page.route("**/api/v1/auth/me", (route) =>
      route.fulfill({
        json: {
          user: { id: "demo", username: "测试用户", email: "test@example.org" },
          expires_at: new Date(Date.now() + 3600000).toISOString(),
        },
      }),
    );
    await page.addInitScript(() =>
      localStorage.setItem("green-agent.console.token", "demo"),
    );
    await page.route("**/api/v1/projects", (route) =>
      route.fulfill({ json: { projects: [] } }),
    );
    await page.goto("/");
    await expect(page.getByText("演示数据")).toBeVisible();
    expect(await page.evaluate(() => document.body.scrollWidth)).toBe(width);
    await page.getByRole("searchbox").fill("SSE");
    await expect(page.locator("button.row")).toHaveCount(1);
    await page.locator("button.row").click();
    await expect(page.getByRole("dialog")).toBeVisible();
    await page.keyboard.press("Escape");
    await page.getByText("查看待审批").click();
    await expect(page.locator("button.row")).toHaveCount(1);
    if (width < 900) await page.getByLabel("打开导航").click();
    await page.getByRole("link", { name: "项目管理" }).click();
    await expect(page.getByText(/暂无项目/)).toBeVisible();
    await expect(page.locator("button.row,.demo")).toHaveCount(0);
    expect(await page.evaluate(() => document.body.scrollWidth)).toBe(width);
    await page.goBack();
    await expect(page.locator("h1")).toHaveText("审批中心");
  });
