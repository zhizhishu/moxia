'use client';

import { useEffect, useRef, useState } from 'react';
import { useTheme } from 'next-themes';
import { useReducedMotion } from 'motion/react';
import { FileUp, RotateCcw, Smile } from 'lucide-react';
import { apiClient, API_BASE_URL, apiCredentialsMode, authHeaders } from '@/api/client';
import { SearchableSelect } from '@/components/ui/searchable-select';
import { PET_BASE, petPreference } from './assistant';

// Private, unmodified image files. Nothing is fetched from a third-party CDN.
const formats = {
    apng: 'banned_long blame bug bye_long cherry clear clone coffee compact conflict deadline deploy detached_long dizzy duck error esc fish forcepush hello leak lgtm loop mini-alert mini-enter-sleep mini-enter mini-happy mini-peek-hold mini-peek mini-sleep-peek mini-sleep mini-working notfound offwork overflow overtime passed_long plan proceed right rmrf simple sleep stash subagents team2 team3 thinking todo ultrathink wake works yawn',
    svg: 'drag idle mini-crabwalk mini-idle roam',
    gif: 'banned blame bug bye cherry clear clone coffee compact conflict deadline deploy detached duck error esc fish forcepush hello leak lgtm limit loop notfound offwork overflow overtime passed plan proceed right rmrf simple sleep stash subagents thinking todo ultrathink works',
};
export const media = Object.entries(formats).flatMap(([ext, stems]) => stems.split(' ').map(s => s + '.' + ext));
const label: Record<string, string> = {
    coffee: '喝杯咖啡', idle: '发呆', thinking: '思考', ultrathink: '深度思考', passed_long: '通过',
    bug: '捉虫', hello: '打招呼', drag: '被拎起', roam: '散步', sleep: '小睡', wake: '睡醒', 'mini-happy': '开心',
    'mini-working': '工作中', plan: '计划', 'mini-alert': '提醒', 'mini-idle': '迷你待机', duck: '小黄鸭',
};
const modes = [{ value: 'auto', label: '跟随状态' }, { value: 'still', label: '静态图标' }, ...media.map(value => ({
    value, label: (label[value.split('.')[0]] ?? value.split('.')[0]) + ' · ' + value.split('.')[1].toUpperCase(),
    keywords: value, group: value.endsWith('.gif') ? '贴纸' : '桌宠',
}))];
export function usePetTheme(userID: number, enabled: boolean, activity: string) {
    const [skin, setSkin] = useState(() => {
        const saved = petPreference(userID, 'skin');
        return modes.some(m => m.value === saved) ? saved : 'auto';
    });
    const [revision, setRevision] = useState(0);
    const [unavailable, setUnavailable] = useState(false);
    const [url, setUrl] = useState('');
    const { resolvedTheme } = useTheme();
    const reduce = useReducedMotion();
    const file = skin === 'auto' ? activity : skin;
    const source = (resolvedTheme === 'dark' ? 'dark-' : 'light-') + file;
    const quiet = skin === 'still' || (skin === 'auto' && reduce === true);
    const pool = useRef(new Map<string, string>());
    useEffect(() => {
        const cache = pool.current;
        return () => {
            cache.forEach(item => URL.revokeObjectURL(item));
            cache.clear();
        };
    }, [revision]);
    useEffect(() => {
        if (!enabled || quiet || unavailable || !media.includes(file)) { setUrl(''); return; }
        const cache = pool.current;
        const known = cache.get(source);
        if (known) { setUrl(known); return; }
        const controller = new AbortController();
        apiClient.getBlob(PET_BASE + '/theme/' + source, { signal: controller.signal }).then(blob => {
            if (controller.signal.aborted) return;
            if (!blob.type.startsWith('image/')) throw new Error('missing');
            const next = URL.createObjectURL(blob);
            cache.set(source, next);
            setUrl(next);
            if (cache.size > 10) {
                const first = Array.from(cache.keys())[0];
                URL.revokeObjectURL(cache.get(first)!);
                cache.delete(first);
            }
        }).catch(() => { if (!controller.signal.aborted) setUnavailable(true); });
        return () => controller.abort();
    }, [source, file, enabled, quiet, unavailable, revision]);
    const choose = (value: string) => { setSkin(value); setUnavailable(false); petPreference(userID, 'skin', value); };
    return { url: quiet || unavailable ? '' : url, skin, choose, unavailable, reload() { setUnavailable(false); setRevision(n => n + 1); } };
}

