// Reproducible data upgrade for internal/modelverify/fingerprint/data (lm-detector / dubias 0.4 snapshot).
//
// This script NEVER reads the reference repository's working tree or HEAD. Every upstream file is extracted
// exactly as a Git blob at the pinned commit with `git show <commit>:<path>`, then verified against the reviewed
// SHA-256 table below. Run it only from the Linux validation host; it is not run by tests.
//
//   node internal/modelverify/fingerprint/testdata/upgrade-data.mjs <reference-git-repo> <fingerprint-dir> [--apply]
//
// Without --apply it verifies and prints the summary without writing anything. With --apply it writes only:
//   data/detector.bin   exact bytes of data/shared_detector.bin
//   data/suite.json     exact bytes of data/enrollment-suite.json (same 36 fixed challenges as before)
//   data/models.json    projection of data/unified_bank.json (90 models, 4357 reference answers)
//
// It does NOT touch testdata/g_*.json, testdata/reference_manifest.json, data/neighbors.json or rerank.wasm.
// After --apply, regenerate goldens with testdata/generate-reference.mjs and then neighbors with
//   MOXIA_REGEN_FP_NEIGHBORS=1 go test ./internal/modelverify/fingerprint -run TestRegenerateNeighbors
import { execFileSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { mkdir, writeFile } from 'node:fs/promises'
import { resolve } from 'node:path'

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
  batches: 218,
  built_at: '2026-12-27T08:59:18.383Z',
  rerank_version: 2,
  tau: 6.694377785929989,
  rerank_tau: 4.334954664799259,
  transition_tau: 4.319277081571435,
}

const [referenceArg, fingerprintArg, ...flags] = process.argv.slice(2)
if (!referenceArg || !fingerprintArg) {
  throw new Error('usage: node upgrade-data.mjs <reference-git-repo> <fingerprint-dir> [--apply]')
}
const apply = flags.includes('--apply')
const reference = resolve(referenceArg)
const fingerprint = resolve(fingerprintArg)
const sha256 = bytes => createHash('sha256').update(bytes).digest('hex')
const gitShow = path => execFileSync('git', ['-C', reference, 'show', `${sourceCommit}:${path}`], { maxBuffer: 256 * 1024 * 1024 })

const detectorBytes = gitShow('data/shared_detector.bin')
const bankBytes = gitShow('data/unified_bank.json')
const referenceBytes = gitShow('data/unified_reference.jsonl')
const suiteBytes = gitShow('data/enrollment-suite.json')
for (const [name, bytes, want] of [
  ['detector', detectorBytes, reviewed.detector],
  ['bank', bankBytes, reviewed.bank],
  ['reference', referenceBytes, reviewed.reference],
  ['suite', suiteBytes, reviewed.suite],
]) {
  if (sha256(bytes) !== want) throw new Error(`${name} is not the reviewed ${sourceCommit} blob`)
}

const bank = JSON.parse(bankBytes.toString('utf8'))
if (bank.schema !== 'robust-number-fingerprint-bank' || bank.built_at !== expected.built_at) {
  throw new Error('Unexpected bank schema or built_at')
}
if (bank.reference_sha256 !== reviewed.reference) throw new Error('Bank reference_sha256 does not match the reference blob')
if (bank.models.length !== expected.model_count) throw new Error(`Expected ${expected.model_count} models, got ${bank.models.length}`)
const totalReferences = bank.models.reduce((sum, model) => sum + model.response_count, 0)
if (totalReferences !== expected.total_references) throw new Error(`Expected ${expected.total_references} reference answers, got ${totalReferences}`)

const batches = referenceBytes.toString('utf8').split('\n').filter(line => line.trim()).map(line => JSON.parse(line))
const sampleCount = batches.reduce((sum, batch) => sum + batch.samples.length, 0)
const referenceModels = new Set(batches.map(batch => batch.model.id))
if (batches.length !== expected.batches || sampleCount !== expected.total_references || referenceModels.size !== expected.model_count) {
  throw new Error(`Unexpected reference file shape: ${batches.length} batches, ${sampleCount} samples, ${referenceModels.size} models`)
}

