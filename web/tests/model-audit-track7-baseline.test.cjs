'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');

/**
 * Fix Track7 MCP + 模型检测切片的文件级底线。
 *
 * 检查编码、行尾空白、原生 select、兼容幽灵类和裸 z-[数字]。
 */

const read = (file) => readFileSync(path.resolve(__dirname, '..', file), 'utf8');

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

test('track7 production files keep encoding and design-system rules', () => {
    for (const file of FILES) {
        const code = read(file);
        assert.ok(!code.startsWith('\uFEFF'), `${file}: no BOM`);
        assert.doesNotMatch(code, /[\t ]+\r?$/m, `${file}: no trailing whitespace`);
        assert.doesNotMatch(code, /<select\b/, `${file}: use Radix Select, not native select`);
        assert.doesNotMatch(code, /(?<![\w-])(?:custom-shadow|border-card-border)(?![\w-])|(?<![\w-])z-\[\d+\]/, `${file}: design-system ghosts`);
    }
});
