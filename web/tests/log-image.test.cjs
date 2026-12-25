const test = require('node:test');
const assert = require('node:assert/strict');

const { load } = require('./load-typescript.cjs');

// 「真实出站请求体」图片占位符：解析与渲染契约。
// 后端格式见 internal/relay/log_image_capture.go，两边必须对得上——
// 一旦对不上，详情页就只剩一串看不懂的方括号，而且不会报任何错。

const HASH = 'a'.repeat(32) + '0123456789abcdef0123456789abcdef';
const HASH2 = 'b'.repeat(32) + 'fedcba9876543210fedcba9876543210';

function loadParser() {
    return load('src/components/modules/log/log-image.ts');
}

function loadRender() {
    return load('src/components/modules/log/LogImagePlaceholder.tsx', {
        'next-intl': { useTranslations: () => (key) => `t:${key}` },
        'lucide-react': { Ban: 'Ban' },
        './LogImageChip': { LogImageChip: 'LogImageChip' },
    });
}

test('认出已保存图片的占位符', () => {
    const { parseLogMediaPlaceholder } = loadParser();
    const p = parseLogMediaPlaceholder(`[image: image/png, 245KB, id=${HASH}]`);
    assert.deepEqual(p, { kind: 'saved', mime: 'image/png', size: '245KB', hash: HASH, raw: `[image: image/png, 245KB, id=${HASH}]` });
});

test('认出带原因和不带原因的 omitted 占位符', () => {
    const { parseLogMediaPlaceholder } = loadParser();
    const withReason = parseLogMediaPlaceholder('[image omitted: image/png, 12MB, too large]');
    assert.equal(withReason.kind, 'omitted');
    assert.equal(withReason.media, 'image');
    assert.equal(withReason.reason, 'too large');
    for (const reason of ['too many images', 'request image limit reached', 'save queue full']) {
        assert.equal(parseLogMediaPlaceholder(`[image omitted: image/jpeg, 9MB, ${reason}]`).reason, reason);
    }
    const legacy = parseLogMediaPlaceholder('[audio omitted: audio/wav, 3KB]');
    assert.equal(legacy.media, 'audio');
    assert.equal(legacy.reason, null);
});

test('不是占位符的字符串一律不认（包括伪造的、残缺的、大写哈希）', () => {
    const { parseLogMediaPlaceholder } = loadParser();
    for (const value of [
        'hello',
        `[image: image/png, 245KB, id=${HASH.slice(0, 63)}]`,
        `[image: image/png, 245KB, id=${HASH.toUpperCase()}]`,
        `[image: image/png, 245KB, id=${HASH}`,
        `看这里 [image: image/png, 245KB, id=${HASH}]`,
        `[image: <script>, 1KB, id=${HASH}]`,
        '[image omitted: image/png, 12MB, because reasons]',
        42,
        null,
        undefined,
    ]) {
        assert.equal(parseLogMediaPlaceholder(value), null, `should reject ${String(value)}`);
    }
});

test('纯文本视图：把占位符切出来，其余文字原样', () => {
    const { splitSavedImagePlaceholders, containsSavedImagePlaceholder } = loadParser();
    const text = `{"data":"[image: image/png, 2KB, id=${HASH}]","t":"x"}\n...[truncated: 99 bytes total]`;
    const segs = splitSavedImagePlaceholders(text);
    assert.equal(segs.length, 3);
    assert.deepEqual(segs[0], { type: 'text', text: '{"data":"' });
    assert.equal(segs[1].type, 'image');
    assert.equal(segs[1].placeholder.hash, HASH);
    assert.equal(segs[2].text, '","t":"x"}\n...[truncated: 99 bytes total]');
    assert.equal(segs.map((s) => s.type === 'text' ? s.text : s.placeholder.raw).join(''), text, '拼回去必须与原文一字不差');
    assert.equal(containsSavedImagePlaceholder(text), true);
    assert.equal(containsSavedImagePlaceholder(text), true, '全局正则的 lastIndex 不能让第二次调用失灵');
    // 截在占位符中间的那张认不出来，当文字显示。
    const cut = `{"data":"[image: image/png, 2KB, id=${HASH.slice(0, 20)}`;
    assert.deepEqual(splitSavedImagePlaceholders(cut), [{ type: 'text', text: cut }]);
    assert.equal(containsSavedImagePlaceholder(cut), false);
    assert.deepEqual(splitSavedImagePlaceholders(''), []);
});

