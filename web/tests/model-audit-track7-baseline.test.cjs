'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');

/**
 * Fix Track7 MCP + 模型检测切片的文件级底线。
 *
 * 生产 TS/TSX 一律不超过 500 物理行；不许 BOM、行尾空白、原生 select、2.5/3.5
 * 非 8pt 间距、兼容幽灵类或裸 z-[数字]。设计系统基线是零容忍，这里直接按源码正文
 * 再锁一遍（与 design-system.test.cjs / copy-and-key-cleanup.test.cjs 同口径）。
 */

const read = (file) => readFileSync(path.resolve(__dirname, '..', file), 'utf8');
const physicalLines = (code) => code.replace(/\r\n/g, '\n').replace(/\n$/, '').split('\n').length;

const FILES = [
    'src/components/modules/mcp/index.tsx',
    'src/components/modules/mcp/endpoint-url.ts',
    'src/components/modules/mcp/breakdown-share.ts',
    'src/components/modules/model-audit/index.tsx',
    'src/components/modules/model-audit/PageSideCards.tsx',
    'src/components/modules/model-audit/recent-audit-label.ts',
    'src/components/modules/model-audit/anomaly-links.ts',
    'src/components/modules/model-audit/anomaly-summary.ts',
    'src/components/modules/model-audit/Queue.tsx',
    'src/components/modules/model-audit/TasksView.tsx',
    'src/api/endpoints/model-audit/hooks/jobs.ts',
];

test('track7 touched production files stay within 500 lines and cheap design-system rules', () => {
    for (const file of FILES) {
        const code = read(file);
        assert.ok(physicalLines(code) <= 500, `${file}: ${physicalLines(code)} lines`);
        assert.ok(!code.startsWith('\uFEFF'), `${file}: no BOM`);
        assert.doesNotMatch(code, /[\t ]+\r?$/m, `${file}: no trailing whitespace`);
        assert.doesNotMatch(code, /<select\b/, `${file}: use Radix Select, not native select`);
        assert.doesNotMatch(code, /(?<![\w-])(?:(?:[a-z0-9-]+:)*)(?:p|px|py|gap|space-y)-(?:2\.5|3\.5)(?![\w-])/, `${file}: 8pt spacing`);
        assert.doesNotMatch(code, /(?<![\w-])(?:custom-shadow|border-card-border)(?![\w-])|(?<![\w-])z-\[\d+\]/, `${file}: design-system ghosts`);
    }
});
