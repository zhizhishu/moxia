'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const path = 'src/components/modules/admin-pet/session.ts';
const mem = load(path, { '@/api/client': { apiClient: {} } });

test('a long chat keeps bounded recent pairs and earlier topics, never replays tools or sensitive turns', () => {
    let t = mem.freshThread();
    for (let i = 0; i < 80; i++) {
        t = mem.addPair(t, `话题${i}`, { role: 'assistant', content: `回答${i}` }, false);
    }
    assert.equal(t.omitted, 48);
    assert.equal(t.visible.length, 64);
    assert.equal(t.visible[0].content, '话题48');
    const out = mem.forModel(t, '继续');
    assert.equal(out.messages.length, 9);
    assert.equal(out.messages[0].content, '话题76');
    assert.deepEqual(out.earlier, ['话题0','话题72','话题73','话题74','话题75']);
    assert.ok(out.messages.every(m => Object.keys(m).length === 2));
    t = mem.addPair(t, 'sample', { role: 'assistant', content: 'sensitive text', reads: ['inspect_record'] }, true);
    t = mem.addPair(t, '我的个人问题', { role: 'assistant', content: '偏好', personal: true }, true);
    assert.equal(mem.ordinaryOnly(t).visible.some(m => m.private), false);
    assert.equal(mem.ordinaryOnly(t,true).visible.at(-1).content, '偏好');
    for (let i = 0; i < 12; i++) t = mem.addPair(t, '😀'.repeat(150) + i, {role:'assistant',content:'y'.repeat(4000)}, false);
    const packed = mem.forModel(t, '问'.repeat(4000));
    assert.ok(packed.messages.reduce((n,m)=>n+Array.from(m.content).length,0)<=12000);
    assert.ok(packed.earlier.length<=5 && packed.earlier.every(m=>Array.from(m).length<=120));
    assert.doesNotMatch(JSON.stringify(packed), /sample|sensitive|偏好|inspect_record|我的个人/);
    assert.deepEqual(mem.forModel(mem.freshThread(),'你好').earlier,[]);
    let pinned = mem.freshThread();
    for (let i = 0; i < 7; i++) pinned = mem.addPair(pinned, '雨天的诗' + i, { role:'assistant',content:'不可作为摘要的回复',personal:true },true,true);
    assert.deepEqual(mem.forModel(pinned,'继续').earlier,['雨天的诗0','雨天的诗1','雨天的诗2']);
    const detached = mem.detachMemory(pinned);
    assert.equal(detached.visible.length,14);
    assert.deepEqual(mem.forModel(detached,'再来').earlier,[]);
    assert.equal(mem.forModel(detached,'再来').messages.length,1);
});

test('a mention needs one exact object, no bare numbers, and string log IDs retain precision', () => {
    assert.equal(mem.mentioned('渠道 #3 和渠道 #7'),undefined);
    assert.equal(mem.mentioned('金额是 1234.50'),undefined);
    assert.equal(mem.mentioned('请求 #9007199254740999').selection.log_id,'9007199254740999');
    assert.equal(mem.mentioned('看审查记录 #45').record_id,45);
    assert.equal(mem.mentioned('提示词 #8').selection.prompt_id,8);
    assert.equal(mem.pageObject('log',{closest:()=>({dataset:{channelId:'12'}})}),undefined);
    assert.equal(mem.pageObject('risk-audit',{closest:()=>({dataset:{auditRecordId:'45'}})}).record_id,45);
    assert.equal(mem.pageObject('channel',{closest:()=>({dataset:{channelId:'0'}})}),undefined);
});

test('remembered references are private to this admin and exact chat model; three per request', () => {
    assert.notEqual(mem.pinKey(1, 'm'),mem.pinKey(2, 'm'));
    assert.notEqual(mem.pinKey(1, 'm'),mem.pinKey(1, 'n'));
    const pins=[{id:9,scope:'personal'}];
    const next=[...pins,{id:2,scope:'audit'},{id:3,scope:'logs'},{id:4,scope:'audit'},{id:5,scope:'audit'}];
    assert.deepEqual(mem.attached({scope:'audit_record'},pins,next).map(m=>m.id),[9,2,4]);
    assert.deepEqual(mem.attached({scope:'none'},pins,next).map(m=>m.id),[9]);
});
