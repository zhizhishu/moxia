import type { ReactElement } from 'react';
import { Bot, Code2, Globe, Terminal } from 'lucide-react';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';

/**
 * 客户端图标解析：日志卡片、在途请求行、图片/视频任务卡共用一套。
 *
 * 输入既可以是 humanizeClient() 的人话标签（'Claude CLI' / 'VS Code'），也可以是原始
 * User-Agent 前缀（'claude-cli/1.2.3'）。品牌图标是 public/icons/clients 下的静态 SVG，
 * id 就是文件名 stem；没有图的客户端回退到 lucide 语义图标，未知输入不拼 src（避免 404）。
 * 规则全部以 ^ 锚定：UA 尾巴经常挂仓库地址，'github.com/org/repo' 不能被当成品牌 GitHub。
 */
export interface ClientIconMeta {
    id: string;
    label: string;
    src?: string;
    mono?: boolean;
    kind: 'agent' | 'ide' | 'app' | 'tool' | 'browser' | 'sdk' | 'unknown';
}

type ClientKind = ClientIconMeta['kind'];

/** 31 个有品牌 SVG 的客户端。mono=单色黑图标，暗色主题要反色（彩色徽标保持原色）。 */
const BRAND_ICONS = {
    'claude-code': { label: 'Claude Code', mono: false, kind: 'agent' },
    claude: { label: 'Claude', mono: false, kind: 'app' },
    codex: { label: 'Codex', mono: false, kind: 'agent' },
    'gemini-cli': { label: 'Gemini CLI', mono: false, kind: 'agent' },
    gemini: { label: 'Gemini', mono: false, kind: 'sdk' },
    'cherry-studio': { label: 'Cherry Studio', mono: false, kind: 'app' },
    lobechat: { label: 'LobeChat', mono: false, kind: 'app' },
    antigravity: { label: 'Antigravity', mono: false, kind: 'ide' },
    kiro: { label: 'Kiro', mono: false, kind: 'ide' },
    amp: { label: 'Amp', mono: false, kind: 'agent' },
    deepseek: { label: 'DeepSeek', mono: false, kind: 'sdk' },
    qwen: { label: 'Qwen', mono: false, kind: 'sdk' },
    openai: { label: 'OpenAI', mono: true, kind: 'sdk' },
    anthropic: { label: 'Anthropic', mono: true, kind: 'sdk' },
    cursor: { label: 'Cursor', mono: true, kind: 'ide' },
    windsurf: { label: 'Windsurf', mono: true, kind: 'ide' },
    cline: { label: 'Cline', mono: true, kind: 'agent' },
    'roo-code': { label: 'Roo Code', mono: true, kind: 'agent' },
    'kilo-code': { label: 'Kilo Code', mono: true, kind: 'agent' },
    opencode: { label: 'OpenCode', mono: true, kind: 'agent' },
    zed: { label: 'Zed', mono: true, kind: 'ide' },
    vscode: { label: 'VS Code', mono: true, kind: 'ide' },
    'github-copilot': { label: 'GitHub Copilot', mono: true, kind: 'agent' },
    trae: { label: 'Trae', mono: true, kind: 'ide' },
    openclaw: { label: 'OpenClaw', mono: true, kind: 'agent' },
    goose: { label: 'Goose', mono: true, kind: 'agent' },
    qoder: { label: 'Qoder', mono: true, kind: 'ide' },
    ollama: { label: 'Ollama', mono: true, kind: 'tool' },
    github: { label: 'GitHub', mono: true, kind: 'tool' },
    kimi: { label: 'Kimi', mono: true, kind: 'app' },
    grok: { label: 'Grok', mono: true, kind: 'app' },
} as const satisfies Record<string, { label: string; mono: boolean; kind: ClientKind }>;

type BrandID = keyof typeof BRAND_ICONS;

/** 品牌识别，最具体的在前：Claude CLI 先于 Claude、GitHub Copilot 先于 GitHub / VS Code。 */
const BRAND_RULES: Array<[RegExp, BrandID]> = [
    [/^claude[-_ ]?(?:code|cli)\b/i, 'claude-code'],
    [/^(?:codex|openai[-_ ]?codex)/i, 'codex'],
    [/^gemini[-_ ]?cli\b/i, 'gemini-cli'],
    [/^github[-_ ]?copilot|^copilot/i, 'github-copilot'],
    [/^roo[-_ ]?(?:code|cline)\b/i, 'roo-code'],
    [/^roo\b/i, 'roo-code'],
    [/^kilo[-_ ]?code\b/i, 'kilo-code'],
    [/^open[-_ ]?code\b/i, 'opencode'],
    [/^open[-_ ]?claw\b/i, 'openclaw'],
    [/^cherry/i, 'cherry-studio'],
    [/^lobe[-_ ]?(?:chat|hub)\b/i, 'lobechat'],
    [/^(?:gemini|google[-_ ]?gen(?:ai|erativeai))\b/i, 'gemini'],
    [/^antigravity\b/i, 'antigravity'],
    [/^kiro\b/i, 'kiro'],
    [/^zed\b/i, 'zed'],
    [/^windsurf\b/i, 'windsurf'],
    [/^cursor\b/i, 'cursor'],
    [/^cline\b/i, 'cline'],
    [/^trae\b/i, 'trae'],
    [/^amp\b/i, 'amp'],
    [/^goose\b/i, 'goose'],
    [/^qoder\b/i, 'qoder'],
    [/^ollama\b/i, 'ollama'],
    // DeepSeek Harness（DSH）是独立客户端，不能因为前缀相同就被认成 DeepSeek 品牌。
    [/^deepseek(?![-_ ]?harness)/i, 'deepseek'],
    [/^qwen\b/i, 'qwen'],
    [/^kimi\b/i, 'kimi'],
    [/^grok\b/i, 'grok'],
    [/^openai\b/i, 'openai'],
    [/^anthropic\b/i, 'anthropic'],
    [/^github(?![./])/i, 'github'],
    [/^(?:visual[-_ ]?studio[-_ ]?code|vscode|vs[-_ ]?code|code)(?=[/\s;,-]|$)/i, 'vscode'],
    [/^claude\b/i, 'claude'],
];