test('先 contains 再 split：第一张已保存图片不会被全局正则的 lastIndex 吃掉', () => {
    const { containsSavedImagePlaceholder, splitSavedImagePlaceholders } = loadParser();
    const first = `[image: image/png, 1KB, id=${HASH}]`;
    const second = `[image: image/jpeg, 2KB, id=${HASH2}]`;
    // 第一张就在纯文本开头：旧实现里 contains 把 lastIndex 推到它末尾，split 从那里开始，直接漏掉。
    const text = `${first}中间文字${second}结尾`;
    for (let i = 0; i < 3; i += 1) assert.equal(containsSavedImagePlaceholder(text), true);
    const segs = splitSavedImagePlaceholders(text);
    assert.equal(segs[0].type, 'image', '第一张占位符必须变成图片段');
    assert.equal(segs[0].placeholder.raw, first);
    assert.equal(segs[0].placeholder.hash, HASH);
    assert.equal(segs[1].type, 'text');
    assert.equal(segs[1].text, '中间文字');
    assert.equal(segs[2].type, 'image');
    assert.equal(segs[2].placeholder.raw, second);
    assert.equal(segs[3].type, 'text');
    assert.equal(segs[3].text, '结尾');
    // 交错再调一轮：contains 不污染下一次 split，split 也不污染下一次 split。
    assert.equal(containsSavedImagePlaceholder(text), true);
    assert.deepEqual(splitSavedImagePlaceholders(text), segs);
});

test('containsSavedImagePlaceholder 反复调用结果稳定，真假交替也不串状态', () => {
    const { containsSavedImagePlaceholder } = loadParser();
    const text = `前 [image: image/gif, 7KB, id=${HASH}] 后`;
    for (let i = 0; i < 5; i += 1) assert.equal(containsSavedImagePlaceholder(text), true);
    for (let i = 0; i < 5; i += 1) assert.equal(containsSavedImagePlaceholder('纯文本，没有图片'), false);
    assert.equal(containsSavedImagePlaceholder(text), true);
    assert.equal(containsSavedImagePlaceholder(`[image: image/png, 1KB, id=${HASH.slice(0, 63)}]`), false);
    assert.equal(containsSavedImagePlaceholder(text), true);
});

test('后端 save queue full or disk pressure 归一为 save queue full，前端映射 omitQueueFull', () => {
    const { parseLogMediaPlaceholder, omitReasonKey } = loadParser();
    const raw = '[image omitted: image/png, 12MB, save queue full or disk pressure]';
    const parsed = parseLogMediaPlaceholder(raw);
    assert.deepEqual(parsed, {
        kind: 'omitted',
        media: 'image',
        mime: 'image/png',
        size: '12MB',
        reason: 'save queue full',
        raw,
    });
    assert.equal(omitReasonKey(parsed.reason), 'omitQueueFull');
    const { LogMediaOmittedBadge } = loadRender();
    assert.match(JSON.stringify(LogMediaOmittedBadge({ placeholder: parsed })), /t:omitQueueFull/);
    // 旧短原因仍然认，映射不变；多一个字、少一个字都不许冒充。
    assert.equal(parseLogMediaPlaceholder('[image omitted: image/png, 12MB, save queue full]').reason, 'save queue full');
    assert.equal(parseLogMediaPlaceholder('[image omitted: image/png, 12MB, save queue full or disk pressure!]'), null);
    assert.equal(parseLogMediaPlaceholder('[image omitted: image/png, 12MB, disk pressure]'), null);
});

test('原因 → 文案 key，以及下载文件名', () => {
    const { omitReasonKey, logImageFileName, shortLogImageHash } = loadParser();
    assert.equal(omitReasonKey('too large'), 'omitTooLarge');
    assert.equal(omitReasonKey('too many images'), 'omitTooMany');
    assert.equal(omitReasonKey('request image limit reached'), 'omitOverBudget');
    assert.equal(omitReasonKey('save queue full'), 'omitQueueFull');
    assert.equal(omitReasonKey(null), 'omitNotSaved');
    assert.equal(logImageFileName({ hash: HASH, mime: 'image/jpeg' }), `${HASH}.jpg`);
    assert.equal(logImageFileName({ hash: HASH, mime: 'image/webp' }), `${HASH}.webp`);
    assert.equal(shortLogImageHash(HASH), `${HASH.slice(0, 12)}…`);
});

