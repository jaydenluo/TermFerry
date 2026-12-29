const test = require('node:test');
const assert = require('node:assert/strict');
const { buildSync } = require('esbuild');
const { chromium, webkit } = require('playwright');

test('server migration previews jump chains, proxies and scripts and respects credential selection', async t => {
  const assets = buildSync({
    stdin: { resolveDir: __dirname, loader:'tsx', contents:`
      import {createRoot} from 'react-dom/client';
      import '../src/style.css';
      import Settings from '../src/components/ConfigurationBackupSettings';
      import {applyLanguage} from '../src/i18n';
      applyLanguage('zh-CN');
      const backup = { version:1, groups:[], tasks:[], shortcuts:[], shortcutGroups:[], favorites:{},
        servers:[{id:'hop',alias:'jump'}, {id:'host',alias:'target',proxyAuth:true,
          proxyUrl:'socks5://proxy.invalid:1080',jumpIds:['hop'],startupScript:'echo fixture'}] };
      window.go = {main:{App:{
        PickLocalFile:async ()=>'backup.json',
        ReadConfigurationBackup:async ()=> JSON.stringify({version:2}),
        PreviewEncryptedConfiguration:async ()=>JSON.stringify({...backup,passwordCount:1}),
        ImportEncryptedConfiguration:async (_,__,sections,replace,restore)=>{
          window.imported={sections,replace,restore};
          return {servers:2, serverIds:{}, tasks:0};
        },
        PickSavePath:async ()=>'backup.json',
        GetConfigurationBackup:async ()=>backup,
        SaveConfigurationBackup:async (_,text)=>{window.exported=JSON.parse(text)},
      }}};
      createRoot(document.getElementById('root')).render(<Settings commandLibrary={{groups:[],shortcuts:[]}}
        onCommandLibraryChange={()=>{}} onImported={async()=>{}}/>);
    `}, bundle:true, write:false, outdir:'out', jsx:'automatic',
  }).outputFiles;
  const browser = await (process.env.TERMFERRY_LAYOUT === 'webkit' ? webkit : chromium).launch();
  t.after(()=>browser.close());
  const page = await browser.newPage({viewport:{width:480,height:560}});
  page.setDefaultTimeout(4000);
  await page.setContent('<div id="root"></div>');
  await page.addStyleTag({content:assets.find(f=>f.path.endsWith('.css')).text});
  await page.addScriptTag({content:assets.find(f=>f.path.endsWith('.js')).text});
  const dialog = page.getByRole('dialog');
  await page.getByRole('button',{name:'导出配置备份'}).click();
  await dialog.getByRole('checkbox').uncheck();
  await dialog.getByText(/明文 JSON/).waitFor();
  await dialog.getByRole('button',{name:'导出配置备份'}).click();
  await dialog.waitFor({state:'hidden'});
  const server = await page.evaluate(()=>window.exported.servers[1]);
  assert.deepEqual(server.jumpIds,['hop']);
  assert.equal(server.proxyUrl,'socks5://proxy.invalid:1080');
  await page.getByRole('button',{name:'导入配置备份'}).click();
  await dialog.locator('input[type=password]').fill('fixture-only');
  await dialog.getByRole('button',{name:'解锁配置备份'}).click();
  await dialog.getByText('代理 1 台 · 跳板机链路 1 条 · 初始化脚本 1 个').waitFor();
  await dialog.getByText('核对代理、跳板机顺序和登录凭证来源').click();
  await dialog.getByText('代理设置 · socks5://proxy.invalid:1080').waitFor();
  await dialog.getByText('跳板机 · jump').waitFor();
  await dialog.getByText(/初始化脚本会在新建终端/).click();
  await dialog.getByText('echo fixture').waitFor();
  await dialog.getByRole('checkbox',{name:/随服务器恢复/}).uncheck();
  await dialog.getByText(/未恢复代理凭据/).waitFor();
  await dialog.getByRole('button',{name:'确认导入'}).click();
  await dialog.waitFor({state:'hidden'});
  assert.deepEqual(await page.evaluate(()=>window.imported),
    {sections:{servers:true,groups:true,tasks:true},replace:false,restore:false});
});
