// 审查方法渠道/模型选择的纯状态逻辑（Fusion 16:20 高-3 修复的可测试内核）：
// 换渠道只更新草稿并清空模型，渠道+模型选齐才允许持久化——首次从空配置打开
// OpenAI 审查时，绝不能把半填值交给保存校验（前端拦死/后端回退都会把下拉弄没）。
//
// 纯函数不依赖 React：npm test（tests/*.test.cjs）直接测它。

export type MethodPick = { channel_id: number; model: string };

/** 换渠道的结果：模型只在「新渠道也有同名模型」时保留，否则清空等人工再选。 */
export function pickChannelDraft(current: MethodPick, channelID: number, channelModels: string[]): MethodPick {
    const model = channelModels.includes(current.model) ? current.model : '';
    return { channel_id: channelID, model };
}

/** 选模型的结果：原样采用（模型候选本来就来自己选渠道）。 */
export function pickModelDraft(current: MethodPick, model: string): MethodPick {
    return { ...current, model };
}

/** 选齐判定：渠道与模型都填了才算完整体，只有完整体允许落库。 */
export function pickComplete(pick: MethodPick): boolean {
    return pick.channel_id > 0 && pick.model.trim() !== '';
}

/** 换渠道/选模型后该不该立刻持久化：完整体才 save，半填只更新草稿。 */
export function shouldPersist(pick: MethodPick): boolean {
    return pickComplete(pick);
}
