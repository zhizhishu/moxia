'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const path = require('node:path');
const fs = require('node:fs');
const ts = require('typescript');

test('glide segments keep equal tracks and the built-in pill inset', () => {
    const src = path.resolve(__dirname, '../src');
    let drawer = false;
    for (const file of fs.readdirSync(src, { recursive: true })) {
        if (!file.endsWith('.tsx')) continue;
        const source = fs.readFileSync(path.join(src, file), 'utf8');
        if (!source.includes('glide')) continue;
        const root = ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
        function visit(node) {
            if (ts.isJsxSelfClosingElement(node) || ts.isJsxOpeningElement(node)) {
                const attrs = node.attributes.properties.filter(ts.isJsxAttribute);
                const get = (name) => attrs.find((attr) => attr.name.getText() === name);
                if (/^(Seg|Segmented)$/.test(node.tagName.getText()) && get('glide')) {
                    const css = get('className')?.initializer?.getText() ?? '';
                    assert.doesNotMatch(css, /(?:^|[\s'"\x60:])(?:inline-flex|flex|block|(?:gap(?:-x|-y)?|px?)-[^\s'"\x60]+)(?=$|[\s'"\x60])/, file + ': ' + css);
                    if (file.endsWith('users-mutate-drawer.tsx') && get('value')?.initializer.getText() === '{tab}') {
                        assert.match(css, /lg:inline-grid/);
                        drawer = true;
                    }
                }
            }
            ts.forEachChild(node, visit);
        }
        visit(root);
    }
    assert.ok(drawer, 'the seven drawer tabs must use glide on desktop');
});
