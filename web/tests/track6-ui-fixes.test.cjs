// Run from web/: node --test tests/track6-ui-fixes.test.cjs
// Track 6 group A (channel + model + redact) source contracts. Static-source first
// so the suite runs without a build; the few pure modules are executed through the
// TS loader to prove the behaviour, not just the shape of the code.
const assert = require('node:assert/strict');
const { test } = require('node:test');
const fs = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const ROOT = path.resolve(__dirname, '..');
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');
const mod = (rel) => read(`src/components/modules/${rel}`);
const lines = (code) => code.replace(/\r\n/g, '\n').replace(/\n$/, '').split('\n');

const CARD = 'channel/CardContent.tsx';
const CREATE = 'channel/Create.tsx';
const IMPORT = 'channel/ImportCSV.tsx';
const IDENTITY = 'channel/form/IdentitySection.tsx';
const HEADERS = 'channel/form/HeadersSection.tsx';
const MUTATIONS = 'src/api/endpoints/channel/hooks/mutations.ts';
const OVERLAYS = 'model/ItemOverlays.tsx';
const PRICE_EDIT = 'model/price-edit.ts';
const AUTO_SYNC = 'model/AutoSyncDialog.tsx';
const REDACT = 'redact/index.tsx';

test('A/channel: create/save/delete failures toast the API message from the mutation hooks', () => {
    const source = read(MUTATIONS);
    assert.match(source, /import \{ getApiErrorMessage \} from '@\/api\/error-message';/);
    assert.match(source, /import \{ toast \} from '@\/components\/common\/Toast';/);
    for (const [hook, nextHook, label] of [
        ['useCreateChannel', 'useCopyChannel', '创建'],
        ['useUpdateChannel', 'useDeleteChannel', '更新'],
        ['useDeleteChannel', 'useEnableChannel', '删除'],
    ]) {
        const start = source.indexOf(`export function ${hook}`);
        const end = source.indexOf(`export function ${nextHook}`);
        assert.ok(start >= 0 && end > start, `${hook} 必须还在 mutations.ts 里`);
        const body = source.slice(start, end);
        assert.match(body, new RegExp(`logger\\.error\\('渠道${label}失败:'`), `${hook}: 日志仍在`);
        assert.match(body, /toast\.error\(getApiErrorMessage\(error\)\)/, `${hook}: 失败必须弹出后端错误原文`);
    }
});

