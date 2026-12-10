'use strict';

// Run from web/: node --test tests/client-icons.test.cjs
//
// 客户端图标/徽章的验收。真实 TSX 经 tests/load-typescript.cjs 在 node:test 里执行：
// 无构建、无浏览器、无新依赖。
//
// 覆盖：
//   1. 31 个品牌 SVG 都存在，id=文件名 stem，src 指向各自的真实路径
//   2. 彩色/单色的显式划分，以及渲染时只有 mono 图标带 dark:invert
//   3. 规范标签 + 原始 UA 都能认，最具体的规则优先（Claude CLI / Copilot / Harness）
//   4. 无品牌图时回退到语义 lucide 图标，未知输入不拼 src
//   5. ClientBadge 优先人话 label、支持只给 ua / 只给 label、两者都空为 null
//   6. humanizeClient 的新增标签，以及短 token / 仓库地址不误判、旧标签不变

const test = require('node:test');
const assert = require('node:assert/strict');
const { existsSync, readdirSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const CLIENTS_DIR = path.join(__dirname, '..', 'public', 'icons', 'clients');

const ICON_IDS = [
    'amp', 'anthropic', 'antigravity', 'cherry-studio', 'claude', 'claude-code', 'cline', 'codex',
    'cursor', 'deepseek', 'gemini', 'gemini-cli', 'github', 'github-copilot', 'goose', 'grok',
    'kilo-code', 'kimi', 'kiro', 'lobechat', 'ollama', 'openai', 'openclaw', 'opencode',
    'qoder', 'qwen', 'roo-code', 'trae', 'vscode', 'windsurf', 'zed',
];

// 彩色徽标（mono:false）与单色黑图标（mono:true）的显式划分。
const COLOR_IDS = [
    'claude-code', 'claude', 'codex', 'gemini-cli', 'gemini', 'cherry-studio',
    'lobechat', 'antigravity', 'kiro', 'amp', 'deepseek', 'qwen',
];
const MONO_IDS = ICON_IDS.filter((id) => !COLOR_IDS.includes(id));

// 与其它 harness 一样把函数型节点立即展开，断言才能看到最终渲染出的 img / lucide 图标。
const renderElement = (type, props) => (typeof type === 'function' ? type(props ?? {}) : { type, props: props ?? {} });
const jsxRuntime = { jsx: renderElement, jsxs: renderElement, Fragment: 'Fragment' };
const lucide = new Proxy({}, { get: (_target, key) => String(key) });

function loadClientIcons() {
    return load('src/lib/client-icons.tsx', {
        'react/jsx-runtime': jsxRuntime,
        'lucide-react': lucide,
        '@/lib/utils': { cn: (...parts) => parts.flat(Infinity).filter(Boolean).join(' ') },
        '@/components/ui/badge': { Badge: 'Badge' },
    });
}
const { resolveClientIcon, ClientIcon, ClientBadge } = loadClientIcons();
const { humanizeClient } = load('src/components/modules/log/humanize.ts');

function findAll(node, predicate, found = []) {
    if (Array.isArray(node)) {
        for (const child of node) findAll(child, predicate, found);
        return found;
    }
    if (!node || typeof node !== 'object') return found;
    if (predicate(node)) found.push(node);
    findAll(node.props?.children, predicate, found);
    return found;
}
function text(node) {
    if (Array.isArray(node)) return node.map(text).join('');
    if (!node || typeof node === 'boolean') return '';
    if (typeof node !== 'object') return String(node);
    return text(node.props?.children);
}
const classes = (node) => String(node?.props?.className ?? '').split(/\s+/).filter(Boolean);

test('31 brand icons: every id maps to its own real svg path', () => {
    assert.equal(ICON_IDS.length, 31, '清单必须正好是 31 个品牌');
    const onDisk = readdirSync(CLIENTS_DIR).filter((name) => name.endsWith('.svg')).map((name) => name.slice(0, -4));
    assert.deepEqual([...onDisk].sort(), [...ICON_IDS].sort(), '图标目录恰好是这 31 个 stem');

    for (const id of ICON_IDS) {
        assert.ok(existsSync(path.join(CLIENTS_DIR, `${id}.svg`)), `${id}.svg 必须存在`);
        const meta = resolveClientIcon(id);
        assert.equal(meta.id, id, `${id} 解析到自己的 id`);
        assert.equal(meta.src, `/icons/clients/${id}.svg`, `${id} 的 src 是真实文件路径`);
        assert.match(meta.src, /^\/icons\/clients\/[a-z0-9-]+\.svg$/);
    }
});

test('mono split: only the hand-picked black icons are inverted in dark mode', () => {
    assert.deepEqual(
        [...COLOR_IDS, ...MONO_IDS].sort(),
        [...ICON_IDS].sort(),
        '彩色 + 单色必须正好覆盖全部 31 个品牌，不漏不重',
    );
    for (const id of COLOR_IDS) assert.equal(resolveClientIcon(id).mono, false, `${id} 是彩色图标`);
    for (const id of MONO_IDS) assert.equal(resolveClientIcon(id).mono, true, `${id} 是单色图标`);

    const color = ClientIcon({ client: 'claude-code', size: 22, className: 'ml-1' });
    assert.equal(color.type, 'img');
    assert.equal(color.props.src, '/icons/clients/claude-code.svg');
    for (const token of ['inline-block', 'shrink-0', 'object-contain', 'ml-1']) {
        assert.ok(classes(color).includes(token), `彩色图标的 className 要带 ${token}`);
    }
    assert.ok(!classes(color).includes('dark:invert'), '彩色图标不许反色');

    const mono = ClientIcon({ client: 'openai' });
    assert.equal(mono.type, 'img');
    assert.equal(mono.props.src, '/icons/clients/openai.svg');
    assert.ok(classes(mono).includes('dark:invert'), '单色图标实际渲染出 dark:invert');
    assert.deepEqual(mono.props.style, { width: 14, height: 14 }, '未传 size 时默认 14');
});

test('brand img is decorative, async-decoded and sized through style', () => {
    const img = ClientIcon({ client: 'cursor', size: 19 });
    assert.equal(img.type, 'img');
    assert.equal(img.props.alt, '', '图片不参与无障碍树');
    assert.equal(img.props['aria-hidden'], 'true');
    assert.equal(img.props.decoding, 'async');
    assert.deepEqual(img.props.style, { width: 19, height: 19 }, '尺寸走 style，不靠 class 猜测');
    assert.equal(resolveClientIcon('cursor').kind, 'ide');
});

test('canonical labels and raw UAs resolve to the same brand; most specific wins', () => {
    const cases = [
        ['Claude CLI', 'claude-code'], ['claude-cli/1.2.3', 'claude-code'],
        ['claude_code/1.2.3', 'claude-code'], ['Claude Code', 'claude-code'], ['Claude', 'claude'], ['claude/0.1', 'claude'],
        ['Codex CLI', 'codex'], ['Codex VS Code', 'codex'], ['codex_cli_rs/0.144.0', 'codex'], ['codex/1.0', 'codex'],
        ['Gemini CLI', 'gemini-cli'], ['geminicli/1.0', 'gemini-cli'], ['gemini-cli/1.0', 'gemini-cli'],
        ['Gemini', 'gemini'], ['google-genai/1.0', 'gemini'],
        ['Cherry Studio', 'cherry-studio'], ['CherryStudio/1.5.2', 'cherry-studio'],
        ['LobeChat', 'lobechat'], ['lobehub/1.0', 'lobechat'],
        ['Roo Code', 'roo-code'], ['Roo-Code/3.1', 'roo-code'], ['roocode/3.1', 'roo-code'],
        ['Kilo Code', 'kilo-code'], ['kilo-code/4.0', 'kilo-code'], ['kilocode/4.0', 'kilo-code'],
        ['OpenCode', 'opencode'], ['open-code/0.9', 'opencode'], ['opencode/0.9', 'opencode'],
        ['OpenClaw', 'openclaw'], ['openclaw/1.0', 'openclaw'],
        ['GitHub Copilot', 'github-copilot'], ['GitHubCopilotChat/0.26.7', 'github-copilot'], ['copilot/1.0', 'github-copilot'],
        ['GitHub', 'github'], ['github-cli/2.4', 'github'],
        ['VS Code', 'vscode'], ['vscode/1.96', 'vscode'], ['code/1.96', 'vscode'], ['Visual Studio Code/1.96', 'vscode'],
        ['Antigravity', 'antigravity'], ['Kiro', 'kiro'], ['Zed', 'zed'], ['Trae', 'trae'],
        ['Amp', 'amp'], ['Goose', 'goose'], ['Qoder', 'qoder'], ['Ollama', 'ollama'],
        ['DeepSeek', 'deepseek'], ['deepseek/1.0', 'deepseek'], ['Qwen', 'qwen'], ['Kimi', 'kimi'], ['Grok', 'grok'],
        ['OpenAI', 'openai'], ['openai-python/1.59', 'openai'],
        ['Anthropic', 'anthropic'], ['anthropic-sdk-python/0.40', 'anthropic'],
        ['Cursor', 'cursor'], ['Cursor/0.45', 'cursor'], ['Windsurf', 'windsurf'], ['Cline', 'cline'],
    ];
    for (const [input, id] of cases) {
        const meta = resolveClientIcon(input);
        assert.equal(meta.id, id, `${input} 应解析成 ${id}，实际 ${meta.id}`);
        assert.equal(meta.src, `/icons/clients/${id}.svg`, `${input} 的 src`);
    }
});

test('fallbacks use semantic lucide glyphs and never invent an svg path', () => {
    const cases = [
        ['Mozilla/5.0 (Windows NT 10.0; Win64; x64)', 'browser', 'Globe'],
        ['Chrome/120.0.0.0', 'browser', 'Globe'], ['Safari/17.2', 'browser', 'Globe'],
        ['Firefox/121.0', 'browser', 'Globe'], ['Edg/120.0', 'browser', 'Globe'], ['Opera/9.80', 'browser', 'Globe'],
        ['Python', 'sdk', 'Code2'], ['python-requests/2.31.0', 'sdk', 'Code2'],
        ['Node.js', 'sdk', 'Code2'], ['node/20.10.0', 'sdk', 'Code2'], ['Go', 'sdk', 'Code2'],
        ['go-http-client/2.0', 'sdk', 'Code2'], ['Java', 'sdk', 'Code2'], ['okhttp/4.12.0', 'sdk', 'Code2'],
        ['SDK', 'sdk', 'Code2'], ['Postman', 'sdk', 'Code2'], ['PostmanRuntime/7.32.3', 'sdk', 'Code2'],
        ['Apifox', 'sdk', 'Code2'], ['Apifox/1.0', 'sdk', 'Code2'],
        ['Continue', 'agent', 'Bot'], ['Continue/1.0', 'agent', 'Bot'],
        ['ChatBox', 'agent', 'Bot'], ['Chatbox/1.9.4', 'agent', 'Bot'],
        ['NextChat', 'agent', 'Bot'], ['NextChat/1.0', 'agent', 'Bot'],
        ['Pi', 'agent', 'Bot'], ['pi/0.1.0', 'agent', 'Bot'],
        ['DSH', 'agent', 'Bot'], ['dsh/0.1.5-rc.2', 'agent', 'Bot'], ['deepseek-harness/0.1.5', 'agent', 'Bot'],
        ['curl', 'tool', 'Terminal'], ['curl/8.4.0', 'tool', 'Terminal'],
        ['wget', 'tool', 'Terminal'], ['wget/1.21', 'tool', 'Terminal'],
        ['API', 'tool', 'Terminal'], ['api/1.0', 'tool', 'Terminal'],
        ['some-internal-tool/1.0', 'unknown', 'Terminal'],
    ];
    for (const [input, kind, glyph] of cases) {
        const meta = resolveClientIcon(input);
        assert.equal(meta.kind, kind, `${input} 的 kind`);
        assert.equal(meta.src, undefined, `${input} 不该拼 svg 路径`);
        const node = ClientIcon({ client: input, size: 18, className: 'shrink-0' });
        assert.equal(node.type, glyph, `${input} 应回退到 ${glyph}，实际 ${node.type}`);
        assert.equal(node.props['aria-hidden'], 'true', `${glyph} 也是装饰性的`);
        assert.equal(node.props.size, 18, `${glyph} 尺寸与品牌图一致`);
        assert.ok(classes(node).includes('inline-block') && classes(node).includes('shrink-0'));
    }
    assert.equal(resolveClientIcon(undefined).id, 'unknown');
    assert.equal(resolveClientIcon('   ').id, 'unknown');
    assert.equal(resolveClientIcon(undefined).src, undefined);
});

test('short tokens and repository urls are not mistaken for brands', () => {
    const falsePositives = [
        'traefik/2.10', 'gooseberry/1.0', 'amplitude/1.0', 'Kirov/1.0',
        'zedge/1.0', 'opencoder/1.0', 'pip/24.0', 'knowledge/1.0',
        'github.com/acme/repo', 'https://github.com/acme/repo',
    ];
    for (const input of falsePositives) {
        const meta = resolveClientIcon(input);
        assert.equal(meta.id, 'unknown', `${input} 不该命中品牌`);
        assert.equal(meta.src, undefined, `${input} 更不该拼出 svg 路径`);
    }
    // DSH 是独立客户端：前缀像 DeepSeek，但不能借用 DeepSeek 品牌图。
    const harness = resolveClientIcon('deepseek-harness/0.1.5-rc.2');
    assert.equal(harness.id, 'agent');
    assert.equal(harness.src, undefined);
    assert.notEqual(harness.id, 'deepseek');
});

test('ClientBadge: human label wins, ua-only and label-only both work, empty gives null', () => {
    const fromUA = ClientBadge({ ua: 'claude-cli/1.2.3' });
    assert.equal(fromUA.type, 'Badge');
    assert.equal(text(fromUA), 'Claude Code', '只给 ua 时按 UA 自己解析出人话名');
    const fromUAIcon = findAll(fromUA, (node) => node.type === 'img')[0];
    assert.ok(fromUAIcon, '徽章里带品牌图标');
    assert.equal(fromUAIcon.props.src, '/icons/clients/claude-code.svg');

    const labelled = ClientBadge({ ua: 'mozilla/5.0 (Macintosh)', label: '自定义浏览器' });
    assert.equal(text(labelled), '自定义浏览器', '传入的人话 label 优先，不被 UA 覆盖');
    assert.equal(findAll(labelled, (node) => node.type === 'Globe').length, 1, '图标仍按 UA 走');

    const labelOnly = ClientBadge({ label: 'CLI 客户端' });
    assert.equal(text(labelOnly), 'CLI 客户端');
    assert.equal(findAll(labelOnly, (node) => node.type === 'Terminal').length, 1, '只有 label 时图标安全回退');

    assert.equal(ClientBadge({}), null, '两者都不给就是 null');
    assert.equal(ClientBadge({ ua: '   ', label: '  ' }), null, '全空白也是 null');
    assert.equal(findAll(ClientBadge({ ua: 'curl/8.4.0' }), (node) => node.type === 'a').length, 0, '不露任何外链');
});

test('ClientBadge stays compact and truncatable with the caller width cap', () => {
    const badge = ClientBadge({ ua: 'curl/8.4.0', label: 'curl', className: 'max-w-[140px]' });
    for (const token of ['min-w-0', 'max-w-full', 'gap-1', 'max-w-[140px]']) {
        assert.ok(classes(badge).includes(token), `徽章要保留 ${token}`);
    }
    const labelNode = findAll(badge, (node) => node.type === 'span' && classes(node).includes('truncate'))[0];
    assert.ok(labelNode, '徽章文本可截断');
    assert.equal(text(labelNode), 'curl');
});

test('humanizeClient learns the new clients without renaming existing labels', () => {
    const additions = [
        ['GeminiCLI/1.0', 'Gemini CLI'], ['gemini-cli/1.0', 'Gemini CLI'],
        ['Kilo-Code/4.0', 'Kilo Code'], ['kilo code/4.0', 'Kilo Code'],
        ['OpenCode/0.9', 'OpenCode'], ['open-code/0.9', 'OpenCode'],
        ['LobeChat/1.0', 'LobeChat'], ['lobehub/1.0', 'LobeChat'],
        ['Zed/0.180', 'Zed'],
        ['GitHub Copilot', 'GitHub Copilot'], ['GitHubCopilotChat/0.26.7', 'GitHub Copilot'], ['copilot/1.0', 'GitHub Copilot'],
        ['Trae/0.1', 'Trae'], ['Antigravity/1.0', 'Antigravity'], ['Kiro/0.1', 'Kiro'],
        ['OpenClaw/1.0', 'OpenClaw'], ['Amp/0.0.3', 'Amp'], ['Goose/1.0', 'Goose'],
        ['Qoder/1.0', 'Qoder'], ['Chatbox/1.9.4', 'ChatBox'], ['NextChat/1.0', 'NextChat'],
        ['PostmanRuntime/7.32.3', 'Postman'], ['Apifox/1.0', 'Apifox'],
    ];
    for (const [ua, label] of additions) {
        assert.equal(humanizeClient(ua), label, `${ua} 应翻成 ${label}`);
    }
});

test('existing humanize labels and unknown-UA url stripping are untouched', () => {
    assert.equal(humanizeClient('claude-cli/1.2.3'), 'Claude CLI');
    assert.equal(humanizeClient('codex_cli_rs/0.144.0'), 'Codex CLI');
    assert.equal(humanizeClient('dsh/0.1.5-rc.2'), 'DSH');
    assert.equal(humanizeClient('Mozilla/5.0 (Windows NT 10.0; Win64; x64)'), '浏览器');
    assert.equal(humanizeClient('curl/8.4.0'), 'curl');
    assert.equal(humanizeClient('vscode/1.96'), 'VS Code');
    assert.equal(humanizeClient('python-requests/2.31.0'), 'Python');

    const stripped = humanizeClient('SomeInternalTool/1.0 (https://github.com/acme/some-internal-tool)');
    assert.ok(stripped.includes('SomeInternalTool'), '识别不出的 UA 保留原名字');
    assert.ok(!stripped.includes('github.com'), '但网址必须剥掉');
});

test('new humanize tokens keep word boundaries (no substring false positives)', () => {
    const untouched = [
        'traefik/2.10', 'gooseberry/1.0', 'amplitude/1.0', 'Kirov/1.0',
        'zedge/1.0', 'opencoder/1.0', 'pip/24.0',
    ];
    for (const ua of untouched) {
        assert.equal(humanizeClient(ua), ua, `${ua} 不该被认成品牌`);
    }
    // 裸仓库地址不是一个客户端：既不能叫 GitHub，也不能把地址原样带进界面。
    assert.equal(humanizeClient('github.com/acme/repo'), undefined);
    assert.notEqual(humanizeClient('https://github.com/acme/repo'), 'GitHub');
});