test('JSON 树：已保存图片渲染成缩略图卡片，omitted 渲染成标签，其它字符串走默认', () => {
    const { renderLogImageJsonString } = loadRender();
    const saved = renderLogImageJsonString({}, { type: 'value', value: `[image: image/png, 2KB, id=${HASH}]` });
    assert.equal(saved.type, 'LogImageChip');
    assert.equal(saved.props.placeholder.hash, HASH);

    const omitted = renderLogImageJsonString({}, { type: 'value', value: '[image omitted: image/png, 12MB, too large]' });
    assert.equal(typeof omitted.type, 'function', '应渲染 LogMediaOmittedBadge');
    assert.equal(omitted.props.placeholder.reason, 'too large');

    assert.equal(renderLogImageJsonString({}, { type: 'value', value: 'https://cdn.example.com/a.png' }), undefined,
        'http 链接不存、不自动加载，保持 JsonView 默认渲染');
    assert.equal(renderLogImageJsonString({}, { type: 'value', value: 'plain' }), undefined);
});

test('omitted 标签写明原因', () => {
    const { LogMediaOmittedBadge } = loadRender();
    const { parseLogMediaPlaceholder } = loadParser();
    const tree = LogMediaOmittedBadge({ placeholder: parseLogMediaPlaceholder('[image omitted: image/png, 12MB, too large]') });
    const flat = JSON.stringify(tree);
    assert.match(flat, /t:omitTooLarge/);
    assert.match(flat, /12MB/);
    const audio = LogMediaOmittedBadge({ placeholder: parseLogMediaPlaceholder('[audio omitted: audio/wav, 3KB]') });
    assert.match(JSON.stringify(audio), /t:omitMedia/);
});

test('纯文本视图组件：占位符变卡片，文字保留', () => {
    const { LogImagePlaceholderText } = loadRender();
    const text = `before "[image: image/gif, 1KB, id=${HASH}]" after`;
    const tree = LogImagePlaceholderText({ text });
    const kids = tree.props.children;
    assert.equal(kids.length, 3);
    assert.equal(kids[0].props.children, 'before "');
    assert.equal(kids[1].type, 'LogImageChip');
    assert.equal(kids[1].props.placeholder.mime, 'image/gif');
    assert.equal(kids[2].props.children, '" after');
});

test('三种语言的文案都齐', () => {
    const { readFileSync } = require('node:fs');
    const path = require('node:path');
    const keys = Object.keys(JSON.parse(readFileSync(path.join(__dirname, '../public/locale/zh_hans.json'), 'utf8')).log.card.logImage);
    assert.ok(keys.length >= 10);
    for (const loc of ['en', 'zh_hant']) {
        const dict = JSON.parse(readFileSync(path.join(__dirname, `../public/locale/${loc}.json`), 'utf8')).log.card.logImage;
        assert.deepEqual(Object.keys(dict).sort(), [...keys].sort(), `${loc} 缺文案`);
    }
});

test('请求内容、响应内容、真实出站请求体三栏都把图片占位符渲染成缩略图', () => {
    const fs = require('node:fs');
    const path = require('node:path');
    const src = fs.readFileSync(path.join(__dirname, '..', 'src/components/modules/log/Item.tsx'), 'utf8');
    for (const content of ['requestContent', 'responseContent', 'upstreamRequestBody']) {
        const re = new RegExp(`<DeferredJsonContent content=\\{${content}\\}[^>]*\\bimagePlaceholders\\b[^>]*/>`);
        assert.match(src, re, `${content} 栏缺少 imagePlaceholders`);
    }
});

test('附件侧通道行转换为已保存占位符并按原因映射文案', () => {
    const { attachmentToSavedPlaceholder, attachmentReasonKey, formatLogAttachmentSize } = loadParser();
    assert.deepEqual(attachmentToSavedPlaceholder({ hash: HASH, mime: 'image/png', size: 2048 }), {
        kind: 'saved',
        mime: 'image/png',
        size: '2KB',
        hash: HASH,
        raw: `[image: image/png, 2KB, id=${HASH}]`,
    });
    assert.equal(attachmentToSavedPlaceholder({ hash: 'bad', mime: 'image/png', size: 1 }), null);
    assert.equal(attachmentReasonKey('queue_full'), 'omitQueueFull');
    assert.equal(attachmentReasonKey('exceeds 64KiB attachment budget'), 'omitTooLarge');
    assert.equal(attachmentReasonKey('policy_changed'), 'omitNotSaved');
    assert.equal(formatLogAttachmentSize(1024 * 1024), '1MB');
});
