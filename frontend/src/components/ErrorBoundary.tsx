import { t } from '../i18n';
import React from 'react';

type Props = { children: React.ReactNode };
type State = { error: Error | null; info: string };

/**
 * 全局错误边界。
 *
 * 背景：React 在渲染期抛出异常时会卸载整棵组件树，
 * 结果就是「窗口还在、内容全白」——用户完全看不到任何线索。
 * 这里把异常捕获下来，直接显示在界面上（错误信息 + 堆栈 + 重载按钮），
 * 保证任何渲染错误都变成可读信息，而不是一个空白窗口。
 */
export default class ErrorBoundary extends React.Component<Props, State> {
  constructor(props: Props) {
    super(props);
    this.state = { error: null, info: '' };
  }

  static getDerivedStateFromError(error: Error): Partial<State> {
    return { error };
  }

  componentDidCatch(error: Error, info: React.ErrorInfo) {
    this.setState({ info: info.componentStack ?? '' });
    // 同时输出到控制台，便于在 wails dev 终端里定位
    console.error(t("[渲染异常]"), error, info.componentStack);
  }

  render() {
    const { error, info } = this.state;
    if (!error) return this.props.children;

    return (
      <div className="error-screen">
        <div className="error-card">
          <div className="error-title">{t("界面渲染出错")}</div>
          <div className="error-msg">{error.message || String(error)}</div>
          {info && <pre className="error-stack">{info.trim()}</pre>}
          <button className="btn btn-primary" onClick={() => window.location.reload()}>
            {t("重新加载界面")}
          </button>
        </div>
      </div>
    );
  }
}
