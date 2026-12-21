const { execFileSync } = require('node:child_process');
const { mkdtempSync, readdirSync, rmSync } = require('node:fs');
const { tmpdir } = require('node:os');
const { join, resolve } = require('node:path');

const cwd = resolve(__dirname, '../..');
const temp = mkdtempSync(join(tmpdir(), 'termferry-tests-'));
const binary = join(temp, process.platform === 'win32' ? 'fixture.exe' : 'fixture');
try {
  execFileSync('go', ['test', '-c', '-o', binary, './internal/desktop/database'], { cwd, stdio: 'inherit' });
  const tests = readdirSync(__dirname).filter(file => /^database-.*\.test\.cjs$/.test(file));
  // Each file can launch Chromium and bundle the workspace. Limit contention
  // with the live SQLite tab fixture while keeping its 15 s deadline intact.
  execFileSync(process.execPath, ['--test', '--test-concurrency=3', ...tests.map(file => join(__dirname, file))], {
    cwd, stdio: 'inherit', env: { ...process.env, TERMFERRY_TAB_TEST_BINARY: binary,
      TERMFERRY_LAYOUT: process.env.TERMFERRY_LAYOUT || 'chromium' },
  });
} finally {
  rmSync(temp, { recursive: true, force: true });
}
