// Run from web/: node --test tests/channel-revision-conflict.test.cjs
//
// Wave 3 Stage 1 B-lane regression: the channel edit dialog must pin the revision
// when editing opens, submit expected_revision, handle 428/409 by keeping the draft
// and never auto-retry, and quick write entry points must carry expected_revision.
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { test } = require('node:test');

const ROOT = path.join(__dirname, '..');
const read = (rel) => readFileSync(path.join(ROOT, rel), 'utf8');

test('channel edit pins revision on open and submits expected_revision', () => {
    const card = read('src/components/modules/channel/CardContent.tsx');
    assert.match(card, /const \[revisionAtEdit, setRevisionAtEdit\] = useState\(channel\.config_revision \?\? 0\)/);
    assert.match(card, /const req: UpdateChannelRequest = \{ id: channel\.id, expected_revision: revisionAtEdit,/);
    assert.match(card, /setRevisionAtEdit\(channel\.config_revision \?\? 0\)/);
});

test('428/409 conflict keeps the draft and does not auto-retry', () => {
    const card = read('src/components/modules/channel/CardContent.tsx');
    assert.match(card, /err\?\.code === 409 \|\| err\?\.code === 428/);
    assert.match(card, /channel_revision_conflict/);
    assert.match(card, /setRevisionConflict\(/);
    assert.match(card, /onSuccess: \(\) => \{[\s\S]*setIsEditing\(false\)/);
    const onError = card.slice(card.indexOf('onError: (error) => {'), card.indexOf('});', card.indexOf('onError: (error) => {')));
    assert.doesNotMatch(onError, /updateChannel\.mutate|setFormData|setIsEditing\(false\)/,
        'conflict handler must keep the draft and never automatically retry');
});

test('quick enable, probe toggle, redact card and key paste carry expected_revision', () => {
    assert.match(read('src/components/modules/channel/Card.tsx'), /expected_revision: channel\.config_revision \?\? 0/);
    assert.match(read('src/components/modules/channel/ChannelProbeToggle.tsx'), /expected_revision: channel\.config_revision \?\? 0/);
    assert.match(read('src/components/modules/redact/ChannelRedactCard.tsx'), /expected_revision: raw\.config_revision \?\? 0/);
    assert.match(read('src/components/modules/channel/createPayload.ts'), /expected_revision: existing\.config_revision \?\? 0/);
    assert.match(read('src/api/endpoints/channel/hooks/types.ts'), /expected_revision: number;/);
    assert.match(read('src/api/endpoints/channel/hooks/list.ts'), /config_revision: item\.config_revision \?\? 0/);
});
