// Independent TypeScript golden generator for the fingerprint snapshot at lm-detector 10d6bf29.
//
// Run only on the Linux validation host with Node 22.23.4 (registerHooks + --experimental-strip-types).
// All upstream files are read with `git show <pinned commit>:<path>`; the reference repository's working tree
// and HEAD are never used (the checked-out HEAD can be older than the pinned data commit).
//
//   node --experimental-strip-types generate-reference.mjs <reference-git-repo> <evidence-dir> <old-checkout-or-fingerprint-dir>
//
// Expected values come from the pinned upstream TypeScript (shared/shared-detector.ts + shared/rerank.ts),
// never from the Go port. This script verifies ../data and never rewrites data or testdata in place:
// it writes candidate g_*.json, reference_manifest.json and comparison evidence into <evidence-dir> for review.
// Refresh data first with testdata/upgrade-data.mjs, then review/replace testdata fixtures and regenerate neighbors.
import { execFileSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { existsSync } from 'node:fs'
import { mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { registerHooks } from 'node:module'
import { tmpdir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

const sourceCommit = '10d6bf291a03424066f7e6fa6854f51d58600371'
const reviewed = {
  detector: '687a5804fc184ea7f714825363e85f2e4a94cd57f0d0d59c41dcc11ecf275512',
  bank: 'b06b8a48d10214ec8248ac6a92b665b45c49db224fb702f3f20f47cec918b7c4',
  reference: 'aa72b5b2c08c9b4637e34e31c10faa66b0e561526f02af40928d7817314ba168',
  suite: '18ccae737392254cbe3bc274a01d5adc8f896a64e79d2bacac0d3ac1444f40c9',
}
const expected = {
  model_count: 90,
  total_references: 4357,
  built_at: '2026-12-27T08:59:18.383Z',
  rerank_version: 2,
  tau: 6.694377785929989,
  rerank_tau: 4.334954664799259,
  transition_tau: 4.319277081571435,
}
const upstreamFiles = [
  'shared/fingerprint-core.js', 'shared/detector-codec.ts', 'shared/positional.ts', 'shared/shared-detector.ts',
  'shared/reference.ts', 'shared/rerank.ts', 'shared/rerank-wasm.ts', 'shared/types.ts',
  'data/shared_detector.bin', 'data/unified_bank.json', 'data/unified_reference.jsonl', 'data/enrollment-suite.json',
]

const [referenceArg, evidenceArg, baselineArg] = process.argv.slice(2)
if (!referenceArg || !evidenceArg || !baselineArg) {
  throw new Error('reference git repository, evidence directory and old checkout/fingerprint directory are required')
}
const referenceRepo = resolve(referenceArg)
const evidence = resolve(evidenceArg)
const baseline = resolve(baselineArg)
const here = dirname(fileURLToPath(import.meta.url))
const data = resolve(here, '../data')
const sha256 = bytes => createHash('sha256').update(bytes).digest('hex')
const readJSON = async path => JSON.parse(await readFile(path, 'utf8'))
const writeJSON = (path, value) => writeFile(path, JSON.stringify(value, null, 2) + '\n')
const gitShow = path => execFileSync('git', ['-C', referenceRepo, 'show', `${sourceCommit}:${path}`], { maxBuffer: 256 * 1024 * 1024 })

const reference = await mkdtemp(join(tmpdir(), 'lmfpd-ref-'))
let exitCode = 0
try {
  for (const file of upstreamFiles) {
    const target = join(reference, file)
    await mkdir(dirname(target), { recursive: true })
    await writeFile(target, gitShow(file))
  }
  const oldData = existsSync(resolve(baseline, 'data/models.json'))
    ? baseline : resolve(baseline, 'internal/modelverify/fingerprint')

  registerHooks({
    resolve(specifier, context, nextResolve) {
      if (specifier.startsWith('.') && !extname(specifier) && context.parentURL?.startsWith(pathToFileURL(reference + '/').href)) {
        const candidate = new URL(specifier + '.ts', context.parentURL)
        if (existsSync(candidate)) return nextResolve(candidate.href, context)
      }
      return nextResolve(specifier, context)
    }
  })
  const upstream = path => import(pathToFileURL(resolve(reference, 'shared', path)).href)
  const core = await upstream('fingerprint-core.js')
  const { decodeDetector } = await upstream('detector-codec.ts')
  const { positionalDecision } = await upstream('positional.ts')
  const { analyzeSharedOutputs, baseRanking, calibrateRanking, rankSharedNumbers, supportsSharedDetector } = await upstream('shared-detector.ts')
  const { parseReference } = await upstream('reference.ts')

  const detectorBytes = await readFile(resolve(reference, 'data/shared_detector.bin'))
  const bankBytes = await readFile(resolve(reference, 'data/unified_bank.json'))
  const referenceBytes = await readFile(resolve(reference, 'data/unified_reference.jsonl'))
  const suiteBytes = await readFile(resolve(reference, 'data/enrollment-suite.json'))
  for (const [name, bytes, want] of [['detector', detectorBytes, reviewed.detector], ['bank', bankBytes, reviewed.bank],
    ['reference', referenceBytes, reviewed.reference], ['suite', suiteBytes, reviewed.suite]]) {
    if (sha256(bytes) !== want) throw new Error(`${name} is not the reviewed ${sourceCommit} blob`)
  }
  const bank = JSON.parse(bankBytes.toString('utf8'))
  const detector = decodeDetector(new Uint8Array(detectorBytes))
  if (sha256(referenceBytes) !== bank.reference_sha256 || !supportsSharedDetector(bank, detector)) {
    throw new Error('Mismatched reference, bank or detector')
  }
  if (bank.built_at !== expected.built_at || bank.models.length !== expected.model_count ||
      bank.models.reduce((sum, model) => sum + model.response_count, 0) !== expected.total_references ||
      detector.rerank?.length !== expected.model_count || detector.rerank_version !== expected.rerank_version ||
      Math.abs(detector.calibration?.tau - expected.tau) > 1e-12 ||
      Math.abs(detector.calibration?.rerank_tau - expected.rerank_tau) > 1e-12 ||
      Math.abs(detector.calibration?.transition_tau - expected.transition_tau) > 1e-12) {
    throw new Error('Reviewed detector shape, version or temperatures changed')
  }
  const tsWasmSource = await readFile(resolve(reference, 'shared/rerank-wasm.ts'), 'utf8')
  const tsWasmBase64 = tsWasmSource.match(/export default '([^']+)'/)?.[1]
  if (!tsWasmBase64) throw new Error('Upstream shared/rerank-wasm.ts has no embedded kernel')
  const tsKernelBytes = Buffer.from(tsWasmBase64, 'base64')

  const batches = parseReference(referenceBytes.toString('utf8'))
  const oldBank = await readJSON(resolve(oldData, 'data/models.json'))
  const oldDetector = decodeDetector(new Uint8Array(await readFile(resolve(oldData, 'data/detector.bin'))))
  const existing = await readJSON(resolve(oldData, 'testdata/g_full.json'))
  const inputs = existing.map(({ source, texts, expected_count }) => ({ source, texts, expected_count }))
  // Models enrolled since the previous snapshot. Their reference answers exist in the new bank, so they join the
  // fixtures; the old bank cannot rank them, so they stay out of the before/after comparison further down.
  const additional = ['gpt-5.5', 'gemini-3.1-pro-preview', 'gemini-4-argon', 'gemini-4-carbon', 'gemini-4-hydrogen',
    'step-5', 'ergo-1.0', 'minimax-m4', 'qwen4-35b-a3b', 'muse-ember-1.1', 'deepseek-v4.1-flash-1214', 'gpt-6.3-astra',
    'claude-opus-5.6', 'claude-sonnet-5.6', 'gemini-helium', 'hy4.1-flash', 'kimi-k3.2-flash', 'mistral-5-flash', 'mistral-5-nano']
  for (const id of additional) {
    if (inputs.some(input => input.source === id)) continue
    const samples = batches.filter(batch => batch.model.id === id).flatMap(batch => batch.samples)
    const picked = ['query-01', 'query-02', 'query-03'].map(challenge => samples.find(sample => sample.challenge_id === challenge))
    if (picked.some(sample => !sample)) throw new Error('Missing fixed reference samples for ' + id)
    inputs.push({ source: id, texts: picked.map(sample => sample.text), expected_count: picked.map(sample => sample.expected_count) })
  }
  // Keep independent complete triples from high-effort and shared-identity batches as regression inputs.
  const queryIDs = ['query-01', 'query-02', 'query-03']
  for (const batch of batches.filter(b => ['gpt-6.3-astra', 'gpt-6-astra'].includes(b.model.id))) {
    const picked = queryIDs.map(id => batch.samples.find(s => s.challenge_id === id))
    if (picked.some(s => !s)) throw new Error('Incomplete reference triple: ' + batch.id)
    const texts = picked.map(s => s.text)
    if (!inputs.some(input => JSON.stringify(input.texts) === JSON.stringify(texts))) {
      inputs.push({ source: batch.model.id + ':' + batch.id, texts, expected_count: picked.map(s => s.expected_count) })
    }
  }
  const analyze = (input, bankValue, artifact) => analyzeSharedOutputs(
    input.texts.map((text, index) => ({ text, expected_count: input.expected_count[index] })), bankValue, artifact, { allowPartial: true })
  const summary = analysis => ({
    decision: analysis.decision ?? 'scorable', prediction: analysis.prediction, family: analysis.family_prediction,
    probability: analysis.probability, score: analysis.ranking_score,
    top5: analysis.results.slice(0, 5).map(({ model, score }) => ({ model, score }))
  })
  const golden = inputs.map(input => ({ ...input, ...summary(analyze(input, bank, detector)) }))
  const notScorable = golden.filter(item => item.decision !== 'scorable')
  if (notScorable.length) {
    throw new Error('A full golden fixture is not scorable: ' +
      notScorable.map(item => item.source + '=' + item.decision).join(', '))
  }
  const parseInputs = (await readJSON(resolve(oldData, 'testdata/g_parse.json'))).map(item => item.in)
  const parseGolden = parseInputs.map(input => {
    const numbers = core.parseNumbers(input)
    return { in: input, want: null, got: numbers, counts: core.countNumbers(numbers) }
  })
  const seq = (await readJSON(resolve(oldData, 'testdata/g_feat.json'))).seq
  const featureGolden = {
    seq, hellinger: core.hellingerFeature(core.countNumbers(seq)), ordered: core.orderedBlockFeature(seq),
    robust: core.robustScoreNumbers(seq, bank), positional: positionalDecision(seq, detector.ranker.positional)
  }
  const oldScores = (await readJSON(resolve(oldData, 'testdata/g_calib.json'))).scores
  const scores = detector.model_ids.map((_, index) => oldScores[index % oldScores.length])
  const calibration = {
    scores, probs: calibrateRanking(scores, detector),
    first_pass_probs: calibrateRanking(scores, { ...detector, rerank: undefined })
  }
  if (!calibration.probs) throw new Error('Calibration is not bound to the reviewed detector')
  const models = {
    schema: 'octopus-fingerprint-models-v1', built_at: bank.built_at, reference_sha256: bank.reference_sha256,
    minimum_valid_numbers: bank.minimum_valid_numbers, recommended_queries: bank.recommended_queries,
    models: bank.models.map(({ id, display_name, family, family_name, response_count }) =>
      ({ id, display_name, family, family_name, response_count }))
  }

  // ../data is preinstalled and reviewed: detector.bin and suite.json must stay byte-identical upstream copies and
  // models.json must still be exactly the table this pin trims from unified_bank.json. The generator only verifies
  // them and never rewrites them; refreshing ../data is a separate reviewed step (see data/README.md).
  const canonical = value => JSON.stringify(value, (_, item) => item && typeof item === 'object' && !Array.isArray(item)
    ? Object.fromEntries(Object.keys(item).sort().map(key => [key, item[key]])) : item)
  for (const [name, expectedBytes] of [['detector.bin', detectorBytes], ['suite.json', suiteBytes]]) {
    const installed = await readFile(resolve(data, name))
    if (!installed.equals(expectedBytes)) {
      throw new Error(`../data/${name} is not the reviewed upstream file; run upgrade-data.mjs in a reviewed step first`)
    }
  }
  const installedModels = await readFile(resolve(data, 'models.json'), 'utf8')
  if (canonical(JSON.parse(installedModels)) !== canonical(models)) {
    throw new Error('../data/models.json is stale or drifted; run upgrade-data.mjs in a reviewed step first')
  }
  await mkdir(evidence, { recursive: true })
  for (const [name, value] of Object.entries({ 'g_parse.json': parseGolden, 'g_feat.json': featureGolden,
    'g_calib.json': calibration, 'g_full.json': golden })) {
    const previous = await readFile(resolve(oldData, 'testdata', name), 'utf8')
    await writeFile(resolve(evidence, name), JSON.stringify(value) + (previous.endsWith('\n') ? '\n' : ''))
  }
  const manifest = {
    source_repository: 'https://github.com/Ikaleio/lm-detector', source_commit: sourceCommit,
    bank_built_at: bank.built_at, model_count: bank.models.length,
    reference_count: bank.models.reduce((sum, model) => sum + model.response_count, 0),
    scorer: 'lm-detector-sdk-0.4.0', rerank_version: detector.rerank_version,
    rerank_kernel: 'native-go-0.4', ts_rerank_wasm_sha256: sha256(tsKernelBytes), sample_mode: 'fixed',
    detector_sha256: sha256(detectorBytes), bank_sha256: sha256(bankBytes), reference_sha256: bank.reference_sha256,
    suite_sha256: sha256(suiteBytes),
    calibration: {
      schema: detector.calibration?.schema, method: detector.calibration?.method, run: detector.calibration?.calibration_run,
      tau: detector.calibration?.tau, rerank_tau: detector.calibration?.rerank_tau,
      transition_tau: detector.calibration?.transition_tau,
      base_sha256: detector.calibration?.binding?.base_sha256,
      reference_sha256: detector.calibration?.binding?.reference_sha256,
    },
    fixture_sources: inputs.map(input => input.source),
    note: 'Closed-set relative scores and probabilities are not proof of model identity. All expected values are exported from the reference TypeScript.'
  }
  await writeJSON(resolve(evidence, 'reference_manifest.json'), manifest)
  await writeJSON(resolve(evidence, 'catalog-reference-inputs.json'), inputs)
  // Independent TS base/final ranking pairs for the native Go 0.4 shortlist comparison.
  const rerankReference = inputs.map(input => {
    const scored = input.texts.map((text, index) =>
      core.requestedNumbers(core.parseNumbers(text), input.expected_count[index]))
    return { source: input.source, base: baseRanking(scored, detector.ranker), ranking: rankSharedNumbers(scored, detector) }
  })
  await writeJSON(resolve(evidence, 'rerank-reference.json'), rerankReference)
  const oldSources = new Set(oldBank.models.map(model => model.id))
  const comparison = inputs.filter(input => !input.source.startsWith('gemini-4-') && oldSources.has(input.source)).map(input => ({
    source: input.source, before: summary(analyze(input, oldBank, oldDetector)), after: summary(analyze(input, bank, detector))
  }))
  await writeJSON(resolve(evidence, 'catalog-legacy-ranking-comparison.json'), comparison)
  console.log(JSON.stringify({
    source_commit: sourceCommit, model_count: models.models.length,
    reference_count: manifest.reference_count, rerank_version: detector.rerank_version,
    fixtures: golden.map(({ source, prediction, family, decision }) => ({ source, prediction, family, decision })),
    legacy: comparison.map(({ source, before, after }) => ({
      source, before: before.prediction, after: after.prediction,
      unchanged: before.prediction === after.prediction && before.family === after.family && before.decision === after.decision
    }))
  }, null, 2))
} catch (error) {
  exitCode = 1
  console.error(error)
} finally {
  await rm(reference, { recursive: true, force: true })
}
if (exitCode) process.exit(exitCode)
