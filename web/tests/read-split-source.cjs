const { readFileSync, readdirSync } = require('node:fs');
const path = require('node:path');

// Source guards inspect the implementation, including mechanically split siblings.
// Runtime load() and its mocks remain untouched.
function readSplitSource(filename, encoding = 'utf8') {
    const normalized = filename.replace(/\\/g, '/');
    const groups = {
        '/components/modules/model-audit/index.tsx': [
            'index.tsx', 'page-model.tsx', 'PageSideCards.tsx',
            'use-audit-page-state.tsx', 'use-audit-report-view.tsx',
            'use-audit-page-actions.tsx', 'audit-params.tsx', 'audit-report-view.tsx',
        ],
        '/components/modules/model-audit/PelicanTest.tsx': [
            'PelicanTest.tsx', 'CreativeCard.tsx', 'CreativeRoundComposer.tsx', 'CreativeRoundToolbar.tsx',
            'CreativeDialogs.tsx', 'CreativeItemControls.tsx', 'creative-control-model.ts',
            'use-creative-clock.ts', 'use-creative-artifacts.ts',
        ],
        '/components/modules/log/index.tsx': [
            'index.tsx', 'log-page-model.tsx', 'use-log-page-state.tsx',
            'use-log-page-controls.tsx', 'log-request-page.tsx', 'log-filter-bar.tsx',
        ],
    };
    for (const [suffix, files] of Object.entries(groups)) {
        if (normalized.endsWith(suffix)) {
            return files.map(file => readFileSync(path.join(path.dirname(filename), file), encoding)).join('\n');
        }
    }
    if (/\/api\/endpoints\/(channel|log|model-audit)\.ts$/.test(normalized)) {
        const scan = dir => readdirSync(dir, { withFileTypes: true })
            .sort((a, b) => a.name.localeCompare(b.name))
            .map(entry => {
                const full = path.join(dir, entry.name);
                return entry.isDirectory() ? scan(full) : /\.tsx?$/.test(entry.name) ? readFileSync(full, encoding) : '';
            }).join('\n');
        return readFileSync(filename, encoding) + '\n' + scan(filename.replace(/\.ts$/, ''));
    }
    return readFileSync(filename, encoding);
}

// Use the integrated Simplified Chinese catalog, not an implementation-copy of the labels.
const zh = require('../public/locale/zh_hans.json');
const testIntl = {
    useLocale: () => 'zh-CN',
    useTranslations: (namespace = '') => (key, vars = {}) => {
        const msg = [namespace,key].filter(Boolean).join('.').split('.').reduce((v,k) => v?.[k], zh);
        return typeof msg === 'string' ? msg.replace(/\{(\w+)\}/g, (s,k) => vars[k] ?? s) : key;
    },
};
module.exports = { readSplitSource, testIntl };
