// 「含图片」标记表验收（Hark 17:56）：OpenAI omni-moderation 图片只按
// 自伤×3、色情、暴力、暴力·血腥 6 项打分；之前错标 illicit/illicit/violent/sexual/minors。
// request-audit.ts 有依赖链不好整模块 load，这里直接抽取常量数组字面量求值比对。
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

test('OPENAI_IMAGE_CATEGORIES is exactly the six image-scored categories', () => {
    const src = fs.readFileSync(path.join(__dirname, '..', 'src', 'api', 'endpoints', 'request-audit.ts'), 'utf8');
    const m = src.match(/OPENAI_IMAGE_CATEGORIES[^=]*=\s*(\[[^\]]*\])/);
    assert.ok(m, 'constant not found');
    const cats = eval(m[1]);
    assert.deepEqual(
        [...cats].sort(),
        ['self-harm', 'self-harm/instructions', 'self-harm/intent', 'sexual', 'violence', 'violence/graphic'].sort(),
    );
    for (const wrong of ['illicit', 'illicit/violent', 'sexual/minors', 'harassment', 'hate']) {
        assert.ok(!cats.includes(wrong), `${wrong} must not be marked image-capable`);
    }
});