export function ThemeSettings({ theme, reset }: { theme: ReturnType<typeof usePetTheme>; reset: (position?: { x: number; y: number }) => void }) {
    const input = useRef<HTMLInputElement>(null);
    const active = useRef<AbortController | null>(null);
    const [message, setMessage] = useState('');
    const [busy, setBusy] = useState(false);
    useEffect(() => () => active.current?.abort(), []);
    const install = async (file: File) => {
        if (active.current) return;
        if (file.size !== 10130801) { setMessage('请选择配套的 moxia-pet.zip 原文件。'); return; }
        const c = new AbortController();
        active.current = c;
        setBusy(true);
        setMessage('正在安装到本站…');
        try {
            const headers = authHeaders();
            headers.set('Content-Type', 'application/zip');
            const res = await fetch(API_BASE_URL + PET_BASE + '/theme', {
                method: 'POST', credentials: apiCredentialsMode(), signal: c.signal, headers, body: file, redirect: 'error',
            });
            if (!res.ok || !(await res.json()).data?.installed) throw new Error('install failed');
            if (c.signal.aborted) return;
            setMessage('已安装，其他管理员刷新后也能使用。');
            theme.reload();
        } catch {
            if (!c.signal.aborted) setMessage('安装失败，请检查原始贴纸包、上传上限与站点数据目录。');
        } finally { active.current = null; if (!c.signal.aborted) setBusy(false); }
    };
    return <section className="space-y-3 text-sm">
        <div className="flex items-center justify-between gap-2">
            <span className="flex items-center gap-2 font-medium"><Smile className="size-4" />外观</span>
            <button type="button" className="flex min-h-11 items-center gap-1 text-primary" onClick={() => reset()}>
                <RotateCcw className="size-4" />回到右下角
            </button>
        </div>
        <div className="grid grid-cols-4 gap-1 rounded-xl bg-muted p-1" role="group" aria-label="移动桌宠">
            {['左上', '右上', '左下', '右下'].map((label, i) => <button type="button" key={label}
                className="min-h-11 rounded-lg text-xs hover:bg-card" onClick={() => reset({ x: i % 2, y: i > 1 ? 1 : 0 })}>{label}</button>)}
        </div>
        <SearchableSelect ariaLabel="桌宠贴纸" value={theme.skin} onValueChange={theme.choose} options={modes}
            className="min-h-11 w-full" searchPlaceholder="搜索贴纸或文件名" emptyText="没有匹配的贴纸" />
        <p className="text-xs leading-5 text-muted-foreground">{theme.unavailable ? '未读取到本站贴纸，暂用墨匣图标。' : '跟随状态会切换待机、拖动、思考与完成等贴纸。'}随系统切换浅色或深色。</p>
        <input hidden ref={input} type="file" accept=".zip,application/zip" aria-label="选择本站贴纸包" onChange={e => {
            const file = e.target.files?.[0]; e.target.value = ''; if (file) void install(file);
        }} />
        <div className="flex items-center gap-3">
            <button type="button" className="inline-flex min-h-11 items-center gap-2 rounded-xl border px-3" disabled={busy}
                onClick={() => input.current?.click()}><FileUp className="size-4" />安装本站贴纸包</button>
            <button type="button" className="min-h-11 text-primary" onClick={theme.reload} disabled={busy}>重新读取</button>
        </div>
        <p className="text-xs text-muted-foreground" role="status">{message || '选择 moxia-pet.zip 即上传到本站，仅管理员可见。'}</p>
        <div className="border-t pt-3 text-xs leading-5 text-muted-foreground">
            <a className="text-primary underline" href="https://github.com/alwinecor/clawd-stickers" target="_blank" rel="noreferrer">alwinecor / clawd-stickers</a>
            <p>© 2026 alwinecor 及贡献者 · 美术 <a className="underline" target="_blank" rel="noreferrer" href="https://github.com/alwinecor/clawd-stickers/blob/3afca7984c8bf71079be5893bd051d12a2316132/LICENSE-ART">CC BY-NC-SA 4.0</a> · <a className="underline" target="_blank" rel="noreferrer" href="https://github.com/alwinecor/clawd-stickers/blob/3afca7984c8bf71079be5893bd051d12a2316132/LICENSE">代码 MIT</a></p>
            <p>Clawd 角色归 Anthropic，非官方作品。</p>
        </div>
    </section>;
}