/** 没有品牌图的客户端按语义回退；id 只用来挑 lucide 图标，不拼 svg 路径。 */
const FALLBACK_RULES: Array<[RegExp, string, string, ClientKind]> = [
    [/^(?:dsh\b|deepseek[-_ ]?harness)/i, 'agent', 'DSH', 'agent'],
    [/^pi(?:[\/_-]|$)/i, 'agent', 'Pi', 'agent'],
    [/^continue\b/i, 'agent', 'Continue', 'agent'],
    [/^chatbox\b/i, 'agent', 'ChatBox', 'agent'],
    [/^(?:nextchat|chatgpt[-_ ]?next[-_ ]?web)\b/i, 'agent', 'NextChat', 'agent'],
    [/^postman/i, 'sdk', 'Postman', 'sdk'],
    [/^apifox/i, 'sdk', 'Apifox', 'sdk'],
    [/^python/i, 'sdk', 'Python', 'sdk'],
    [/^(?:node(?:\.js)?|axios|undici)\b/i, 'sdk', 'Node.js', 'sdk'],
    [/^go\b/i, 'sdk', 'Go', 'sdk'],
    [/^(?:java|okhttp)\b/i, 'sdk', 'Java', 'sdk'],
    [/^sdk\b/i, 'sdk', 'SDK', 'sdk'],
    [/\bmozilla\/|\bbrowser\b|浏览器|\bchrome\/|\bsafari\/|\bfirefox\/|\bedg\/|\bedge\/|\bopera\b|\bopr\//i, 'browser', '浏览器', 'browser'],
    [/^curl\b/i, 'terminal', 'curl', 'tool'],
    [/^wget\b/i, 'terminal', 'wget', 'tool'],
    [/^api\b/i, 'terminal', 'API', 'tool'],
];

const UNKNOWN_ICON: ClientIconMeta = { id: 'unknown', label: '未知客户端', kind: 'unknown' };

export function resolveClientIcon(input?: string): ClientIconMeta {
    const raw = input?.trim();
    if (!raw) return UNKNOWN_ICON;
    for (const [pattern, id] of BRAND_RULES) {
        if (!pattern.test(raw)) continue;
        const brand = BRAND_ICONS[id];
        return { id, label: brand.label, src: `/icons/clients/${id}.svg`, mono: brand.mono, kind: brand.kind };
    }
    for (const [pattern, id, label, kind] of FALLBACK_RULES) {
        if (pattern.test(raw)) return { id, label, kind };
    }
    return UNKNOWN_ICON;
}

/** 回退图标同样是装饰性的（名字由旁边的人话标签承担），尺寸跟品牌图一致。 */
function FallbackGlyph({ id, size, className }: { id: string; size: number; className?: string }): ReactElement {
    const classes = cn('inline-block shrink-0', className);
    if (id === 'browser') return <Globe aria-hidden="true" size={size} className={classes} />;
    if (id === 'sdk') return <Code2 aria-hidden="true" size={size} className={classes} />;
    if (id === 'agent') return <Bot aria-hidden="true" size={size} className={classes} />;
    return <Terminal aria-hidden="true" size={size} className={classes} />;
}

export function ClientIcon({ client, size = 14, className }: { client?: string; size?: number; className?: string }): ReactElement {
    const meta = resolveClientIcon(client);
    if (meta.src) {
        return (
            // eslint-disable-next-line @next/next/no-img-element -- 静态品牌 SVG，next/image 不适用
            <img
                src={meta.src}
                alt=""
                aria-hidden="true"
                decoding="async"
                style={{ width: size, height: size }}
                className={cn('inline-block shrink-0 object-contain', meta.mono && 'dark:invert', className)}
            />
        );
    }
    return <FallbackGlyph id={meta.id} size={size} className={className} />;
}

/**
 * 客户端徽章：调用方传人话 label（humanizeClient 的结果）优先，没有就按 ua 自己解析。
 * 两者都为空才返回 null；文本可截断、不使用任何外链，也不新增翻译键。
 */
export function ClientBadge({ ua, label, className }: { ua?: string; label?: string; className?: string }): ReactElement | null {
    const rawUA = ua?.trim() ?? '';
    const human = label?.trim() ?? '';
    if (!rawUA && !human) return null;
    const meta = resolveClientIcon(rawUA || human);
    const text = human || meta.label;
    return (
        <Badge variant="outline" className={cn('min-w-0 max-w-full gap-1 px-2 py-0 text-[11px] font-normal', className)}>
            <ClientIcon client={rawUA || human} size={12} />
            <span className="min-w-0 truncate">{text}</span>
        </Badge>
    );
}
