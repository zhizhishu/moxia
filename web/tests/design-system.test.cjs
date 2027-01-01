// Run from web/: node --test tests/design-system.test.cjs
// Source-only contracts: no dependencies, TS loader, build, browser or network.
const assert = require('node:assert/strict');
const { test } = require('node:test');
const fs = require('node:fs');
const path = require('node:path');

const ROOT = path.resolve(__dirname, '../..');
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');

// Mask comments, preserving offsets/newlines and quoted strings (including URLs).
// Template ${...} expressions are code, so their comments are masked too.
function withoutComments(source) {
    const chars = source.split('');
    const modes = [{}];
    for (let i = 0; i < chars.length; i += 1) {
        const ch = chars[i];
        const next = chars[i + 1];
        const mode = modes[modes.length - 1];
        if (mode.quote) {
            if (ch === '\\') i += 1;
            else if (ch === mode.quote) modes.pop();
            else if (mode.quote === '`' && ch === '$' && next === '{') {
                modes.push({ depth: 1 });
                i += 1;
            }
            continue;
        }
        if (ch === '/' && (next === '/' || next === '*')) {
            const block = next === '*';
            chars[i] = chars[i + 1] = ' ';
            i += 2;
            while (i < chars.length) {
                if (block && chars[i] === '*' && chars[i + 1] === '/') {
                    chars[i] = chars[i + 1] = ' ';
                    i += 1;
                    break;
                }
                if (!block && /[\r\n]/.test(chars[i])) break;
                if (!/[\r\n]/.test(chars[i])) chars[i] = ' ';
                i += 1;
            }
        } else if (ch === '/') {
            // Expression-start regex literals must not open string/comment modes.
            // In particular /^['"]|['"]$/g and /https?:\/\// occur in real sources.
            let previous = i - 1;
            while (previous >= 0 && /\s/.test(chars[previous])) previous -= 1;
            const prefix = chars.slice(Math.max(0, previous - 8), previous + 1).join('');
            if (previous < 0 || /[=(,:\[!&|?{;]/.test(chars[previous]) || /(?:=>|\b(?:return|throw|case|yield))$/.test(prefix)) {
                let inClass = false;
                for (let j = i + 1; j < chars.length && !/[\r\n]/.test(chars[j]); j += 1) {
                    if (chars[j] === '\\') j += 1;
                    else if (chars[j] === '[') inClass = true;
                    else if (chars[j] === ']') inClass = false;
                    else if (chars[j] === '/' && !inClass) {
                        i = j;
                        break;
                    }
                }
            }
        } else if (ch === '"' || ch === "'" || ch === '`') modes.push({ quote: ch });
        else if (mode.depth && ch === '{') mode.depth += 1;
        else if (mode.depth && ch === '}' && --mode.depth === 0) modes.pop();
    }
    return chars.join('');
}

// Balanced CSS blocks, ignoring braces inside quoted strings. Comments have
// already been masked; regex only locates the prelude, never the closing brace.
function blockAt(source, at) {
    const start = source.indexOf('{', at);
    assert.notEqual(start, -1, 'expected CSS block opener');
    let depth = 0;
    for (let i = start; i < source.length; i += 1) {
        const ch = source[i];
        if (ch === '"' || ch === "'") {
            const quote = ch;
            for (i += 1; i < source.length && source[i] !== quote; i += 1) {
                if (source[i] === '\\') i += 1;
            }
        } else if (ch === '{') depth += 1;
        else if (ch === '}' && --depth === 0) {
            return { start, end: i, body: source.slice(start + 1, i) };
        }
    }
    throw new Error('unbalanced CSS block');
}

const blocksOf = (source, pattern) => [...source.matchAll(pattern)]
    .map((match) => blockAt(source, match.index));
const declarations = (source) => [...source.matchAll(/(--[\w-]+)\s*:\s*([^;{}]+)(?:;|$)/g)];
function valueOf(source, name) {
    const hits = declarations(source).filter((match) => match[1] === name);
    assert.equal(hits.length, 1, `${name} must be declared exactly once in its block`);
    return hits[0][2].trim();
}
function themeSelfReferences(source) {
    return blocksOf(withoutComments(source), /@theme\s+inline\s*\{/g).flatMap((block) =>
        declarations(block.body).filter((match) =>
            [...match[2].matchAll(/var\(\s*(--[\w-]+)\s*(?:,|\))/g)]
                .some((ref) => ref[1] === match[1])
        ).map((match) => match[1])
    );
}

// These exact boundaries/prefixes are also the manual grep inventory's scope.
// Scan non-comment source, not just className: cn/cva/constants count equally.
const RULES = {
    // Grid and flex gaps depend on the controls and available width, not a fixed token list.
    'non-8pt-spacing': /(?<![A-Za-z0-9_-])(?:(?:[a-z0-9-]+:)*)(?:p|px|py|space-y)-(?:2\.5|3\.5)(?![A-Za-z0-9_-])/g,
    'deprecated-ghost-utility': /(?<![A-Za-z0-9_-])(?:(?:[a-z0-9-]+:)*)(?:custom-shadow|border-card-border)(?![A-Za-z0-9_-])/g,
    'arbitrary-z-index': /(?<![A-Za-z0-9_-])(?:(?:[a-z0-9-]+:)*)z-\[\d+\](?![A-Za-z0-9_-])/g,
};
function scan(source) {
    const clean = withoutComments(source);
    return Object.fromEntries(Object.entries(RULES).map(([rule, pattern]) =>
        [rule, [...clean.matchAll(pattern)].map((match) => match[0])]
    ));
}
function record(file, source) {
    return Object.fromEntries(Object.entries(scan(source)).filter(([, hits]) => hits.length)
        .map(([rule, hits]) => [`${file}|${rule}`, hits]));
}
function baselineErrors(actual, entries) {
    return [...new Set([...Object.keys(actual), ...Object.keys(entries)])].sort().flatMap((key) => {
        const hits = actual[key] || [];
        const limit = entries[key] || 0;
        if (hits.length === limit) return [];
        const advice = hits.length < limit
            ? 'debt removed: lower the baseline count or delete this entry'
            : 'new violations are forbidden; use standard design-system utilities';
        return [`${key}: actual ${hits.length}, baseline ${limit}; tokens: ${hits.join(', ') || '(none)'}; ${advice}`];
    });
}
function sourceFiles(dir) {
    return fs.readdirSync(dir, { withFileTypes: true }).sort((a, b) => a.name.localeCompare(b.name))
        .flatMap((entry) => {
            const file = path.join(dir, entry.name);
            if (entry.isDirectory()) return sourceFiles(file);
            return entry.isFile() && /\.tsx?$/.test(entry.name) && !/\.test\./.test(entry.name) ? [file] : [];
        });
}

const css = withoutComments(read('web/src/app/globals.css'));
const root = blocksOf(css, /:root\s*\{/g)[0].body;
const dark = blocksOf(css, /html\.dark,\s*\.dark\s*\{/g)[0].body;
const theme = blocksOf(css, /@theme\s+inline\s*\{/g)[0].body;

test('design-system: frozen brand colors and spacing geometry', () => {
    assert.equal(valueOf(root, '--background'), 'oklch(0.9331 0.0081 98.8844)');
    assert.equal(valueOf(root, '--primary'), 'oklch(0.6205 0.1199 144.8607)');
    assert.equal(valueOf(root, '--spacing'), '0.25rem');
});

test('design-system: no @theme inline variable may refer to itself', () => {
    assert.deepEqual(themeSelfReferences(css), [], 'theme variable self-reference cycle');
});

test('design-system: elevation mappings, compatibility utilities and required tokens', () => {
    const elevations = {
        '-2xs': '0 1px 3px 0px hsl(0 0% 0% / 0.05)',
        '-xs': '0 1px 3px 0px hsl(0 0% 0% / 0.05)',
        '-sm': '0 1px 3px 0px hsl(0 0% 0% / 0.10), 0 1px 2px -1px hsl(0 0% 0% / 0.10)',
        '': '0 1px 3px 0px hsl(0 0% 0% / 0.10), 0 1px 2px -1px hsl(0 0% 0% / 0.10)',
        '-md': '0 1px 3px 0px hsl(0 0% 0% / 0.10), 0 2px 4px -1px hsl(0 0% 0% / 0.10)',
        '-lg': '0 1px 3px 0px hsl(0 0% 0% / 0.10), 0 4px 6px -1px hsl(0 0% 0% / 0.10)',
        '-xl': '0 1px 3px 0px hsl(0 0% 0% / 0.10), 0 8px 10px -1px hsl(0 0% 0% / 0.10)',
        '-2xl': '0 1px 3px 0px hsl(0 0% 0% / 0.25)',
    };
    for (const [suffix, value] of Object.entries(elevations)) {
        for (const scope of [root, dark]) assert.equal(valueOf(scope, `--elevation${suffix}`), value);
        assert.equal(valueOf(theme, `--shadow${suffix}`), `var(--elevation${suffix})`);
    }
    for (const scope of [root, dark]) assert.equal(valueOf(scope, '--card-border'), 'var(--border)');
    assert.equal(valueOf(theme, '--color-card-border'), 'var(--card-border)');
    assert.equal(valueOf(theme, '--radius-2xl'), '1rem');
    assert.equal(valueOf(theme, '--radius-3xl'), '1.5rem');
    for (const [name, value] of Object.entries({ sticky: 20, dock: 40, overlay: 50, dialog: 60, toast: 80 })) {
        assert.equal(valueOf(root, `--z-${name}`), String(value));
    }
    const utilities = blocksOf(css, /@layer\s+utilities\s*\{/g);
    const shadows = utilities.flatMap((layer) => blocksOf(layer.body, /\.custom-shadow\s*\{/g));
    assert.equal(shadows.length, 1, 'one layered custom-shadow compatibility definition');
    assert.match(shadows[0].body, /box-shadow:\s*var\(--elevation-sm\)\s*;/);
});

test('design-system: <40rem forms and hit areas are continuous and inside @layer base', () => {
    assert.doesNotMatch(css, /max-width:\s*(?:639|640)px/);
    const layers = blocksOf(css, /@layer\s+base\s*\{/g);
    const mobile = blocksOf(css, /@media\s*\(width\s*<\s*40rem\)\s*\{/g);
    const forms = mobile.filter((block) => /input\s*,\s*select\s*,\s*textarea\s*\{\s*font-size:\s*16px\s*;/.test(block.body));
    const targets = mobile.filter((block) => /min-height:\s*44px\s*;/.test(block.body));
    assert.equal(forms.length, 1, '16px input/select/textarea rule must use <40rem');
    assert.equal(targets.length, 1, '44px hit-area rule must use <40rem');
    assert.match(targets[0].body, /min-width:\s*44px\s*;/);
    for (const media of [...forms, ...targets]) {
        assert.ok(layers.some((layer) => layer.start < media.start && layer.end > media.end),
            'mobile rule must be structurally nested in @layer base');
    }
});

test('design-system: initial-loader background uses the native theme color (Track A)', () => {
    assert.doesNotMatch(read('web/src/app/layout.tsx'), /hsl\(\s*var\(\s*--background\s*\)\s*\)/);
});

test('design-system: source debt matches every per-file baseline count exactly', () => {
    const fixture = JSON.parse(read('web/tests/fixtures/design-system-baseline.json'));
    assert.deepEqual(Object.keys(fixture), ['entries']);
    const entries = fixture.entries;
    assert.ok(entries && typeof entries === 'object' && !Array.isArray(entries));
    for (const [key, count] of Object.entries(entries)) {
        const [file, rule, extra] = key.split('|');
        assert.ok(!extra && file.startsWith('web/src/') && /\.tsx?$/.test(file) && !file.includes('\\'), key);
        assert.ok(Object.hasOwn(RULES, rule), `unknown baseline rule: ${key}`);
        assert.ok(Number.isInteger(count) && count > 0, `positive exact count required: ${key}`);
    }
    const files = sourceFiles(path.join(ROOT, 'web/src'));
    assert.ok(files.length > 0, 'source scan must not be empty');
    const actual = Object.assign({}, ...files.map((file) =>
        record(path.relative(ROOT, file).split(path.sep).join('/'), fs.readFileSync(file, 'utf8'))));
    assert.deepEqual(baselineErrors(actual, entries), [], 'design-system baseline drift');
});

test('design-system guard self-check: shadow cycles cannot pass', () => {
    assert.deepEqual(themeSelfReferences('@theme inline { --shadow-sm: var(--elevation-sm); }'), []);
    assert.deepEqual(themeSelfReferences('@theme inline { --shadow-sm: var(--shadow-sm); }'), ['--shadow-sm']);
    assert.deepEqual(themeSelfReferences('@theme inline { --a: calc(1px + var(--a)); }'), ['--a']);
    assert.deepEqual(themeSelfReferences('@theme inline { --shadow-sm: var(--shadow-sm) }'), ['--shadow-sm']);
});

test('design-system guard self-check: new files, increases and stale allowances all fail', () => {
    for (const [rule, token] of [
        ['non-8pt-spacing', 'px-2.5'],
        ['deprecated-ghost-utility', 'custom-shadow'],
        ['deprecated-ghost-utility', 'border-card-border'],
        ['arbitrary-z-index', 'z-[200]'],
    ]) {
        const file = 'web/src/guard-fixture.tsx';
        const key = `${file}|${rule}`;
        const actual = record(file, `const cls = "${token}";`);
        assert.deepEqual(actual[key], [token], `${token} must be detected`);
        assert.deepEqual(baselineErrors(actual, { [key]: 1 }), []);
        assert.match(baselineErrors(actual, {})[0], /actual 1, baseline 0/);
        const newFile = baselineErrors(record('web/src/new.tsx', `"${token}"`), { [key]: 1 });
        assert.ok(newFile.some((error) => error.includes(`web/src/new.tsx|${rule}`) && error.includes(token)));
        const increased = baselineErrors(record(file, `"${token} ${token}"`), { [key]: 1 });
        assert.equal(increased.length, 1);
        assert.ok(increased[0].includes(key) && increased[0].includes(token));
        assert.match(increased[0], /actual 2, baseline 1/);
        assert.match(baselineErrors({}, { [key]: 1 })[0], /lower the baseline count or delete/);
    }
});

test('design-system guard self-check: token boundaries, variants, comments and literals', () => {
    assert.deepEqual(scan('"gap-2.5 sm:gap-3.5 gap-x-2.5"')['non-8pt-spacing'], []);
    const tokens = ['p', 'px', 'py', 'space-y'].flatMap((prefix) =>
        [`${prefix}-2.5`, `sm:md:${prefix}-3.5`]);
    assert.deepEqual(scan(`"${tokens.join(' ')}"`)['non-8pt-spacing'], tokens);
    const ignored = scan('// gap-2.5 custom-shadow z-[200]\n/* sm:py-3.5 border-card-border */');
    assert.ok(Object.values(ignored).every((hits) => hits.length === 0));
    const boundaries = scan('"not-gap-2.5 gap-2.50 p-3.5x custom-shadowed border-card-borderish z-[200]x"');
    assert.ok(Object.values(boundaries).every((hits) => hits.length === 0));
    assert.deepEqual(scan('const url = "https://upstream.example/px-2.5";')['non-8pt-spacing'], ['px-2.5']);
    assert.deepEqual(scan('const cls = "/* custom-shadow */";')['deprecated-ghost-utility'], ['custom-shadow']);
    assert.deepEqual(scan('const cls = `py-2.5 ${ /* py-3.5 */ value }`;')['non-8pt-spacing'], ['py-2.5']);
    const regexes = String.raw`const re = /^['"]|['"]$/g;
// gap-2.5 custom-shadow z-[200]
const url = /https?:\/\//; /* gap-3.5 */
const cls = "sm:py-2.5";`;
    assert.deepEqual(scan(regexes), {
        'non-8pt-spacing': ['sm:py-2.5'], 'deprecated-ghost-utility': [], 'arbitrary-z-index': [],
    });
    assert.deepEqual(scan('"hover:custom-shadow sm:z-[200]"')['deprecated-ghost-utility'], ['hover:custom-shadow']);
    assert.deepEqual(scan('"hover:custom-shadow sm:z-[200]"')['arbitrary-z-index'], ['sm:z-[200]']);
});
