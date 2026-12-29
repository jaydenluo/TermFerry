import PageDialog from './PageDialog';
import { diagnostic, t } from '../i18n';
import FileSyncDirection, { getSyncDirection, syncDirectionSettings } from './FileSyncDirection';
import Dropdown from './Dropdown';
import FileSyncDirectoryDialog from './FileSyncDirectoryDialog';
import React, { useRef, useState } from 'react';
import * as api from '../../wailsjs/go/main/App';
import { filesync } from '../../wailsjs/go/models';
import { pickLocalFolder } from '../api';
import type { ServerWithKeys } from '../types';

export type SyncTask = Omit<filesync.Task, 'convertValues'>;
export const newTask = (): SyncTask => ({
  id: '', name: '', left: { serverId: '', path: '' }, right: { serverId: '', path: '' },
  direction: 'right', policy: 'update', transport: 'auto', syncEmptyDirectories: false, include: '', exclude: '', lastRun: '', lastResult: '',
});

export function fileSyncTransportLabel(task: Pick<SyncTask, 'left' | 'right' | 'transport'>) {
  if (!task.left.serverId && !task.right.serverId) return '本机智能复制';
  if (task.transport === 'auto') return '智能传输';
  if (task.transport === 'rsync') return 'rsync 差量传输';
  if (task.transport === 'direct') return '服务器直传';
  if (task.left.serverId && task.right.serverId) return 'SFTP 本机中转';
  return 'SFTP 加速';
}

