import { test, expect } from "@playwright/test";
import { randomUUID } from "node:crypto";
const key = "green-agent.console.token";
const click = (page, name) =>
  page.getByRole("button", { name, exact: true }).click();
const heading = (page, name) => expect(page.locator("h1")).toHaveText(name);

test("mobile gate and UTF-8 password bounds", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 850 });
  await page.goto("/#projects");
  await heading(page, "欢迎回来");
  await click(page, "还没有账号？创建一个");
  await page.getByLabel("用户名").fill("用户");
  await page.getByLabel("邮箱").fill("user@example.com");
  for (const password of ["short", "绿".repeat(25)]) {
    await page.getByLabel("密码").fill(password);
    await click(page, "创建账号");
    await expect(page.getByRole("status")).toContainText("8 至 72 字节");
  }
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(
    390,
  );
});

test("retry preserves credentials; revocation clears them", async ({
  page,
}) => {
  let state = "offline";
  await page.route("**/api/v1/auth/me", (route) => {
    if (state === "offline") return route.abort();
    if (state === "revoked") return route.fulfill({ status: 401 });
    return route.fulfill({
      json: {
        user: { id: "alice", username: "Alice", email: "alice@example.org" },
        expires_at: new Date(Date.now() + 3600000).toISOString(),
      },
    });
  });
  await page.goto("/#tasks");
  await page.evaluate((k) => localStorage.setItem(k, "demo"), key);
  await page.reload();
  await expect(page.getByText(/无法验证会话/)).toBeVisible();
  state = "ok";
  await click(page, "重新连接");
  await heading(page, "任务列表");
  state = "revoked";
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await heading(page, "欢迎回来");
  await expect(page.getByRole("status")).toContainText("会话已失效");
  expect(
    await page.evaluate((k) => localStorage.getItem(k) === null, key),
  ).toBe(true);
});

test("registration, deep link, recovery and shared logout against Go API", async ({
  page,
  context,
}) => {
  test.skip(
    process.env.GREEN_AUTH_E2E !== "1",
    "requires a disposable API database",
  );
  const email = randomUUID() + "@example.org";
  await page.goto("/#approvals");
  await heading(page, "欢迎回来");
  await expect(page.locator(".demo")).toHaveCount(0);
  await click(page, "还没有账号？创建一个");
  await page.getByLabel("用户名").fill("测试账号");
  await page.getByLabel("邮箱").fill(email);
  const password = page.getByLabel("密码");
  await password.fill("console-test-123");
  await click(page, "创建账号");
  await expect(page.getByRole("status")).toHaveText("账号已创建，请登录");
  await click(page, "还没有账号？创建一个");
  await click(page, "创建账号");
  await expect(page.getByRole("status")).toHaveText("该邮箱已注册");
  await click(page, "已有账号？返回登录");
  await password.fill("incorrect-password");
  await click(page, "登录");
  await expect(page.getByRole("status")).toHaveText("邮箱或密码不正确");
  await password.fill("console-test-123");
  await click(page, "登录");
  await heading(page, "审批中心");
  await expect(page.locator(".account")).toHaveText("测试账号");
  await expect(page.locator(".demo")).toHaveText("演示数据");
  await page.reload();
  await heading(page, "审批中心");
  await expect(page).toHaveURL(/#approvals$/);
  const tab = await context.newPage();
  await tab.goto("/#projects");
  await heading(tab, "项目管理");
  const response = tab.waitForResponse((r) => r.url().endsWith("/auth/logout"));
  await click(tab, "退出登录");
  expect((await response).status()).toBe(204);
  await heading(page, "欢迎回来");
  await heading(tab, "欢迎回来");
  await page.reload();
  await heading(page, "欢迎回来");
});