// Decode shared_detector.bin exactly like shared/detector-codec.ts (MIT, same pinned commit).
const view = new DataView(detectorBytes.buffer, detectorBytes.byteOffset, detectorBytes.byteLength)
const headerLength = view.getUint32(0, true)
const start = Math.ceil((4 + headerLength) / 4) * 4
const count = (detectorBytes.length - start) / 4
const raw = new Uint8Array(count * 4)
for (let i = 0; i < count; i++) for (let b = 0; b < 4; b++) raw[i * 4 + b] = detectorBytes[start + b * count + i]
const little = new DataView(raw.buffer)
const floats = new Float32Array(count)
for (let i = 0; i < count; i++) floats[i] = little.getFloat32(i * 4, true)
const header = JSON.parse(new TextDecoder().decode(detectorBytes.subarray(4, 4 + headerLength)))
const f32 = ref => Array.from(floats.subarray(ref.$f32, ref.$f32 + ref.n))
const detector = {
  schema: header.schema,
  rerank_version: header.rerank_version,
  base_sha256: header.base_sha256,
  source_reference_sha256: header.source_reference_sha256,
  bank_built_at: header.bank_built_at,
  model_ids: header.model_ids,
  response_counts: f32(header.response_counts),
  calibration: header.calibration,
  rerank: (header.rerank ?? []).map(f32),
}
if (detector.schema !== 'shared-detector-v2' || detector.rerank_version !== expected.rerank_version) {
  throw new Error(`Unexpected detector schema/version: ${detector.schema}/${detector.rerank_version}`)
}
if (detector.bank_built_at !== bank.built_at || detector.source_reference_sha256 !== bank.reference_sha256) {
  throw new Error('Detector does not match the bank')
}
if (detector.model_ids.length !== bank.models.length || detector.response_counts.length !== bank.models.length ||
    detector.rerank.length !== bank.models.length) {
  throw new Error('Detector model/response/shortlist count mismatch')
}
for (let i = 0; i < bank.models.length; i++) {
  if (detector.model_ids[i] !== bank.models[i].id || detector.response_counts[i] !== bank.models[i].response_count) {
    throw new Error(`Detector model mismatch at ${i}`)
  }
}
const calibration = detector.calibration
if (!calibration || calibration.schema !== 'shared-confidence-v2' || calibration.method !== 'ranking-temperature' ||
    calibration.binding?.base_sha256 !== detector.base_sha256 ||
    calibration.binding?.reference_sha256 !== bank.reference_sha256 ||
    calibration.binding?.model_ids?.length !== detector.model_ids.length ||
    !calibration.binding.model_ids.every((id, i) => id === detector.model_ids[i])) {
  throw new Error('Calibration is not bound to the reviewed detector')
}
for (const [name, got, want] of [['tau', calibration.tau, expected.tau], ['rerank_tau', calibration.rerank_tau, expected.rerank_tau],
  ['transition_tau', calibration.transition_tau, expected.transition_tau]]) {
  if (!Number.isFinite(got) || Math.abs(got - want) > 1e-12) throw new Error(`Unexpected ${name}: ${got}`)
}
for (const row of detector.rerank) {
  const groups = row[0]
  if (!Number.isInteger(groups) || groups < 1 || groups > 1024) throw new Error('Invalid packed reference group count')
  let p = 1
  for (let g = 0; g < groups * 3; g++) {
    const n = row[p++]
    if (!Number.isInteger(n) || n < 80 || p + n > row.length) throw new Error('Invalid packed reference answer')
    p += n
  }
  if (p !== row.length) throw new Error('Packed reference row has trailing words')
}

const models = {
  schema: 'octopus-fingerprint-models-v1',
  built_at: bank.built_at,
  reference_sha256: bank.reference_sha256,
  minimum_valid_numbers: bank.minimum_valid_numbers,
  recommended_queries: bank.recommended_queries,
  models: bank.models.map(({ id, display_name, family, family_name, response_count }) =>
    ({ id, display_name, family, family_name, response_count })),
}
const modelsBytes = Buffer.from(JSON.stringify(models, null, 1) + '\n')

if (apply) {
  const data = resolve(fingerprint, 'data')
  await mkdir(data, { recursive: true })
  await writeFile(resolve(data, 'detector.bin'), detectorBytes)
  await writeFile(resolve(data, 'suite.json'), suiteBytes)
  await writeFile(resolve(data, 'models.json'), modelsBytes)
}
console.log(JSON.stringify({
  source_commit: sourceCommit,
  applied: apply,
  model_count: models.models.length,
  total_references: totalReferences,
  reference_batches: batches.length,
  reference_samples: sampleCount,
  detector_sha256: sha256(detectorBytes),
  bank_sha256: sha256(bankBytes),
  reference_sha256: sha256(referenceBytes),
  suite_sha256: sha256(suiteBytes),
  models_sha256: sha256(modelsBytes),
  rerank_version: detector.rerank_version,
  calibration: {
    schema: calibration.schema, method: calibration.method, run: calibration.calibration_run,
    tau: calibration.tau, rerank_tau: calibration.rerank_tau, transition_tau: calibration.transition_tau,
  },
}, null, 2))
