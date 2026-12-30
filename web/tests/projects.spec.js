import { test, expect } from "@playwright/test";
import { randomUUID } from "node:crypto";
const key = "green-agent.console.token";
const click = (p, name) => p.getByRole("button", { name, exact: true }).click();
async function account(page) {
  const data = {
    username: "测试用户",
    email: randomUUID() + "@example.org",
    password: "console-test-123",
  };
  expect(
    (await page.request.post("/api/v1/auth/register", { data })).status(),
  ).toBe(201);
  const response = await page.request.post("/api/v1/auth/login", { data });
  expect(response.status()).toBe(200);
  return (await response.json()).token;
}
async function switchTo(page, token) {
  await page.evaluate(([k, t]) => localStorage.setItem(k, t), [key, token]);
}

test("project CRUD, ownership and active task conflict", async ({ page }) => {
  test.skip(process.env.GREEN_AUTH_E2E !== "1", "requires disposable API");
  await page.setViewportSize({ width: 390, height: 850 });
  await page.goto("/");
  const alice = await account(page),
    bob = await account(page);
  await switchTo(page, alice);
  await page.goto("/#projects");
  await page.reload();
  await expect(page.getByText(/暂无项目/)).toBeVisible();
  await click(page, "新建项目");
  await page.getByLabel("项目名称").fill("   ");
  await click(page, "保存项目");
  await expect(page.getByRole("alert")).toContainText("不能为空");
  await page.getByLabel("项目名称").fill("山茶");
  await page
    .getByLabel("仓库地址", { exact: false })
    .fill("https://example.org/tea.git");
  const created = page.waitForResponse(
    (r) => r.url().endsWith("/projects") && r.request().method() === "POST",
  );
  await click(page, "保存项目");
  const { id } = await (await created).json();
  await expect(page.getByText("默认分支：main")).toBeVisible();
  await click(page, "编辑项目");
  await page.getByLabel("项目名称").fill("春茶");
  await page.getByLabel("默认分支").fill("dev");
  await click(page, "保存项目");
  await expect(page.getByText("默认分支：dev")).toBeVisible();
  await page.reload();
  await page.getByLabel("搜索项目").fill("missing");
  await expect(page.getByText("没有匹配的项目")).toBeVisible();
  await page.getByLabel("搜索项目").fill("dev");
  await page.getByText("春茶").click();
  await expect(page.getByText("默认分支：dev")).toBeVisible();
  await click(page, "删除项目");
  await click(page, "取消");
  await expect(page.getByText("春茶")).toBeVisible();
  const url = "/api/v1/projects/" + id;
  await switchTo(page, bob);
  await page.reload();
  await expect(page.getByText(/暂无项目/)).toBeVisible();
  for (const method of ["GET", "PATCH", "DELETE"])
    expect(
      (
        await page.request.fetch(url, {
          method,
          headers: { Authorization: "Bearer " + bob },
          data: { name: "other" },
        })
      ).status(),
    ).toBe(404);
  await switchTo(page, alice);
  await page.reload();
  await page.getByText("春茶").click();
  await click(page, "删除项目");
  await click(page, "确认删除");
  await expect(page.getByText(/暂无项目/)).toBeVisible();
  await page.reload();
  await expect(page.getByText(/暂无项目/)).toBeVisible();
  const headers = { Authorization: "Bearer " + alice };
  const busy = await page.request.post("/api/v1/projects", {
    headers,
    data: { name: "运行中" },
  });
  const busyId = (await busy.json()).id;
  expect(
    (
      await page.request.post("/api/v1/projects/" + busyId + "/tasks", {
        headers,
        data: { prompt: "test", idempotency_key: randomUUID() },
      })
    ).status(),
  ).toBe(201);
  await click(page, "刷新列表");
  await page.getByText("运行中", { exact: true }).click();
  await click(page, "删除项目");
  await click(page, "确认删除");
  await expect(page.getByRole("alert")).toContainText("活动任务");
});

test("late project list cannot replace another account; 401 signs out", async ({
  page,
  context,
}) => {
  const tab = await context.newPage();
  await tab.goto("/");
  await switchTo(tab, "alice");
  await page.route("**/auth/me", (route) =>
    route.fulfill({
      json: {
        user: {
          id: route.request().headers().authorization.slice(7),
          username: "user",
        },
        expires_at: new Date(Date.now() + 360000).toISOString(),
      },
    }),
  );
  let release, arrive;
  const gate = new Promise((resolve) => {
      release = resolve;
    }),
    ready = new Promise((resolve) => {
      arrive = resolve;
    });
  await page.route("**/projects", async (route) => {
    const name = route.request().headers().authorization.slice(7);
    if (name === "alice") {
      arrive();
      await gate;
    }
    await route.fulfill({
      json: {
        projects: [
          { name, id: name, default_branch: "main", repository_url: "" },
        ],
      },
    });
  });
  await page.goto("/#projects");
  await ready;
  await switchTo(tab, "bob");
  await expect(page.getByText("bob")).toBeVisible();
  const response = page.waitForResponse("**/projects");
  release();
  await (await response).finished();
  await expect(page.locator(".projects strong")).toHaveText("bob");
  await page.route("**/projects", (route) => route.fulfill({ status: 401 }));
  await click(page, "刷新列表");
  await expect(page.locator("h1")).toHaveText("欢迎回来");
});
