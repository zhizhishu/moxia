// Match archguard's physical-line count. UI slice budgets are advice, not test failures.
function warnIfLong(t, file, source, limit = 500) {
    const lines = source.split('\n').length - Number(source.endsWith('\n'));
    if (lines > limit) t.diagnostic(`warning: ${file} has ${lines} physical lines, recommended maximum ${limit}`);
}

module.exports = { warnIfLong };
