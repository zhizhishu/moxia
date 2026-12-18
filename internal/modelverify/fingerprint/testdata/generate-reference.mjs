// Regenerate only on the Linux validation host with Node 22.23.4. That release provides registerHooks
// (node:module API, available since 22.15) for the extensionless relative imports, and
// --experimental-strip-types is needed only to load the upstream shared/*.ts modules:
//   node --experimental-strip-types generate-reference.mjs /path/to/lm-detector /path/to/evidence /path/to/old/octopus
// All expected values come from the pinned upstream TypeScript, never the Go port.
// This verifies ../data and never rewrites it: the data files are reviewed bytes of their own commit.
import { createHash } from 'node:crypto';
import { readFile, writeFile, mkdir } from 'node:fs/promises';
import { existsSync } from 'node:fs';
import { registerHooks } from 'node:module';
import { dirname, resolve, extname } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const sourceCommit = '99c77bca4a9e07c9d17b9f3e44fd0c274e3356b7';
// Reviewed upstream snapshot (main @ sourceCommit): shared_detector.bin, unified_bank.json,
// unified_reference.jsonl and enrollment-suite.json. A mismatch means the pin moved without review.
const reviewed = {
  detector: 'a209ffa4f8b88620c884bbb3ae4494308b2a81d95996672f034413cb759ebf0f',
  bank: '866ae73584299f1a443399d70ca410a9c3590057a14ee642aa1625f0ae15ed89',
  reference: '7421147ce74aff1bb66d467a75c494634bed3eb3cc51fb021a38c325b86abe0a',
  wasm: 'de671313926e779dfd4e89fdb67428011b3bcaa88fadec5f4827bd708a507f4e',
  suite: '18ccae737392254cbe3bc274a01d5adc8f896a64e79d2bacac0d3ac1444f40c9'
};
const [referenceArg, evidenceArg, baselineArg] = process.argv.slice(2);
if (!referenceArg || !evidenceArg || !baselineArg) throw new Error('reference, evidence and baseline directories are required');
const reference = resolve(referenceArg);
const evidence = resolve(evidenceArg);
const baseline = resolve(baselineArg);
const here = dirname(fileURLToPath(import.meta.url));
const data = resolve(here, '../data');
const sha256 = bytes => createHash('sha256').update(bytes).digest('hex');
const readJSON = async path => JSON.parse(await readFile(path, 'utf8'));
const writeJSON = (path, value) => writeFile(path, JSON.stringify(value, null, 2) + '\n');

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier.startsWith('.') && !extname(specifier) && context.parentURL?.startsWith(pathToFileURL(reference + '/').href)) {
      const candidate = new URL(specifier + '.ts', context.parentURL);
      if (existsSync(candidate)) return nextResolve(candidate.href, context);
    }
    return nextResolve(specifier, context);
  }
});
const upstream = path => import(pathToFileURL(resolve(reference, 'shared', path)).href);
const core = await upstream('fingerprint-core.js');
const { decodeDetector } = await upstream('detector-codec.ts');
const { positionalDecision } = await upstream('positional.ts');
const { analyzeSharedOutputs, calibrateRanking, supportsSharedDetector } = await upstream('shared-detector.ts');
const { parseReference } = await upstream('reference.ts');
const detectorBytes = await readFile(resolve(reference, 'data/shared_detector.bin'));
const bankBytes = await readFile(resolve(reference, 'data/unified_bank.json'));
if (sha256(detectorBytes) !== reviewed.detector ||
    sha256(bankBytes) !== reviewed.bank) {
  throw new Error('Reference data is not the reviewed snapshot; review and update the source pin first');
}
const suiteBytes = await readFile(resolve(reference, 'data/enrollment-suite.json'));
if (sha256(suiteBytes) !== reviewed.suite) throw new Error('Challenge suite is not the reviewed Git blob');
const bank = JSON.parse(bankBytes.toString('utf8'));
const detector = decodeDetector(detectorBytes);
const referenceBytes = await readFile(resolve(reference, 'data/unified_reference.jsonl'));
if (sha256(referenceBytes) !== reviewed.reference || sha256(referenceBytes) !== bank.reference_sha256 ||
    !supportsSharedDetector(bank, detector)) throw new Error('Mismatched reference, bank or detector');
