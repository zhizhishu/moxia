'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const { load } = require('./load-typescript.cjs');
const mod = 'src/components/modules/log/';
const { validLogID, pastedLogID } = load(mod+'request-number.ts');
const { attemptKind, attemptHTTP, cancellationKind } = load(mod+'item/attempt-evidence.ts');

test('log direct lookup: public ID stays decimal; upstream IDs, ambiguous and unsafe forms never pick a log', () => {
    const big = '9007199254740993';
    for (const s of ['Service temporarily unavailable. (request id: '+big+')', 'X-Request-ID: '+big,'#'+big,'请求编号：'+big,'request_id: '+big]) assert.equal(pastedLogID(s), big);
    assert.ok(validLogID('9223372036854775807'));
    for (const s of ['0','-1','0002','1.2','1e2','2/5','9223372036854775808','12345678912345678901']) assert.equal(validLogID(s),false);
    for (const s of ['42','渠道 #123','upstream_request_id: 42','X-Upstream-Request-ID: 42','(request id: 12) (request id: 13)','request id: 99xyz','request id: 9.2','#0','request id: 9223372036854775808']) assert.equal(pastedLogID(s),undefined);
});

test('attempt receipt: HTTP status is not the outcome; concurrency needs evidence, not durations', () => {
    const loser={status:'failed',msg:'raced_out',http_status:200};
    assert.equal(attemptKind(loser),'raceLost');
    assert.equal(attemptHTTP(loser),'HTTP 200');
    assert.equal(attemptKind({status:'failed',duration:19}),undefined);
    assert.equal(attemptKind({status:'success',dispatch_mode:'race'}),'racing');
    assert.equal(attemptKind({status:'failed',dispatch_mode:'serial'}),'serial');
    assert.equal(attemptKind({status:'skipped',dispatch_mode:'serial'}),undefined);
    for (const http_status of [0, -1, 600, undefined, 502.4]) assert.equal(attemptHTTP({http_status}),'');
    assert.equal(cancellationKind({error_code:'moxia_request_canceled'}),'operatorCanceled');
    assert.equal(cancellationKind({error_code:'moxia_client_canceled'}),'clientCanceled');
    assert.equal(cancellationKind({error_status:499}),undefined);
});

test('a canceled contender is not named as a failed channel or described as fallback', () => {
    const { getLogVerdict } = load(mod+'humanize.ts');
    const attempts = [{channel_name:'primary',status:'failed',dispatch_mode:'serial'},
        {channel_name:'other',status:'failed',msg:'raced_out'}, {channel_name:'winner',status:'success',dispatch_mode:'race'}];
    const v=getLogVerdict({attempts},'warn');
    assert.match(v.text,/primary/);assert.match(v.text,/winner/);
    assert.doesNotMatch(v.text,/other|自动切换|重试成功/);
    assert.match(getLogVerdict({error_code:'moxia_request_canceled'},'error').text,/管理员/);
});

test('a request number uses one exact path without passing pasted text to the list', async () => {
    const calls = [];
    const { fetchLogById } = load('src/api/endpoints/log/hooks/records.ts', {
        '@tanstack/react-query': {}, 'next-intl': {}, '../client': {apiClient:{get:(...args)=>calls.push(args)}}, '../../../client': {}, './user': {},
        '@/lib/log-export': {}, '@/lib/log-live-buffer': {}, '@/lib/logger': {}, '@/components/common/Toast': {},
    });
    const signal = new AbortController().signal;
    await fetchLogById('9007199254740993',signal);
    assert.deepEqual(calls,[['/api/v1/log/9007199254740993',undefined,{signal}]]);
    await assert.rejects(fetchLogById('1?user_id=7',signal));
    assert.equal(calls.length,1);
});
