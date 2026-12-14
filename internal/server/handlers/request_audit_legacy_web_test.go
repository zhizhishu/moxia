package handlers

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestRequestAuditLegacyConfigWeb(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required to render the risk audit page")
	}
	web, err := filepath.Abs("../../../web")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(web, "node_modules", "typescript")); os.IsNotExist(err) {
		t.Skip("install web dependencies to render the risk audit page")
	} else if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"legacy-banner", "completed-or-disabled", "record-label", "daily-column"} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(node, "-e", auditLegacyWebFixture, name)
			cmd.Dir = web
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("risk audit page assertions failed: %v\n%s", err, output)
			}
		})
	}
}

// Render the production component and real locale with React. The only data
// here comes from app-boundary stubs, so the test needs no browser or network.
const auditLegacyWebFixture = `
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');
const React = require('react');
const { renderToStaticMarkup } = require('react-dom/server');
const messages = require('./public/locale/zh_hans.json');

const src = path.resolve('src');
const moduleCache = new Map();
const endpointPath = path.join(src, 'api/endpoints/request-audit');
const rawBase = { enabled: true, scope: 'global', channel_id: 5, rules: [] };
const modelName = 'fixture-audit-model';
const record = {
    id: 1, api_key_id: 10, channel_id: 5, audit_model: '', called: false,
    created_at: '2026-11-27T08:00:00Z', verdict: 'unaudited', reason: 'config_incomplete',
};
const daily = { date: '2026-11-27', config_incomplete: 37, decisions_calls: 0, openai_calls: 0, local_runs: 0, blocked: 0 };
const warning = '没选决策模型，请求暂不审查';
const label = '配置不完整·未审';
let raw = '';
let records = [];
let rows = [];

const get = (obj, key) => key.split('.').reduce((current, part) => current?.[part], obj);
const intl = {
    useLocale: () => 'zh-Hans',
    useTranslations: (namespace) => (key, params) =>
        (get(messages, namespace + '.' + key) ?? key).replace(/\{(\w+)\}/g, (m, id) => params?.[id] ?? m),
};
const stub = {
    'next-intl': intl,
    '@/api/endpoints/access-plan': { useAccessPlanList: () => ({ data: [], isLoading: false }) },
    '@/api/endpoints/apikey': { useAPIKeyList: () => ({ data: [], isLoading: false }) },
    '@/api/endpoints/log': { fetchLogById: async () => null },
    '@/api/endpoints/channel': {
        ChannelType: { OpenAIChat: 0, OpenAIResponse: 1, Anthropic: 2, Gemini: 3, OpenAI: 5, CustomOpenAIChat: 6, SystemOne: 7, OpenAIDecisions: 8, OpenAIModeration: 9 },
        useChannelList: () => ({ data: [{ raw: { id: 5, name: 'audit fixture', enabled: true, selected_models: [modelName] } }] }),
    },
    '@/api/endpoints/model': { useModelTest: () => ({ mutate: () => {}, isPending: false }) },
    '@/api/endpoints/setting': {
        useSetSetting: () => ({ isPending: false, mutate: () => assert.fail('render triggered a settings write') }),
    },
    './setting': { useSettingList: () => ({ data: [{ key: 'request_audit', value: raw }], isLoading: false }) },
    '../client': { apiClient: {} },
    '@/components/common/Toast': { toast: { error() {}, success() {} } },
    '@/components/ui/button': { Button: ({ children, ...p }) => React.createElement('button', p, children) },
    '@/components/ui/searchable-select': { SearchableSelect: () => null },
    '@/components/ui/switch': { Switch: () => null },
    '@/components/modules/channel/channel-utils': { getSelectedChannelModels: (channel) => channel.selected_models },
    '@/components/modules/user/components/ui-bits': {
        HelpTip: () => null,
        Pill: ({ children }) => React.createElement('span', null, children),
        Seg: () => null,
        btn: '',
        btnPrimary: '',
    },
    '@/lib/utils': { cn: (...values) => values.filter(Boolean).join(' ') },
    './channel-multiselect': { ChannelMultiSelect: () => null },
    './rule-dialog': { RuleDialog: () => null },
    '../log/Item': { LogCard: () => null },
    '../navbar/nav-store': { useNavStore: { getState: () => ({ setActiveItem() {} }) } },
};

function compile(base) {
    const file = ['', '.ts', '.tsx', '/index.ts', '/index.tsx']
        .map((suffix) => base + suffix)
        .find((candidate) => fs.statSync(candidate, { throwIfNoEntry: false })?.isFile());
    if (!file) throw new Error('Module not found: ' + base);
    if (moduleCache.has(file)) return moduleCache.get(file).exports;
    const mod = { exports: {} };
    moduleCache.set(file, mod);
    const localRequire = (name) => {
        if (Object.hasOwn(stub, name)) return stub[name];
        if (name === '@/api/endpoints/request-audit') {
            const endpoint = compile(endpointPath);
            return {
                ...endpoint,
                useRequestAuditRecords: () => ({ data: { items: records, total: records.length }, isLoading: false }),
                useRequestAuditCost: () => ({ data: { rows }, isLoading: false, isSuccess: true }),
            };
        }
        if (name === '@tanstack/react-query') return {
            useQueryClient: () => ({ invalidateQueries: () => {}, cancelQueries: () => {} }),
            useQuery: () => ({ data: undefined, isLoading: false }),
            useMutation: () => ({ mutate: () => {}, mutateAsync: async () => ({}), isPending: false }),
        };
        if (name.startsWith('@/')) return compile(path.join(src, name.slice(2)));
        if (name.startsWith('.')) return compile(path.resolve(path.dirname(file), name));
        return require(name);
    };
    const js = ts.transpileModule(fs.readFileSync(file, 'utf8'), {
        fileName: file,
        compilerOptions: { jsx: ts.JsxEmit.ReactJSX, module: ts.ModuleKind.CommonJS, esModuleInterop: true, target: ts.ScriptTarget.ES2022 },
    });
    new Function('require', 'module', 'exports', js.outputText)(localRequire, mod, mod.exports);
    return mod.exports;
}

const { RiskAudit } = compile(path.join(src, 'components/modules/risk-audit/index.tsx'));
function render(config, visibleRecords = [], dailyRows = [], initialTab = 'review') {
    raw = JSON.stringify(config);
    records = visibleRecords;
    rows = dailyRows;
    return renderToStaticMarkup(React.createElement(RiskAudit, { initialTab }));
}
function beforeSection(html, heading) {
    const index = html.indexOf(heading);
    assert.ok(index >= 0, 'the risk audit section did not render: ' + heading);
    return html.slice(0, index);
}

switch (process.argv[1]) {
case 'legacy-banner':
    for (const config of [rawBase, { ...rawBase, model: '' }, { ...rawBase, model: '  ' }]) {
        const html = render(config);
        assert.ok(html.includes('>' + messages.riskAudit.decision.title + '<'), 'missing top-of-page decision base card');
        const top = beforeSection(html, '<fieldset');
        const alerts = [...top.matchAll(/<([a-z][\w-]*)\b([^>]*\brole="alert"[^>]*)>([\s\S]*?)<\/\1>/gi)];
        const banner = alerts.find((match) => match[3].replace(/<[^>]+>/g, '').includes(warning));
        assert.ok(banner, 'missing top-of-page alert: ' + warning);
        assert.match(banner[2], /(?:destructive|red-[1-9]|danger)/, 'incomplete configuration alert should use the error color');
    }
    break;
case 'completed-or-disabled':
    assert.ok(!render({ ...rawBase, model: modelName }).includes(warning));
    assert.ok(!render({ ...rawBase, enabled: false }).includes(warning));
    break;
case 'record-label': {
    const html = render(rawBase, [record], [], 'records');
    const recordsStart = html.indexOf(messages.riskAudit.records.title);
    assert.ok(recordsStart >= 0, 'the risk audit section did not render: ' + messages.riskAudit.records.title);
    const recordsHtml = html.slice(recordsStart);
    assert.match(recordsHtml, /<tr\b[\s\S]*?配置不完整\s*·\s*未审[\s\S]*?<\/tr>/, 'the individual record must display ' + label);
    break;
}
case 'daily-column': {
    const html = render(rawBase, [], [daily], 'records');
    const costStart = html.indexOf(messages.riskAudit.cost.title);
    assert.ok(costStart >= 0, 'the risk audit section did not render: ' + messages.riskAudit.cost.title);
    const recordsStart = html.indexOf(messages.riskAudit.records.title, costStart);
    const cost = recordsStart >= 0 ? html.slice(costStart, recordsStart) : html.slice(costStart);
    const thead = cost.match(/<thead\b[^>]*>([\s\S]*?)<\/thead>/i)?.[1] ?? '';
    const header = Array.from(thead.matchAll(/<th\b[^>]*>([\s\S]*?)<\/th>/gi));
    const index = header.findIndex((match) => match[1].replace(/<[^>]+>/g, '').includes('配置不完整'));
    assert.ok(index >= 0, 'the daily table needs a separate configuration-incomplete column');
    const body = cost.match(/<tbody\b[^>]*>([\s\S]*?)<\/tbody>/i)?.[1] ?? '';
    const cells = Array.from(body.matchAll(/<(?:th|td)\b[^>]*>([\s\S]*?)<\/(?:th|td)>/gi));
    assert.equal(cells[index]?.[1].replace(/<[^>]+>/g, '').trim(), '37', 'the daily column should show the incomplete count');
    break;
}
}
`
