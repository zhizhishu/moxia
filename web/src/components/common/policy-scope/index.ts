// 策略范围公共入口（Redact / 提示词规则 / 风控审查共用）：
//   - scope-logic.ts：纯逻辑（模式归一、放行判定、一键增删、矩阵真值、摘要、残留清理）；
//   - PlanMatrixGrid.tsx：整方案快捷卡矩阵（新方案自动出现，绝不硬编码档名）；
//   - PlanChannelScopePicker.tsx：分段条 + 矩阵 + 高级精准配置 + 摘要的完整选择器（纯 props 驱动）。
// 组件都带 'use client'，纯逻辑文件零依赖：这个 barrel 只做转出，不引入任何运行时行为。

export * from './scope-logic';
export * from './PlanMatrixGrid';
export * from './PlanChannelScopePicker';
export type { PlanChannelScopeCopy } from './ScopeSide';
