'use client';

// ⑤ 拦截反馈卡：选择被拦截的请求回给客户端的口径（HTTP 200 的助手拒答 / HTTP 400 报错）
// 与那句拒绝文案，写进 request_audit 的 block_response_mode / block_message。
// 口径本身在后端（internal/relay/requestaudit/block_response.go）：空值 = 友好拒绝 + 默认文案，
// 写错的值后端整份配置拒收，所以这里只做归一与长度挡板，不替后端猜。
// 图片 / 视频 / MJ / raw 这些入口不看这个设置，一律按错误口径返回——界面只留一行说明。

import { useState } from 'react';
import { useLocale } from 'next-intl';
import {
    DEFAULT_BLOCK_MESSAGE, MAX_BLOCK_MESSAGE_LENGTH, effectiveBlockResponseMode, type BlockResponseMode,
} from '@/api/endpoints/request-audit-guard';
import { Seg } from '@/components/modules/user/components/ui-bits';
import { Surface } from '@/components/ui/surface';
import { Field, inputCls } from './risk-fields';
import { normalizePresetLocale, type PresetLocale } from './rule-presets';
import type { useRiskAuditPage } from './use-risk-audit-page';

type RiskAuditState = ReturnType<typeof useRiskAuditPage>;

type BlockResponseCopy = {
    title: string;
    friendly: string;
    http400: string;
    messageLabel: string;
    mediaNote: string;
};

// 文案跟 locale 走：next-intl 语言包里还没有这组键，卡片自己带三语（不动语言包）。
const COPY: Record<PresetLocale, BlockResponseCopy> = {
    zh_hans: {
        title: '拦截反馈',
        friendly: '友好拒绝（HTTP 200）',
        http400: '报错拦截（HTTP 400）',
        messageLabel: '拒绝提示文案',
        mediaNote: '图片、视频等媒体接口仍按 HTTP 400 返回',
    },
    zh_hant: {
        title: '攔截回饋',
        friendly: '友善拒絕（HTTP 200）',
        http400: '報錯攔截（HTTP 400）',
        messageLabel: '拒絕提示文案',
        mediaNote: '圖片、影片等媒體介面仍按 HTTP 400 回傳',
    },
    en: {
        title: 'Block response',
        friendly: 'Friendly refusal (HTTP 200)',
        http400: 'Error (HTTP 400)',
        messageLabel: 'Refusal message',
        mediaNote: 'Image, video and other media endpoints still return HTTP 400',
    },
};

export function BlockResponseCard({ state }: { state: RiskAuditState }) {
    const locale = normalizePresetLocale(useLocale());
    const copy = COPY[locale];
    const mode = effectiveBlockResponseMode(state.draft);
    const stored = state.draft.block_message ?? '';
    // 输入框本地态跟上草稿的外部变化（保存回刷 / 别人改了设置）：渲染期比上一次的值，不用 effect。
    const [text, setText] = useState(stored);
    const [seenStored, setSeenStored] = useState(stored);
    if (stored !== seenStored) {
        setSeenStored(stored);
        setText(stored);
    }
    // 失焦 / 回车才提交：去空白后与已存值一样就不发保存（空 = 交回后端默认文案）。
    const commit = () => {
        const trimmed = text.trim();
        if (trimmed === stored.trim()) return;
        state.saveBlockResponse({ block_message: trimmed || undefined });
    };

    return (
        <Surface aria-label={copy.title}>
            <h3 className="min-w-0 break-words text-sm font-semibold leading-5">{copy.title}</h3>
            <div role="group" aria-label={copy.title} className="mt-4 flex min-w-0 max-w-full flex-wrap items-center gap-2">
                <Seg
                    value={mode}
                    onChange={(next: BlockResponseMode) => state.saveBlockResponse({ block_response_mode: next })}
                    glide
                    className="w-full min-w-0 max-w-full"
                    itemClassName="min-w-0 whitespace-normal text-center leading-5"
                    options={[
                        { value: 'friendly_refusal', label: copy.friendly },
                        { value: 'http_400', label: copy.http400 },
                    ]}
                />
            </div>
            <div className="mt-4 min-w-0 max-w-full">
                <Field label={copy.messageLabel}>
                    <input
                        value={text}
                        onChange={(event) => setText(event.target.value)}
                        onBlur={commit}
                        onKeyDown={(event) => { if (event.key === 'Enter') event.currentTarget.blur(); }}
                        placeholder={DEFAULT_BLOCK_MESSAGE}
                        maxLength={MAX_BLOCK_MESSAGE_LENGTH}
                        aria-label={copy.messageLabel}
                        className={inputCls}
                    />
                </Field>
            </div>
            {mode === 'friendly_refusal' ? (
                <p className="mt-2 min-w-0 max-w-full break-words text-[11px] leading-5 text-muted-foreground">{copy.mediaNote}</p>
            ) : null}
        </Surface>
    );
}
