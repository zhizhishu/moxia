'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const { dialogHarness, savedChannel, find, text } = require('./channel-test-harness.test.cjs');

function fixture() {
    const channel = savedChannel({ keys: [21, 22, 23].map(id => ({ id, enabled: id !== 22, channel_key: 'fake-key-' + id })) });
    const h = dialogHarness(channel);
    const picker = () => find(h.tree(), n => n.type === 'Select' && find(n, x => x.props?.id === 'probe-key-1').length > 0)[0];
    h.render();
    const select = value => { picker().props.onValueChange(value); h.render(); };
    return { h, select, channel, picker };
}

test('default test uses channel policy; explicit pin includes the numeric ID, never the channel secret', async () => {
    const { h, select, picker } = fixture();
    assert.doesNotMatch(text(picker()), /fake-key|#22/);
    await h.run().props.onClick();
    assert.equal(h.writes.length, 1);
    assert.equal(h.writes[0].channel_key_id, undefined);
    select('21');
    h.respond(async () => ({ results: [{ success: true, channel_id: 1, channel_key_id: 23 }] }));
    await h.run().props.onClick();
    assert.equal(h.toasts.at(-1).kind, 'error', 'a different key must not pass');
    assert.equal(h.writes[1].channel_key_id, 21);
    assert.doesNotMatch(JSON.stringify(h.writes), /fake-key/);
});

test('all keys have separate results; disabled key is not tested and a stale selection fails closed', async () => {
    const { h, select, channel } = fixture();
    select('all');
    h.respond(async request => ({ results: [{ success: request.channel_key_id === 23, channel_key_id: request.channel_key_id, duration_ms: 13, error: 'fixture-failure' }] }));
    await h.run().props.onClick(); h.render();
    assert.deepEqual(h.writes.map(r => r.channel_key_id).sort(), [21, 23]);
    assert.equal(h.toasts.at(-1).kind, 'warning');
    const table = find(h.tree(), n => n.type === 'TableBody').map(text).join(' ');
    assert.match(table, /Key #21/); assert.match(table, /Key #23/);
    select('21');
    channel.keys[0].enabled = false;
    h.render();
    assert.equal(h.run().props.disabled, true);
    await h.run().props.onClick();
    assert.equal(h.writes.length, 2);
});
