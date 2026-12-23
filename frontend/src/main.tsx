import { applyLanguage, readLanguagePreference, t } from './i18n';
import React from 'react'
import {createRoot} from 'react-dom/client'
import './style.css'
import App from './App'
import ErrorBoundary from './components/ErrorBoundary'
import { applyTheme, readTheme } from './theme'
import { OnFileDrop } from '../wailsjs/runtime/runtime'

const container = document.getElementById('root')
applyTheme(readTheme())
applyLanguage(readLanguagePreference())

// Wails has one native drop listener for the whole window, including all open workspaces.
if (typeof (window as Window & { runtime?: { OnFileDrop?: unknown } }).runtime?.OnFileDrop === 'function') {
    OnFileDrop((x, y, paths) => {
        const target = document.elementFromPoint(x, y)?.closest('[data-upload-directory]');
        if (target && paths.length) {
            target.dispatchEvent(new CustomEvent('termferry:local-upload-drop', { bubbles: true, detail: paths }));
        }
    }, false);
}

// 兜底：把未捕获异常输出到控制台，避免留下无法解释的白屏
window.addEventListener('error', (e) => {
    console.error(t("[全局错误]"), e.error ?? e.message)
})
window.addEventListener('unhandledrejection', (e) => {
    console.error(t("[未处理的 Promise 异常]"), e.reason)
})

const root = createRoot(container!)

root.render(
    <React.StrictMode>
        <ErrorBoundary>
            <App/>
        </ErrorBoundary>
    </React.StrictMode>
)