test('A/channel: deleting a channel closes the dialog only after the delete really succeeded', () => {
    const source = mod(CARD);
    const start = source.indexOf('const handleDeleteClick');
    assert.ok(start > 0, 'handleDeleteClick 必须存在');
    const body = source.slice(start, source.indexOf('return (', start));
    // 失败时确认态保留（onError 重新置 true），成功才收弹窗。
    assert.match(body, /deleteChannel\.mutate\(channel\.id, \{[\s\S]*onSuccess: \(\) => setIsOpen\(false\)/);
    assert.match(body, /onError: \(\) => setIsConfirmingDelete\(true\)/);
    assert.doesNotMatch(body, /setTimeout/, '不能在发请求前就把弹窗关掉再延时删除');
    assert.equal((body.match(/setIsOpen\(/g) || []).length, 1, 'setIsOpen 只允许出现在 onSuccess 里');
    assert.doesNotMatch(body, /setIsOpen\(false\);\s*\n\s*deleteChannel\.mutate/);
});

test('A/channel: save (edit) failures keep the editor open and are not faked as success', () => {
    const source = mod(CARD);
    const start = source.indexOf('updateChannel.mutate(req, {');
    assert.ok(start > 0, '保存走 updateChannel.mutate');
    const body = source.slice(start, source.indexOf('const handleDeleteClick', start));
    assert.match(body, /onSuccess: \(\) => \{[\s\S]*setIsEditing\(false\)/);
    const onErrorAt = body.indexOf('onError');
    assert.ok(onErrorAt > 0, '保存失败要有 onError');
    assert.doesNotMatch(body.slice(onErrorAt), /setIsEditing\(false\)/, 'onError 不负责关闭编辑态');
});

test('A/channel: a missing fingerprint profile keeps the dangling id and says so', () => {
    const source = mod(IDENTITY);
    // 不再有「自动选第一个档案」的兜底 effect / fallbackProfileId。
    assert.doesNotMatch(source, /fallbackProfileId/);
    assert.doesNotMatch(source, /useEffect/, '编辑状态不能被副作用改写');
    assert.doesNotMatch(source, /cloak_profile_id: (?:sortedFingerprintProfiles|fallbackProfileId)/);
    // 选择值恒等于表单里的 id（越界 id 也照旧），并给出“已删除”的明确文案。
    assert.match(source, /value=\{String\(currentProfileId\)\}/);
    assert.match(source, /const missingProfileConfirmed = missingProfile && fingerprintProfiles !== undefined;/);
    assert.doesNotMatch(source, /missingProfileConfirmed = missingProfile && sortedFingerprintProfiles\.length > 0/,
        '查成功但为空列表（档案全被删）也必须确认悬空');
    assert.match(source, /原档案已删除（当前回落全局默认）/);
    // 只有用户显式选择才会改 cloak_profile_id。
    assert.match(source, /onValueChange=\{\(value\) => onFormDataChange\(\{ \.\.\.formData, cloak_profile_id: Number\(value\) \}\)\}/);
    // 跟随全局仍然是显式的一项。
    assert.match(source, /value="0">\{t\('cloakProfileGlobal'\)\}/);
});

test('A/channel: HeadersSection no longer blocks deleting its last row (Form.tsx reinsert is out of scope)', () => {
    const source = mod(HEADERS);
    const body = source.slice(source.indexOf('const handleRemoveHeader'), source.indexOf('const parseBulkHeaders'));
    assert.match(body, /custom_header: curr\.filter\(\(_, i\) => i !== idx\)/);
    assert.doesNotMatch(body, /length <= 1/, 'section 自己不再把最后一行钉死');
    const removeButton = source.slice(source.indexOf('onClick={() => handleRemoveHeader(idx)}') - 200);
    assert.doesNotMatch(removeButton.slice(0, 400), /disabled=\{[^}]*\.length <= 1\}/, '删除按钮不能再按行数禁用');

    // Form.tsx 已同步移除空列表自动重插空白 header 分支，零行状态端到端保持。
    const form = read('src/components/modules/channel/Form.tsx');
    assert.doesNotMatch(form, /length === 0[\s\S]{0,200}header_key: ''/, 'Form.tsx 不再在空列表时重插空白 header');
});

test('A/channel: CSV import errors go through getApiErrorMessage', () => {
    const source = mod(IMPORT);
    assert.match(source, /import \{ getApiErrorMessage \} from '@\/api\/error-message';/);
    assert.match(source, /catch \(error\) \{\s*\/\/[^\n]*\n\s*toast\.error\(getApiErrorMessage\(error\)\);/);
    assert.doesNotMatch(source, /error instanceof Error \? error\.message : t\('failed'\)/);
});

test('A/channel: create failures surface the API message inside the still-open dialog', () => {
    const source = mod(CREATE);
    assert.match(source, /import \{ getApiErrorMessage \} from '@\/api\/error-message';/);
    assert.match(source, /onError: \(error\) => setCreateError\(getApiErrorMessage\(error\)\)/);
    assert.match(source, /role="alert"/);
    assert.match(source, /setCreateError\(null\)/);
    // 成功后照旧复位并关闭。
    assert.match(source, /setFormData\(createInitialChannelFormData\(\)\);[\s\S]*setIsOpen\(false\);/);
});

test('A/model: every price field rejects negative / NaN / Infinity in the parser and in the form', () => {
    const price = load('src/components/modules/model/price-edit.ts');
    assert.deepEqual([...price.PRICE_FIELDS], ['input', 'output', 'cache_read', 'cache_write', 'per_call']);
    for (const bad of ['-1', '-0.5', 'NaN', 'Infinity', '-Infinity', '1e999', 'abc']) {
        assert.equal(price.parsePriceInput(bad), null, `${bad} 必须被解析层拒绝`);
    }
    assert.equal(price.parsePriceInput(''), 0, '空串仍按 0（沿用旧行为）');
    assert.equal(price.parsePriceInput('0'), 0);
    assert.equal(price.parsePriceInput('1.25'), 1.25);

    const values = { input: '1', output: '2', cache_read: '0', cache_write: '0', per_call: '0' };
    for (const field of price.PRICE_FIELDS) {
        for (const bad of ['-1', 'NaN', 'Infinity']) {
            const invalid = price.firstInvalidPriceField({ ...values, [field]: bad });
            assert.equal(invalid, field, `${field}=${bad} 必须被提交前校验拦下`);
        }
    }
    assert.equal(price.firstInvalidPriceField(values), null);
    // 解析器必须“拒绝”而不是“静默改写”：-5 不能变 5，1e999 不能变 1999，Infinity 不能变空→0。
    assert.equal(price.parsePriceInput('-5'), null);
    assert.equal(price.parsePriceInput('1e999'), null);
    assert.equal(price.parsePriceInput('Infinity'), null);
    assert.equal(Object.hasOwn(price, 'sanitizePriceInput'), false, '静默清洗器必须已删除');
    assert.throws(() => price.buildModelUpdatePayload('m', { ...values, input: '-5' }), /invalid price value/,
        'payload 构造必须报错，不能 ??0 拾起非法值');
    assert.equal(price.buildModelUpdatePayload('m', { ...values, input: '' }).input, 0, '空白仍按 0');
});

test('A/model: the edit overlay keeps raw input, guards submit and reports an explicit finite-number error', () => {
    const source = mod(OVERLAYS);
    assert.match(source, /firstInvalidPriceField, type PriceEditValues, type PriceField/);
    assert.doesNotMatch(source, /sanitizePriceInput/, '输入不能被静默改写（-5 不能变 5）');
    assert.match(source, /const invalidField = firstInvalidPriceField\(editValues\);/);
    assert.match(source, /const save = \(\) => \{[\s\S]*if \(invalidField\) \{[\s\S]*toast\.error[\s\S]*return;[\s\S]*onSave\(\);/);
    assert.match(source, /onClick=\{save\}/);
    assert.equal((source.match(/type="text"/g) || []).length, 5, '文本输入避免原生 number 把 NaN 变成空串');
    assert.equal((source.match(/inputMode="decimal"/g) || []).length, 5);
    assert.equal((source.match(/aria-invalid=/g) || []).length, 5, '每个价格格都要标出非法态');
    assert.equal((source.match(/onChange=\{\(e\) => onChange\(\{ \.\.\.editValues, \w+: e\.target\.value \}\)\}/g) || []).length, 5,
        'onChange 原样保留用户输入');
    assert.match(source, /PRICE_ERROR_TEXT/);
    assert.match(source, /不能是负数、NaN 或 Infinity/);
    assert.match(source, /role="alert"/);
    assert.match(source, /\{t\('perCallTip'\)\}<\/p>/);
});

test('A/model: the auto-sync dialog settles every write, refreshes real state and reports per key', () => {
    const source = mod(AUTO_SYNC);
    assert.match(source, /import \{ getApiErrorMessage \} from '@\/api\/error-message';/);
    assert.match(source, /Promise\.allSettled\(/);
    assert.doesNotMatch(source, /for \(const w of writes\) \{\s*await setSetting\.mutateAsync\(w\);/,
        '串行 await 会在第一个失败时掩盖后面的真实结果');
    assert.match(source, /queryClient\.invalidateQueries\(\{ queryKey: \['models', 'price-sync-status'\] \}\)/);
    // 全部成功才允许只说一句 saved 并关闭；部分失败必须逐项说清楚。
    assert.match(source, /if \(failed\.length === 0\) \{[\s\S]*toast\.success\(t\('saved'\)\);[\s\S]*onOpenChange\(false\);[\s\S]*return;/);
    assert.match(source, /for \(const item of failed\) \{\s*toast\.error\(/);
    assert.match(source, /description: getApiErrorMessage\(item\.error\)/);
    assert.match(source, /if \(savedCount > 0\) toast\.success/);
});

test('A/redact: an empty detector string means all eight letters, in data and in rendering', () => {
    const flags = load('src/components/modules/redact/flags.ts');
    assert.equal(flags.ALL_REDACT_FLAGS, 'HPSIBEGM');
    assert.deepEqual(flags.DETECTORS.map((d) => d.letter), ['H', 'P', 'S', 'I', 'B', 'E', 'G', 'M']);
    assert.equal(flags.resolveFlags(''), 'HPSIBEGM', '空串 = 全部八个');
    assert.equal(flags.resolveFlags('  '), 'HPSIBEGM');
    assert.equal(flags.resolveFlags('hbs'), 'HSB');    assert.equal(flags.normalizeFlags('GPH'), 'HPG', '规范化后按字母表顺序');
    assert.equal(flags.normalizeFlags(''), '');

    // 页面与渠道卡都必须先 resolve，再渲染/显示“全部检测器”。
    for (const file of [REDACT, 'redact/ChannelRedactCard.tsx']) {
        const source = mod(file);
        assert.match(source, /resolveFlags\(/, `${file}: 空串必须先翻成八个字母`);
        assert.doesNotMatch(source, /effectiveFlags === ''/, `${file}: 不能再把空串当“一个都没开”`);
    }
    assert.match(mod(REDACT), /t\('global\.allDetectors'\)/);
});

test('A/redact: the last detector cannot be deselected; guidance explains the way out', () => {
    const picker = mod('redact/DetectorPicker.tsx');
    assert.match(picker, /if \(next === ''\) \{[\s\S]*setBlocked\(true\);[\s\S]*return;/);
    assert.match(picker, /const effective = resolveFlags\(flags\);/);
    assert.match(picker, /role="alert"/);
    assert.match(picker, /至少保留一个检测器/);
    // 停用路径按作用域分开说：全局不冒充“本渠道开关”。
    assert.match(picker, /global: '[^']*关闭上方的总开关/);
    assert.match(picker, /channel: '[^']*请在「脱敏范围」里排除这个渠道/);
    assert.match(mod(REDACT), /scope="global"/);
    const channelCard = mod('redact/ChannelRedactCard.tsx');
    assert.match(channelCard, /scope="channel"/);
    // 后端把空串当继承；两端空白必须先剔除，不能因为多一个空格就当自定义。
    assert.match(channelCard, /const channelFlags = \(raw\.redact_flags \?\? ''\)\.trim\(\);/);
    assert.match(channelCard, /onChange=\{\(next\) => patchChannel\(\{ id: raw\.id, expected_revision: raw\.config_revision \?\? 0, redact_flags: next \}\)\}/);
    assert.doesNotMatch(channelCard, /redact_flags: normalizeFlags\(\)/);
    // 渠道的显式“恢复继承全局默认”按钮保留（那是用户自己的选择，不是取消最后一个）。
    assert.match(channelCard, /redact_flags: ''/);
});

test('A/redact: module errors use getApiErrorMessage and the master hint survives', () => {
    const source = mod(REDACT);
    assert.match(source, /import \{ getApiErrorMessage \} from '@\/api\/error-message';/);
    assert.ok((source.match(/getApiErrorMessage\(/g) || []).length >= 2, '保存失败与测试失败都要翻译');
    assert.match(source, /t\('global\.masterHint'\)/);
    assert.doesNotMatch(source, /t\('global\.subtitle'\)/);
});

test('A/size: source caps, design tokens, BOM and trailing whitespace', () => {
    assert.ok(lines(mod(CARD)).length <= 677, `${CARD} must stay <= 677 physical lines`);
    assert.ok(lines(mod(REDACT)).length <= 500, `${REDACT} must stay <= 500 physical lines`);
    assert.ok(lines(read(MUTATIONS)).length <= 500, `${MUTATIONS} must stay <= 500 physical lines`);
    for (const file of [
        `src/components/modules/${REDACT}`,
        'src/components/modules/redact/ChannelRedactCard.tsx',
        'src/components/modules/redact/DetectorPicker.tsx',
        'src/components/modules/redact/flags.ts',
        `src/components/modules/${CREATE}`,
        `src/components/modules/${IMPORT}`,
        `src/components/modules/${IDENTITY}`,
        `src/components/modules/${HEADERS}`,
        `src/components/modules/${OVERLAYS}`,
        `src/components/modules/${PRICE_EDIT}`,
        `src/components/modules/${AUTO_SYNC}`,
    ]) {
        const source = read(file);
        assert.ok(lines(source).length <= 500, `${file}: ${lines(source).length} > 500`);
        assert.notEqual(source.charCodeAt(0), 0xfeff, `${file}: UTF-8 BOM`);
        assert.doesNotMatch(source, /[\t ]+\r?$/m, `${file}: trailing whitespace`);
        assert.doesNotMatch(source, /<select\b/, `${file}: native select`);
        assert.doesNotMatch(source, /(?<![\w-])(?:(?:[a-z0-9-]+:)*)(?:p|px|py|gap|space-y)-(?:2\.5|3\.5)(?![\w-])/, `${file}: non-8pt spacing`);
        assert.doesNotMatch(source, /(?<![\w-])(?:custom-shadow|border-card-border)(?![\w-])|(?<![\w-])z-\[\d+\]/, `${file}: deprecated utility`);
    }
});

// ---------------------------------------------------------------------------
// Track 6 C: setting backup/token confirmations, DB import fan-out, circuit
// breaker layout, fingerprint delete toast, header-profile partial saves.
// ---------------------------------------------------------------------------

const settingModule = (file) => read(`src/components/modules/setting/${file}`);

test('C/setting: destructive import asks for confirmation and reports via getApiErrorMessage', () => {
    const source = settingModule('Backup.tsx');
    assert.match(source, /import \{ getApiErrorMessage \} from '@\/api\/error-message';/);
    assert.match(source, /const \[confirmOpen, setConfirmOpen\] = useState\(false\)/);
    assert.match(source, /<Dialog open=\{confirmOpen\}/);
    assert.match(source, /toast\.error\(getApiErrorMessage\(e, t\('backup\.import\.failed'\)\)\)/);
    // 上传中不能被“点外面”把对话框撤掉
    assert.match(source, /onOpenChange=\{\(open\) => \{ if \(!open && importDB\.isPending\) return; setConfirmOpen\(open\); \}\}/);
    assert.match(source, /setConfirmOpen\(false\)/);
});

test('C/setting: every access-token failure is translated, not left as a raw Error.message', () => {
    const source = settingModule('AccessToken.tsx');
    assert.match(source, /import \{ getApiErrorMessage \} from '@\/api\/error-message';/);
    assert.ok((source.match(/getApiErrorMessage\(/g) || []).length >= 3, '读取/生成/保存/清除都要翻译');
    assert.match(source, /toast\.error\(getApiErrorMessage\(e, '生成令牌失败'\)\)/);
    assert.match(source, /toast\.error\(getApiErrorMessage\(e, '清除令牌失败'\)\)/);
});

test('C/setting: DB import refreshes every key family it can touch', () => {
    const source = read('src/api/endpoints/setting.ts');
    const start = source.indexOf('const DB_IMPORT_INVALIDATE_KEYS');
    assert.ok(start > 0, '导入的失效清单必须是显式常量');
    const list = source.slice(start, source.indexOf('];', start));
    for (const key of [
        "['settings', 'list']", "['models', 'list']", "['models', 'price-sync-status']",
        "['access-plans', 'list']", "['channels', 'list']", "['channels', 'probes']",
        "['channels', 'circuits']", "['users', 'list']",
    ]) {
        assert.ok(list.includes(key), `导入后必须刷新 ${key}`);
    }
    assert.match(source, /for \(const queryKey of DB_IMPORT_INVALIDATE_KEYS\) invalidate\(queryKey\)/);
    assert.match(source, /touched\.has\('redeem_codes'\)/);
    assert.match(source, /touched\.has\('relay_logs'\)/);
    assert.match(source, /table\.startsWith\('stats_'\)/);
});

test('C/setting: circuit breaker keeps the audit summary/hint and no longer renders a raw textarea', () => {
    const source = settingModule('CircuitBreaker.tsx');
    assert.doesNotMatch(source, /<textarea\b/, '规则原文已换成结构化编辑器');
    assert.match(source, /t\('circuitBreaker\.audit\.summary'\)/);
    assert.match(source, /t\('circuitBreaker\.audit\.hint'\)/);
    assert.match(source, /<Switch[\s\S]{0,400}?disabled=/, '审查/探测开关在保存中必须锁住');
    assert.match(source, /useCircuitBreaker\(\)/);
    assert.match(source, /probeSummary/);
});

test('C/setting: deleting a fingerprint profile toasts the localized delete key', () => {
    const source = settingModule('FingerprintProfile.tsx');
    assert.match(source, /toast\.success\(t\('fingerprintProfile\.delete'\)\)/);
    assert.match(source, /t\('fingerprintProfile\.confirmDelete'\)/);
    assert.match(source, /setConfirmingDeleteID\(null\)/);
    assert.match(source, /deleteProfile\.mutate\(id, \{/);
});

test('C/setting: header-profile saves settle every key and keep the failed drafts', () => {
    const source = read('src/components/modules/setting/system/HeaderProfile.tsx');
    assert.match(source, /await Promise\.allSettled\(/);
    assert.match(source, /update\.apply\(result\.value\?\.value \?\? update\.value\)/);
    assert.match(source, /for \(const failure of failed\)/);
    assert.match(source, /if \(succeeded\.length > 0\)/);
    assert.match(source, /if \(failed\.length === 0\) setEditingHeaderProfile\(null\)/);
});

// ---------------------------------------------------------------------------
// Round-1 rework: behaviours the reviewer called out explicitly.
// ---------------------------------------------------------------------------

test('A/rework: the create dialog cannot let the late Debian default overwrite an explicit pick', () => {
    const source = mod(CREATE);
    assert.match(source, /const profileTouchedByUser = useRef\(false\)/);
    assert.match(source, /if \(profileTouchedByUser\.current\) return;/);
    // ChannelFormProps 允许函数式变更：wrapper 必须同时接受数据与 updater，并在 prev 上求值。
    assert.match(source, /next: ChannelFormData \| \(\(prev: ChannelFormData\) => ChannelFormData\)/);
    assert.match(source, /setFormData\(\(prev\) => \{[\s\S]*const resolved = typeof next === 'function' \? next\(prev\) : next;/);
    assert.match(source, /onFormDataChange=\{handleFormDataChange\}/);
    // 只在身份套件真的变了才锁住默认；其余字段改动不能误锁。
    assert.match(source, /\(resolved\.cloak_profile_id \?\? 0\) !== \(prev\.cloak_profile_id \?\? 0\)/);
});

test('A/rework: the auto-sync dialog seeds the draft only on the open transition', () => {
    const source = mod(AUTO_SYNC);
    assert.match(source, /const seeded = useRef\(false\)/);
    assert.match(source, /const ready = status !== undefined;/);
    // 未加载完时不许改也不许存：首个响应当前不能覆盖用户输入。
    assert.equal((source.match(/disabled=\{!ready\}/g) || []).length, 3, '两个开关 + 间隔输入都要等状态就绪');
    assert.match(source, /const save = async \(\) => \{\s*if \(!status\) return;/);
    assert.match(source, /disabled=\{saving \|\| !ready\}/);
    assert.match(source, /if \(seeded\.current \|\| !status\) return;\s*seeded\.current = true;/);
    // 播种只在 ref 允许时做一次，不能直接跟 status 对象走。
    assert.doesNotMatch(source, /useEffect\(\(\) => \{\s*if \(!open \|\| !status\) return;/);
});

test('A/rework: a dangling fingerprint id is confirmed by a successful empty query too', () => {
    const source = mod(IDENTITY);
    assert.match(source, /const \{ data: fingerprintProfiles \} = useFingerprintProfileList\(\);/);
    assert.match(source, /fingerprintProfiles !== undefined/);
    assert.doesNotMatch(source, /sortedFingerprintProfiles\.length > 0/);
    // 仍然保留悬空 id（不做任何自动改写）。
    assert.match(source, /value=\{String\(currentProfileId\)\}/);
});

test('A/rework: DB import fan-out also refreshes user/usage families', () => {
    const source = read('src/api/endpoints/setting.ts');
    const start = source.indexOf('const DB_IMPORT_INVALIDATE_KEYS');
    const list = source.slice(start, source.indexOf('];', start));
    for (const key of ["['users', 'list']", "['users', 'usage']", "['apikeys', 'list']", "['apikeys', 'usage']", "['usage-report']"]) {
        assert.ok(list.includes(key), `导入后必须刷新 ${key}`);
    }
});

test('C/rework: backup export reports through getApiErrorMessage', () => {
    const source = settingModule('Backup.tsx');
    assert.match(source, /await exportDB\.mutateAsync\(\{ include_logs: includeLogs, include_stats: includeStats \}\)/);
    assert.match(source, /toast\.success\(t\('backup\.export\.success'\)\)/);
    assert.match(source, /toast\.error\(getApiErrorMessage\(e\)\)/);
});

// B is still being reworked in production; these assert the invariants only,
// not the exact identifier names (snapshot compare / raw tags / retry branch).
test('B (semantic): red-team config adoption only replaces the draft when nothing was typed after submit', () => {
    const source = mod('prompt/RedTeamLab.tsx');
    assert.match(source, /const adoptSavedConfig = \(submitted[\s\S]{0,240}JSON\.stringify\(current\) === JSON\.stringify\(submitted\)/);
    assert.match(source, /adoptSavedConfig\(submitted, /);
    assert.match(source, /const submitted = /, '保存前必须先拍快照');
});

test('B (semantic): V2 parses raw tag text on submit/blur and keeps a newer draft', () => {
    const source = mod('prompt/RedTeamV2.tsx');
    assert.match(source, /parseTags\(/, '标签只在失焦/提交时解析，不能边打边拆');
    assert.match(source, /const submitted = /);
    assert.match(source, /JSON\.stringify\(current\) === JSON\.stringify\(submitted\) \? /, '晚到的保存响应不能吞掉后改的草稿');
    assert.match(source, /isError[\s\S]{0,400}refetch\(\)/, '详情读失败要能重试，不能显示成空数据');
});

test('B (semantic): risk-audit rules keep raw literals, 44px close, id tip and no dev type', () => {
    const source = mod('risk-audit/rule-dialog.tsx');
    assert.match(source, /const \[literalsText, setLiteralsText\] = useState\(/);
    assert.match(source, /literalsText\.split\(\/\[\\n,，\]\/\)/, '原始文本在提交时才拆分');
    assert.match(source, /max-sm:size-11/, '关闭按钮手机 44px');
    assert.match(source, /td\('idTip'\)/);
    assert.doesNotMatch(source, /'dev'/, '开发类型已退役');
    assert.doesNotMatch(source, /<textarea[\s\S]{0,400}onChange=\{\(event\) => set\(\{ literals: event\.target\.value\.split/);
});

test('B (semantic): risk-cost failure shows retry instead of zeros and methods avoid a duplicate switch label', () => {
    const cost = mod('risk-audit/risk-cost.tsx');
    assert.match(cost, /costQuery\.isError/);
    assert.match(cost, /role="alert"/);
    assert.match(cost, /costQuery\.refetch\(\)/);
    assert.match(cost, /t\('cost\.unpriced'\)/); assert.match(cost, /formatAuditCost\(/);
    const methods = mod('risk-audit/risk-methods.tsx');
    assert.equal((methods.match(/t\('openai\.toggle'\)/g) || []).length, 1, '同一个开关不再重复写一遍标签');
    assert.match(methods, /break-words[^\n]*\{t\('openai\.desc'\)\}/);
});
