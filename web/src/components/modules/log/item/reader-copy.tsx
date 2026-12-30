import { useLocale } from 'next-intl';

const labels = {
    zh_hans: {
        copyPart: '复制这段内容', more: '更多筛选', fields: '请求信息', request: '对话', response: '正文', raw: '已保存原文', copy: '复制完整已保存原文',
        latest: '最新用户输入', history: '历史对话', context: '系统与开发者', definitions: '工具定义',
        call: '工具调用', result: '工具回填', thinking: '推理', refusal: '拒绝', media: '附件',
        definition: '定义', moreItems: '继续展开', read: '按需解析', unavailable: '无法解析为对话',
    },
    zh_hant: {
        copyPart: '複製這段內容', more: '更多篩選', fields: '請求資訊', request: '對話', response: '正文', raw: '已儲存原文', copy: '複製完整已儲存原文',
        latest: '最新使用者輸入', history: '歷史對話', context: '系統與開發者', definitions: '工具定義',
        call: '工具呼叫', result: '工具回填', thinking: '推理', refusal: '拒絕', media: '附件',
        definition: '定義', moreItems: '繼續展開', read: '按需解析', unavailable: '無法解析為對話',
    },
    en: {
        copyPart: 'Copy this part', more: 'More filters', fields: 'Request details', request: 'Conversation', response: 'Content', raw: 'Saved text', copy: 'Copy full saved text',
        latest: 'Latest user input', history: 'History', context: 'System & developer', definitions: 'Tool definitions',
        call: 'Tool call', result: 'Tool result', thinking: 'Reasoning', refusal: 'Refusal', media: 'Attachment',
        definition: 'Definition', moreItems: 'Show more', read: 'Parse on demand', unavailable: 'No readable conversation',
    },
};

export function useReaderText() {
    const locale = useLocale().toLowerCase().replace('-', '_');
    return locale.startsWith('en') ? labels.en : locale === 'zh_hant' || locale === 'zh_tw' ? labels.zh_hant : labels.zh_hans;
}

export function MoreFiltersLabel() {
    return useReaderText().more;
}
