import { useEffect, useId, useRef, useState } from 'react';
import { GetDockerInstallation, GetDockerMirrors, InstallDocker, SetDockerMirrors } from '../../wailsjs/go/main/App';
import { diagnostic, t } from '../i18n';
import type { WorkspaceInfo } from '../types';

const actionLabels: Record<string, string> = {
  install: '安装 Docker 和 Compose',
  compose: '安装 Compose',
  start: '启动 Docker',
};

const defaultMirrors = [
  'https://docker.m.daocloud.io/',
  'https://docker.1panel.live/',
  'https://mirror.ccs.tencentyun.com/',
];

function parseMirrorJSON(value: string): string[] | undefined {
  try {
    const parsed: unknown = JSON.parse(value);
    if (Array.isArray(parsed) && parsed.every((item) => typeof item === 'string' && item.trim())) {
      return parsed.map((item: string) => item.trim());
    }
  } catch {
    // Keep incomplete JSON in the editor while the user types.
  }
  return undefined;
}

export default function DockerInstallDialog({ info, onClose }: { info: WorkspaceInfo; onClose(): void }) {
  const dialog = useRef<HTMLDialogElement>(null);
  const mirrorEditorId = useId();
  const [status, setStatus] = useState<Awaited<ReturnType<typeof GetDockerInstallation>>>();
  const [request, setRequest] = useState(0);
  const [checking, setChecking] = useState(true);
  const [mirrorRequest, setMirrorRequest] = useState(0);
  const [readingMirrors, setReadingMirrors] = useState(true);
  const [replaceDraft, setReplaceDraft] = useState(false);
  const [operation, setOperation] = useState<'install' | 'mirrors'>();
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [mirrorError, setMirrorError] = useState('');
  const [savedMirrors, setSavedMirrors] = useState<string[] | null>();
  const [mirrorJSON, setMirrorJSON] = useState('[]');
  const busy = checking || readingMirrors || !!operation;

  function loadMirrors(addresses: string[] | null) {
    setSavedMirrors(addresses);
    setMirrorJSON(JSON.stringify(addresses ?? defaultMirrors, null, 2));
  }

  useEffect(() => {
    if (dialog.current && !dialog.current.open) dialog.current.showModal();
  }, []);

  useEffect(() => {
    let active = true;
    void GetDockerInstallation(info.workspaceId).then((installed) => {
      if (active) setStatus(installed);
    }).catch((failure) => {
      if (active) {
        setStatus(undefined);
        setError(diagnostic(failure));
      }
    }).finally(() => {
      if (active) setChecking(false);
    });
    return () => { active = false; };
  }, [info.workspaceId, request]);

  useEffect(() => {
    let active = true;
    void GetDockerMirrors(info.workspaceId).then((configured) => {
      if (!active) return;
      loadMirrors(configured ?? null);
      if (mirrorRequest > 0) setNotice(configured == null
        ? t("服务器尚未配置镜像源，已填入默认地址。")
        : t("已获取服务器镜像源"));
    }).catch((failure) => {
      if (active) setMirrorError(diagnostic(failure));
    }).finally(() => {
      if (active) setReadingMirrors(false);
    });
    return () => { active = false; };
  }, [info.workspaceId, mirrorRequest]);

  function refresh() {
    setError('');
    setNotice('');
    setChecking(true);
    setRequest((current) => current + 1);
  }

  function readMirrors() {
    setReplaceDraft(false);
    setMirrorError('');
    setNotice('');
    setReadingMirrors(true);
    setMirrorRequest((current) => current + 1);
  }

  async function submit(applyMirrors: boolean) {
    if (busy || (applyMirrors && !addresses)) return;
    setReplaceDraft(false);
    setError('');
    setNotice('');
    const installFirst = !applyMirrors || needsInstall;
    setOperation(installFirst ? 'install' : 'mirrors');
    try {
      if (installFirst) setStatus(await InstallDocker(info.workspaceId));
      if (applyMirrors && addresses) {
        setOperation('mirrors');
        loadMirrors((await SetDockerMirrors(info.workspaceId, addresses)) ?? []);
        const updated = await GetDockerInstallation(info.workspaceId).catch(() => undefined);
        if (updated) setStatus(updated);
        setNotice(t("Docker 镜像源已生效"));
      } else {
        setNotice(t("Docker 和 Compose 已通过检查。"));
      }
    } catch (failure) {
      setError(diagnostic(failure));
      setStatus(await GetDockerInstallation(info.workspaceId).catch(() => undefined));
    } finally {
      setOperation(undefined);
    }
  }

  const action = status && !status.blocker && actionLabels[status.action];
  const addresses = parseMirrorJSON(mirrorJSON);
  const changed = savedMirrors !== undefined && JSON.stringify(addresses) !== JSON.stringify(savedMirrors);
  const draftEdited = savedMirrors !== undefined &&
    JSON.stringify(addresses) !== JSON.stringify(savedMirrors ?? defaultMirrors);
  const needsInstall = status?.action === 'install';
  const canApply = !!status && (needsInstall ? !!action : !!status.engineVersion);

  return (
    <dialog ref={dialog} className="file-action-dialog docker-install-dialog" aria-label={t("安装 Docker")}
      onCancel={(event) => { event.preventDefault(); if (!operation) onClose(); }}>
      <header className="modal-head">
        <h2 className="modal-title">{t("安装 Docker")}</h2>
        <button type="button" className="btn btn-ghost btn-sm" disabled={!!operation} onClick={onClose}>{t("关闭")}</button>
      </header>
      <div className="modal-body codex-install-body">
        <div className="codex-install-target"><code>{info.user}@{info.host}</code></div>
        {status && (
          <dl className="docker-install-status">
            <dt>{t("服务器系统")}</dt><dd>{status.system}</dd>
            <dt>Docker Engine</dt><dd>{status.engineVersion || t("未安装")}</dd>
            <dt>Docker Compose</dt><dd>{status.composeVersion || t("未安装")}</dd>
            <dt>{t("Docker 服务")}</dt><dd>{status.running ? t("运行中") : t("未运行")}</dd>
          </dl>
        )}
        {action && !busy && status?.action !== 'start' && <p className="hint">{t("将通过服务器的软件包管理器安装。")}</p>}
        {status?.blocker && <p className="alert alert-error" role="alert">{t(status.blocker)}</p>}
        {status?.running && !status.userAccess && <p className="hint">{t("Docker 服务正在运行。当前 SSH 用户无法访问 Docker 套接字。")}</p>}
        <section className="docker-mirrors">
          <div className="docker-mirror-heading">
            <label htmlFor={mirrorEditorId}>{t("Docker Hub 镜像源")}</label>
            <button type="button" className="btn btn-ghost btn-sm" disabled={busy}
              onClick={() => draftEdited ? setReplaceDraft(true) : readMirrors()}>
              {readingMirrors ? t("获取中…") : t("获取")}
            </button>
          </div>
          {replaceDraft && (
            <div className="docker-mirror-heading">
              <p className="hint">{t("重新获取将替换未保存的镜像源。")}</p>
              <button type="button" className="btn btn-ghost btn-sm" onClick={() => setReplaceDraft(false)}>{t("取消")}</button>
              <button type="button" className="btn btn-ghost btn-sm" disabled={busy} onClick={readMirrors}>{t("重新获取")}</button>
            </div>
          )}
          {savedMirrors !== undefined && <>
            <textarea id={mirrorEditorId} className="input docker-mirror-json" rows={5} value={mirrorJSON} disabled={busy} spellCheck={false} autoCapitalize="off"
              aria-label={t("镜像源 JSON")} aria-invalid={!addresses}
              onChange={(event) => { setMirrorJSON(event.target.value); setReplaceDraft(false); setNotice(''); }} />
            {addresses
              ? <p className="hint">{t("每行填写一个带双引号的地址，用逗号分隔。[] 表示直连 Docker Hub。")}</p>
              : <p className="alert alert-error" role="alert">{t("请输入有效的 JSON 数组，每项为非空地址字符串。")}</p>}
            {changed && addresses && <p className="hint">{needsInstall
              ? t("点击确定后会安装 Docker 并应用所选镜像源。")
              : t("应用镜像源会重启 Docker，运行中的容器可能短暂中断。")}</p>}
          </>}
          {mirrorError && <p className="alert alert-error" role="alert">{mirrorError}</p>}
        </section>
        {checking && <p className="hint" role="status">{t("正在检测 Docker…")}</p>}
        {operation === 'install' && <p className="hint" role="status">{t("正在安装或启动 Docker，请保持 SSH 连接…")}</p>}
        {operation === 'mirrors' && <p className="hint" role="status">{t("正在应用 Docker 镜像源…")}</p>}
        {notice && <p role="status">{notice}</p>}
        {error && <p className="alert alert-error docker-install-error" role="alert">{error}</p>}
        <div className="page-actions">
          <button type="button" className="btn btn-ghost" disabled={busy} onClick={refresh}>{t("刷新")}</button>
          {action && !(needsInstall && changed) && <button type="button" className={changed ? 'btn btn-ghost' : 'btn btn-primary'} disabled={busy}
            onClick={() => void submit(false)}>{t(action)}</button>}
          {changed && <button type="button" className="btn btn-primary" disabled={busy || !canApply || !addresses}
            onClick={() => void submit(true)}>{t("确定")}</button>}
        </div>
      </div>
    </dialog>
  );
}
