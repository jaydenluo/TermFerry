# AGENTS.md

<!-- VIBE PLAN MANAGED START -->
Before working on a task, read .vibe/instructions.md and the related task file.
When a user asks to add a task to Vibe Plan, follow the confirmation protocol in .vibe/instructions.md.
Update task status, changed files, tests, and remaining issues before reporting completion.
<!-- VIBE PLAN MANAGED END -->

## 下拉控件

- 下拉列表以浮层展开，页面布局、字段和按钮的位置保持原位。浮层须避开自己的触发控件，允许临时覆盖其他区域。
- 优先在触发控件下方展开，下方空间不足时可向上展开。限制列表高度并允许列表内部滚动。新增或修改下拉控件时，验证常规窗口、窄窗口和弹窗底部的展开状态，确保控件可见、可点击。

## Go 目录结构

- 根目录的 Go 文件负责程序入口、资源嵌入和 Wails 应用组装。桌面绑定、原生交互和功能模块放在 `internal/desktop/<模块>`，相关测试与代码放在同一包。
- 新增业务功能时优先归入现有功能包，业务逻辑保留在 service 及对应底层包中。通过根目录的 `App` 组装桌面绑定，并在变更绑定后重新生成 Wails 前端接口。
