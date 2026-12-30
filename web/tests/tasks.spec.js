import { test, expect } from "@playwright/test";
import { randomUUID } from "node:crypto";
const click = (page, name) =>
  page.getByRole("button", { name, exact: true }).click();
const key = "green-agent.console.token";
test("real task replay, project navigation, filtering and cancellation", async ({
  page,
}) => {
  test.skip(process.env.GREEN_AUTH_E2E !== "1", "requires a disposable API");
  await page.setViewportSize({ width: 390, height: 850 });
  const data = {
    username: "测试用户",
    email: randomUUID() + "@example.org",
    password: "console-test-123",
  };
  expect(
    (await page.request.post("/api/v1/auth/register", { data })).status(),
  ).toBe(201);
  const { token } = await (
    await page.request.post("/api/v1/auth/login", { data })
  ).json();
  const headers = { Authorization: "Bearer " + token };
  await page.goto("/#tasks");
  await page.evaluate(([k, t]) => localStorage.setItem(k, t), [key, token]);
  await page.reload();
  await page.getByText("前往项目管理").waitFor();
  for (const name of ["茶园", "另一项目"])
    expect(
      (
        await page.request.post("/api/v1/projects", {
          headers,
          data: { name, default_branch: "dev" },
        })
      ).status(),
    ).toBe(201);
  await page.getByText("前往项目管理").click();
  await page.getByText("茶园", { exact: true }).click();
  await click(page, "查看任务");
  await expect(page.getByText("此项目暂无任务")).toBeVisible();
  await expect(page.locator(".demo")).toHaveCount(0);
  await click(page, "新建任务");
  await expect(page.getByLabel("分支", { exact: true })).toHaveValue("dev");
  await page.getByLabel("任务描述").fill("  ");
  await click(page, "提交任务");
  await expect(page.getByRole("status")).toContainText("请填写");
  await page.getByLabel("任务描述").fill("检查茶园🌱");
  await page.getByLabel("模型").fill("example");
  await page.getByLabel("最大步数").fill("12");
  let original;
  await page.route(
    "**/projects/*/tasks",
    async (route) => {
      const response = await route.fetch();
      expect(response.status()).toBe(201);
      original = await response.json();
      await route.abort();
    },
    { times: 1 },
  );
  await click(page, "提交任务");
  await expect(page.getByRole("status")).toContainText("未确认");
  await page.getByLabel("任务描述").fill("changed");
  await click(page, "提交任务");
  await expect(page.getByRole("status")).toContainText("内容已改变");
  await page.getByLabel("任务描述").fill("检查茶园🌱");
  const result = page.waitForResponse("**/projects/*/tasks");
  await click(page, "提交任务");
  expect(await (await result).json()).toEqual(original);
  await expect(page.locator("h2")).toHaveText("检查茶园🌱");
  await expect(page.getByText(/模型：example/)).toContainText("12");
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(
    390,
  );
  page.once("dialog", (d) => d.accept());
  await click(page, "取消任务");
  await expect(page.getByText(/已取消 · dev/)).toBeVisible();
  await click(page, "返回列表");
  await expect(page.locator(".task-line")).toHaveCount(1);
  await page.getByLabel("任务状态").selectOption("pending");
  await expect(page.getByText("没有匹配的任务")).toBeVisible();
  await page.getByLabel("任务状态").selectOption("cancelled");
  await page.getByLabel("搜索任务").fill("茶园");
  await page.locator(".task-line").click();
  await expect(page.getByText("任务 ID：" + original.task_id)).toBeVisible();
  await page.getByLabel("所属项目").selectOption({ index: 0 });
  await expect(page.getByText("此项目暂无任务")).toBeVisible();
});
test("old list cannot replace selected project and task 401 signs out", async ({
  page,
}) => {
  await page.addInitScript((k) => localStorage.setItem(k, "demo"), key);
  await page.route("**/auth/me", (r) =>
    r.fulfill({
      json: {
        user: { id: "test", username: "user" },
        expires_at: new Date(Date.now() + 360000).toISOString(),
      },
    }),
  );
  await page.route("**/projects", (r) =>
    r.fulfill({
      json: {
        projects: [
          { id: "a", name: "A" },
          { id: "b", name: "B" },
        ],
      },
    }),
  );
  let release, started;
  const gate = new Promise((res) => (release = res)),
    ready = new Promise((res) => (started = res));
  await page.route("**/projects/a/tasks", async (r) => {
    started();
    await gate;
    await r.fulfill({ json: { tasks: [] } });
  });
  await page.route("**/projects/b/tasks", (r) =>
    r.fulfill({
      json: {
        tasks: [{ title: "new", id: "item", status: "pending", branch: "dev" }],
      },
    }),
  );
  await page.goto("/#tasks");
  await ready;
  await page.getByLabel("所属项目").selectOption("b");
  await expect(page.locator(".task-line")).toContainText("new");
  const old = page.waitForResponse("**/projects/a/tasks");
  release();
  await (await old).finished();
  await expect(page.locator(".task-line")).toContainText("new");
  await page.route("**/tasks/item", (r) => r.fulfill({ status: 401 }));
  await page.locator(".task-line").click();
  await expect(page.locator("h1")).toHaveText("欢迎回来");
});
