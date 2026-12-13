'use client';

// 共用设置中的请求前拦截反馈：选择被拦截的请求回给客户端的口径（HTTP 200 的助手拒答 / HTTP 400 报错）
// 与那句拒绝文案，写进 request_audit 的 block_response_mode / block_message。
// 口径本身在后端（internal/relay/requestaudit/block_response.go）：空值 = 友好拒绝 + 默认文案，
// 写错的值后端整份配置拒收，所以这里只做归一与长度挡板，不替后端猜。
// 图片 / 视频 / MJ / raw 这些入口不看这个设置，一律按错误口径返回——界面只留一行说明。

import { useState } from 'react';
import {
    DEFAULT_BLOCK_MESSAGE, blockMessageTooLong, effectiveBlockResponseMode, type BlockResponseMode,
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
    tooLong: string;
};

// 文案跟 locale 走：next-intl 语言包里还没有这组键，卡片自己带三语（不动语言包）。
const COPY: Record<PresetLocale, BlockResponseCopy> = {
    zh_hans: {
        title: '拦截反馈',
        friendly: '友好拒绝',
        http400: '报错拦截',
        messageLabel: '拦截提示',
        tooLong: '提示超过 500 字，未保存',
        mediaNote: '图片和视频请求仍返回 HTTP 400',
    },
    zh_hant: {
        title: '攔截回饋',
        friendly: '友善拒絕',
        http400: '報錯攔截',
        messageLabel: '攔截提示',
        tooLong: '提示超過 500 字，未儲存',
        mediaNote: '圖片和影片請求仍回傳 HTTP 400',
    },
    en: {
        title: 'Block response',
        friendly: 'Friendly refusal',
        http400: 'Error',
        messageLabel: 'Block message',
        tooLong: 'Not saved. Use 500 characters or fewer.',
        mediaNote: 'Image and video requests still return HTTP 400.',
    },
};

export function blockResponseSummary(state: RiskAuditState) {
    const copy = COPY[normalizePresetLocale(state.locale)];
    return effectiveBlockResponseMode(state.draft) === 'http_400' ? copy.http400 : copy.friendly;
}

export function BlockResponseCard({ state }: { state: RiskAuditState }) {
    const copy = COPY[normalizePresetLocale(state.locale)];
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
    const tooLong = blockMessageTooLong(text.trim());
    const commit = () => {
        const trimmed = text.trim();
        if (trimmed === stored.trim() || tooLong) return;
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
                    itemClassName="min-w-0 flex-col whitespace-nowrap px-1 text-center text-xs leading-5 md:flex-row md:gap-2 md:text-sm"
                    options={[
                        { value: 'friendly_refusal', label: <><span>{copy.friendly}</span><span className="whitespace-nowrap">HTTP 200</span></> },
                        { value: 'http_400', label: <><span>{copy.http400}</span><span className="whitespace-nowrap">HTTP 400</span></> },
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
                        aria-label={copy.messageLabel}
                        aria-invalid={tooLong}
                        className={inputCls}
                    />
                </Field>
                {tooLong ? <p role="alert" className="mt-2 text-xs text-destructive">{copy.tooLong}</p> : null}
            </div>
            {mode === 'friendly_refusal' ? (
                <p className="mt-2 min-w-0 max-w-full break-words text-[11px] leading-5 text-muted-foreground">{copy.mediaNote}</p>
            ) : null}
        </Surface>
    );
}
