// Build only. Run the printed command on an isolated desktop with existing
// permission. Only a real OS click can select a record in this fixture.
const { execFileSync } = require('node:child_process');
const { mkdirSync, mkdtempSync, writeFileSync } = require('node:fs');
const { tmpdir } = require('node:os');
const { join, resolve } = require('node:path');
const { buildSync } = require('esbuild');

const dir = mkdtempSync(join(tmpdir(), 'termferry-inspection-'));
const assets = join(dir, 'assets');
const mac = (process.env.GOOS || process.platform) === 'darwin';
const contents = join(dir, 'InspectionFixture.app', 'Contents');
const binary = mac ? join(contents, 'MacOS', 'InspectionFixture') : join(dir, 'InspectionFixture.exe');
if (mac) {
  mkdirSync(join(contents, 'MacOS'), { recursive: true });
  writeFileSync(join(contents, 'Info.plist'), `<plist version="1.0"><dict>
    <key>CFBundleExecutable</key><string>InspectionFixture</string>
    <key>CFBundleIdentifier</key><string>local.termferry.inspectionfixture</string>
    <key>CFBundleName</key><string>InspectionFixture</string>
    <key>CFBundlePackageType</key><string>APPL</string>
    <key>CFBundleVersion</key><string>1</string>
  </dict></plist>`);
}
buildSync({
  stdin: { resolveDir: __dirname, loader: 'tsx', contents: `
    import { createRoot } from 'react-dom/client';
    import '../src/style.css';
    import InspectionCenter from '../src/components/InspectionCenter';
    import { ToastProvider } from '../src/components/Toast';
    import { ConfirmationProvider } from '../src/components/ConfirmationDialog';
    import { applyLanguage } from '../src/i18n';
    applyLanguage('zh-CN');
    createRoot(document.getElementById('fixture')).render(<ToastProvider><ConfirmationProvider>
      <InspectionCenter servers={[]} active onOpen={() => {}} />
    </ConfirmationProvider></ToastProvider>);
  ` },
  bundle: true, jsx: 'automatic', outfile: join(assets, 'fixture.js'),
});
writeFileSync(join(assets, 'index.html'), '<!doctype html><meta charset="utf-8"><link rel="stylesheet" href="fixture.css"><div id="fixture"></div><script src="fixture.js" defer></script>');
execFileSync('go', ['build', '-tags', 'production',
  ...(mac ? ['-ldflags', '-extldflags "-framework UniformTypeIdentifiers"'] : []),
  '-o', binary, './internal/inspectionnotify/testdata/desktop'],
  { cwd: resolve(__dirname, '../..'), stdio: 'inherit' });
console.log(`"${binary}" "${assets}"`);