const installedKernel = await readFile(resolve(here, '../rerank.wasm'));
const sdkKernel = await readFile(resolve(reference, 'sdk/go/rerank.wasm'));
const webKernel = Buffer.from((await upstream('rerank-wasm.ts')).default, 'base64');
if (sha256(installedKernel) !== reviewed.wasm || !installedKernel.equals(sdkKernel) || !installedKernel.equals(webKernel))
  throw new Error('The installed, SDK and TypeScript shortlist kernels must all match');
if (bank.models.length !== 83 || detector.rerank?.length !== 83 ||
    detector.calibration?.tau !== 6.046473388162649 || detector.calibration?.rerank_tau !== 4.025871164111761)
  throw new Error('Reviewed detector shape or temperatures changed');
const batches = parseReference(referenceBytes.toString('utf8'));
const oldData = resolve(baseline, 'internal/modelverify/fingerprint');
const oldBank = await readJSON(resolve(oldData, 'data/models.json'));
const oldDetector = decodeDetector(await readFile(resolve(oldData, 'data/detector.bin')));
const existing = await readJSON(resolve(oldData, 'testdata/g_full.json'));
const inputs = existing.map(({source,texts,expected_count}) => ({source,texts,expected_count}));
// Models enrolled since the previous snapshot. Their reference answers exist in the new bank, so they join the
// fixtures; the old bank cannot rank them, so they stay out of the before/after comparison further down.
const additional = ['gpt-5.5', 'gemini-3.1-pro-preview', 'gemini-4-argon', 'gemini-4-carbon', 'gemini-4-hydrogen',
  'step-5', 'ergo-1.0', 'minimax-m4', 'qwen4-35b-a3b', 'muse-ember-1.1', 'deepseek-v4.1-flash-1214', 'gpt-6.3-astra'];
for (const id of additional) {
  if (inputs.some(input => input.source === id)) continue;
  const samples = batches.filter(batch => batch.model.id === id).flatMap(batch => batch.samples);
  const picked = ['query-01','query-02','query-03'].map(challenge => samples.find(sample => sample.challenge_id === challenge));
  if (picked.some(sample => !sample)) throw new Error('Missing fixed reference samples for ' + id);
  inputs.push({source:id,texts:picked.map(sample => sample.text),expected_count:picked.map(sample => sample.expected_count)});
}
// Keep independent complete triples from high-effort and shared-identity batches as regression inputs.
const queryIDs = ['query-01','query-02','query-03'];
for (const batch of batches.filter(b => ['gpt-6.3-astra','gpt-6-astra'].includes(b.model.id))) {
  const picked = queryIDs.map(id => batch.samples.find(s => s.challenge_id === id));
  if (picked.some(s => !s)) throw new Error('Incomplete reference triple: ' + batch.id);
  const texts = picked.map(s => s.text);
  if (!inputs.some(input => JSON.stringify(input.texts) === JSON.stringify(texts)))
    inputs.push({source:batch.model.id + ':' + batch.id,texts,expected_count:picked.map(s=>s.expected_count)});
}
const analyze = (input, bank, artifact) => analyzeSharedOutputs(
  input.texts.map((text,index) => ({text,expected_count:input.expected_count[index]})), bank, artifact, {allowPartial:true});
const summary = analysis => ({
  decision: analysis.decision ?? 'scorable', prediction:analysis.prediction, family:analysis.family_prediction,
  probability:analysis.probability, score:analysis.ranking_score,
  top5:analysis.results.slice(0,5).map(({model,score}) => ({model,score}))
});
const golden = inputs.map(input => ({...input,...summary(analyze(input,bank,detector))}));
const notScorable = golden.filter(item => item.decision !== 'scorable');
if (notScorable.length) {
  throw new Error('A full golden fixture is not scorable: ' +
    notScorable.map(item => item.source + '=' + item.decision).join(', '));
}
const parseInputs = (await readJSON(resolve(oldData,'testdata/g_parse.json'))).map(item => item.in);
const parseGolden = parseInputs.map(input => {
  const numbers = core.parseNumbers(input);
  return {in:input,want:null,got:numbers,counts:core.countNumbers(numbers)};
});
const seq = (await readJSON(resolve(oldData,'testdata/g_feat.json'))).seq;
const featureGolden = {
  seq,hellinger:core.hellingerFeature(core.countNumbers(seq)),ordered:core.orderedBlockFeature(seq),
  robust:core.robustScoreNumbers(seq,bank),positional:positionalDecision(seq,detector.ranker.positional)
};
const oldScores = (await readJSON(resolve(oldData,'testdata/g_calib.json'))).scores;
const scores = detector.model_ids.map((_,index) => oldScores[index % oldScores.length]);
const calibration = {scores,probs:calibrateRanking(scores,detector),first_pass_probs:calibrateRanking(scores,{...detector,rerank:undefined})};
if (!calibration.probs) throw new Error('Calibration is not bound to the reviewed detector');
const models = {
  schema:'octopus-fingerprint-models-v1',built_at:bank.built_at,reference_sha256:bank.reference_sha256,
  minimum_valid_numbers:bank.minimum_valid_numbers,recommended_queries:bank.recommended_queries,
  models:bank.models.map(({id,display_name,family,family_name,response_count})=>({id,display_name,family,family_name,response_count}))
};