export default function FileSyncTaskDialog({ task, servers, onClose, onSaved }: {
  task: SyncTask;
  servers: ServerWithKeys[];
  onClose(): void;
  onSaved(task: filesync.Task, close: boolean): void;
}) {
  const [draft, setDraft] = useState(() => ({
    ...task,
    transport: !task.left.serverId && !task.right.serverId ? 'sftp' : task.transport,
    left: task.left.needsLocalPath ? { ...task.left, path: '' } : task.left,
    right: task.right.needsLocalPath ? { ...task.right, path: '' } : task.right,
  }));
  const [pending, setPending] = useState('');
  const [error, setError] = useState('');
  const [browsingSide, setBrowsingSide] = useState<'left' | 'right'>();
  const savedTask = useRef<SyncTask>(task);
  const browseServer = browsingSide && servers.find((server) => server.id === draft[browsingSide].serverId);
  const busy = useRef(false);
  const bothRemote = !!draft.left.serverId && !!draft.right.serverId;
  const bothLocal = !draft.left.serverId && !draft.right.serverId;
  const transport = draft.transport || 'sftp';
  const remoteDestination = draft.direction === 'right' ? draft.right : draft.left;
  const uploadSource = draft.direction === 'right' ? draft.left : draft.right;
  const canBackUp = draft.policy !== 'two-way' && !uploadSource.serverId && !!remoteDestination.serverId;
  const canSave = draft.left.path.trim() && draft.right.path.trim();

  function save(close: boolean) {
    if (!canSave) return;
    void perform(t(close ? '正在保存并关闭…' : '正在保存…'), async () => {
      const input = new filesync.Task({ ...draft, id: savedTask.current.id || draft.id });
      const saved = await api.SaveFileSyncTask(input);
      savedTask.current = { ...saved };
      setDraft({ ...saved });
      onSaved(saved, close);
    });
  }

  async function perform(label: string, run: () => Promise<void>) {
    if (busy.current) return;
    busy.current = true;
    setPending(label);
    setError('');
    try {
      await run();
    } catch (failure) {
      setError(diagnostic(failure));
    } finally {
      busy.current = false;
      setPending('');
    }
  }

  function editEndpoint(side: 'left' | 'right', endpoint: SyncTask['left']) {
    const next = { ...draft, [side]: endpoint };
    const bothRemote = next.left.serverId && next.right.serverId;
    if (!next.left.serverId && !next.right.serverId) {
      next.transport = 'sftp';
    } else if (bothLocal || (next.transport === 'direct' && !bothRemote) || (next.transport === 'rsync' && bothRemote)) {
      next.transport = 'auto';
    }
    setDraft(next);
  }

  function endpointEditor(side: 'left' | 'right') {
    const endpoint = draft[side];
    const title = side === 'left' ? t("左侧") : t("右侧");
    const twoWay = draft.policy === 'two-way';
    const source = side === 'left' ? draft.direction === 'right' : draft.direction === 'left';
    return (
      <fieldset className="sync-endpoint" disabled={!!pending}>
        <legend>{title}{!twoWay && (source ? " · " + t("源目录") : " · " + t("目标目录"))}</legend>
        <label className="field">
          <span className="field-label">{title}{t("位置")}</span>
          <Dropdown className="input" value={endpoint.serverId} onValueChange={(value) => editEndpoint(side, { serverId: value, path: '' })}>
            <option value="">{t("本机")}</option>
            {endpoint.serverId && !servers.some((server) => server.id === endpoint.serverId) && <option value={endpoint.serverId}>{t("主机已移除")}</option>}
            {servers.map((server) => <option value={server.id} key={server.id}>{server.alias} · {server.host}</option>)}
          </Dropdown>
        </label>
        <div className="sync-path">
          <label className="field">
            <span className="field-label">{title}{t("目录")}</span>
            <input className="input mono" placeholder={endpoint.serverId ? '/srv/project' : t("本机绝对路径")} value={endpoint.path}
              onChange={(event) => editEndpoint(side, { ...endpoint, path: event.target.value, needsLocalPath: false })} />
            {!endpoint.serverId && task[side].needsLocalPath && (
              <span className="field-hint">{t("备份中的本机目录为 {0}。请指定当前机器上的目录。", task[side].path)}</span>
            )}
          </label>
          <button type="button" className="btn btn-ghost"
            disabled={!!endpoint.serverId && !servers.some((server) => server.id === endpoint.serverId)}
            onClick={() => {
              if (endpoint.serverId) {
                setBrowsingSide(side);
                return;
              }
              void perform(t("选择目录"), async () => {
                const path = await pickLocalFolder();
                if (path) editEndpoint(side, { ...endpoint, path, needsLocalPath: false });
              });
            }}>{t("浏览")}</button>
        </div>
      </fieldset>
    );
  }

  return (
    <><PageDialog className="modal sync-task-dialog" aria-labelledby="sync-task-dialog-title" onCancel={(event) => {
      event.preventDefault();
      if (!busy.current) onClose();
    }}>
      <form onSubmit={(event) => {
        event.preventDefault();
        save(true);
      }}>
        <header className="modal-head">
          <h2 className="modal-title" id="sync-task-dialog-title">{task.id ? t("编辑任务") : t("新建任务")}</h2>
        </header>
        <div className="modal-body sync-content">
          <label className="field">
            <span className="field-label">{t("任务名称")}</span>
            <input className="input" value={draft.name} autoFocus placeholder={t("可留空，保存时按源目录 → 目标目录命名")}
              disabled={!!pending} onChange={(event) => setDraft({ ...draft, name: event.target.value })} />
          </label>
          <div className="sync-endpoints">
            {endpointEditor('left')}
            <FileSyncDirection value={getSyncDirection(draft)} disabled={!!pending}
              onChange={(direction) => setDraft((current) => ({ ...current, ...syncDirectionSettings(current, direction) }))} />
            {endpointEditor('right')}
          </div>
          {draft.policy === 'two-way' ? (
            <p className="field-hint sync-direction-help">{t("同步两侧各自的修改。同名文件首次不一致或两侧都修改时，由你选择保留的版本。删除需单独确认。")}</p>
          ) : <fieldset className="sync-choice-group" disabled={!!pending} aria-describedby="sync-policy-help">
            <legend className="field-label">{t("策略")}</legend>
            <div className="sync-choice-row">
              {[
                { value: 'update', label: '增量更新' },
                { value: 'mirror', label: '文件镜像' },
              ].map(({ value, label }) => (
                <label className="sync-choice" key={value}>
                  <input type="radio" name="sync-policy" value={value} checked={draft.policy === value}
                    onChange={() => setDraft({ ...draft, policy: value })} />
                  {t(label)}
                </label>
              ))}
            </div>
            <span className="field-hint" id="sync-policy-help">{draft.policy === 'mirror' ? t("覆盖有差异的文件。目标侧独有文件需在预览中勾选后才会删除。") : t("复制缺失文件，更新源侧较新的文件，保留目标侧独有文件。")}</span>
          </fieldset>}
          {draft.policy === 'mirror' && <label className="field">
            <span className="checkbox-inline">
              <input type="checkbox" checked={!!draft.deleteTargetOnly} disabled={!!pending}
                onChange={(event) => setDraft({ ...draft, deleteTargetOnly: event.target.checked })} />
              {t('预览时自动勾选目标侧独有文件删除')}
            </span>
            <span className="field-hint">{t('仍会在预览中列出删除项，并在同步前要求确认。')}</span>
          </label>}
          <label className="field">
            <span className="checkbox-inline">
              <input type="checkbox" checked={!!draft.syncEmptyDirectories} disabled={!!pending}
                onChange={(event) => setDraft({ ...draft, syncEmptyDirectories: event.target.checked })} />
              {t("同步空文件夹")}
            </span>
            <span className="field-hint">{t("将源端的空文件夹列入预览，并按过滤规则创建目标端缺少的文件夹。")}</span>
          </label>
          {canBackUp && <label className="field">
            <span className="checkbox-inline">
              <input type="checkbox" checked={!!draft.backupBeforeOverwrite} disabled={!!pending}
                onChange={(event) => setDraft({ ...draft, backupBeforeOverwrite: event.target.checked })} />
              {t('覆盖前备份远程文件')}
            </span>
            <span className="field-hint">{t('旧版本保存在本机，可在此任务的覆盖备份记录中恢复。')}</span>
          </label>}
          <section className="sync-options" aria-labelledby="sync-transport-title">
            <h2 id="sync-transport-title">{t("传输方式")}</h2>
            {bothLocal ? (
              <p className="field-hint">
                <strong>{t("本机智能复制")}</strong>{' · '}
                {t("根据磁盘类型、文件数量和大小自动调整并发与分块。同卷支持文件克隆时优先使用克隆。")}
              </p>
            ) : <>
              <fieldset className="sync-choice-group" aria-labelledby="sync-transport-title"
                aria-describedby="sync-transport-help" disabled={!!pending}>
                <div className="sync-choice-row">
                  {[
                    { value: 'auto', label: '智能传输' },
                    { value: 'sftp', label: fileSyncTransportLabel({ ...draft, transport: 'sftp' }) },
                    { value: 'rsync', label: 'rsync 差量传输', reason: bothRemote ? t("rsync 差量传输要求至少一侧为本机目录。") : undefined },
                    { value: 'direct', label: '服务器直传（rsync）', reason: !bothRemote ? t("服务器直传要求左右两侧都选择远程服务器。") : undefined },
                  ].map(({ value, label, reason }) => (
                    <div className="sync-transport-choice" key={value} tabIndex={reason ? 0 : undefined}
                      aria-describedby={reason ? `sync-transport-${value}-reason` : undefined}>
                      <label className="sync-choice">
                        <input type="radio" name="sync-transport" value={value} checked={transport === value}
                          disabled={!!reason} onChange={() => setDraft({ ...draft, transport: value })} />
                        {t(label)}
                      </label>
                      {reason && (
                        <span className="sync-transport-reason" id={`sync-transport-${value}-reason`} role="tooltip">
                          {reason}
                        </span>
                      )}
                    </div>
                  ))}
                </div>
                <span className="field-hint" id="sync-transport-help">
                  {transport === 'auto'
                    ? bothRemote
                      ? t("同一服务器优先内部复制。跨服务器尝试用已有 SSH 密钥直传，不可用时自动通过本机中转。")
                      : t("根据延迟和文件大小调整并发。同目录小文件可打包传输，大文件覆盖优先尝试 rsync，不可用时自动使用 SFTP。")
                    : transport === 'direct'
                    ? t("适合两台远程主机之间同步。文件由源主机直接发到目标主机，已有文件可按数据块更新。两台主机都需安装 rsync 3.x，且源主机能用 SSH 密钥登录目标主机。")
                    : transport === 'rsync'
                      ? t("适合反复同步只改动一部分的大文件。目标侧已有文件时会复用相同的数据块，新文件会完整传输。本机与远程主机需安装 rsync 3.x，传输复用软件已认证的 SSH 连接。")
                      : t("适合日常同步，无需安装 rsync。大文件分块流水写入，多个小文件并行传输。两台远程主机之间的文件会经本机中转。")}
                </span>
              </fieldset>
              {(transport === 'auto' || transport === 'sftp') && (
                <p className="field-hint">{t("单向 SFTP 大文件传输中断后，可在本次会话中点「重试未完成项」续传。续传完成后会校验文件内容。")}</p>
              )}
            </>}
          </section>
          <section className="sync-options" aria-labelledby="sync-filters-title">
            <h2 id="sync-filters-title">{t("过滤规则")}</h2>
            <p className="field-hint">{t("左右两侧各自从所选目录开始匹配，切换同步方向时沿用同一套规则。每行写一条，目录之间用")}{' '}<code>/</code>{' '}{t("分隔。规则不区分大小写，匹配的是相对路径，不要填写本机盘符或远程绝对路径。")}</p>
            <div className="sync-filter-fields">
              <label className="field">
                <span className="field-label">{t("包含")}</span>
                <textarea className="input mono" rows={3} value={draft.include} placeholder="**/*.pdf" disabled={!!pending}
                  aria-describedby="sync-include-help"
                  onChange={(event) => setDraft({ ...draft, include: event.target.value })} />
                <span className="field-hint" id="sync-include-help">{t("留空时允许所有文件参与比较。填写后，命中任意一条包含规则即可参与比较。")}</span>
              </label>
              <label className="field">
                <span className="field-label">{t("排除")}</span>
                <textarea className="input mono" rows={3} value={draft.exclude} placeholder={'.git/**\n**/*.log'} disabled={!!pending}
                  aria-describedby="sync-exclude-help"
                  onChange={(event) => setDraft({ ...draft, exclude: event.target.value })} />
                <span className="field-hint" id="sync-exclude-help">{t("命中任意一条排除规则就跳过，即使也命中包含规则。留空时跳过这一步。")}</span>
              </label>
            </div>
            <dl className="sync-filter-examples field-hint" aria-label={t("过滤规则示例")}>
              <dt><code>docs/README.md</code></dt>
              <dd>{t("只匹配同步根目录下的这一个文件。")}</dd>
              <dt><code>*.pdf</code></dt>
              <dd><code>*</code>{' '}{t("可匹配零个或多个字符。这里仅匹配根目录的 PDF。")}</dd>
              <dt><code>report-?.csv</code></dt>
              <dd><code>?</code>{' '}{t("匹配一个字符，例如")}{' '}<code>report-1.csv</code>。</dd>
              <dt><code>**/*.pdf</code></dt>
              <dd><code>**</code>{' '}{t("可跨目录匹配。这里包括根目录和所有子目录的 PDF。")}</dd>
              <dt><code>**/node_modules/**</code></dt>
              <dd>{t("写在「排除」里，跳过任意层级的")}{' '}<code>node_modules</code>{' '}{t("及其内容。")}</dd>
              <dt><code>{'*.{jpg,png,gif}'}</code></dt>
              <dd>{t("花括号表示多个选择，等同于分别写三条后缀规则。")}</dd>
              <dt><code>build-[0-9].zip</code></dt>
              <dd>{t("方括号匹配一个字符，支持 [abc] 和排除字符的 [!0-9]。")}</dd>
              <dt><code>cache/</code></dt>
              <dd>{t("末尾的 / 表示目录本身。用于排除时会连同内容一起跳过；若要包含整个目录，请写 cache/**。")}</dd>
            </dl>
            <div className="sync-filter-guide" role="note">
              <strong>{t("推荐写法")}</strong>
              <span>{t("包含留空表示全部文件。需要白名单时先写包含规则，再用排除规则排掉缓存、日志和依赖目录。排除优先级更高，即使同一项同时命中包含，也会被跳过。")}</span>
              <span>{t("TermFerry 使用相对路径、包含与排除两组规则。排除目录会连同内容一起跳过，规则不区分大小写，并支持 **、字符组和花括号。")}</span>
              <span>{t("注意：规则只决定参与比较和同步的范围，镜像模式不会删除过滤范围外的目标文件。保存任务后可先点“比较并预览”检查命中结果。")}</span>
            </div>
          </section>
          {error && <div role="alert" className="alert alert-error">{error}</div>}
        </div>
        <footer className="modal-footer">
          <button type="button" className="btn btn-ghost" disabled={!!pending} onClick={onClose}>{t("取消")}</button>
          <button type="button" className="btn btn-ghost" disabled={!!pending || !canSave}
            onClick={() => save(false)}>{pending && pending !== t('正在保存并关闭…') ? pending : t('仅保存')}</button>
          <button type="submit" className="btn btn-primary" disabled={!!pending || !canSave}>
            {pending === t('正在保存并关闭…') ? pending : t('保存并关闭')}
          </button>
        </footer>
      </form>
    </PageDialog>
    {browsingSide && browseServer && (
      <FileSyncDirectoryDialog server={browseServer} initialPath={draft[browsingSide].path}
        onClose={() => setBrowsingSide(undefined)}
        onSelect={(path) => {
          editEndpoint(browsingSide, { ...draft[browsingSide], path, needsLocalPath: false });
          setBrowsingSide(undefined);
        }} />
    )}</>
  );
}
