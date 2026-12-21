// Optional real-browser extension of overview_smoke.py. Only the loopback
// monitor uses a temporary, self-signed certificate.
import assert from "node:assert/strict";
import { pathToFileURL } from "node:url";

const [base, region] = process.argv.slice(2);
for (const url of [base, region]) assert.equal(new URL(url).hostname, "127.0.0.1");
const { chromium } = await import(pathToFileURL(process.env.PLAYWRIGHT_MODULE).href);
const browser = await chromium.launch({ headless: true, executablePath: process.env.BROWSER_EXECUTABLE });
try {
  const page = await browser.newPage({ ignoreHTTPSErrors: true, viewport: { width: 1440, height: 960 } });
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await page.goto(region);
  await page.locator("#node-list a[data-value=name]").waitFor();
  // Each page shows the pace it is served at: two seconds from a monitor, and
  // from the Overview the one-second push interval overview_smoke.py sets.
  const pace = page.locator("#snapshot-refresh-seconds");
  assert.equal(await pace.textContent(), "2");
  const filters = page.locator("#node-group-filter");
  assert.equal(await filters.isVisible(), false);
  assert.equal(await page.locator("#node-list [data-value=groups]").isVisible(), false);

  await page.goto(base);
  await filters.getByRole("button", { name: /地域 日本/ }).waitFor();
  assert.deepEqual(await filters.locator("button").allTextContents(), ["全部", "香港", "日本", "美国"]);
  assert.equal(await pace.textContent(), "1");
  const links = page.locator("#node-list a[data-value=name]:visible");
  assert.equal(await links.count(), 3);
  await filters.getByRole("button", { name: /地域 日本/ }).click();
  assert.deepEqual(await links.allTextContents(), ["Demo-2"]);
  await page.reload();
  await page.locator("#node-list a[data-value=name]:visible", { hasText: "Demo-2" }).waitFor();
  assert.equal(await links.count(), 1);
  const history = page.waitForResponse(
    (response) => response.url().includes("/api/public/v1/nodes/2000000001/history?") && response.ok(),
  );
  await links.click();
  assert.equal((await (await history).json()).node_id, "2000000001");
  assert.equal(await pace.textContent(), "1");
  assert.equal(await page.locator("#node-detail [data-value=groups]").textContent(), "日本");
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(base);
  await filters.getByRole("button", { name: /全部节点/ }).click();
  assert.equal(await links.count(), 3);
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
  assert.deepEqual(errors, []);
  console.log("PASS desktop and mobile region filters, node link and history");
} finally {
  await browser.close();
}
