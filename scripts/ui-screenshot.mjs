// UI 视觉验证脚本：用 Playwright 渲染前端并截图。
// 运行方式：node scripts/ui-screenshot.mjs
import { chromium } from 'playwright';
import { readFileSync, mkdirSync } from 'fs';
import { dirname, resolve } from 'path';
import { fileURLToPath } from 'url';

const __dirname = dirname(fileURLToPath(import.meta.url));
const root = resolve(__dirname, '..');
const outDir = resolve(root, 'screenshots');
mkdirSync(outDir, { recursive: true });

const mockSource = readFileSync(resolve(root, 'frontend/src/mockBackend.ts'), 'utf8');
const mockCode = mockSource.match(/export const MOCK_BACKEND = `([\s\S]*?)`;/)[1];

const base = process.env.PREVIEW_URL || 'http://localhost:5173';

const browser = await chromium.launch();
const page = await browser.newPage({ viewport: { width: 1360, height: 880 }, deviceScaleFactor: 2 });

// 在任何页面脚本之前注入 mock 后端
await page.addInitScript(mockCode);

async function shot(name, action) {
  if (action) await action();
  await page.waitForTimeout(700);
  await page.screenshot({ path: resolve(outDir, `${name}.png`) });
  console.log(`已保存 ${name}.png`);
}

// 1) 服务器列表 + 详情 + 日志流
await page.goto(base, { waitUntil: 'networkidle' });
await page.getByRole('navigation', { name: '主导航' })
  .getByRole('button', { name: '服务器', exact: true }).click();
await shot('01-overview');

// 2) 选中告警机器
await shot('02-alert-selected', async () => {
  await page.getByText('db-master-01').click();
  await page.waitForTimeout(400);
});

// 3) 密钥管理
await shot('03-keys', async () => {
  await page.getByRole('button', { name: '密钥', exact: true }).click();
  await page.waitForTimeout(500);
});

// 4) 审计日志
await shot('04-audit', async () => {
  await page.getByRole('button', { name: '审计', exact: true }).click();
  await page.waitForTimeout(500);
});

// 5) 设置
await shot('05-settings', async () => {
  await page.getByRole('button', { name: '设置', exact: true }).click();
  await page.waitForTimeout(500);
});

// 6) 添加服务器弹窗
await shot('06-add-server', async () => {
  await page.getByRole('button', { name: '服务器', exact: true }).click();
  await page.waitForTimeout(400);
  await page.getByRole('button', { name: '添加服务器' }).click();
  await page.waitForTimeout(500);
});

// 7) 批量操作弹窗
await shot('07-batch', async () => {
  await page.locator('.modal').getByRole('button', { name: '取消', exact: true }).click();
  await page.getByRole('button', { name: '批量操作', exact: true }).click();
});

await browser.close();
console.log('全部截图完成');