// ../data is preinstalled and reviewed: detector.bin and suite.json must stay byte-identical upstream copies and
// models.json must still be exactly the table this pin trims from unified_bank.json. The generator only verifies
// them and never rewrites them; refreshing ../data is a separate reviewed commit (see data/README.md).
const canonical = value => JSON.stringify(value, (_, item) => item && typeof item === 'object' && !Array.isArray(item)
  ? Object.fromEntries(Object.keys(item).sort().map(key => [key, item[key]])) : item);
for (const [name, expected] of [['detector.bin', detectorBytes], ['suite.json', suiteBytes]]) {
  const installed = await readFile(resolve(data, name));
  if (!installed.equals(expected)) {
    throw new Error(`../data/${name} is not the reviewed upstream file; refresh it in a separate reviewed commit`);
  }
}
const installedModels = await readFile(resolve(data, 'models.json'), 'utf8');
if (canonical(JSON.parse(installedModels)) !== canonical(models)) {
  throw new Error('../data/models.json is stale or drifted; refresh it in a separate reviewed commit');
}
await mkdir(evidence,{recursive:true});
for (const [name,value] of Object.entries({'g_parse.json':parseGolden,'g_feat.json':featureGolden,'g_calib.json':calibration,'g_full.json':golden})) {
  const previous = await readFile(resolve(oldData,'testdata',name),'utf8');
  await writeFile(resolve(here,name),JSON.stringify(value) + (previous.endsWith('\n') ? '\n' : ''));
}
const manifest = {
  source_repository:'https://github.com/Ikaleio/lm-detector',source_commit:sourceCommit,
  bank_built_at:bank.built_at,model_count:bank.models.length,
  scorer:'lm-detector-sdk-0.3.0', kernel_sha256:reviewed.wasm, sample_mode:'fixed',
  detector_sha256:sha256(detectorBytes),bank_sha256:sha256(bankBytes),reference_sha256:bank.reference_sha256,
  suite_sha256:sha256(await readFile(resolve(reference,'data/enrollment-suite.json'))),
  calibration:{schema:detector.calibration?.schema,method:detector.calibration?.method,tau:detector.calibration?.tau,rerank_tau:detector.calibration?.rerank_tau,
    base_sha256:detector.calibration?.binding?.base_sha256,reference_sha256:detector.calibration?.binding?.reference_sha256},
  fixture_sources:inputs.map(input => input.source),
  note:'Closed-set relative scores and probabilities are not proof of model identity. All expected values are exported from the reference TypeScript.'
};
await writeJSON(resolve(here,'reference_manifest.json'),manifest);
await writeJSON(resolve(evidence,'catalog-reference-inputs.json'),inputs);
const oldSources = new Set(oldBank.models.map(model => model.id));
const comparison = inputs.filter(input=>!input.source.startsWith('gemini-4-') && oldSources.has(input.source)).map(input=>({
  source:input.source,before:summary(analyze(input,oldBank,oldDetector)),after:summary(analyze(input,bank,detector))
}));
await writeJSON(resolve(evidence,'catalog-legacy-ranking-comparison.json'),comparison);
console.log(JSON.stringify({source_commit:sourceCommit,model_count:models.models.length,fixtures:golden.map(({source,prediction,family,decision})=>({source,prediction,family,decision})),legacy:comparison.map(({source,before,after})=>({source,before:before.prediction,after:after.prediction,unchanged:before.prediction===after.prediction&&before.family===after.family&&before.decision===after.decision}))},null,2));
