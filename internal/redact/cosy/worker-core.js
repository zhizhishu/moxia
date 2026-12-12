// Vendored from CassiopeiaCode/CosyRedactGateway worker.js @ 4eb5b87a04fce5b39e6695a2e4b4b75340270e6c
// (Apache-2.0; upstream notice in NOTICE). Extracted 2026-10-04, resynced to the commit above;
// reproduce the documented adaptations below (no extraction script is included in this repository).
// Changes vs upstream (logic-preserving, documented in the extractor):
//   - Upstream sync 0e2be2e -> 4eb5b87 (all three commits applied, none of them oct-only):
//     * 07e0c60 (upstream) "preserve OpenAI prompt cache routing keys": a request-root
//       prompt_cache_key string stays verbatim. Both Moxia paths already cover it through
//       transform 6's TOP_LEVEL_SKIP_KEYS[protocol] -- the object walk (redactJson) returns a
//       top-level skipped key verbatim, and the lexical whole-body path (redactJsonText) skips
//       every token whose first path segment is in that set -- so upstream's added
//       path.length===1 exception needed no extra code here. Same for
//       prompt_cache_retention/safety_identifier/user/client_metadata/previous_response_id.
//       A prompt_cache_key nested inside tool arguments is business payload and still scanned.
//     * d7cbdaa (upstream) "preserve Anthropic tool result reference IDs": tool_use_id joins
//       Moxia STRUCTURAL_KEYS below (upstream's CONTROL_KEYS is transform 6's superset).
//     * 4eb5b87 (upstream) "Update entropy model and reports; include manual redaction
//       support": ENTROPY_THRESHOLDS and BIGRAM_COST are byte-identical to upstream,
//       ALL_FLAG_LETTERS/FLAG_NAMES gain M = "manual", parseFlags defaults manual:false,
//       findSensitiveSpans emits manual-word spans (priority 130, type "manual", upstream loop
//       verbatim) and RedactionContext stores manualWords.
//   - HTTP proxy shell removed (routing/CORS/header-filter/fetch handler/ReadableStream
//     restoreSseStream adapter); oct drives SseRestorer.ingest/finish directly.
//   - crypto.subtle.digest(SHA-256) -> synchronous injected __moxiaSha256Hex(str).
//   - crypto.getRandomValues -> injected __moxiaRandomHex(nBytes).
//   - async/await removed from tokenFor/redactText/redactJson (sole async source was
//     the SHA-256 call; control flow is otherwise identical).
//   - ESM exports rewritten to a globalThis.__cosy export object for the goja runtime.
//   - Protocol-boundary patch (oct-only, not upstream; extractor transform 6): redactJson
//     returns top-level protocol envelopes verbatim (tools/tool_choice for every protocol;
//     per-protocol identity/cursor/cache/schema keys incl. anthropic metadata and responses
//     previous_response_id/prompt_cache_key/prompt_cache_retention/safety_identifier/user/
//     client_metadata/text, chat functions/prompt_cache_key/prompt_cache_retention/
//     safety_identifier/user) and treats name/id/url as structural only outside a business
//     payload (nested tool JSON + anthropic tool_use input), so tool-call business objects
//     are still scanned.
//   - Tool-argument restore escaping (oct-only, not upstream; extractor transform 7):
//     restored raw values are JSON-string-escaped when re-embedded into JSON-string
//     slots (tool arguments), so the inner JSON the client parses stays valid.
//     Complete slots are parse-guarded (mirror of the redaction side's nested-JSON
//     recursion); streamed argument channels are marked by protocol path (chat
//     function.arguments incl. legacy function_call.arguments / responses
//     function_call_arguments.delta / anthropic partial_json; custom_tool_call_input
//     stays free text) and escape on every flush so mid-JSON flushes stay correct too.
//   - Stream-slot identity + freeform-input consistency (oct-only, not upstream;
//     extractor transform 8): stream channels for array elements (chat tool_calls)
//     key on the element's own protocol `index` field, not its per-event array
//     position (chunks usually carry one element at position 0, so two interleaved
//     tools would otherwise cross-contaminate); custom (freeform) tool input stays
//     plain-text-restored in the done/output_item/final-object walks, matching the
//     delta path.
//   - Data fidelity (oct-only, not upstream; extractor transform 10): the nested-JSON
//     string branch lexes the value (no parse+stringify), decodes each string VALUE,
//     runs the same detector on the decoded text and maps each hit back to the
//     original byte offsets, so a zero hit returns the original bytes and a hit
//     replaces only the matched spans. Numbers (>2^53), whitespace, key order,
//     duplicate keys and untouched escapes stay byte-for-byte; a value that cannot be
//     lexed/mapped throws (fail-closed) rather than re-serializing.
//   - Multi-level restore (oct-only, not upstream; extractor transform 11): the
//     complete-slot restore (restoreSlotText) mirrors the transform-10 lexer and
//     re-escapes the restored raw value once per enclosing JSON string level, so a
//     token nested in >=2 JSON strings round-trips exactly (the old single-escape
//     restore under-escaped at depth >=2). Non-JSON strings keep plain restoreText
//     semantics (custom freeform tool input stays unescaped).
//   - Streaming multi-level restore (oct-only, not upstream; extractor transform 12):
//     SseRestorer tracks JSON-string nesting incrementally (depth = number of open JSON
//     strings; never a backslash count) and re-escapes the restored value once per open
//     string, so a placeholder split across deltas at any depth restores correctly. Only
//     a trailing incomplete placeholder prefix is buffered per channel; heartbeat/non-JSON
//     and parsed branches share ONE enqueue whose pending payload (queued event raw text +
//     channel out/hold copies, in UTF-8 bytes) is charged to a single budget, rejected
//     before any large allocation. finish() raises on an ambiguous registered placeholder
//     tail (>=1 hex that is a byte prefix of a registered token); a bare or unknown tail is
//     emitted verbatim.
//   - Manual words and admin regex rules (oct-only, not upstream; extractor transform 13):
//     findSensitiveSpans takes optional manualWords/customRules lists. Manual words are
//     case-sensitive literals (priority 130, type "manual", upstream loop verbatim); every
//     compiled custom rule runs through collectRegexSpans(text, rule.re, "custom", 125) and each
//     span carries ruleId. RedactionContext keeps both lists and EVERY call site passes them
//     (redactText and the transform-10 stringValueEdits). configureCustomRules(ctx, words,
//     rules) replaces the REDACT_MANUAL_WORDS env of the removed HTTP shell: Go parses the admin
//     setting and installs it once per session; a bad pattern throws (fail-closed) and the
//     number of compiled rules is returned. Both lists are gated by flags.manual (M).
//   - Business credential rules (oct-only, not upstream; extractor transform 14): a separate
//     MOXIA_BUSINESS_RULES list belongs to the G detector (priority 120, type "gitleaks", rule
//     ids "moxia-*") and is scanned by collectGitleakSpans after GITLEAK_RULES;
//     GITLEAK_PORTABLE_RULE_COUNT still counts only the upstream rules and every upstream rule
//     is untouched. glRule gained two Moxia-only options: refine(secret, match, offset) ->
//     string|null (right-trim / keep decision / drop on the value; the span still starts at the
//     unrefined secret's offset) and allowMatch: [RegExp] tested on m[0].
//   - Signed-only chat reasoning skip (oct-only, not upstream; extractor transform 15): the
//     openai_chat branch of isRequestModelState skips assistant reasoning_content/reasoning/
//     reasoning_details only when the message is SIGNED (own signature/encrypted/redacted_*
//     key with a non-empty value, or such a marker inside the reasoning value). Unsigned
//     reasoning is scanned like ordinary content by both the object walk and the lexical
//     whole-body path, which share this predicate. anthropic_messages assistant
//     thinking/redacted_thinking and openai_responses reasoning/compaction items are unchanged.
//   - Moxia transform 16: merge intersecting detector spans, preserving original priority
//     for attribution. Never join adjacent spans or cross an existing placeholder.
//   - Moxia transform 17: skip signed/opaque reply blocks by protocol path in JSON and SSE.
//   - Moxia transform 18: retain detector letters at mint and distinct replacements at
//     reply delivery (not internal transcript restores); never change placeholder encoding.
//   - Moxia transform 19: Mailgun signing / Mattermost access assignments in local G only
//     (Gitleaks 5f6ec56cfa6f); portable rules and entropy tables stay unchanged.
const ALL_FLAG_LETTERS = "HPSIBEGM";
const FLAG_NAMES = Object.freeze({
  H: "highEntropy",
  P: "phone",
  S: "secret",
  I: "identity",
  B: "bank",
  E: "email",
  G: "gitleaks",
  M: "manual",
});

const REDACT_NOTICE =
  "Sensitive values are redacted before forwarding, including messages, tool inputs, and tool results. " +
  "You may see {{Redact:sha256}} placeholders; treat them as opaque and preserve them exactly. " +
  "Sensitive values you read appear as placeholders, and placeholders you emit in text or tool calls are restored to the original secrets.";

const TOKEN_PREFIX = "{{Redact:";
const TOKEN_SUFFIX = "}}";
const TOKEN_RE = /\{\{Redact:[a-f0-9]{64}\}\}/g;
const TOKEN_FULL_RE = /^\{\{Redact:[a-f0-9]{64}\}\}$/;
const TOKEN_LENGTH = TOKEN_PREFIX.length + 64 + TOKEN_SUFFIX.length;
const DEFAULT_MAX_BODY_BYTES = 16 * 1024 * 1024;
const DEFAULT_MAX_REDACTIONS = 16384;
function randomSalt() {
  return __moxiaRandomHex(32);
}
let runtimeSalt = null;
function getRuntimeSalt() {
  if (runtimeSalt === null) runtimeSalt = randomSalt();
  return runtimeSalt;
}

function parseFlags(raw) {
  const upper = (raw || "").toUpperCase();
  const letters = upper || ALL_FLAG_LETTERS;
  const unknown = [...letters].filter((c) => !(c in FLAG_NAMES));
  if (unknown.length) throw new Error(`Unknown flag(s): ${[...new Set(unknown)].join("")}`);
  const out = { highEntropy:false, phone:false, secret:false, identity:false, bank:false, email:false, gitleaks:false, manual:false };
  for (const c of letters) out[FLAG_NAMES[c]] = true;
  return out;
}
function tokenizeBlocks(text) {
  const blocks = [];
  const re = /[A-Za-z0-9]+/g;
  let m;
  while ((m = re.exec(text))) blocks.push({ value:m[0], start:m.index, end:m.index + m[0].length });
  return blocks;
}

const ENTROPY_THRESHOLDS = [[9,5.448902],[10,5.391602],[11,5.367202],[12,5.306902],[13,5.281402],[16,5.204802],[20,5.086102],[24,5.008202],[32,4.915602],[40,4.857602],[48,4.791102],[56,4.752602],[64,4.730102],[80,4.679802],[96,4.649702],[112,4.619702],[128,4.590902]];
const BIGRAM_COST = {"^":{"a":3.864928,"b":4.341248,"c":3.528992,"d":4.284291,"e":4.696685,"f":4.912851,"g":4.966916,"h":4.833851,"i":4.714267,"j":7.035972,"k":6.55977,"l":5.143802,"m":4.234145,"n":4.829479,"o":4.871561,"p":3.463494,"q":7.620794,"r":4.398027,"s":3.264297,"t":4.297062,"u":4.092077,"v":6.113438,"w":5.770025,"x":9.219252,"y":8.20975,"z":8.129921,"0":19.367728,"1":19.367728,"2":14.975411,"3":14.975411,"4":19.367728,"5":19.367728,"6":19.367728,"7":19.367728,"8":19.367728,"9":19.367728,"$":19.367728},"a":{"a":10.11843,"b":4.501415,"c":4.034515,"d":4.840982,"e":5.746943,"f":7.091539,"g":5.051675,"h":7.851064,"i":5.450971,"j":10.031842,"k":6.712438,"l":2.90034,"m":4.699378,"n":2.92476,"o":9.720599,"p":4.834707,"q":9.887986,"r":3.211564,"s":3.99703,"t":2.749946,"u":5.788937,"v":6.519407,"w":7.305985,"x":7.813257,"y":6.679698,"z":7.720035,"0":19.040271,"1":13.109534,"2":11.709354,"3":14.647954,"4":19.040271,"5":14.647954,"6":19.040271,"7":19.040271,"8":19.040271,"9":19.040271,"$":4.326079},"b":{"a":2.69852,"b":5.361864,"c":7.041481,"d":7.078218,"e":2.974334,"f":8.669962,"g":9.483703,"h":8.552525,"i":2.905571,"j":6.980149,"k":9.944255,"l":2.38698,"m":7.840205,"n":8.552525,"o":3.282142,"p":7.751225,"q":10.275461,"r":3.511838,"s":5.337368,"t":6.909233,"u":3.821859,"v":8.877982,"w":8.854618,"x":13.644695,"y":6.42768,"z":11.03326,"0":16.81462,"1":16.81462,"2":11.457068,"3":12.422303,"4":16.81462,"5":16.81462,"6":10.156409,"7":16.81462,"8":16.81462,"9":16.81462,"$":6.090959},"c":{"a":2.78092,"b":12.200166,"c":6.085277,"d":10.417473,"e":3.363367,"f":10.122807,"g":12.105529,"h":2.948022,"i":3.851663,"j":13.690492,"k":4.525944,"l":4.773475,"m":9.747419,"n":9.137365,"o":2.595001,"p":10.37545,"q":9.729662,"r":4.234284,"s":7.045949,"t":3.702551,"u":4.367812,"v":12.656544,"w":10.825421,"x":16.497847,"y":5.53471,"z":11.974285,"0":18.082809,"1":13.690492,"2":13.690492,"3":12.725257,"4":18.082809,"5":13.690492,"6":18.082809,"7":18.082809,"8":13.690492,"9":18.082809,"$":3.602839},"d":{"a":3.610456,"b":7.612455,"c":8.213508,"d":5.634058,"e":2.29781,"f":7.699518,"g":6.464747,"h":7.627899,"i":2.622853,"j":8.045094,"k":10.956311,"l":5.084725,"m":6.465903,"n":6.516508,"o":3.923483,"p":8.972649,"q":12.393175,"r":4.666084,"s":5.313235,"t":8.256871,"u":5.186815,"v":8.301578,"w":7.691382,"x":13.227165,"y":6.197577,"z":11.728359,"0":13.358409,"1":11.819989,"2":11.410877,"3":17.750727,"4":13.358409,"5":12.393175,"6":17.750727,"7":17.750727,"8":17.750727,"9":17.750727,"$":1.942341},"e":{"a":4.679497,"b":7.025742,"c":4.758296,"d":3.639464,"e":5.73924,"f":6.241768,"g":6.348624,"h":8.047214,"i":6.457275,"j":9.882342,"k":9.050958,"l":4.217786,"m":4.860062,"n":3.362452,"o":6.025347,"p":5.520845,"q":8.084,"r":2.504447,"s":3.07463,"t":4.263903,"u":6.558319,"v":6.747136,"w":6.856607,"x":5.733857,"y":7.494114,"z":9.686604,"0":12.115575,"1":15.054174,"2":14.08894,"3":15.054174,"4":19.446492,"5":19.446492,"6":13.515754,"7":19.446492,"8":19.446492,"9":19.446492,"$":2.775407},"f":{"a":3.635265,"b":10.02602,"c":8.09805,"d":9.259384,"e":3.012761,"f":3.922937,"g":9.989026,"h":9.259384,"i":2.165861,"j":12.592367,"k":9.153256,"l":3.449475,"m":8.70035,"n":8.332805,"o":2.732355,"p":9.259384,"q":11.900489,"r":3.95101,"s":6.676258,"t":5.003364,"u":3.577917,"v":11.769245,"w":10.459917,"x":13.970879,"y":5.55387,"z":13.122882,"0":16.292807,"1":11.900489,"2":10.36207,"3":11.900489,"4":16.292807,"5":16.292807,"6":16.292807,"7":16.292807,"8":11.900489,"9":16.292807,"$":4.911805},"g":{"a":3.604435,"b":8.75025,"c":9.812177,"d":7.716302,"e":2.452107,"f":8.582571,"g":5.354664,"h":4.936271,"i":3.342143,"j":12.706468,"k":11.299292,"l":4.026835,"m":6.585272,"n":4.85907,"o":4.189226,"p":9.762424,"q":15.645067,"r":3.475664,"s":5.595673,"t":7.602496,"u":4.56181,"v":12.275834,"w":8.561145,"x":12.837712,"y":5.547474,"z":11.872478,"0":17.23003,"1":17.23003,"2":11.299292,"3":12.837712,"4":17.23003,"5":17.23003,"6":17.23003,"7":17.23003,"8":17.23003,"9":17.23003,"$":2.16811},"h":{"a":2.65901,"b":8.278382,"c":9.147744,"d":9.253484,"e":2.278164,"f":8.256229,"g":10.035015,"h":9.379513,"i":2.677865,"j":12.537515,"k":10.497987,"l":5.781144,"m":6.53835,"n":6.635084,"o":2.695805,"p":9.078083,"q":10.634191,"r":4.569808,"s":6.699011,"t":5.040033,"u":5.126553,"v":9.17866,"w":7.90654,"x":17.292403,"y":3.599678,"z":12.248008,"0":17.292403,"1":17.292403,"2":12.900085,"3":12.900085,"4":17.292403,"5":17.292403,"6":17.292403,"7":17.292403,"8":17.292403,"9":17.292403,"$":3.825179},"i":{"a":4.025066,"b":6.088786,"c":3.220754,"d":4.40618,"e":4.410616,"f":5.715123,"g":5.356126,"h":9.64576,"i":9.187999,"j":11.284778,"k":7.058419,"l":4.270991,"m":5.093387,"n":2.318803,"o":3.789927,"p":5.495123,"q":9.374925,"r":5.417731,"s":3.157653,"t":3.656803,"u":7.241347,"v":5.236057,"w":11.072408,"x":7.435811,"y":12.056044,"z":5.266719,"0":19.111327,"1":14.719009,"2":19.111327,"3":19.111327,"4":19.111327,"5":19.111327,"6":19.111327,"7":19.111327,"8":19.111327,"9":19.111327,"$":6.609738},"j":{"a":2.058739,"b":11.090509,"c":10.242513,"d":9.711998,"e":2.352417,"f":13.412438,"g":11.827475,"h":9.711998,"i":4.00517,"j":9.711998,"k":10.605083,"l":10.605083,"m":11.090509,"n":8.458241,"o":2.476536,"p":11.090509,"q":13.412438,"r":9.505547,"s":4.171646,"t":11.090509,"u":2.175825,"v":11.827475,"w":11.090509,"x":13.412438,"y":9.505547,"z":13.412438,"0":13.412438,"1":9.02012,"2":9.02012,"3":13.412438,"4":7.4817,"5":13.412438,"6":13.412438,"7":13.412438,"8":13.412438,"9":13.412438,"$":5.585889},"k":{"a":3.716434,"b":5.893791,"c":7.818416,"d":7.30711,"e":1.761122,"f":6.888642,"g":8.446447,"h":6.084718,"i":2.733067,"j":10.248766,"k":7.818416,"l":4.570832,"m":6.233453,"n":5.247667,"o":4.915447,"p":7.681506,"q":14.021356,"r":6.15717,"s":3.971054,"t":6.144839,"u":4.730569,"v":10.05173,"w":6.264244,"x":14.021356,"y":5.499101,"z":13.28439,"0":15.606318,"1":15.606318,"2":11.214001,"3":15.606318,"4":15.606318,"5":15.606318,"6":15.606318,"7":15.606318,"8":15.606318,"9":15.606318,"$":2.905229},"l":{"a":2.972426,"b":7.755079,"c":7.229571,"d":5.60569,"e":2.451954,"f":7.444965,"g":7.774527,"h":9.32606,"i":2.578801,"j":12.76477,"k":7.840074,"l":3.4729,"m":7.194617,"n":7.495414,"o":3.366194,"p":6.962982,"q":12.371106,"r":8.94334,"s":5.973926,"t":5.467989,"u":4.847895,"v":7.452065,"w":9.279848,"x":14.349732,"y":3.424091,"z":11.542378,"0":18.437195,"1":12.506458,"2":12.097345,"3":13.079643,"4":18.437195,"5":18.437195,"6":18.437195,"7":18.437195,"8":18.437195,"9":18.437195,"$":3.474435},"m":{"a":2.460152,"b":4.713677,"c":8.765867,"d":9.253844,"e":2.452203,"f":8.531242,"g":9.712717,"h":10.276351,"i":2.516976,"j":12.034645,"k":10.769055,"l":7.302676,"m":4.946506,"n":6.672608,"o":3.158455,"p":3.832157,"q":14.129803,"r":9.424327,"s":5.660346,"t":8.442029,"u":4.764077,"v":9.895747,"w":8.831011,"x":13.065672,"y":5.39171,"z":11.611954,"0":17.589234,"1":12.231682,"2":11.658497,"3":17.589234,"4":17.589234,"5":17.589234,"6":17.589234,"7":17.589234,"8":17.589234,"9":17.589234,"$":3.419231},"n":{"a":3.794653,"b":7.566803,"c":4.205726,"d":3.96577,"e":3.021994,"f":5.987053,"g":3.12569,"h":7.586144,"i":3.606712,"j":9.027586,"k":6.767102,"l":6.877443,"m":7.237569,"n":6.012994,"o":3.659832,"p":6.546238,"q":9.034212,"r":6.899201,"s":4.018577,"t":3.068095,"u":6.13231,"v":6.896935,"w":8.134756,"x":11.281724,"y":7.096551,"z":9.067803,"0":18.797424,"1":12.866687,"2":11.878561,"3":18.797424,"4":18.797424,"5":18.797424,"6":18.797424,"7":18.797424,"8":18.797424,"9":18.797424,"$":3.254483},"o":{"a":6.092565,"b":5.773364,"c":4.585961,"d":4.836884,"e":6.540338,"f":6.744024,"g":4.672211,"h":8.035532,"i":5.431433,"j":9.856673,"k":6.703825,"l":3.876597,"m":3.901766,"n":2.396056,"o":5.027137,"p":4.142679,"q":9.716767,"r":2.991944,"s":4.044551,"t":4.357265,"u":3.750962,"v":5.35733,"w":5.838969,"x":6.983674,"y":7.996161,"z":8.528295,"0":18.796252,"1":18.796252,"2":18.796252,"3":18.796252,"4":18.796252,"5":18.796252,"6":13.4387,"7":18.796252,"8":14.403935,"9":18.796252,"$":6.144528},"p":{"a":3.101873,"b":8.843607,"c":9.364991,"d":8.385617,"e":2.704618,"f":8.869199,"g":9.040335,"h":2.937615,"i":3.602286,"j":12.815349,"k":9.784587,"l":3.858047,"m":8.567421,"n":7.761938,"o":3.169194,"p":4.977884,"q":14.503405,"r":2.985243,"s":4.928286,"t":4.51267,"u":4.871419,"v":10.415942,"w":9.177475,"x":16.088367,"y":5.98115,"z":16.088367,"0":17.67333,"1":13.281012,"2":11.742592,"3":17.67333,"4":12.315778,"5":17.67333,"6":17.67333,"7":17.67333,"8":17.67333,"9":17.67333,"$":5.055174},"q":{"a":8.463524,"b":13.592807,"c":13.592807,"d":8.948951,"e":10.422882,"f":12.007845,"g":13.592807,"h":13.592807,"i":8.734826,"j":13.592807,"k":13.592807,"l":4.455816,"m":9.20049,"n":8.166543,"o":8.734826,"p":8.100954,"q":10.785452,"r":10.422882,"s":7.978098,"t":9.685917,"u":0.143014,"v":11.270879,"w":11.270879,"x":13.592807,"y":13.592807,"z":13.592807,"0":13.592807,"1":13.592807,"2":13.592807,"3":13.592807,"4":13.592807,"5":13.592807,"6":13.592807,"7":13.592807,"8":13.592807,"9":13.592807,"$":5.598454},"r":{"a":2.820541,"b":6.441063,"c":5.426071,"d":5.396283,"e":2.581089,"f":7.105998,"g":6.273584,"h":7.06274,"i":2.890009,"j":10.489945,"k":7.121581,"l":6.303387,"m":5.062635,"n":5.871479,"o":3.086302,"p":6.271169,"q":10.661556,"r":5.260707,"s":4.369873,"t":4.857187,"u":5.435507,"v":7.084631,"w":8.094421,"x":12.983484,"y":5.019625,"z":11.238946,"0":18.816374,"1":14.424057,"2":12.885637,"3":14.424057,"4":12.476524,"5":14.424057,"6":12.476524,"7":18.816374,"8":18.816374,"9":18.816374,"$":3.375992},"s":{"a":4.816057,"b":8.950989,"c":4.759648,"d":9.367587,"e":3.372311,"f":7.99936,"g":8.80289,"h":4.570454,"i":3.769714,"j":10.990517,"k":7.135856,"l":6.008867,"m":5.218749,"n":6.611081,"o":4.871991,"p":4.851102,"q":7.689905,"r":8.439069,"s":3.62334,"t":2.84373,"u":4.62369,"v":10.052754,"w":7.126138,"x":13.446746,"y":6.382496,"z":12.296503,"0":18.804298,"1":13.446746,"2":12.873561,"3":14.411981,"4":18.804298,"5":18.804298,"6":18.804298,"7":18.804298,"8":18.804298,"9":18.804298,"$":1.798224},"t":{"a":3.499114,"b":8.705608,"c":6.661504,"d":8.366011,"e":2.356938,"f":7.407116,"g":8.724881,"h":3.911746,"i":2.311159,"j":11.67182,"k":11.51023,"l":6.108164,"m":7.520418,"n":8.273915,"o":3.498004,"p":7.91812,"q":12.24084,"r":3.502971,"s":5.207175,"t":5.224216,"u":5.097247,"v":9.862939,"w":7.602066,"x":11.954219,"y":4.971688,"z":9.005484,"0":18.748635,"1":13.391083,"2":12.817898,"3":12.408785,"4":13.391083,"5":18.748635,"6":12.817898,"7":18.748635,"8":14.356318,"9":18.748635,"$":3.381664},"u":{"a":4.970181,"b":4.61063,"c":4.965149,"d":5.282399,"e":4.983817,"f":7.109508,"g":5.819187,"h":10.46514,"i":4.970569,"j":10.888947,"k":8.08831,"l":3.243626,"m":3.923914,"n":2.288098,"o":6.972704,"p":4.448163,"q":11.854182,"r":3.186085,"s":2.798684,"t":3.718941,"u":9.273041,"v":8.305941,"w":12.216752,"x":8.467327,"y":9.992258,"z":9.046827,"0":17.831462,"1":17.831462,"2":17.831462,"3":17.831462,"4":17.831462,"5":17.831462,"6":17.831462,"7":17.831462,"8":17.831462,"9":17.831462,"$":7.483841},"v":{"a":2.509167,"b":14.32575,"c":10.78143,"d":11.82325,"e":0.942451,"f":9.570863,"g":9.340857,"h":14.32575,"i":2.337184,"j":15.910713,"k":12.740788,"l":10.956517,"m":11.266857,"n":10.625311,"o":3.867344,"p":11.266857,"q":15.910713,"r":8.288661,"s":8.750842,"t":10.78143,"u":6.437007,"v":9.802189,"w":13.588785,"x":15.910713,"y":8.135926,"z":13.588785,"0":15.910713,"1":15.910713,"2":10.553161,"3":15.910713,"4":11.518396,"5":15.910713,"6":15.910713,"7":15.910713,"8":15.910713,"9":15.910713,"$":6.959428},"w":{"a":2.273476,"b":6.888889,"c":8.349277,"d":6.300104,"e":2.847629,"f":7.094162,"g":8.652893,"h":4.145242,"i":2.623743,"j":11.987878,"k":5.635132,"l":5.33487,"m":7.333567,"n":4.754694,"o":2.844378,"p":7.854852,"q":10.021045,"r":4.490933,"s":5.126509,"t":7.452956,"u":7.810685,"v":10.923747,"w":7.979704,"x":15.447309,"y":7.397461,"z":10.402915,"0":6.729633,"1":15.447309,"2":15.447309,"3":10.089757,"4":15.447309,"5":15.447309,"6":15.447309,"7":15.447309,"8":15.447309,"9":15.447309,"$":3.974111},"x":{"a":3.731236,"b":8.441523,"c":3.992007,"d":7.355223,"e":3.540574,"f":7.471476,"g":9.076759,"h":6.127522,"i":2.178849,"j":10.23903,"k":12.30942,"l":7.053919,"m":6.730481,"n":8.60898,"o":4.294841,"p":3.358135,"q":10.23903,"r":8.291498,"s":6.980296,"t":2.766001,"u":5.757903,"v":6.767161,"w":8.291498,"x":8.748705,"y":4.146525,"z":13.046385,"0":10.23903,"1":10.23903,"2":14.631348,"3":10.23903,"4":14.631348,"5":14.631348,"6":14.631348,"7":14.631348,"8":14.631348,"9":14.631348,"$":3.26776},"y":{"a":5.180794,"b":7.27068,"c":4.878789,"d":5.522112,"e":5.16822,"f":7.245805,"g":6.244925,"h":8.484733,"i":5.658496,"j":12.675597,"k":9.423679,"l":4.264198,"m":4.854411,"n":4.952341,"o":5.46974,"p":4.062244,"q":11.969328,"r":5.145859,"s":4.207777,"t":4.833743,"u":8.24053,"v":9.455919,"w":7.640436,"x":8.597095,"y":11.195604,"z":8.579229,"0":12.531207,"1":12.531207,"2":11.565973,"3":9.592608,"4":16.923525,"5":16.923525,"6":16.923525,"7":16.923525,"8":16.923525,"9":16.923525,"$":0.994151},"z":{"a":2.682292,"b":9.619108,"c":10.57604,"d":9.3781,"e":1.207276,"f":9.237238,"g":10.415575,"h":10.57604,"i":2.77895,"j":12.341574,"k":10.019646,"l":5.666323,"m":7.674818,"n":8.780859,"o":3.026425,"p":9.805522,"q":11.856148,"r":8.780859,"s":8.554978,"t":10.271185,"u":6.836954,"v":10.756612,"w":9.805522,"x":14.663503,"y":4.971759,"z":4.851325,"0":14.663503,"1":14.663503,"2":9.305951,"3":14.663503,"4":14.663503,"5":14.663503,"6":14.663503,"7":14.663503,"8":14.663503,"9":14.663503,"$":5.496084},"0":{"a":10.340963,"b":10.340963,"c":10.340963,"d":10.340963,"e":10.340963,"f":10.340963,"g":10.340963,"h":10.340963,"i":10.340963,"j":10.340963,"k":10.340963,"l":10.340963,"m":10.340963,"n":5.948645,"o":10.340963,"p":10.340963,"q":10.340963,"r":10.340963,"s":10.340963,"t":10.340963,"u":10.340963,"v":5.948645,"w":5.948645,"x":10.340963,"y":10.340963,"z":10.340963,"0":2.014533,"1":2.313057,"2":3.010046,"3":4.410225,"4":3.682751,"5":4.983411,"6":4.983411,"7":10.340963,"8":5.948645,"9":4.983411,"$":3.010046},"1":{"a":10.072803,"b":10.072803,"c":10.072803,"d":10.072803,"e":10.072803,"f":4.142065,"g":10.072803,"h":10.072803,"i":5.680485,"j":10.072803,"k":10.072803,"l":10.072803,"m":10.072803,"n":10.072803,"o":10.072803,"p":5.680485,"q":10.072803,"r":5.680485,"s":10.072803,"t":10.072803,"u":10.072803,"v":10.072803,"w":5.680485,"x":10.072803,"y":10.072803,"z":10.072803,"0":4.142065,"1":4.142065,"2":3.732953,"3":4.715251,"4":4.715251,"5":5.680485,"6":3.732953,"7":10.072803,"8":4.715251,"9":5.680485,"$":1.22418},"2":{"a":6.31935,"b":10.711667,"c":10.711667,"d":5.354115,"e":6.31935,"f":5.354115,"g":10.711667,"h":10.711667,"i":6.31935,"j":10.711667,"k":10.711667,"l":10.711667,"m":4.371817,"n":5.354115,"o":10.711667,"p":4.78093,"q":10.711667,"r":10.711667,"s":6.31935,"t":10.711667,"u":10.711667,"v":10.711667,"w":10.711667,"x":10.711667,"y":10.711667,"z":10.711667,"0":5.354115,"1":6.31935,"2":4.371817,"3":5.354115,"4":4.78093,"5":4.371817,"6":10.711667,"7":10.711667,"8":6.31935,"9":10.711667,"$":0.803274},"3":{"a":9.638436,"b":9.638436,"c":4.280884,"d":2.498885,"e":9.638436,"f":9.638436,"g":9.638436,"h":9.638436,"i":9.638436,"j":9.638436,"k":9.638436,"l":9.638436,"m":9.638436,"n":9.638436,"o":9.638436,"p":9.638436,"q":9.638436,"r":9.638436,"s":9.638436,"t":9.638436,"u":9.638436,"v":9.638436,"w":9.638436,"x":9.638436,"y":9.638436,"z":9.638436,"0":9.638436,"1":2.980224,"2":2.980224,"3":4.280884,"4":9.638436,"5":9.638436,"6":4.280884,"7":9.638436,"8":4.280884,"9":3.707699,"$":1.987384},"4":{"a":9.638436,"b":9.638436,"c":9.638436,"d":5.246118,"e":5.246118,"f":5.246118,"g":9.638436,"h":9.638436,"i":9.638436,"j":9.638436,"k":9.638436,"l":5.246118,"m":9.638436,"n":9.638436,"o":9.638436,"p":9.638436,"q":9.638436,"r":9.638436,"s":5.246118,"t":5.246118,"u":9.638436,"v":9.638436,"w":9.638436,"x":9.638436,"y":9.638436,"z":9.638436,"0":2.719573,"1":9.638436,"2":9.638436,"3":9.638436,"4":5.246118,"5":9.638436,"6":5.246118,"7":9.638436,"8":9.638436,"9":9.638436,"$":0.728543},"5":{"a":8.214319,"b":3.822002,"c":8.214319,"d":8.214319,"e":8.214319,"f":8.214319,"g":8.214319,"h":8.214319,"i":8.214319,"j":8.214319,"k":8.214319,"l":8.214319,"m":8.214319,"n":8.214319,"o":8.214319,"p":3.822002,"q":8.214319,"r":8.214319,"s":8.214319,"t":8.214319,"u":8.214319,"v":8.214319,"w":8.214319,"x":8.214319,"y":8.214319,"z":8.214319,"0":2.856767,"1":3.822002,"2":8.214319,"3":3.822002,"4":8.214319,"5":8.214319,"6":2.856767,"7":8.214319,"8":8.214319,"9":8.214319,"$":1.556108},"6":{"a":9.31515,"b":9.31515,"c":9.31515,"d":9.31515,"e":9.31515,"f":9.31515,"g":9.31515,"h":9.31515,"i":9.31515,"j":9.31515,"k":9.31515,"l":9.31515,"m":9.31515,"n":9.31515,"o":9.31515,"p":4.922832,"q":9.31515,"r":9.31515,"s":9.31515,"t":9.31515,"u":9.31515,"v":9.31515,"w":9.31515,"x":9.31515,"y":9.31515,"z":9.31515,"0":3.957598,"1":4.922832,"2":3.957598,"3":9.31515,"4":1.287244,"5":9.31515,"6":9.31515,"7":9.31515,"8":9.31515,"9":9.31515,"$":1.527247},"7":{"a":5.209453,"b":5.209453,"c":5.209453,"d":5.209453,"e":5.209453,"f":5.209453,"g":5.209453,"h":5.209453,"i":5.209453,"j":5.209453,"k":5.209453,"l":5.209453,"m":5.209453,"n":5.209453,"o":5.209453,"p":5.209453,"q":5.209453,"r":5.209453,"s":5.209453,"t":5.209453,"u":5.209453,"v":5.209453,"w":5.209453,"x":5.209453,"y":5.209453,"z":5.209453,"0":5.209453,"1":5.209453,"2":5.209453,"3":5.209453,"4":5.209453,"5":5.209453,"6":5.209453,"7":5.209453,"8":5.209453,"9":5.209453,"$":5.209453},"8":{"a":8.005625,"b":8.005625,"c":8.005625,"d":8.005625,"e":8.005625,"f":8.005625,"g":8.005625,"h":8.005625,"i":8.005625,"j":8.005625,"k":8.005625,"l":8.005625,"m":8.005625,"n":3.613307,"o":8.005625,"p":8.005625,"q":8.005625,"r":8.005625,"s":8.005625,"t":8.005625,"u":8.005625,"v":8.005625,"w":8.005625,"x":8.005625,"y":8.005625,"z":8.005625,"0":8.005625,"1":8.005625,"2":3.613307,"3":8.005625,"4":3.613307,"5":3.613307,"6":2.648073,"7":8.005625,"8":8.005625,"9":8.005625,"$":1.347413},"9":{"a":7.294621,"b":7.294621,"c":7.294621,"d":7.294621,"e":7.294621,"f":7.294621,"g":7.294621,"h":7.294621,"i":7.294621,"j":7.294621,"k":7.294621,"l":7.294621,"m":7.294621,"n":7.294621,"o":7.294621,"p":7.294621,"q":7.294621,"r":7.294621,"s":7.294621,"t":7.294621,"u":7.294621,"v":7.294621,"w":7.294621,"x":7.294621,"y":7.294621,"z":7.294621,"0":7.294621,"1":2.902303,"2":7.294621,"3":7.294621,"4":7.294621,"5":7.294621,"6":7.294621,"7":7.294621,"8":2.902303,"9":7.294621,"$":0.954771}};

function entropyThreshold(length) {
  if (length <= 8) return Infinity;
  if (length >= ENTROPY_THRESHOLDS[ENTROPY_THRESHOLDS.length - 1][0]) return ENTROPY_THRESHOLDS[ENTROPY_THRESHOLDS.length - 1][1];
  for (let i = 0; i < ENTROPY_THRESHOLDS.length - 1; i++) {
    const [l1, h1] = ENTROPY_THRESHOLDS[i];
    const [l2, h2] = ENTROPY_THRESHOLDS[i + 1];
    if (length >= l1 && length <= l2) {
      const t = (length - l1) / (l2 - l1);
      return h1 + (h2 - h1) * t;
    }
  }
  return ENTROPY_THRESHOLDS[0][1];
}

function shannonEntropy(s) {
  const counts = new Map();
  for (const c of s) counts.set(c, (counts.get(c) || 0) + 1);
  let h = 0;
  for (const n of counts.values()) { const p = n / s.length; h -= p * Math.log2(p); }
  return h;
}

function entropyScore(block) {
  if (block.length <= 8 || !/^[A-Za-z0-9]+$/.test(block) || /^\d+$/.test(block)) return 0;
  const s = block.toLowerCase();
  let prev = "^", bits = 0;
  for (const ch of s) {
    const row = BIGRAM_COST[prev] || BIGRAM_COST["^"];
    bits += row[ch] ?? 12;
    prev = ch;
  }
  bits += (BIGRAM_COST[prev] || BIGRAM_COST["^"])["$"] ?? 12;
  return bits / (s.length + 1);
}

function isHighEntropyBlock(block) {
  if (block.length <= 8 || /^\d+$/.test(block)) return false;
  // Cross-entropy alone can rate repeated odd strings highly. Require actual symbol diversity too.
  if (shannonEntropy(block.toLowerCase()) < Math.min(2.5, Math.log2(block.length) * 0.72)) return false;
  return entropyScore(block) > entropyThreshold(block.length);
}

function luhnValid(digits) {
  let sum = 0, doubleIt = false;
  for (let i = digits.length - 1; i >= 0; i--) {
    let n = digits.charCodeAt(i) - 48;
    if (doubleIt) { n *= 2; if (n > 9) n -= 9; }
    sum += n; doubleIt = !doubleIt;
  }
  return sum % 10 === 0;
}

function chinaIdValid(id) {
  if (!/^\d{17}[0-9Xx]$/.test(id)) return false;
  const weights = [7,9,10,5,8,4,2,1,6,3,7,9,10,5,8,4,2];
  const checks = "10X98765432";
  let sum = 0;
  for (let i = 0; i < 17; i++) sum += Number(id[i]) * weights[i];
  return checks[sum % 11] === id[17].toUpperCase();
}
function regexEscape(value) {
  return value.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function glRule(id, regex, options = {}) {
  return {
    id,
    regex,
    secretGroup: options.secretGroup || 0,
    entropy: options.entropy || 0,
    keywords: (options.keywords || []).map((x) => x.toLowerCase()),
    allowRegexes: options.allowRegexes || [],
    stopwords: (options.stopwords || []).map((x) => x.toLowerCase()),
    // Moxia-only extensions (extractor transform 14); every upstream rule leaves them unset.
    // refine(secret, match, offset): match is m[0], offset is the index of the unrefined
    // secret inside m[0]; returns the value to redact (possibly right-trimmed, same start)
    // or null to drop the match. allowMatch: RegExps tested on m[0] that drop the match.
    refine: options.refine || null,
    allowMatch: options.allowMatch || [],
  };
}

function assignmentRule(id, names, valueSource, options = {}) {
  const keys = Array.isArray(names) ? names : [names];
  const keySource = options.keySource || keys.map(regexEscape).join("|");
  const regex = new RegExp(
    String.raw`[\w.-]{0,50}?(?:${keySource})(?:[ \t\w.-]{0,20})[\s'"]{0,3}(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}(${valueSource})(?:[\x60'"\s;]|\\[nr]|$)`,
    "gi",
  );
  return glRule(id, regex, { ...options, secretGroup: 1, keywords: options.keywords || keys });
}

const GITLEAK_DIRECT_RULES = [
  glRule("1password-secret-key", /\b(A3-[A-Z0-9]{6}-(?:(?:[A-Z0-9]{11})|(?:[A-Z0-9]{6}-[A-Z0-9]{5}))-[A-Z0-9]{5}-[A-Z0-9]{5}-[A-Z0-9]{5})\b/g, { secretGroup:1, entropy:3.8, keywords:["a3-"] }),
  glRule("1password-service-account-token", /(ops_eyJ[A-Za-z0-9+/]{250,}={0,3})/g, { secretGroup:1, entropy:4, keywords:["ops_"] }),
  glRule("age-secret-key", /(AGE-SECRET-KEY-1[QPZRY9X8GF2TVDW0S3JN54KHCE6MUA7L]{58})/g, { secretGroup:1, keywords:["age-secret-key-1"] }),
  glRule("airtable-personal-access-token", /\b(pat[A-Za-z0-9]{14}\.[a-f0-9]{64})\b/g, { secretGroup:1, keywords:["pat"] }),
  glRule("alibaba-access-key-id", /\b(LTAI[a-z0-9]{20})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:2, keywords:["ltai"] }),
  glRule("anthropic-admin-api-key", /\b(sk-ant-admin01-[A-Za-z0-9_-]{93}AA)(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, keywords:["sk-ant-admin01"] }),
  glRule("anthropic-api-key", /\b(sk-ant-api03-[A-Za-z0-9_-]{93}AA)(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, keywords:["sk-ant-api03"] }),
  glRule("artifactory-api-key", /\b(AKCp[A-Za-z0-9]{69})\b/g, { secretGroup:1, entropy:4.5, keywords:["akcp"] }),
  glRule("artifactory-reference-token", /\b(cmVmd[A-Za-z0-9]{59})\b/g, { secretGroup:1, entropy:4.5, keywords:["cmvmd"] }),
  glRule("aws-access-token", /\b((?:A3T[A-Z0-9]|AKIA|ASIA|ABIA|ACCA)[A-Z2-7]{16})\b/g, { secretGroup:1, entropy:3, keywords:["a3t","akia","asia","abia","acca"], allowRegexes:[/.+EXAMPLE$/] }),
  glRule("aws-bedrock-long-lived", /\b(ABSK[A-Za-z0-9+/]{109,269}={0,2})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:3, keywords:["absk"] }),
  glRule("aws-bedrock-short-lived", /(bedrock-api-key-YmVkcm9jay5hbWF6b25hd3MuY29t)/g, { secretGroup:1, entropy:3, keywords:["bedrock-api-key-"] }),
  glRule("azure-ad-client-secret", /(?:^|[\\'"`\s>=:(,)])([A-Za-z0-9_~.]{3}\dQ~[A-Za-z0-9_~.-]{31,34})(?:$|[\\'"`\s<),])/g, { secretGroup:1, entropy:3, keywords:["q~"] }),
  glRule("clickhouse-cloud-api-secret-key", /\b(4b1d[A-Za-z0-9]{38})\b/g, { secretGroup:1, entropy:3, keywords:["4b1d"] }),
  glRule("clojars-api-token", /(CLOJARS_[A-Za-z0-9]{60})/gi, { secretGroup:1, entropy:2, keywords:["clojars_"] }),
  glRule("databricks-api-token", /\b(dapi[a-f0-9]{32}(?:-\d)?)(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:3, keywords:["dapi"] }),
  glRule("defined-networking-api-token", /\b(dnkey-[A-Za-z0-9=_-]{26}-[A-Za-z0-9=_-]{52})\b/gi, { secretGroup:1, keywords:["dnkey"] }),
  glRule("digitalocean-access-token", /\b(doo_v1_[a-f0-9]{64})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:3, keywords:["doo_v1_"] }),
  glRule("digitalocean-pat", /\b(dop_v1_[a-f0-9]{64})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:3, keywords:["dop_v1_"] }),
  glRule("digitalocean-refresh-token", /\b(dor_v1_[a-f0-9]{64})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, keywords:["dor_v1_"] }),
  glRule("doppler-api-token", /(dp\.pt\.[A-Za-z0-9]{43})/gi, { secretGroup:1, entropy:2, keywords:["dp.pt."] }),
  glRule("dropbox-short-lived-api-token", /\b(sl\.[A-Za-z0-9=_-]{135})\b/gi, { secretGroup:1, keywords:["sl."] }),
  glRule("flutterwave-encryption-key", /(FLWSECK_TEST-[A-H0-9]{12})/gi, { secretGroup:1, entropy:2, keywords:["flwseck_test"] }),
  glRule("flutterwave-public-key", /(FLWPUBK_TEST-[A-H0-9]{32}-X)/gi, { secretGroup:1, entropy:2, keywords:["flwpubk_test"] }),
  glRule("flutterwave-secret-key", /(FLWSECK_TEST-[A-H0-9]{32}-X)/gi, { secretGroup:1, entropy:2, keywords:["flwseck_test"] }),
  glRule("flyio-access-token", /\b((?:fo1_[\w-]{43}|fm1[ar]_[A-Za-z0-9+/]{100,}={0,3}|fm2_[A-Za-z0-9+/]{100,}={0,3}))(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:4, keywords:["fo1_","fm1","fm2_"] }),
  glRule("frameio-api-token", /(fio-u-[A-Za-z0-9\-_=]{64})/gi, { secretGroup:1, keywords:["fio-u-"] }),
  glRule("gcp-api-key", /\b(AIza[\w-]{35})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:4, keywords:["aiza"], allowRegexes:[/^AIzaSyabcdefghijklmnopqrstuvwxyz1234567$/] }),
  glRule("github-classic-token", /\b(gh[pousr]_[A-Za-z0-9]{36,255})\b/g, { secretGroup:1, keywords:["ghp_","gho_","ghu_","ghs_","ghr_"] }),
  glRule("github-fine-grained-pat", /\b(github_pat_[A-Za-z0-9_]{70,255})\b/g, { secretGroup:1, keywords:["github_pat_"] }),
  glRule("gitlab-deploy-token", /(gldt-[0-9A-Za-z_-]{20})/g, { secretGroup:1, entropy:3, keywords:["gldt-"] }),
  glRule("gitlab-feature-flag-client-token", /(glffct-[0-9A-Za-z_-]{20})/g, { secretGroup:1, entropy:3, keywords:["glffct-"] }),
  glRule("gitlab-feed-token", /(glft-[0-9A-Za-z_-]{20})/g, { secretGroup:1, entropy:3, keywords:["glft-"] }),
  glRule("gitlab-incoming-mail-token", /(glimt-[0-9A-Za-z_-]{25})/g, { secretGroup:1, entropy:3, keywords:["glimt-"] }),
  glRule("gitlab-kubernetes-agent-token", /(glagent-[0-9A-Za-z_-]{50})/g, { secretGroup:1, entropy:3, keywords:["glagent-"] }),
  glRule("gitlab-oauth-app-secret", /(gloas-[0-9A-Za-z_-]{64})/g, { secretGroup:1, entropy:3, keywords:["gloas-"] }),
  glRule("gitlab-pat", /(glpat-[\w-]{20})/g, { secretGroup:1, entropy:3, keywords:["glpat-"] }),
  glRule("gitlab-pat-routable", /\b(glpat-[0-9A-Za-z_-]{27,300}\.[0-9a-z]{9})\b/g, { secretGroup:1, entropy:4, keywords:["glpat-"] }),
  glRule("gitlab-ptt", /(glptt-[0-9a-f]{40})/g, { secretGroup:1, entropy:3, keywords:["glptt-"] }),
  glRule("gitlab-rrt", /(GR1348941[\w-]{20})/g, { secretGroup:1, entropy:3, keywords:["gr1348941"] }),
  glRule("gitlab-scim-token", /(glsoat-[0-9A-Za-z_-]{20})/g, { secretGroup:1, entropy:3, keywords:["glsoat-"] }),
  glRule("gitlab-session-cookie", /(_gitlab_session=[0-9a-z]{32})/g, { secretGroup:1, entropy:3, keywords:["_gitlab_session="] }),
  glRule("grafana-api-key", /\b(eyJrIjoi[A-Za-z0-9]{70,400}={0,3})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:3, keywords:["eyjrijoi"] }),
  glRule("grafana-cloud-api-token", /\b(glc_[A-Za-z0-9+/]{32,400}={0,3})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:3, keywords:["glc_"] }),
  glRule("grafana-service-account-token", /\b(glsa_[A-Za-z0-9]{32}_[A-Fa-f0-9]{8})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:3, keywords:["glsa_"] }),
  glRule("harness-api-key", /\b((?:pat|sat)\.[A-Za-z0-9_-]{22}\.[A-Za-z0-9]{24}\.[A-Za-z0-9]{20})\b/g, { secretGroup:1, keywords:["pat.","sat."] }),
  glRule("hashicorp-tf-api-token", /\b([a-z0-9]{14}\.atlasv1\.[a-z0-9\-_=]{60,70})\b/gi, { secretGroup:1, entropy:3.5, keywords:["atlasv1"] }),
  glRule("heroku-api-key-v2", /\b(HRKU-AA[0-9A-Za-z_-]{58})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:4, keywords:["hrku-aa"] }),
  glRule("huggingface-access-token", /\b(hf_[a-z]{34})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:2, keywords:["hf_"] }),
  glRule("huggingface-organization-api-token", /\b(api_org_[a-z]{34})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:2, keywords:["api_org_"] }),
  glRule("infracost-api-token", /\b(ico-[A-Za-z0-9]{32})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:3, keywords:["ico-"] }),
  glRule("intra42-client-secret", /\b(s-s4t2(?:ud|af)-[a-f0-9]{64})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:3, keywords:["s-s4t2ud-","s-s4t2af-"] }),
  glRule("jwt-compact-broad", /\b(eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{16,})\b/g, { secretGroup:1, entropy:3 }),
  glRule("linear-api-key", /(lin_api_[A-Za-z0-9]{40})/gi, { secretGroup:1, entropy:2, keywords:["lin_api_"] }),
  glRule("mailgun-private-api-token", /\b(key-[a-f0-9]{32})\b/gi, { secretGroup:1, keywords:["key-"] }),
  glRule("microsoft-teams-webhook", /(https:\/\/[a-z0-9]+\.webhook\.office\.com\/webhookb2\/[a-z0-9]{8}-(?:[a-z0-9]{4}-){3}[a-z0-9]{12}@[a-z0-9]{8}-(?:[a-z0-9]{4}-){3}[a-z0-9]{12}\/IncomingWebhook\/[a-z0-9]{32}\/[a-z0-9]{8}-(?:[a-z0-9]{4}-){3}[a-z0-9]{12})/gi, { secretGroup:1, keywords:["webhook.office.com","incomingwebhook"] }),
  glRule("new-relic-browser-api-token", /\b(NRJS-[a-f0-9]{19})\b/gi, { secretGroup:1, keywords:["nrjs-"] }),
  glRule("new-relic-user-api-key", /\b(NRAK-[a-z0-9]{27})\b/gi, { secretGroup:1, keywords:["nrak"] }),
  glRule("notion-api-token", /\b(ntn_[0-9]{11}[A-Za-z0-9]{35})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:4, keywords:["ntn_"] }),
  glRule("npm-access-token", /\b(npm_[a-z0-9]{36})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:2, keywords:["npm_"] }),
  glRule("openshift-user-token", /\b(sha256~[\w-]{43})(?:[^\w-]|$)/g, { secretGroup:1, entropy:3.5, keywords:["sha256~"] }),
  glRule("openai-api-key", /\b(sk-(?:proj-)?[A-Za-z0-9_-]{20,200})\b/g, { secretGroup:1, entropy:3, keywords:["sk-"] }),
  glRule("perplexity-api-key", /\b(pplx-[A-Za-z0-9]{48})(?:[\x60'"\s;]|\\[nr]|$|\b)/g, { secretGroup:1, entropy:4, keywords:["pplx-"] }),
  glRule("planetscale-api-token", /\b(pscale_tkn_[\w=.-]{32,64})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:3, keywords:["pscale_tkn_"] }),
  glRule("planetscale-oauth-token", /\b(pscale_oauth_[\w=.-]{32,64})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:3, keywords:["pscale_oauth_"] }),
  glRule("planetscale-password", /\b(pscale_pw_[\w=.-]{32,64})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:3, keywords:["pscale_pw_"] }),
  glRule("postman-api-token", /\b(PMAK-[a-f0-9]{24}-[a-f0-9]{34})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:3, keywords:["pmak-"] }),
  glRule("prefect-api-token", /\b(pnu_[A-Za-z0-9]{36})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:2, keywords:["pnu_"] }),
  glRule("private-key", /(-----BEGIN[ A-Z0-9_-]{0,100}PRIVATE KEY(?: BLOCK)?-----[\s\S-]{64,}?KEY(?: BLOCK)?-----)/gi, { secretGroup:1, keywords:["-----begin"] }),
  glRule("pulumi-api-token", /\b(pul-[a-f0-9]{40})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:2, keywords:["pul-"] }),
  glRule("pypi-upload-token", /(pypi-AgEIcHlwaS5vcmc[\w-]{50,1000})/g, { secretGroup:1, entropy:3, keywords:["pypi-ageichlwas5vcmc"] }),
  glRule("readme-api-token", /\b(rdme_[a-z0-9]{70})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:2, keywords:["rdme_"] }),
  glRule("rubygems-api-token", /\b(rubygems_[a-f0-9]{48})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:2, keywords:["rubygems_"] }),
  glRule("scalingo-api-token", /\b(tk-us-[\w-]{48})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:2, keywords:["tk-us-"] }),
  glRule("sendgrid-api-token", /\b(SG\.[A-Za-z0-9=_\-.]{66})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:2, keywords:["sg."] }),
  glRule("sendinblue-api-token", /\b(xkeysib-[a-f0-9]{64}-[a-z0-9]{16})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:2, keywords:["xkeysib-"] }),
  glRule("sentry-org-token", /\b(sntrys_eyJpYXQiO[A-Za-z0-9+/]{10,200}(?:LCJyZWdpb25fdXJs|InJlZ2lvbl91cmwi|cmVnaW9uX3VybCI6)[A-Za-z0-9+/]{10,200}={0,2}_[A-Za-z0-9+/]{43})(?:[^A-Za-z0-9+/]|$)/g, { secretGroup:1, entropy:4.5, keywords:["sntrys_eyjpyxqio"] }),
  glRule("sentry-user-token", /\b(sntryu_[a-f0-9]{64})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:3.5, keywords:["sntryu_"] }),
  glRule("settlemint-application-access-token", /\b(sm_aat_[A-Za-z0-9]{16})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:3, keywords:["sm_aat"] }),
  glRule("settlemint-personal-access-token", /\b(sm_pat_[A-Za-z0-9]{16})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:3, keywords:["sm_pat"] }),
  glRule("settlemint-service-access-token", /\b(sm_sat_[A-Za-z0-9]{16})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:3, keywords:["sm_sat"] }),
  glRule("shippo-api-token", /\b(shippo_(?:live|test)_[A-Fa-f0-9]{40})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:2, keywords:["shippo_"] }),
  glRule("shopify-access-token", /(shpat_[A-Fa-f0-9]{32})/g, { secretGroup:1, entropy:2, keywords:["shpat_"] }),
  glRule("shopify-custom-access-token", /(shpca_[A-Fa-f0-9]{32})/g, { secretGroup:1, entropy:2, keywords:["shpca_"] }),
  glRule("shopify-private-app-access-token", /(shppa_[A-Fa-f0-9]{32})/g, { secretGroup:1, entropy:2, keywords:["shppa_"] }),
  glRule("shopify-shared-secret", /(shpss_[A-Fa-f0-9]{32})/g, { secretGroup:1, entropy:2, keywords:["shpss_"] }),
  glRule("slack-app-token", /(xapp-\d-[A-Z0-9]+-\d+-[a-z0-9]+)/gi, { secretGroup:1, entropy:2, keywords:["xapp"] }),
  glRule("slack-bot-token", /(xoxb-[0-9]{10,13}-[0-9]{10,13}[A-Za-z0-9-]*)/g, { secretGroup:1, entropy:3, keywords:["xoxb"] }),
  glRule("slack-config-access-token", /(xoxe.xox[bp]-\d-[A-Z0-9]{163,166})/gi, { secretGroup:1, entropy:2, keywords:["xoxe.xoxb-","xoxe.xoxp-"] }),
  glRule("slack-config-refresh-token", /(xoxe-\d-[A-Z0-9]{146})/gi, { secretGroup:1, entropy:2, keywords:["xoxe-"] }),
  glRule("slack-legacy-bot-token", /(xoxb-[0-9]{8,14}-[A-Za-z0-9]{18,26})/g, { secretGroup:1, entropy:2, keywords:["xoxb"] }),
  glRule("slack-legacy-token", /(xox[os]-\d+-\d+-\d+-[A-Fa-f\d]+)/g, { secretGroup:1, entropy:2, keywords:["xoxo","xoxs"] }),
  glRule("slack-legacy-workspace-token", /(xox[ar]-(?:\d-)?[0-9A-Za-z]{8,48})/g, { secretGroup:1, entropy:2, keywords:["xoxa","xoxr"] }),
  glRule("slack-user-token", /(xox[pe](?:-[0-9]{10,13}){3}-[A-Za-z0-9-]{28,34})/g, { secretGroup:1, entropy:2, keywords:["xoxp-","xoxe-"] }),
  glRule("slack-webhook-url", /((?:https?:\/\/)?hooks\.slack\.com\/(?:services|workflows|triggers)\/[A-Za-z0-9+/]{43,56})/g, { secretGroup:1, keywords:["hooks.slack.com"] }),
  glRule("sourcegraph-access-token", /\b((?:sgp_(?:[A-Fa-f0-9]{16}|local)_[A-Fa-f0-9]{40}|sgp_[A-Fa-f0-9]{40}))(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:3, keywords:["sgp_","sourcegraph"] }),
  glRule("square-access-token", /\b((?:EAAA|sq0atp-)[\w-]{22,60})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:2, keywords:["sq0atp-","eaaa"] }),
  glRule("square-secret", /\b(sq0csp-[A-Za-z0-9_-]{20,})\b/g, { secretGroup:1, entropy:2, keywords:["sq0csp-"] }),
  glRule("stripe-access-token", /\b((?:sk|rk)_(?:test|live|prod)_[A-Za-z0-9]{10,99})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:2, keywords:["sk_test","sk_live","sk_prod","rk_test","rk_live","rk_prod"] }),
  glRule("twilio-api-key", /\b(SK[0-9A-Fa-f]{32})\b/g, { secretGroup:1, entropy:3, keywords:["sk"] }),
  glRule("vault-batch-token", /\b(hvb\.[\w-]{138,300})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:4, keywords:["hvb."] }),
  glRule("vault-service-token", /\b((?:hvs\.[\w-]{90,120}|s\.[a-z0-9]{24}))(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:3.5, keywords:["hvs.","s."], allowRegexes:[/^s\.[A-Za-z]{24}$/] }),
  // Additional current upstream Gitleaks signatures that do not fit the generic assignment template.
  glRule("adobe-client-secret", /\b(p8e-[A-Za-z0-9]{32})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:2, keywords:["p8e-"] }),
  glRule("atlassian-api-token-routable", /\b(ATATT3[A-Za-z0-9_\-=]{186})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:3.5, keywords:["atatt3"] }),
  glRule("authress-service-client-access-key", /\b((?:sc|ext|scauth|authress)_[A-Za-z0-9]{5,30}\.[A-Za-z0-9]{4,6}\.acc[_-][A-Za-z0-9-]{10,32}\.[A-Za-z0-9+/_=-]{30,120})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:2, keywords:["sc_","ext_","scauth_","authress_"] }),
  glRule("cloudflare-origin-ca-key", /\b(v1\.0-[a-f0-9]{24}-[a-f0-9]{146})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:2, keywords:["v1.0-","cloudflare"] }),
  glRule("duffel-api-token", /(duffel_(?:test|live)_[A-Za-z0-9_\-=]{43})/gi, { secretGroup:1, entropy:2, keywords:["duffel_"] }),
  glRule("dynatrace-api-token", /(dt0c01\.[A-Za-z0-9]{24}\.[A-Za-z0-9]{64})/gi, { secretGroup:1, entropy:4, keywords:["dt0c01."] }),
  glRule("easypost-api-token", /\b(EZAK[A-Za-z0-9]{54})\b/gi, { secretGroup:1, entropy:2, keywords:["ezak"] }),
  glRule("easypost-test-api-token", /\b(EZTK[A-Za-z0-9]{54})\b/gi, { secretGroup:1, entropy:2, keywords:["eztk"] }),
  glRule("facebook-access-token", /\b(\d{15,16}(?:\||%)[A-Za-z0-9_-]{27,40})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:3 }),
  glRule("facebook-page-access-token", /\b(EAA[MC][A-Za-z0-9]{100,})(?:[\x60'"\s;]|\\[nr]|$)/gi, { secretGroup:1, entropy:4, keywords:["eaam","eaac"] }),
  glRule("freemius-secret-key", /["']secret_key["']\s*=>\s*["'](sk_\S{29})["']/gi, { secretGroup:1, keywords:["secret_key"] }),
  glRule("gitlab-cicd-job-token", /(glcbt-[0-9A-Za-z]{1,5}_[0-9A-Za-z_-]{20})/g, { secretGroup:1, entropy:3, keywords:["glcbt-"] }),
  glRule("gitlab-runner-authentication-token-routable", /\b(glrt-t\d_[0-9A-Za-z_-]{27,300}\.[0-9a-z]{9})\b/g, { secretGroup:1, entropy:4, keywords:["glrt-"] }),
  glRule("jwt", /\b(ey[A-Za-z0-9]{17,}\.ey[A-Za-z0-9/_-]{17,}\.(?:[A-Za-z0-9/_-]{10,}={0,2})?)(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:3, keywords:["ey"] }),
  glRule("jwt-base64", /\b(ZXlK[A-Za-z0-9/_+\-\r\n]{40,}={0,2})/g, { secretGroup:1, entropy:2, keywords:["zxlk"] }),
  glRule("maxmind-license-key", /\b([A-Za-z0-9]{6}_[A-Za-z0-9]{29}_mmk)(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:4, keywords:["_mmk"] }),
  glRule("octopus-deploy-api-key", /\b(API-[A-Z0-9]{26})(?:[\x60'"\s;]|\\[nr]|$)/g, { secretGroup:1, entropy:3, keywords:["api-"] }),
  glRule("sidekiq-sensitive-url", /\bhttps?:\/\/([a-f0-9]{8}:[a-f0-9]{8})@(?:gems\.contribsys\.com|enterprise\.contribsys\.com)(?:[\/#?:]|$)/gi, { secretGroup:1, keywords:["gems.contribsys.com","enterprise.contribsys.com"] }),
  // curl's upstream RE2 rule has several alternate capture groups. Split it into
  // JS-friendly rules while preserving the actual credential as secretGroup 1.
  glRule("curl-auth-header-basic", /\bcurl\b[\s\S]{0,1000}?(?:-H|--header)(?:=|\s{0,5})["']?Authorization:\s{0,5}Basic\s+([A-Za-z0-9+/]{8,}={0,3})/gi, { secretGroup:1, entropy:2.75, keywords:["curl"] }),
  glRule("curl-auth-header-bearer", /\bcurl\b[\s\S]{0,1000}?(?:-H|--header)(?:=|\s{0,5})["']?Authorization:\s{0,5}(?:Bearer|(?:Api-)?Token)\s+([\w=~@.+/-]{8,})/gi, { secretGroup:1, entropy:2.75, keywords:["curl"] }),
  glRule("curl-api-header", /\bcurl\b[\s\S]{0,1000}?(?:-H|--header)(?:=|\s{0,5})["']?(?:(?:X-(?:[a-z]+-)?)?(?:Api-?)?(?:Key|Token)):\s{0,5}([\w=~@.+/-]{8,})/gi, { secretGroup:1, entropy:2.75, keywords:["curl"] }),
  glRule("curl-auth-user", /\bcurl\b[\s\S]{0,1000}?(?:-u|--user)(?:=|\s{0,5})["']?([^\s"']{3,}:[^\s"']{3,})/gi, { secretGroup:1, entropy:2, keywords:["curl"], allowRegexes:[/^[^:]+:(?:change(?:it|me)|pass(?:word)?|pwd|test|token|\*+|x+)$/i] }),
  // Path-conditioned upstream Kubernetes rule: in an LLM body there is no file
  // path, so content matching is intentionally executed regardless of path.
  glRule("kubernetes-secret-yaml", /\bkind:\s*["']?secret\b[\s\S]{0,300}?\bdata:[\s\S]{0,150}?\b[\w.-]+:\s*["']?([A-Za-z0-9+/]{10,}={0,3})["']?/gi, { secretGroup:1, keywords:["secret","data:"] }),
  glRule("nuget-config-password", /<add\s+key="(?:ClearText)?Password"\s*value="(.{8,})"\s*\/>/gi, { secretGroup:1, entropy:1, keywords:["<add key="] , allowRegexes:[/^33f!!lloppa$/i,/^hal\+9ooo_da!sY$/i,/^%\S.*%$/] }),
  glRule("sourcegraph-bare-access-token", /\b([a-f0-9]{40})\b/gi, { secretGroup:1, entropy:3, keywords:["sourcegraph"] }),
];

const GITLEAK_ASSIGNMENT_RULES = [
  assignmentRule("adafruit-api-key", ["adafruit"], "[a-z0-9_-]{32}"),
  assignmentRule("adobe-client-id", ["adobe"], "[a-f0-9]{32}", { entropy:2 }),
  assignmentRule("airtable-api-key", ["airtable"], "[a-z0-9]{17}"),
  assignmentRule("algolia-api-key", ["algolia"], "[a-z0-9]{32}"),
  assignmentRule("alibaba-secret-key", ["alibaba"], "[a-z0-9]{30}", { entropy:2 }),
  assignmentRule("asana-client-id", ["asana"], "[0-9]{16}"),
  assignmentRule("asana-client-secret", ["asana"], "[a-z0-9]{32}"),
  assignmentRule("atlassian-api-token", ["atlassian","confluence","jira"], "[a-z0-9]{24}", { entropy:3.5, keySource:"atlassian|confluence|jira" }),
  assignmentRule("beamer-api-token", ["beamer"], "b_[a-z0-9=_-]{44}"),
  assignmentRule("bitbucket-client-id", ["bitbucket"], "[a-z0-9]{32}"),
  assignmentRule("bitbucket-client-secret", ["bitbucket"], "[a-z0-9=_-]{64}"),
  assignmentRule("bittrex-access-key", ["bittrex"], "[a-z0-9]{32}"),
  assignmentRule("bittrex-secret-key", ["bittrex"], "[a-z0-9]{32}"),
  assignmentRule("cisco-meraki-api-key", ["meraki"], "[0-9a-f]{40}", { entropy:3 }),
  assignmentRule("cloudflare-api-key", ["cloudflare"], "[a-z0-9_-]{40}", { entropy:2 }),
  assignmentRule("cloudflare-global-api-key", ["cloudflare"], "[a-f0-9]{37}", { entropy:2 }),
  assignmentRule("etsy-access-token", ["etsy"], "[a-z0-9]{24}", { entropy:3 }),
  assignmentRule("facebook-secret", ["facebook"], "[a-f0-9]{32}", { entropy:3 }),
  assignmentRule("fastly-api-token", ["fastly"], "[a-z0-9=_-]{32}"),
  assignmentRule("codecov-access-token", ["codecov"], "[a-z0-9]{32}"),
  assignmentRule("cohere-api-token", ["cohere","CO_API_KEY"], "[A-Za-z0-9]{40}", { entropy:4 }),
  assignmentRule("coinbase-access-token", ["coinbase"], "[a-z0-9_-]{64}"),
  assignmentRule("confluent-access-token", ["confluent"], "[a-z0-9]{16}"),
  assignmentRule("confluent-secret-key", ["confluent"], "[a-z0-9]{64}"),
  assignmentRule("contentful-delivery-api-token", ["contentful"], "[a-z0-9=_-]{43}"),
  assignmentRule("datadog-access-token", ["datadog"], "[a-z0-9]{40}"),
  assignmentRule("discord-api-token", ["discord"], "[a-f0-9]{64}"),
  assignmentRule("discord-client-id", ["discord"], "[0-9]{18}", { entropy:2 }),
  assignmentRule("discord-client-secret", ["discord"], "[a-z0-9=_-]{32}", { entropy:2 }),
  assignmentRule("droneci-access-token", ["droneci"], "[a-z0-9]{32}"),
  assignmentRule("dropbox-api-token", ["dropbox"], "[a-z0-9]{15}"),
  assignmentRule("dropbox-long-lived-api-token", ["dropbox"], "[a-z0-9]{11}AAAAAAAAAA[a-z0-9=_-]{43}"),
  assignmentRule("finicity-api-token", ["finicity"], "[a-f0-9]{32}"),
  assignmentRule("finicity-client-secret", ["finicity"], "[a-z0-9]{20}"),
  assignmentRule("finnhub-access-token", ["finnhub"], "[a-z0-9]{20}"),
  assignmentRule("flickr-access-token", ["flickr"], "[a-z0-9]{32}"),
  assignmentRule("freshbooks-access-token", ["freshbooks"], "[a-z0-9]{64}"),
  assignmentRule("hashicorp-tf-password", ["administrator_login_password","password"], "[a-z0-9=_-]{8,20}", { entropy:2, keySource:"administrator_login_password|password" }),
  assignmentRule("heroku-api-key", ["heroku"], "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"),
  assignmentRule("hubspot-api-key", ["hubspot"], "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"),
  assignmentRule("intercom-api-key", ["intercom"], "[a-z0-9=_-]{60}"),
  assignmentRule("gitter-access-token", ["gitter"], "[a-z0-9_-]{40}"),
  assignmentRule("gocardless-api-token", ["gocardless","live_"], "live_[a-z0-9_\\-=]{40}", { keySource:"gocardless" }),
  assignmentRule("jfrog-api-key", ["jfrog","artifactory","bintray","xray"], "[a-z0-9]{73}", { keySource:"jfrog|artifactory|bintray|xray" }),
  assignmentRule("jfrog-identity-token", ["jfrog","artifactory","bintray","xray"], "[a-z0-9]{64}", { keySource:"jfrog|artifactory|bintray|xray" }),
  assignmentRule("kraken-access-token", ["kraken"], "[a-z0-9/=_+\\-]{80,90}"),
  assignmentRule("kucoin-access-token", ["kucoin"], "[a-f0-9]{24}"),
  assignmentRule("kucoin-secret-key", ["kucoin"], "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"),
  assignmentRule("launchdarkly-access-token", ["launchdarkly"], "[a-z0-9=_-]{40}"),
  assignmentRule("linear-client-secret", ["linear"], "[a-f0-9]{32}", { entropy:2 }),
  assignmentRule("linkedin-client-id", ["linkedin","linked_in","linked-in"], "[a-z0-9]{14}", { entropy:2, keySource:"linked[_-]?in" }),
  assignmentRule("linkedin-client-secret", ["linkedin","linked_in","linked-in"], "[a-z0-9]{16}", { entropy:2, keySource:"linked[_-]?in" }),
  assignmentRule("lob-api-key", ["lob","test_","live_"], "(?:live|test)_[a-f0-9]{35}", { keySource:"lob" }),
  assignmentRule("lob-pub-api-key", ["lob","test_pub","live_pub"], "(?:test|live)_pub_[a-f0-9]{31}", { keySource:"lob" }),
  assignmentRule("looker-client-id", ["looker"], "[a-z0-9]{20}"),
  assignmentRule("looker-client-secret", ["looker"], "[a-z0-9]{24}"),
  assignmentRule("mailchimp-api-key", ["mailchimp","MailchimpSDK.initialize"], "[a-f0-9]{32}-us\\d{2}", { keySource:"MailchimpSDK\\.initialize|mailchimp" }),
  assignmentRule("messagebird-client-id", ["messagebird","message-bird","message_bird"], "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}", { keySource:"message[_-]?bird" }),
  assignmentRule("netlify-access-token", ["netlify"], "[a-z0-9=_-]{40,46}"),
  assignmentRule("new-relic-insert-key", ["new-relic","newrelic","new_relic","nrii-"], "NRII-[a-z0-9-]{32}", { keySource:"new-relic|newrelic|new_relic" }),
  assignmentRule("new-relic-user-api-id", ["new-relic","newrelic","new_relic"], "[a-z0-9]{64}", { keySource:"new-relic|newrelic|new_relic" }),
  assignmentRule("nytimes-access-token", ["nytimes","new-york-times","newyorktimes"], "[a-z0-9=_-]{32}", { keySource:"nytimes|new-york-times|newyorktimes" }),
  assignmentRule("okta-access-token", ["okta"], "00[\\w=-]{40}", { entropy:4 }),
  assignmentRule("plaid-api-token", ["plaid"], "access-(?:sandbox|development|production)-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"),
  assignmentRule("plaid-client-id", ["plaid"], "[a-z0-9]{24}", { entropy:3.5 }),
  assignmentRule("plaid-secret-key", ["plaid"], "[a-z0-9]{30}", { entropy:3.5 }),
  assignmentRule("privateai-api-token", ["privateai","private_ai","private-ai"], "[a-z0-9]{32}", { entropy:3, keySource:"private[_-]?ai" }),
  assignmentRule("rapidapi-access-token", ["rapidapi"], "[a-z0-9_-]{50}"),
  assignmentRule("sendbird-access-id", ["sendbird"], "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"),
  assignmentRule("sendbird-access-token", ["sendbird"], "[a-f0-9]{40}"),
  assignmentRule("sentry-access-token", ["sentry"], "[a-f0-9]{64}", { entropy:3 }),
  assignmentRule("snyk-api-token", ["snyk"], "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}", { keySource:"snyk[_.-]?(?:(?:api|oauth)[_.-]?)?(?:key|token)" }),
  assignmentRule("sonar-api-token", ["sonar"], "(?:squ_|sqp_|sqa_)?[a-z0-9=_-]{40}", { keySource:"sonar[_.-]?(?:login|token)" }),
  assignmentRule("squarespace-access-token", ["squarespace"], "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"),
  assignmentRule("sidekiq-secret", ["bundle_enterprise__contribsys__com","bundle_gems__contribsys__com"], "[a-f0-9]{8}:[a-f0-9]{8}", { keySource:"BUNDLE_ENTERPRISE__CONTRIBSYS__COM|BUNDLE_GEMS__CONTRIBSYS__COM" }),
  assignmentRule("sumologic-access-id", ["sumo"], "su[A-Za-z0-9]{12}", { entropy:3 }),
  assignmentRule("sumologic-access-token", ["sumo"], "[a-z0-9]{64}", { entropy:3 }),
  assignmentRule("telegram-bot-api-token", ["telegr","telegram"], "[0-9]{5,16}:A[a-z0-9_-]{34}", { keySource:"telegr(?:am)?" }),
  assignmentRule("travisci-access-token", ["travis"], "[a-z0-9]{22}"),
  assignmentRule("twitch-api-token", ["twitch"], "[a-z0-9]{30}"),
  assignmentRule("twitter-access-secret", ["twitter"], "[a-z0-9]{45}"),
  assignmentRule("twitter-access-token", ["twitter"], "[0-9]{15,25}-[A-Za-z0-9]{20,40}"),
  assignmentRule("twitter-api-key", ["twitter"], "[a-z0-9]{25}"),
  assignmentRule("twitter-api-secret", ["twitter"], "[a-z0-9]{50}"),
  assignmentRule("twitter-bearer-token", ["twitter"], "A{22}[A-Za-z0-9%]{80,100}"),
  assignmentRule("typeform-api-token", ["typeform","tfp_"], "tfp_[a-z0-9_.=-]{59}", { keywords:["tfp_"] }),
  assignmentRule("yandex-access-token", ["yandex"], "t1\\.[A-Za-z0-9_-]+={0,2}\\.[A-Za-z0-9_-]{86}={0,2}"),
  assignmentRule("yandex-api-key", ["yandex"], "AQVN[A-Za-z0-9_-]{35,38}"),
  assignmentRule("yandex-aws-access-token", ["yandex"], "YC[A-Za-z0-9_-]{38}"),
  assignmentRule("zendesk-secret-key", ["zendesk"], "[a-z0-9]{40}"),
];

const GENERIC_GITLEAK_STOPWORDS = [
  // Privacy proxy bias: retain only high-confidence placeholder words here.
  // The upstream global stopword list is broader, but false negatives are more
  // damaging for this use case than a modest increase in false positives.
  "example", "sample", "dummy", "placeholder", "changeme",
  "localhost", "undefined", "null", "true", "false",
];

const GITLEAK_RULES = [
  ...GITLEAK_DIRECT_RULES,
  ...GITLEAK_ASSIGNMENT_RULES,
  assignmentRule(
    "generic-api-key",
    ["access","auth","api","credential","creds","key","passwd","password","secret","token"],
    "(?:[\\w.=-]{10,150}|[a-z0-9][a-z0-9+/]{11,}={0,3})",
    {
      entropy: 3.5,
      keySource: "access|auth|api|credential|creds|key|passw(?:or)?d|secret|token",
      allowRegexes: [/^[A-Za-z_.-]+$/],
      stopwords: GENERIC_GITLEAK_STOPWORDS,
    },
  ),
];

const GITLEAK_PORTABLE_RULE_COUNT = GITLEAK_RULES.length;

// Business credential rules (oct-only, not upstream; extractor transform 14). Moxia-only list,
// scanned by collectGitleakSpans after GITLEAK_RULES with the same span shape (type
// "gitleaks", priority 120); only the VALUE is ever redacted, never the key.
//
// Shared assignment grammar: a key boundary that is not another identifier character, an
// optional (possibly escaped) closing quote after the key, `[ \t]*[:=][ \t]*`, an optional
// (possibly escaped) opening quote, then the rule's value class. The trailing negative
// lookahead keeps a token from being cut in half when the quantifier is capped.
const BIZ_KEY_TAIL = String.raw`(?:\\{0,3}["'])?`;
const BIZ_KEY_SEP = String.raw`[ \t]*[:=][ \t]*`;
const BIZ_VALUE_OPEN = String.raw`(?:\\{0,3}["'])?`;
// Printable ASCII minus whitespace, quotes, backslash, backtick and , ; { } [ ]
const BIZ_VALUE_ASCII = String.raw`[!#$%&()*+\-./0-9:<=>?@A-Z^_a-z|~]`;
const BIZ_VALUE_SESSION = String.raw`[A-Za-z0-9%._~+/=\-]`;
const BIZ_VALUE_PRIVATE = String.raw`[A-Za-z0-9+/=_.~\-]`;
const BIZ_VALUE_TRIM = /[.!?:)]+$/;
const BIZ_PATH_LIKE = /^(?:[./~]|[A-Za-z]:[\\/])/;
const BIZ_PATH_SUFFIX = /\.(?:pem|key|crt|cer|der|p12|pfx|jks|json|yaml|yml|txt|env)$/i;
const BIZ_PLACEHOLDERS = [
  /^\$\{[^}]*\}$/,
  /^\$[A-Za-z_][A-Za-z0-9_]*$/,
  /^%[^%]+%$/,
  /^<[^>]*>$/,
  /^\{\{.*\}\}$/,
  /^[*xX\u2022#._-]+$/,
  /^(?:true|false|null|none|nil|undefined|required|optional)$/i,
];
const BIZ_STOPWORDS = ["example", "changeme", "change_me", "placeholder", "your_", "your-", "dummy", "redacted", "xxxxxx"];

function isBizPlaceholder(value) {
  const lower = value.toLowerCase();
  if (BIZ_STOPWORDS.some((word) => lower.includes(word))) return true;
  return BIZ_PLACEHOLDERS.some((re) => re.test(value));
}
function hasAsciiLetter(s) { return /[A-Za-z]/.test(s); }
function hasAsciiDigit(s) { return /[0-9]/.test(s); }
// Right-trim applies to an UNQUOTED value only: a quoted value is delimited by its quote.
function bizTrimValue(secret, match, offset) {
  if (offset > 0) {
    const prev = match[offset - 1];
    if (prev === "\"" || prev === "'") return secret;
  }
  return secret.replace(BIZ_VALUE_TRIM, "");
}
// moxia-session-cookie: (letter AND digit) OR entropy >= 3.0.
function bizSessionKeep(secret) {
  if (isBizPlaceholder(secret)) return false;
  return (hasAsciiLetter(secret) && hasAsciiDigit(secret)) || shannonEntropy(secret) >= 3.0;
}
// moxia-private-key-assignment: length >= 16 AND ((letter AND digit) OR entropy >= 3.0) AND
// not a filesystem path or a file name that only names the key file.
function bizPrivateKeyKeep(secret) {
  if (secret.length < 16 || isBizPlaceholder(secret)) return false;
  if (BIZ_PATH_LIKE.test(secret) || BIZ_PATH_SUFFIX.test(secret)) return false;
  return (hasAsciiLetter(secret) && hasAsciiDigit(secret)) || shannonEntropy(secret) >= 3.0;
}
// moxia-secret-assignment: length >= 6 AND not purely ASCII letters.
function bizSecretKeep(secret) {
  if (secret.length < 6 || isBizPlaceholder(secret)) return false;
  return !/^[A-Za-z]+$/.test(secret);
}
// moxia-password-assignment: length >= 6 AND ((letter AND digit) OR a non-alphanumeric char).
function bizPasswordKeep(secret) {
  if (secret.length < 6 || isBizPlaceholder(secret)) return false;
  return (hasAsciiLetter(secret) && hasAsciiDigit(secret)) || /[^A-Za-z0-9]/.test(secret);
}

const MOXIA_BUSINESS_RULES = [
  glRule(
    "moxia-mailgun-signing-key",
    new RegExp(String.raw`(?<![A-Za-z0-9])mailgun[ _.-]?(?:webhook[ _.-]?)?signing[ _.-]?key` + BIZ_KEY_TAIL + BIZ_KEY_SEP + BIZ_VALUE_OPEN +
      "([a-h0-9]{32}-[a-h0-9]{8}-[a-h0-9]{8})(?![a-z0-9_-])", "gi"),
    { secretGroup: 1, keywords: ["mailgun"] },
  ),
  glRule(
    "moxia-mattermost-access-token",
    new RegExp(String.raw`(?<![A-Za-z0-9])mattermost[ _.-]?(?:access[ _.-]?)?token` + BIZ_KEY_TAIL + BIZ_KEY_SEP + BIZ_VALUE_OPEN +
      "([a-z0-9]{26})(?![a-z0-9_-])", "gi"),
    { secretGroup: 1, keywords: ["mattermost"] },
  ),
  // Session cookies. A preceding `.` is allowed so `connect.sid` matches; `sidebar`,
  // `inside` and `x-session-id` never do (identifier boundary).
  glRule(
    "moxia-session-cookie",
    new RegExp(
      String.raw`(?<![A-Za-z0-9_-])\.?(?:jsessionid|phpsessid|session[_-]?id|sid)` + BIZ_KEY_TAIL + BIZ_KEY_SEP + BIZ_VALUE_OPEN +
        "(" + BIZ_VALUE_SESSION + "{16,4096})(?!" + BIZ_VALUE_SESSION + ")",
      "gi",
    ),
    { secretGroup: 1, keywords: ["sid", "session"], refine: (secret) => (bizSessionKeep(secret) ? secret : null) },
  ),
  // Private keys / client secrets, including identifier prefixes (`GITHUB_CLIENT_SECRET`,
  // `app.client_secret`, `trust_private_key`); a path or a key-file name is never a secret.
  glRule(
    "moxia-private-key-assignment",
    new RegExp(
      String.raw`(?<![A-Za-z0-9_.-])(?:[A-Za-z0-9]+[_.-])*?(?:(?:trust[_-]?)?private[_-]?key|client[_-]?secret)` +
        BIZ_KEY_TAIL + BIZ_KEY_SEP + BIZ_VALUE_OPEN +
        "(" + BIZ_VALUE_PRIVATE + "{16,8192})(?!" + BIZ_VALUE_PRIVATE + ")",
      "gi",
    ),
    { secretGroup: 1, keywords: ["private", "client"], refine: (secret) => (bizPrivateKeyKeep(secret) ? secret : null) },
  ),
  // Bare `secret` key (optional PowerShell `$`), so `client_secret`, `secret_length` and
  // `x-secret` never match.
  glRule(
    "moxia-secret-assignment",
    new RegExp(
      String.raw`(?<![A-Za-z0-9_.-])\$?secret` + BIZ_KEY_TAIL + BIZ_KEY_SEP + BIZ_VALUE_OPEN +
        "(" + BIZ_VALUE_ASCII + "{6,512})(?!" + BIZ_VALUE_ASCII + ")",
      "gi",
    ),
    {
      secretGroup: 1,
      keywords: ["secret"],
      refine: (secret, match, offset) => {
        const value = bizTrimValue(secret, match, offset);
        return bizSecretKeep(value) ? value : null;
      },
    },
  ),
  // Passwords: English keys with optional identifier prefix segments and either the shared
  // separator or plain whitespace (`password is ...`), plus the Chinese key 密码 (no boundary,
  // so 数据库密码 works). The value class is ASCII only, so CJK never enters a value.
  glRule(
    "moxia-password-assignment",
    new RegExp(
      String.raw`(?:(?<![A-Za-z0-9_.-])(?:[A-Za-z0-9]+[_.-])*?(?:password|passwd)` + BIZ_KEY_TAIL +
        String.raw`(?:[ \t]*[:=][ \t]*|[ \t]+)|` + "\u5bc6\u7801" + BIZ_KEY_TAIL + String.raw`[:\uff1a\s]+)` +
        BIZ_VALUE_OPEN + "(" + BIZ_VALUE_ASCII + "{6,128})(?!" + BIZ_VALUE_ASCII + ")",
      "gi",
    ),
    {
      secretGroup: 1,
      keywords: ["password", "passwd", "\u5bc6\u7801"],
      refine: (secret, match, offset) => {
        const value = bizTrimValue(secret, match, offset);
        return bizPasswordKeep(value) ? value : null;
      },
    },
  ),
];

// Upstream rules first, then the Moxia business rules (same loop, so refinements and the
// line "only the value is redacted" hold for both).
const GITLEAK_SCAN_RULES = GITLEAK_RULES.concat(MOXIA_BUSINESS_RULES);

function collectGitleakSpans(text) {
  const out = [];
  const lower = text.toLowerCase();
  for (const rule of GITLEAK_SCAN_RULES) {
    if (rule.keywords.length && !rule.keywords.some((k) => lower.includes(k))) continue;
    const re = rule.regex;
    re.lastIndex = 0;
    let m;
    while ((m = re.exec(text))) {
      if (!m[0].length) { re.lastIndex++; continue; }
      if (rule.allowMatch.some((allow) => { allow.lastIndex = 0; return allow.test(m[0]); })) continue;
      let secret = rule.secretGroup ? m[rule.secretGroup] : m[0];
      if (!secret) continue;
      const relative = rule.secretGroup ? m[0].indexOf(secret) : 0;
      if (relative < 0) continue;
      if (rule.refine) {
        secret = rule.refine(secret, m[0], relative);
        if (!secret) continue;
      }
      if (rule.entropy && shannonEntropy(secret) < rule.entropy) continue;
      const secretLower = secret.toLowerCase();
      if (rule.stopwords.some((word) => secretLower.includes(word))) continue;
      if (rule.allowRegexes.some((allow) => { allow.lastIndex = 0; return allow.test(secret); })) continue;
      out.push({
        start: m.index + relative,
        end: m.index + relative + secret.length,
        type: "gitleaks",
        priority: 120,
        ruleId: rule.id,
      });
    }
  }
  return out;
}
function collectRegexSpans(text, regex, type, priority, validator = null) {
  const out = [];
  regex.lastIndex = 0;
  let m;
  while ((m = regex.exec(text))) {
    if (!m[0].length) { regex.lastIndex++; continue; }
    if (!validator || validator(m[0])) out.push({ start:m.index, end:m.index + m[0].length, type, priority });
  }
  return out;
}

function overlaps(a, b) { return a.start < b.end && a.end > b.start; }

function findSensitiveSpans(text, flags, manualWords = [], customRules = []) {
  const protectedSpans = collectRegexSpans(text, /\{\{Redact:[a-f0-9]{64}\}\}/g, "existing", 1000);
  const c = [];
  // Manual words (upstream loop, case-sensitive literal) then the admin regex rules; both are
  // the M flag. Manual words outrank every detector, rules outrank gitleaks.
  if (flags.manual) {
    for (const word of manualWords) {
      if (!word) continue;
      let start = text.indexOf(word);
      while (start !== -1) {
        c.push({ start, end: start + word.length, type: "manual", priority: 130 });
        start = text.indexOf(word, start + 1);
      }
    }
    for (const rule of customRules) {
      if (!rule || !rule.re) continue;
      for (const span of collectRegexSpans(text, rule.re, "custom", 125)) c.push({ ...span, ruleId: rule.id });
    }
  }
  if (flags.secret) c.push(...collectRegexSpans(text, /\bsk-[A-Za-z0-9]{60,}\b/g, "secret", 110));
  if (flags.email) c.push(...collectRegexSpans(text, /[A-Za-z0-9.!#$%&'*+/=?^_`{|}~-]+@[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)+/g, "email", 90));
  if (flags.identity) c.push(...collectRegexSpans(text, /(?<!\d)\d{17}[0-9Xx](?!\d)/g, "identity", 100, (s) => chinaIdValid(s)));
  if (flags.bank) {
    const bankValid = (s) => { const d=s.replace(/\D/g,""); return d.length>=13 && d.length<=19 && luhnValid(d); };
    c.push(...collectRegexSpans(text, /(?<!\d)\d{13,19}(?!\d)/g, "bank", 85, bankValid));
    c.push(...collectRegexSpans(text, /(?<!\d)\d{4}(?:[ -]\d{4}){2,3}(?:[ -]\d{1,3})?(?!\d)/g, "bank", 85, bankValid));
  }
  if (flags.phone) {
    c.push(...collectRegexSpans(text, /(?<!\d)1[3-9]\d{9}(?!\d)/g, "phone", 88));
    c.push(...collectRegexSpans(text, /(?<!\d)\+(?:\d[ .()\-]?){7,14}\d(?!\d)/g, "phone", 88));
  }
  if (flags.gitleaks) c.push(...collectGitleakSpans(text));
  if (flags.highEntropy) for (const b of tokenizeBlocks(text)) if (isHighEntropyBlock(b.value)) c.push({ start:b.start, end:b.end, type:"entropy", priority:10 });

  const candidates = c.filter((x) => !protectedSpans.some((p) => overlaps(x, p)));
  candidates.sort((a,b) => a.start-b.start);
  const selected = [];
  let winner;
  for (const s of candidates) {
    const last = selected[selected.length - 1];
    if (!last || s.start >= last.end) {
      winner = s;
      selected.push(s);
      continue;
    }
    // Rank the original hits, not the expanded union. Start order breaks ties.
    if (s.priority > winner.priority ||
        (s.priority === winner.priority && s.end-s.start > winner.end-winner.start)) winner = s;
    selected[selected.length - 1] = { ...winner, start:last.start, end:Math.max(last.end, s.end) };
  }
  return selected;
}

class RedactionLimitError extends Error {}

const DETECTOR_LETTERS = { entropy:"H", phone:"P", secret:"S", identity:"I", bank:"B", email:"E", gitleaks:"G", manual:"M", custom:"M" };

class RedactionContext {
  constructor({ salt = getRuntimeSalt(), maxRedactions = DEFAULT_MAX_REDACTIONS, parseNestedJson = true, manualWords = [], customRules = [] } = {}) {
    this.salt = salt;
    this.maxRedactions = maxRedactions;
    this.parseNestedJson = parseNestedJson;
    this.manualWords = manualWords;
    // Already compiled: [{ id, re }] where re is a global RegExp (collectRegexSpans resets
    // lastIndex, so one compiled pattern may be shared by several sessions of a VM).
    this.customRules = customRules;
    this.rawToToken = new Map();
    this.tokenToRaw = new Map();
    this.tokenDetector = new Map();
    this.restoredTokens = new Set();
  }
  tokenFor(raw, type) {
    if (this.rawToToken.has(raw)) return this.rawToToken.get(raw);
    if (this.rawToToken.size >= this.maxRedactions) throw new RedactionLimitError(`Redaction limit exceeded (${this.maxRedactions})`);
    const hex = __moxiaSha256Hex(raw + this.salt);
    const token = TOKEN_PREFIX + hex + TOKEN_SUFFIX;
    const collision = this.tokenToRaw.get(token);
    if (collision !== undefined && collision !== raw) throw new Error("SHA-256 redaction token collision");
    this.rawToToken.set(raw, token); this.tokenToRaw.set(token, raw);
    this.tokenDetector.set(token, DETECTOR_LETTERS[type]);
    return token;
  }
  redactText(text, flags) {
    const spans = findSensitiveSpans(text, flags, this.manualWords, this.customRules);
    if (!spans.length) return text;
    let out = "", at = 0;
    for (const s of spans) {
      out += text.slice(at, s.start);
      out += this.tokenFor(text.slice(s.start, s.end), s.type);
      at = s.end;
    }
    return out + text.slice(at);
  }
  // Share the mapping but stage telemetry per client body/event until it is emitted.
  forReply() {
    const reply = Object.create(this);
    reply.replacements = new Set();
    return reply;
  }
  restoreToken(token) {
    const raw = this.tokenToRaw.get(token);
    if (raw !== undefined) this.replacements?.add(token);
    return raw;
  }
  restoreText(text) {
    return text.replace(TOKEN_RE, (token) => this.restoreToken(token) ?? token);
  }
}

// configureCustomRules(ctx, manualWords, regexRules) -- oct-only (extractor transform 13).
// Installs the admin manual words and admin regex rules on one session's RedactionContext and
// returns the number of compiled rules. This replaces the REDACT_MANUAL_WORDS env parsing of
// the removed HTTP shell: Go reads the setting, validates it, JSON-parses both arrays inside
// the VM and calls this once per session, before any Redact* call. Both lists are consumed
// only when the M flag is set (findSensitiveSpans). Fail-closed: a non-array, an empty word,
// a missing id/pattern throws TypeError, and a bad pattern lets the RegExp SyntaxError
// propagate rather than starting a session with a silently dropped rule.
const CUSTOM_RULE_CACHE_MAX = 256;
const customRulePatternCache = new Map();
function compileCustomRule(pattern) {
  let re = customRulePatternCache.get(pattern);
  if (re === undefined) {
    re = new RegExp(pattern, "g");
    if (customRulePatternCache.size >= CUSTOM_RULE_CACHE_MAX) customRulePatternCache.clear();
    customRulePatternCache.set(pattern, re);
  }
  return re;
}
function configureCustomRules(ctx, manualWords, regexRules) {
  if (!ctx || typeof ctx !== "object") throw new TypeError("configureCustomRules: ctx is required");
  if (!Array.isArray(manualWords)) throw new TypeError("configureCustomRules: manualWords must be an array of non-empty strings");
  const words = [];
  for (const word of manualWords) {
    if (typeof word !== "string" || !word.length) throw new TypeError("configureCustomRules: manualWords must be an array of non-empty strings");
    words.push(word);
  }
  if (!Array.isArray(regexRules)) throw new TypeError("configureCustomRules: regexRules must be an array of {id, pattern}");
  const rules = [];
  for (const rule of regexRules) {
    if (!rule || typeof rule !== "object") throw new TypeError("configureCustomRules: regexRules must be an array of {id, pattern}");
    const id = rule.id, pattern = rule.pattern;
    if (typeof id !== "string" || !id.length || typeof pattern !== "string" || !pattern.length)
      throw new TypeError("configureCustomRules: regexRules must be an array of {id, pattern}");
    rules.push({ id, re: compileCustomRule(pattern) });
  }
  ctx.manualWords = [...new Set(words)];
  ctx.customRules = rules;
  return rules.length;
}

// Structural keys: protocol metadata that is never user/model payload -- like ENVELOPE_KEYS
// they are structural only outside a business payload (see isBusinessPayload), so a
// business value under one of these key names is still scanned.
// Envelope keys: structural only outside a business payload (see isBusinessPayload).
const STRUCTURAL_KEYS = new Set(["model","role","type","object","status","call_id","tool_call_id","tool_use_id","finish_reason","stop_reason","media_type","mime_type","encoding","format"]);
const ENVELOPE_KEYS = new Set(["name","id","url"]);
// Top-level protocol envelopes (identity / cursor / cache / tool declarations / schema output
// text). Returned verbatim: they are routing and client-identity metadata, not content.
// "generic" gets the shared subset only (tools/tool_choice).
const TOP_LEVEL_SKIP_KEYS = {
  generic: new Set(["tools","tool_choice"]),
  openai_chat: new Set(["tools","tool_choice","functions","prompt_cache_key","prompt_cache_retention","safety_identifier","user"]),
  openai_responses: new Set(["tools","tool_choice","previous_response_id","prompt_cache_key","prompt_cache_retention","safety_identifier","user","client_metadata","text"]),
  anthropic_messages: new Set(["tools","tool_choice","metadata"]),
};
// Business payload = user/tool-supplied content rather than a protocol envelope:
//   (a) anywhere under a JSON-encoded tool-argument string (path contains "<nested-json>");
//   (b) under an anthropic tool_use block's input object (root back-lookup, mirrors isRequestModelState).
function isBusinessPayload(protocol, root, path) {
  if (path.indexOf("<nested-json>") >= 0) return true;
  if (protocol === "anthropic_messages" &&
      path.length >= 5 && path[0] === "messages" && path[2] === "content" && path[4] === "input" &&
      /^\d+$/.test(path[1]) && /^\d+$/.test(path[3])) {
    const block = root?.messages?.[Number(path[1])]?.content?.[Number(path[3])];
    return block?.type === "tool_use";
  }
  return false;
}
function shouldSkipString(path, businessPayload) {
  const key = path[path.length - 1] || "";
  if (STRUCTURAL_KEYS.has(key)) return !businessPayload;
  const p = path.join(".").toLowerCase();
  // Media paths are structural only outside a business payload (same rule as STRUCTURAL_KEYS):
  // a tool argument whose key is literally named image_url/input_audio/... is business
  // content and must still be scanned.
  if (/(?:image_url|input_image|input_audio|audio|file_data|b64_json|source\.data|image\.data)/.test(p)) return !businessPayload;
  if (key === "image_url") return !businessPayload;
  if (ENVELOPE_KEYS.has(key)) return !businessPayload;
  return false;
}

const CHAT_REASONING_KEYS = new Set(["reasoning_content", "reasoning", "reasoning_details"]);
// Signed reasoning markers (extractor transform 15). A chat assistant message is SIGNED when
// it carries one of these keys with a non-empty value, or when the value of one of its
// reasoning keys holds such a marker / an encrypted-or-redacted `type`. Signed reasoning is
// upstream model state and stays verbatim; unsigned reasoning is ordinary content and is
// scanned. Field names alone never bypass redaction: the marker must be present and non-empty.
const SIGNED_REASONING_KEY_RE = /signature|encrypted|redacted_(?:thinking|reasoning)/i;
const SIGNED_REASONING_INNER_KEYS = new Set(["signature", "encrypted_content", "data"]);
const SIGNED_REASONING_TYPE_RE = /encrypted|redacted/i;
const SIGNED_REASONING_MAX_DEPTH = 4;

function hasSignedValue(value) {
  if (value === null || value === undefined) return false;
  if (typeof value === "string") return value.length > 0;
  if (Array.isArray(value)) return value.length > 0;
  if (typeof value === "object") return Object.keys(value).length > 0;
  return true;
}
function signedReasoningValue(value, depth) {
  if (!value || typeof value !== "object" || depth > SIGNED_REASONING_MAX_DEPTH) return false;
  if (Array.isArray(value)) return value.some((item) => signedReasoningValue(item, depth + 1));
  for (const key of Object.keys(value)) {
    const child = value[key];
    if (key === "type" && typeof child === "string" && SIGNED_REASONING_TYPE_RE.test(child)) return true;
    if (SIGNED_REASONING_INNER_KEYS.has(key) && hasSignedValue(child)) return true;
    if (child && typeof child === "object" && signedReasoningValue(child, depth + 1)) return true;
  }
  return false;
}
function isSignedReasoningMessage(message) {
  if (!message || typeof message !== "object") return false;
  for (const key of Object.keys(message)) {
    if (SIGNED_REASONING_KEY_RE.test(key) && hasSignedValue(message[key])) return true;
  }
  for (const key of CHAT_REASONING_KEYS) {
    if (message[key] !== undefined && signedReasoningValue(message[key], 0)) return true;
  }
  return false;
}

function isRequestModelState(protocol, root, path, value) {
  // Historical assistant reasoning/thinking is upstream-generated model state.
  // Recognition is protocol-, path-, and role-aware; field names alone never bypass redaction.
  if (protocol === "openai_responses") {
    return path.length === 2 && path[0] === "input" && /^\d+$/.test(path[1]) &&
      value && typeof value === "object" && !Array.isArray(value) &&
      (value.type === "reasoning" || value.type === "compaction");
  }
  if (protocol === "anthropic_messages") {
    if (path.length !== 4 || path[0] !== "messages" || path[2] !== "content" ||
        !/^\d+$/.test(path[1]) || !/^\d+$/.test(path[3])) return false;
    const message = root?.messages?.[Number(path[1])];
    return message?.role === "assistant" && value && typeof value === "object" && !Array.isArray(value) &&
      (value.type === "thinking" || value.type === "redacted_thinking");
  }
  if (protocol === "openai_chat") {
    if (path.length !== 3 || path[0] !== "messages" || !/^\d+$/.test(path[1]) ||
        !CHAT_REASONING_KEYS.has(path[2])) return false;
    const message = root?.messages?.[Number(path[1])];
    return message?.role === "assistant" && isSignedReasoningMessage(message);
  }
  return false;
}

// Byte-preserving nested-JSON redaction (oct-only, not upstream; extractor transform
// 10). Lexical, no parse+stringify: decode each JSON string VALUE, run the SAME
// detector on the decoded text, and map each hit back to the original byte offsets so
// only the matched spans change. Numbers, keys, duplicate keys, whitespace and
// untouched escapes keep their original bytes; a value that cannot be lexed/mapped
// throws (fail-closed) instead of re-serializing the whole value.
//
// decodeJsonStringContent(content): decode the bytes between a JSON string's quotes
// -> {value, map}, where map[k] is the raw offset (within `content`) of the
// escape/literal that produced decoded UTF-16 code unit k, and
// map[value.length] === content.length. Every JSON escape yields exactly one code
// unit (\uXXXX incl. surrogate halves, \n \\ \" \/ ...), so a hit boundary can never
// land inside an escape.
function decodeJsonStringContent(content) {
  let value = "";
  const map = [];
  let i = 0;
  while (i < content.length) {
    map.push(i);
    if (content[i] === "\\") {
      const e = content[i + 1];
      if (e === "u") { value += String.fromCharCode(parseInt(content.slice(i + 2, i + 6), 16)); i += 6; }
      else if (e === "b") { value += "\b"; i += 2; }
      else if (e === "f") { value += "\f"; i += 2; }
      else if (e === "n") { value += "\n"; i += 2; }
      else if (e === "r") { value += "\r"; i += 2; }
      else if (e === "t") { value += "\t"; i += 2; }
      else { value += e; i += 2; } // \" \\ \/ (JSON.parse rejects any other escape)
    } else {
      value += content[i];
      i += 1;
    }
  }
  map.push(content.length);
  return { value: value, map: map };
}
// jsonStringTokens(text, basePath): lexical scan of a JSON container -> every string
// VALUE as {path,start,end} (byte offsets of the content between the quotes). Object
// keys advance the path but are never emitted (keys are never redacted); array
// elements use their index. Returns null when `text` is not a well-formed JSON
// container -- the caller then falls back to the plain-text path, exactly as a failed
// JSON.parse did. Numbers are consumed but never tokenized.
function jsonStringTokens(text, basePath, extras) {
  let i = 0;
  const out = [];
  function skipWs() {
    while (i < text.length) {
      const d = text.charCodeAt(i);
      if (d === 0x20 || d === 0x09 || d === 0x0a || d === 0x0d) i++; else break;
    }
  }
  function readString() {
    i++; // opening quote
    const start = i;
    while (i < text.length) {
      const c = text[i];
      if (c === "\\") { i += 2; continue; }
      if (c === '"') break;
      i++;
    }
    if (i >= text.length) return null;
    const end = i; i++; // closing quote
    return { start: start, end: end };
  }
  function readNumber() {
    const start = i;
    while (i < text.length) {
      const c = text[i];
      if ((c >= "0" && c <= "9") || c === "-" || c === "+" || c === "." || c === "e" || c === "E") i++; else break;
    }
    return i > start;
  }
  function readLiteral() {
    if (text.startsWith("true", i)) { i += 4; return true; }
    if (text.startsWith("false", i)) { i += 5; return true; }
    if (text.startsWith("null", i)) { i += 4; return true; }
    return false;
  }
  function parseObject(path) {
    i++;
    skipWs();
    if (text[i] === "}") { i++; return true; }
    while (true) {
      skipWs();
      if (text[i] !== '"') return false;
      const keyTok = readString();
      if (!keyTok) return false;
      const key = decodeJsonStringContent(text.slice(keyTok.start, keyTok.end)).value;
      skipWs();
      if (text[i] !== ":") return false;
      i++;
      if (!parseValue(path.concat(key))) return false;
      skipWs();
      if (text[i] === ",") { i++; continue; }
      if (text[i] === "}") { i++; return true; }
      return false;
    }
  }
  function parseArray(path) {
    const open = i;
    i++;
    if (extras && extras.arrays) extras.arrays.push({ path: path, open: open });
    skipWs();
    if (text[i] === "]") { i++; return true; }
    let idx = 0;
    while (true) {
      if (!parseValue(path.concat(String(idx)))) return false;
      idx++;
      skipWs();
      if (text[i] === ",") { i++; continue; }
      if (text[i] === "]") { i++; return true; }
      return false;
    }
  }
  function parseValue(path) {
    skipWs();
    const c = text[i];
    if (c === "{") return parseObject(path);
    if (c === "[") return parseArray(path);
    if (c === '"') {
      const t = readString();
      if (!t) return false;
      out.push({ path: path, start: t.start, end: t.end });
      return true;
    }
    if (readLiteral()) return true;
    if (readNumber()) return true;
    return false;
  }
  skipWs();
  if (!parseValue(basePath)) return null;
  skipWs();
  if (i !== text.length) return null;
  return out;
}
// stringValueEdits(value, ...): the decoded string's replacement edits in its own
// coordinates. A JSON-container value is lexed and recursed (a "<nested-json>" path
// segment keeps it business payload, mirroring the old JSON.parse recursion); every
// other string is scanned by the SAME findSensitiveSpans detector. tokenFor stays
// idempotent, so a secret already minted earlier still yields an edit.
function stringValueEdits(value, ctx, flags, protocol, path, root) {
  if (ctx.parseNestedJson && /^[\s]*[\[{]/.test(value)) {
    let parsed;
    try { parsed = JSON.parse(value); } catch (e) { parsed = undefined; }
    if (parsed && typeof parsed === "object") {
      const toks = jsonStringTokens(value, path.concat("<nested-json>"));
      if (!toks) throw new Error("redact: nested JSON lexical scan failed");
      const edits = [];
      for (const tok of toks) {
        const bp = isBusinessPayload(protocol, root, tok.path);
        if (shouldSkipString(tok.path, bp)) continue;
        const dec = decodeJsonStringContent(value.slice(tok.start, tok.end));
        const sub = stringValueEdits(dec.value, ctx, flags, protocol, tok.path, root);
        for (const e of sub) edits.push({ start: tok.start + dec.map[e.start], end: tok.start + dec.map[e.end], repl: e.repl });
      }
      return edits;
    }
  }
  const edits = [];
  const spans = findSensitiveSpans(value, flags, ctx.manualWords, ctx.customRules);
  for (const s of spans) edits.push({ start: s.start, end: s.end, repl: ctx.tokenFor(value.slice(s.start, s.end), s.type) });
  return edits;
}
// redactJsonStringValue(value, ...): apply the edits to the ORIGINAL bytes. Zero hit
// -> the input verbatim (no reflow); a hit -> only the matched raw spans are swapped
// for their placeholder. The placeholder is {{Redact:<hex>}} -- '{', '}', ':' and hex
// only, so it is inserted unescaped and the value stays valid JSON.
function redactJsonStringValue(value, ctx, flags, protocol, path, root) {
  const edits = stringValueEdits(value, ctx, flags, protocol, path, root);
  if (!edits.length) return value;
  edits.sort((a, b) => a.start - b.start);
  let out = "", at = 0;
  for (const e of edits) { out += value.slice(at, e.start) + e.repl; at = e.end; }
  return out + value.slice(at);
}
function redactJson(value, ctx, flags, protocol = "generic", path = [], root = value) {
  if (isRequestModelState(protocol, root, path, value)) return value;
  if (typeof value === "string") {
    const businessPayload = isBusinessPayload(protocol, root, path);
    if (!shouldSkipString(path, businessPayload) && ctx.parseNestedJson && /^[\s]*[\[{]/.test(value)) {
      // Lexical, byte-preserving nested-JSON redaction (extractor transform 10). The
      // value is never re-serialized: numbers, keys, duplicate keys, whitespace and
      // untouched escapes keep their original bytes. A genuine scan failure throws and
      // is NOT swallowed as ordinary text (fail-closed), so a value that cannot be
      // mapped safely is never sent raw or corrupted.
      return redactJsonStringValue(value, ctx, flags, protocol, path, root);
    }
    return shouldSkipString(path, businessPayload) ? value : ctx.redactText(value, flags);
  }
  if (Array.isArray(value)) {
    const out = [];
    for (let i=0;i<value.length;i++) out.push(redactJson(value[i], ctx, flags, protocol, path.concat(String(i)), root));
    return out;
  }
  if (value && typeof value === "object") {
    const topSkip = path.length === 0 ? TOP_LEVEL_SKIP_KEYS[protocol] : null;
    const out = {};
    for (const [k,v] of Object.entries(value)) {
      if (topSkip && topSkip.has(k)) { out[k] = v; continue; }
      out[k] = redactJson(v, ctx, flags, protocol, path.concat(k), root);
    }
    return out;
  }
  return value;
}
// Whole-body lexical redaction: keep the original JSON bytes, replacing only string
// VALUES whose detector produced edits. Numbers, keys, duplicate keys, whitespace,
// skipped envelopes and request-model-state subtrees stay verbatim. A body that
// cannot be lexed throws (fail-closed) instead of JSON.stringify.
function redactJsonText(text, ctx, flags, protocol = "generic", root = null) {
  const toks = jsonStringTokens(text, []);
  if (!toks) throw new Error("redact: JSON lexical scan failed");
  let parsedRoot = root;
  if (parsedRoot == null) {
    try { parsedRoot = JSON.parse(text); } catch (e) { throw new Error("redact: JSON parse failed"); }
  }
  const topSkip = TOP_LEVEL_SKIP_KEYS[protocol];
  const edits = [];
  for (const tok of toks) {
    if (topSkip && tok.path.length >= 1 && topSkip.has(tok.path[0])) continue;
    let skipPrefix = false, walk = parsedRoot;
    for (let i = 0; i < tok.path.length; i++) {
      const prefix = tok.path.slice(0, i + 1);
      walk = walk?.[tok.path[i]];
      if (isRequestModelState(protocol, parsedRoot, prefix, walk)) { skipPrefix = true; break; }
    }
    if (skipPrefix) continue;
    const bp = isBusinessPayload(protocol, parsedRoot, tok.path);
    if (shouldSkipString(tok.path, bp)) continue;
    const dec = decodeJsonStringContent(text.slice(tok.start, tok.end));
    const sub = stringValueEdits(dec.value, ctx, flags, protocol, tok.path, parsedRoot);
    for (const e of sub) edits.push({ start: tok.start + dec.map[e.start], end: tok.start + dec.map[e.end], repl: e.repl });
  }
  if (!edits.length) return text;
  edits.sort((a, b) => a.start - b.start);
  let out = "", at = 0;
  for (const e of edits) { out += text.slice(at, e.start) + e.repl; at = e.end; }
  return out + text.slice(at);
}

// Tool-argument slots are JSON strings nested inside JSON: restoring a raw value
// that contains newlines/quotes/backslashes back into such a slot unescaped breaks
// the inner JSON the client parses. jsonStringEscape escapes only the inserted
// fragment (the restored raw value); every other byte of the slot is untouched —
// no re-serialization, so numbers, key order, duplicate keys and pre-existing
// escapes are preserved exactly.
function jsonStringEscape(s) {
  let o = "";
  for (const ch of s) {
    const c = ch.codePointAt(0);
    if (ch === "\"") o += "\\\"";
    else if (ch === "\\") o += "\\\\";
    else if (ch === "\n") o += "\\n";
    else if (ch === "\r") o += "\\r";
    else if (ch === "\t") o += "\\t";
    else if (ch === "\b") o += "\\b";
    else if (ch === "\f") o += "\\f";
    else if (c < 0x20) o += "\\u" + c.toString(16).padStart(4, "0");
    else o += ch;
  }
  return o;
}

// Multi-level restore (extractor transform 11). Mirror of the redaction lexer:
// restoreValueEdits(value, ctx) returns edits (in value's own coordinates) that
// replace registered tokens with their raw value, descending into JSON-container
// strings so the raw value is JSON-string-escaped exactly ONCE per enclosing JSON
// string level. The escaping depth therefore matches the nesting (1 level -> 1
// escape, N levels -> N escapes), which the old single-escape slot restore could not
// do for >=2 levels. Unmatched bytes are never touched; every non-container string
// keeps plain ctx.restoreText semantics (custom freeform input stays unescaped).
function restoreValueEdits(value, ctx) {
  if (/^[\s]*[\[{]/.test(value)) {
    let parsed;
    try { parsed = JSON.parse(value); } catch (e) { parsed = undefined; }
    if (parsed && typeof parsed === "object") {
      const toks = jsonStringTokens(value, []);
      if (toks) {
        const edits = [];
        for (const tok of toks) {
          const dec = decodeJsonStringContent(value.slice(tok.start, tok.end));
          const sub = restoreValueEdits(dec.value, ctx);
          for (const e of sub) edits.push({ start: tok.start + dec.map[e.start], end: tok.start + dec.map[e.end], repl: jsonStringEscape(e.repl) });
        }
        return edits;
      }
    }
  }
  const edits = [];
  TOKEN_RE.lastIndex = 0;
  let m;
  while ((m = TOKEN_RE.exec(value))) {
    const raw = ctx.restoreToken(m[0]);
    if (raw !== undefined) edits.push({ start: m.index, end: m.index + m[0].length, repl: raw });
  }
  return edits;
}
// Complete-slot restore with a parse guard mirroring the redaction side's nested-JSON
// recursion (parseNestedJson + leading '{'/'[' + JSON.parse object): JSON-container
// strings are restored by the same lexical recursion as redaction (so any nesting
// depth is escaped correctly); every other string falls back to plain restoreText,
// byte-for-byte unchanged. Shared by the complete done/final slot walks too.
function restoreSlotText(text, ctx) {
  if (text.indexOf(TOKEN_PREFIX) < 0) return ctx.restoreText(text);
  const t = text.replace(/^\s+/, "");
  if (t[0] !== "{" && t[0] !== "[") return ctx.restoreText(text);
  let parsed;
  try { parsed = JSON.parse(text); } catch { return ctx.restoreText(text); }
  if (!parsed || typeof parsed !== "object") return ctx.restoreText(text);
  const edits = restoreValueEdits(text, ctx);
  if (!edits.length) return text;
  edits.sort((a, b) => a.start - b.start);
  let out = "", at = 0;
  for (const e of edits) { out += text.slice(at, e.start) + e.repl; at = e.end; }
  return out + text.slice(at);
}
// A custom (freeform-grammar) tool call carries its payload as raw text in `input`:
// streamed deltas restore it as plain text, so the done/output_item/final-object
// paths must match — a JSON-shaped freeform payload must NOT get fragment-escaped
// restoration (that would double-escape what the client concatenates as raw text).
function isCustomToolInputSlot(parent, key) {
  if (key !== "input") return false;
  const t = parent && typeof parent === "object" ? parent.type : null;
  return t === "custom_tool_call" || (typeof t === "string" && t.indexOf("custom_tool_call_input") >= 0);
}
function restoreJson(value, ctx) {
  if (typeof value === "string") return restoreSlotText(value, ctx);
  if (Array.isArray(value)) return value.map((v) => restoreJson(v, ctx));
  if (value && typeof value === "object") { for (const k of Object.keys(value)) value[k] = (typeof value[k] === "string" && isCustomToolInputSlot(value, k)) ? ctx.restoreText(value[k]) : restoreJson(value[k], ctx); }
  return value;
}
// Match response envelopes only. A tool's own input.signature or input.content
// is business data, never an instruction to skip restoration.
function isReplyModelState(root, path) {
  const [top, index, slot, key] = path;
  if (top === "choices" && (slot === "message" || slot === "delta") && key) {
    return (CHAT_REASONING_KEYS.has(key) || SIGNED_REASONING_KEY_RE.test(key)) &&
      isSignedReasoningMessage(root.choices[index]?.[slot]);
  }
  if (top === "delta") return root.delta?.type === "thinking_delta" || root.delta?.type === "signature_delta";
  const block = top === "content" ? root.content?.[index] :
    top === "message" && index === "content" ? root.message?.content?.[slot] :
    top === "content_block" ? root.content_block : null;
  if (block?.type === "thinking" || block?.type === "redacted_thinking") return true;
  const item = top === "output" ? root.output?.[index] :
    top === "response" && index === "output" ? root.response?.output?.[slot] :
    top === "item" ? root.item : null;
  return item?.type === "reasoning" || item?.type === "compaction";
}

// Whole-body lexical restore: keep the original JSON bytes, replacing only string
// VALUES whose restored text differs. Custom freeform input stays unescaped (same
// rule as restoreJson); JSON-container slots use restoreSlotText. A body that
// cannot be lexed throws (fail-closed) instead of JSON.stringify.
function restoreJsonText(text, ctx, root) {
  const toks = jsonStringTokens(text, []);
  if (!toks) throw new Error("redact: JSON lexical scan failed");
  if (root === undefined) root = JSON.parse(text);
  ctx = ctx.forReply();
  const edits = [];
  for (const tok of toks) {
    if (isReplyModelState(root, tok.path)) continue;
    const parent = getAt(root, tok.path);
    const key = tok.path[tok.path.length - 1];
    const orig = decodeJsonStringContent(text.slice(tok.start, tok.end)).value;
    const next = (parent && typeof parent === "object" && isCustomToolInputSlot(parent, key))
      ? ctx.restoreText(orig)
      : restoreSlotText(orig, ctx);
    if (next === orig) continue;
    edits.push({ start: tok.start, end: tok.end, repl: jsonStringEscape(next) });
  }
  if (!edits.length) return text;
  edits.sort((a, b) => a.start - b.start);
  let out = "", at = 0;
  for (const e of edits) { out += text.slice(at, e.start) + e.repl; at = e.end; }
  ctx.replacements.forEach(token => ctx.restoredTokens.add(token));
  return out + text.slice(at);
}

function detectProtocol(body, upstream, headers) {
  const p = upstream.pathname.toLowerCase();
  if (/\/chat\/completions\/?$/.test(p)) return "openai_chat";
  if (/\/responses\/?$/.test(p)) return "openai_responses";
  if (/\/messages\/?$/.test(p)) return "anthropic_messages";
  if (body && Array.isArray(body.messages)) return headers?.get?.("anthropic-version") ? "anthropic_messages" : "openai_chat";
  if (body && (typeof body.input === "string" || Array.isArray(body.input))) return "openai_responses";
  return "generic";
}

function prependToContent(message, protocol) {
  const prefix = REDACT_NOTICE + "\n\n";
  if (typeof message.content === "string") { message.content = prefix + message.content; return true; }
  if (Array.isArray(message.content)) {
    for (const block of message.content) {
      if (block && typeof block === "object" && typeof block.text === "string" && (block.type === "text" || block.type === "input_text" || !block.type)) { block.text = prefix + block.text; return true; }
    }
    message.content.unshift({ type: protocol === "openai_responses" ? "input_text" : "text", text: REDACT_NOTICE });
    return true;
  }
  message.content = prefix;
  return true;
}

function injectRedactNotice(body, protocol, options = {}) {
  if (options.enabled === false) return false;
  const position = options.position || "first_user";
  if (position !== "first_user" && position !== "last_user") throw new Error("REDACT_NOTICE_POSITION must be 'first_user' or 'last_user'");
  if (!body || typeof body !== "object") return false;
  if (protocol === "openai_responses") {
    if (typeof body.input === "string") { body.input = REDACT_NOTICE + "\n\n" + body.input; return true; }
    if (Array.isArray(body.input)) {
      const start = position === "first_user" ? 0 : body.input.length - 1;
      const end = position === "first_user" ? body.input.length : -1;
      const step = position === "first_user" ? 1 : -1;
      for (let i = start; i !== end; i += step) {
        const item = body.input[i];
        if (item && item.role === "user") return prependToContent(item, protocol);
      }
      return false;
    }
  }
  if (Array.isArray(body.messages)) {
    const start = position === "first_user" ? 0 : body.messages.length - 1;
    const end = position === "first_user" ? body.messages.length : -1;
    const step = position === "first_user" ? 1 : -1;
    for (let i = start; i !== end; i += step) {
      const m = body.messages[i];
      if (m && m.role === "user") return prependToContent(m, protocol);
    }
  }
  return false;
}
// Lexical notice inject: prepend the notice into an existing string slot and keep
// every other byte. When the first user has no string slot (image-only content),
// splice a text part into the content array instead of JSON.stringify.
function findUserIndex(arr, position) {
  if (!Array.isArray(arr)) return -1;
  if (position === "first_user") {
    for (let i = 0; i < arr.length; i++) if (arr[i] && arr[i].role === "user") return i;
  } else {
    for (let i = arr.length - 1; i >= 0; i--) if (arr[i] && arr[i].role === "user") return i;
  }
  return -1;
}
function contentStringPath(message, base) {
  if (!message || typeof message !== "object") return null;
  if (typeof message.content === "string") return base.concat("content");
  if (Array.isArray(message.content)) {
    for (let j = 0; j < message.content.length; j++) {
      const block = message.content[j];
      if (block && typeof block === "object" && typeof block.text === "string" && (block.type === "text" || block.type === "input_text" || !block.type))
        return base.concat("content", String(j), "text");
    }
  }
  return null;
}
function noticeInjectArrayPath(body, protocol, position) {
  if (!body || typeof body !== "object") return null;
  if (protocol === "openai_responses" && Array.isArray(body.input)) {
    const idx = findUserIndex(body.input, position);
    if (idx < 0) return null;
    const item = body.input[idx];
    if (item && Array.isArray(item.content)) return ["input", String(idx), "content"];
    return null;
  }
  if (Array.isArray(body.messages)) {
    const idx = findUserIndex(body.messages, position);
    if (idx < 0) return null;
    const m = body.messages[idx];
    if (m && Array.isArray(m.content)) return ["messages", String(idx), "content"];
  }
  return null;
}
function sameJsonPath(a, b) {
  if (!a || !b || a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) if (String(a[i]) !== String(b[i])) return false;
  return true;
}
function noticeInjectStringPath(body, protocol, position) {
  if (!body || typeof body !== "object") return null;
  if (protocol === "openai_responses") {
    if (typeof body.input === "string") return ["input"];
    if (Array.isArray(body.input)) {
      const idx = findUserIndex(body.input, position);
      if (idx < 0) return null;
      return contentStringPath(body.input[idx], ["input", String(idx)]);
    }
    return null;
  }
  if (Array.isArray(body.messages)) {
    const idx = findUserIndex(body.messages, position);
    if (idx < 0) return null;
    return contentStringPath(body.messages[idx], ["messages", String(idx)]);
  }
  return null;
}
function injectRedactNoticeText(text, protocol, options = {}) {
  if (options.enabled === false) return text;
  const position = options.position || "first_user";
  if (position !== "first_user" && position !== "last_user") throw new Error("REDACT_NOTICE_POSITION must be 'first_user' or 'last_user'");
  const extras = { arrays: [] };
  const toks = jsonStringTokens(text, [], extras);
  if (!toks) throw new Error("redact: JSON lexical scan failed");
  let root;
  try { root = JSON.parse(text); } catch (e) { throw new Error("redact: JSON parse failed"); }
  const path = noticeInjectStringPath(root, protocol, position);
  let hit = null;
  if (path) {
    for (const tok of toks) {
      if (tok.path.length !== path.length) continue;
      let same = true;
      for (let i = 0; i < path.length; i++) if (tok.path[i] !== path[i]) { same = false; break; }
      if (same) hit = tok;
    }
  }
  if (hit) return text.slice(0, hit.start) + jsonStringEscape(REDACT_NOTICE + "\n\n") + text.slice(hit.start);
  // No string slot (image-only content): splice a text part into the content
  // array. JSON.stringify would round >2^53 integers and fold duplicate keys.
  const arrPath = noticeInjectArrayPath(root, protocol, position);
  if (!arrPath) return null;
  const arr = extras.arrays.find((a) => sameJsonPath(a.path, arrPath));
  if (!arr) return null;
  const insertAt = arr.open + 1;
  let j = insertAt;
  while (j < text.length) {
    const d = text.charCodeAt(j);
    if (d === 0x20 || d === 0x09 || d === 0x0a || d === 0x0d) j++; else break;
  }
  const type = protocol === "openai_responses" ? "input_text" : "text";
  const part = `{"type":"${type}","text":"${jsonStringEscape(REDACT_NOTICE)}"}`;
  const ins = text[j] === "]" ? part : part + ",";
  return text.slice(0, insertAt) + ins + text.slice(insertAt);
}
function isJsonContentType(ct) { return /(^|[+\/])json(?:$|[; ])/i.test(ct || "") || /application\/.*\+json/i.test(ct || ""); }
function isTextualContentType(ct) { return isJsonContentType(ct) || /^text\//i.test(ct || "") || /javascript|xml/i.test(ct || ""); }

function possibleTokenSuffixLength(s) {
  const last = s.lastIndexOf(TOKEN_PREFIX);
  if (last >= 0) {
    const tail = s.slice(last);
    if (tail.length < TOKEN_LENGTH) {
      const rest = tail.slice(TOKEN_PREFIX.length);
      if (tail.length <= TOKEN_PREFIX.length || /^[a-f0-9]{0,64}}?$/.test(rest)) return s.length - last;
    }
  }
  const max = Math.min(TOKEN_PREFIX.length - 1, s.length);
  for (let k=max;k>0;k--) if (s.endsWith(TOKEN_PREFIX.slice(0,k))) return k;
  return 0;
}

function parseSseEvent(raw) {
  const lines = raw.split("\n");
  const data = [], nonData = [];
  let insertAt = -1, eventName = "";
  for (const line of lines) {
    if (line.startsWith("data:")) { if (insertAt < 0) insertAt = nonData.length; data.push(line.slice(5).replace(/^ /,"")); }
    else { if (line.startsWith("event:")) eventName = line.slice(6).trim(); nonData.push(line); }
  }
  return { raw, lines, dataText:data.join("\n"), nonData, insertAt, eventName };
}

function serializeSseEvent(parsed, dataText) {
  if (parsed.insertAt < 0) return parsed.raw + "\n\n";
  const lines = parsed.nonData.slice();
  lines.splice(parsed.insertAt, 0, "data: " + dataText);
  return lines.join("\n") + "\n\n";
}

function getAt(obj, path) { let x=obj; for (let i=0;i<path.length-1;i++) x=x?.[path[i]]; return x; }
function collectStringLeaves(value, basePath, channelPrefix, fields, local = [], channelLocal = null) {
  if (channelLocal === null) channelLocal = local;
  if (!value || typeof value !== "object") return;
  for (const [key, child] of Object.entries(value)) {
    const next = local.concat(key);
    // Stream chunks usually carry a single tool_call element whose array position
    // (the key) is always 0; the element's own numeric `index` field is the protocol
    // identity that keeps two interleaved tools on separate restore channels. The
    // write-back path keeps the real array position (next), only the channel key
    // is remapped.
    const channelKey = (Array.isArray(value) && child && typeof child === "object" && !Array.isArray(child) && typeof child.index === "number") ? String(child.index) : key;
    const channelNext = channelLocal.concat(channelKey);
    if (typeof child === "string") {
      // Metadata fields are not streamed user/model text and must not be coalesced.
      if (["role","type","id","object","status","finish_reason","stop_reason"].includes(key)) continue;
      fields.push({ path:basePath.concat(next), channel:`${channelPrefix}:${channelNext.join(".")}` });
    } else if (child && typeof child === "object") {
      collectStringLeaves(child, basePath, channelPrefix, fields, next, channelNext);
    }
  }
}

function streamFields(data, eventName="") {
  const fields=[];
  if (Array.isArray(data?.choices)) {
    data.choices.forEach((choice, ci) => {
      if (choice?.delta && typeof choice.delta === "object") {
        collectStringLeaves(choice.delta,["choices",ci,"delta"],`chat:${choice.index ?? ci}:delta`,fields);
      }
      // Some compatible providers use a legacy text delta.
      if (typeof choice?.text === "string") fields.push({ path:["choices",ci,"text"], channel:`chat:${choice.index ?? ci}:text` });
    });
  }
  const typ = data?.type || eventName || "event";
  if (typeof data?.delta === "string" && /delta/i.test(typ)) {
    fields.push({ path:["delta"], channel:`responses:${typ}:${data.output_index ?? ""}:${data.content_index ?? ""}:${data.item_id ?? ""}` });
  } else if (data?.delta && typeof data.delta === "object") {
    collectStringLeaves(data.delta,["delta"],`delta:${typ}:${data.index ?? ""}`,fields);
  }
  return fields.filter(f => !isReplyModelState(data, f.path));
}

function restoreCompleteStrings(value, ctx, excluded = new Set(), path = [], root = value) {
  if (isReplyModelState(root, path)) return value;
  if (typeof value === "string") return excluded.has(path.join(".")) ? value : restoreSlotText(value, ctx);
  if (value && typeof value === "object") {
    for (const k of Object.keys(value)) {
      value[k] = typeof value[k] === "string" && isCustomToolInputSlot(value, k)
        ? ctx.restoreText(value[k])
        : restoreCompleteStrings(value[k], ctx, excluded, path.concat(k), root);
    }
  }
  return value;
}

// isJsonArgsChannel reports whether a stream channel carries a protocol-defined JSON
// tool-argument slot: chat function.arguments (incl. legacy function_call.arguments),
// responses function_call_arguments.delta, anthropic partial_json. Custom tool input
// is free text and must stay byte-identical.
function isJsonArgsChannel(channel) {
  if (channel.indexOf("custom_tool_call_input") >= 0) return false;
  return channel.endsWith("function.arguments") ||
    channel.endsWith("function_call.arguments") ||
    channel.indexOf("response.function_call_arguments.delta") >= 0 ||
    channel.endsWith("partial_json");
}
// Streaming multi-level restore (extractor transform 12). The streamed arguments
// text is itself JSON nested inside JSON: a placeholder split across SSE deltas must
// be re-escaped once per enclosing JSON string level, and that level is only known
// from the whole prefix seen so far. JsonDepth tracks the structure incrementally (a
// bounded stack of open JSON strings; it NEVER counts backslashes): depth(byte) =
// number of open JSON strings. Per channel only a trailing incomplete placeholder
// prefix is buffered -- the full arguments text is never accumulated.
//
// Memory contract (payload budget, NOT an exact JS-heap cap): every retained payload
// byte -- each queued event's raw text AND each channel's retained out/hold copies --
// is charged to one counter in UTF-8 bytes (jsonUtf8Len; never String.length, which
// is UTF-16). The budget bounds pending bytes (a stream that drains each event never
// accrues), and the JS object graph is additionally bounded by explicit event /
// channel / nesting-depth counts. Limits are explicit and fail closed.
const MAX_SSE_STRING_DEPTH = 32;
const MAX_SSE_HOLD_BYTES = TOKEN_LENGTH;
const MAX_SSE_PENDING_EVENTS = 4096;
// One pending payload budget, reusing the existing body-size ceiling (no arbitrary
// cap that would reject a legitimate large-but-draining stream).
const MAX_SSE_PENDING_BYTES = DEFAULT_MAX_BODY_BYTES;
const MAX_SSE_CHANNELS = DEFAULT_MAX_REDACTIONS;

// UTF-8 byte length of a JS string (String.length counts UTF-16 code units, so it is
// not a byte measure -- astral chars would be under-counted).
function jsonUtf8Len(s) {
  let n = 0;
  for (const ch of s) { const c = ch.codePointAt(0); n += c < 0x80 ? 1 : c < 0x800 ? 2 : c < 0x10000 ? 3 : 4; }
  return n;
}
function JsonDepth() { this.stack = [{ inStr: false, escMode: 0, uHex: "", first: false, child: null }]; }
JsonDepth.prototype.depth = function () { let n = 0; for (const l of this.stack) if (l.inStr) n++; return n; };
JsonDepth.prototype.feed = function (c) { this.step(this.stack[0], c); };
JsonDepth.prototype.step = function (lv, c) {
  if (!lv.inStr) { if (c === '"') { lv.inStr = true; lv.escMode = 0; lv.first = true; lv.child = null; } return; }
  if (lv.escMode === 2) { lv.uHex += c; if (lv.uHex.length === 4) { lv.escMode = 0; this.content(lv, String.fromCharCode(parseInt(lv.uHex, 16))); lv.uHex = ""; } return; }
  if (lv.escMode === 1) { lv.escMode = 0; if (c === "u") { lv.escMode = 2; lv.uHex = ""; return; } this.content(lv, jsonUnescapeChar(c)); return; }
  if (c === "\\") { lv.escMode = 1; return; }
  if (c === '"') { this.closeString(lv); return; }
  this.content(lv, c);
};
JsonDepth.prototype.content = function (lv, ch) {
  if (lv.child) { this.step(lv.child, ch); return; }
  if (!lv.first) return;
  if (ch === " " || ch === "\t" || ch === "\n" || ch === "\r") return;
  lv.first = false;
  if (ch === "{" || ch === "[") {
    lv.child = { inStr: false, escMode: 0, uHex: "", first: false, child: null };
    this.stack.push(lv.child);
    if (this.stack.length > MAX_SSE_STRING_DEPTH) throw new RedactionLimitError(`redact: SSE string nesting depth exceeded (${MAX_SSE_STRING_DEPTH})`);
  }
};
JsonDepth.prototype.closeString = function (lv) {
  lv.inStr = false; lv.child = null; lv.first = false; lv.escMode = 0; lv.uHex = "";
  while (this.stack.length && this.stack[this.stack.length - 1] !== lv) this.stack.pop();
};
function jsonUnescapeChar(c) {
  if (c === "n") return "\n"; if (c === "t") return "\t"; if (c === "r") return "\r";
  if (c === "b") return "\b"; if (c === "f") return "\f";
  return c;
}
function jsonStringEscapeTimes(s, n) { for (let i = 0; i < n; i++) s = jsonStringEscape(s); return s; }
// Indeterminate-tail contract. A held tail that has AT LEAST ONE hex digit after the
// prefix and is a byte prefix of a REGISTERED token is ambiguous: it is either a
// truncated placeholder or a user literal that spells exactly the same bytes. Those
// are byte-identical, so NO threshold can separate them -- finish() therefore FAILS
// CLOSED (explicit indeterminate-restore error) rather than emit the fragment or
// claim zero false-positives. A bare prefix (zero hex) is an ordinary literal and is
// emitted; a tail that is not a prefix of any registered token (unknown) is emitted
// verbatim; a COMPLETE unknown token is likewise emitted verbatim.
function isIndeterminateRegisteredPlaceholder(h, ctx) {
  if (h.length <= TOKEN_PREFIX.length) return false;
  if (!/^\{\{Redact:[a-f0-9]{1,64}\}?\}?$/.test(h)) return false;
  for (const tok of ctx.tokenToRaw.keys()) if (tok.startsWith(h)) return true;
  return false;
}
// Replace complete REGISTERED placeholders in the committed bytes, escaping once per
// enclosing JSON string (JsonDepth). Every other byte is copied verbatim; the token
// bytes are not fed to the depth tracker (they are string content, not structure).
function sseRestoreJsonChunk(ch, ctx, chunk) {
  let out = "", i = 0;
  while (i < chunk.length) {
    const c = chunk[i];
    if (c === "{") {
      TOKEN_RE.lastIndex = i;
      const m = TOKEN_RE.exec(chunk);
      if (m && m.index === i) {
        const raw = ctx.restoreToken(m[0]);
        if (raw !== undefined) { out += jsonStringEscapeTimes(raw, ch.depth.depth()); i = m.index + m[0].length; continue; }
      }
    }
    ch.depth.feed(c); out += c; i++;
  }
  return out;
}
// SSE event body splice: keep the original data: bytes, replacing only JSON string
// VALUES whose restored text (already on `data`) differs. Numbers, keys, duplicate
// keys, whitespace and untouched escapes stay verbatim. Returns null when the
// payload is not a well-formed JSON container (caller then falls back to stringify).
function spliceRestoredSseData(payload, data) {
  const toks = jsonStringTokens(payload, []);
  if (!toks) return null;
  const edits = [];
  for (const tok of toks) {
    const parent = getAt(data, tok.path);
    const next = parent?.[tok.path[tok.path.length - 1]];
    if (typeof next !== "string") continue;
    const orig = decodeJsonStringContent(payload.slice(tok.start, tok.end)).value;
    if (next === orig) continue;
    edits.push({ start: tok.start, end: tok.end, repl: jsonStringEscape(next) });
  }
  if (!edits.length) return payload;
  edits.sort((a, b) => a.start - b.start);
  let out = "", at = 0;
  for (const e of edits) { out += payload.slice(at, e.start) + e.repl; at = e.end; }
  return out + payload.slice(at);
}
class SseRestorer {
  constructor(ctx) { this.ctx=ctx; this.channels=new Map(); this.queue=[]; this.pendingBytes=0; }
  // The single charge point for pending payload; fail closed before/after any grow.
  chargeBytes(n) {
    this.pendingBytes += n;
    if (this.pendingBytes > MAX_SSE_PENDING_BYTES) throw new RedactionLimitError(`redact: SSE pending payload exceeded (${MAX_SSE_PENDING_BYTES} bytes)`);
  }
  releaseBytes(n) { this.pendingBytes -= n; }
  // Unified enqueue for ALL three ingest outcomes (heartbeat/[DONE], non-JSON, and a
  // parsed event), so the queue cap cannot be bypassed by the early-return branches.
  enqueue(ev) {
    this.queue.push(ev);
    this.chargeBytes(ev.bytes);
    if (this.queue.length > MAX_SSE_PENDING_EVENTS) throw new RedactionLimitError(`redact: SSE pending event queue exceeded (${MAX_SSE_PENDING_EVENTS})`);
  }
  getChannel(key) {
    let ch=this.channels.get(key);
    if (!ch) {
      if (this.channels.size >= MAX_SSE_CHANNELS) throw new RedactionLimitError(`redact: SSE channel count exceeded (${MAX_SSE_CHANNELS})`);
      ch={records:[], out:"", hold:"", probeState:0, depth:null}; this.channels.set(key,ch);
    }
    return ch;
  }
  finalizeChannel(ch) {
    if (!ch.records.length) return;
    for (const r of ch.records) r.parent[r.key]="";
    const last=ch.records[ch.records.length-1]; last.parent[last.key]=ch.out;
    for (const r of ch.records) { r.ev.pending--; if (r.ev.pending===0) r.ev.safe=true; }
    this.releaseBytes(jsonUtf8Len(ch.out));
    ch.records=[]; ch.out="";
  }
  ingest(raw) {
    // Reject BEFORE any large allocation (parseSseEvent's split/join): the unified
    // pending budget is checked here for every branch, using real UTF-8 bytes.
    const rawBytes = jsonUtf8Len(raw);
    if (this.pendingBytes + rawBytes > MAX_SSE_PENDING_BYTES) throw new RedactionLimitError(`redact: SSE pending payload exceeded (${MAX_SSE_PENDING_BYTES} bytes)`);
    const parsed=parseSseEvent(raw);
    const payload=parsed.dataText;
    if (!payload || payload === "[DONE]") { this.enqueue({safe:true, output:raw+"\n\n", bytes:rawBytes}); return this.drain(); }
    const reply = this.ctx.forReply();
    let data;
    try { data=JSON.parse(payload); } catch {
      this.enqueue({safe:true, output:serializeSseEvent(parsed,reply.restoreText(payload)), bytes:rawBytes, replacements:reply.replacements});
      return this.drain();
    }
    if (data && (isReplyModelState(data, ["delta"]) || isReplyModelState(data, ["content_block"]))) {
      this.enqueue({safe:true, output:raw+"\n\n", bytes:rawBytes});
      return this.drain();
    }
    const fields=streamFields(data, parsed.eventName);
    const excluded=new Set(fields.map((f)=>f.path.join(".")));
    restoreCompleteStrings(data,reply,excluded);
    const ev={safe:fields.length===0,pending:fields.length,parsed,data,output:null,bytes:rawBytes,replacements:reply.replacements};
    this.enqueue(ev);
    for (const f of fields) {
      const parent=getAt(data,f.path), key=f.path[f.path.length-1], source=parent[key];
      const ch=this.getChannel(f.channel);
      // Latch JSON-args vs plain on the channel's first NON-whitespace byte, skipping
      // only JSON whitespace. Arbitrarily long leading whitespace never latches plain,
      // so it cannot be used to bypass the per-level escaping; nothing is buffered
      // (the scan state is one tri-state: 0 unknown, 1 json, 2 plain).
      if (ch.probeState === 0 && isJsonArgsChannel(f.channel)) {
        for (let i = 0; i < source.length; i++) {
          const c = source[i];
          if (c === " " || c === "\t" || c === "\n" || c === "\r") continue;
          ch.probeState = (c === "{" || c === "[") ? 1 : 2;
          break;
        }
      }
      if (ch.depth === null) ch.depth = new JsonDepth();
      ch.records.push({ev,parent,key});
      const buf=ch.hold + source;
      const split=buf.length - possibleTokenSuffixLength(buf);
      const committed=buf.slice(0,split);
      const newHold=buf.slice(split);
      if (jsonUtf8Len(newHold) > MAX_SSE_HOLD_BYTES) throw new RedactionLimitError(`redact: SSE pending placeholder tail exceeded (${MAX_SSE_HOLD_BYTES})`);
      const piece = ch.probeState === 1 ? sseRestoreJsonChunk(ch, reply, committed) : reply.restoreText(committed);
      this.releaseBytes(jsonUtf8Len(ch.hold));
      this.chargeBytes(jsonUtf8Len(piece));
      this.chargeBytes(jsonUtf8Len(newHold));
      ch.hold=newHold;
      ch.out += piece;
      if (ch.hold.length === 0) this.finalizeChannel(ch);
    }
    return this.drain();
  }
  finish() {
    for (const ch of this.channels.values()) {
      if (ch.hold.length) {
        // Ambiguous registered prefix -> explicit failure for the caller; a literal /
        // unknown tail is emitted verbatim (never swallowed, never deleted).
        if (isIndeterminateRegisteredPlaceholder(ch.hold, this.ctx)) throw new Error(`redact: indeterminate registered placeholder at stream finish (${ch.hold.length} chars held)`);
        ch.out += ch.hold; ch.hold="";
      }
      this.finalizeChannel(ch);
    }
    this.channels.clear();
    return this.drain(true);
  }
  drain(force=false) {
    let out="";
    while (this.queue.length && (this.queue[0].safe || force)) {
      const ev=this.queue.shift();
      this.releaseBytes(ev.bytes);
      if (ev.output != null) out += ev.output;
      else if (ev.data !== undefined) {
        const spliced = spliceRestoredSseData(ev.parsed.dataText, ev.data);
        out += serializeSseEvent(ev.parsed, spliced != null ? spliced : JSON.stringify(ev.data));
      }
      else out += ev.parsed?.raw ? ev.parsed.raw+"\n\n" : "";
      ev.replacements?.forEach(token => this.ctx.restoredTokens.add(token));
    }
    return out;
  }
}

globalThis.__cosy = {
  parseFlags: parseFlags,
  tokenizeBlocks: tokenizeBlocks,
  entropyThreshold: entropyThreshold,
  entropyScore: entropyScore,
  shannonEntropy: shannonEntropy,
  isHighEntropyBlock: isHighEntropyBlock,
  findSensitiveSpans: findSensitiveSpans,
  collectGitleakSpans: collectGitleakSpans,
  configureCustomRules: configureCustomRules,
  GITLEAK_PORTABLE_RULE_COUNT: GITLEAK_PORTABLE_RULE_COUNT,
  RedactionLimitError: RedactionLimitError,
  RedactionContext: RedactionContext,
  redactJson: redactJson,
  redactJsonText: redactJsonText,
  restoreJson: restoreJson,
  restoreJsonText: restoreJsonText,
  detectProtocol: detectProtocol,
  injectRedactNotice: injectRedactNotice,
  injectRedactNoticeText: injectRedactNoticeText,
  REDACT_NOTICE: REDACT_NOTICE,
  SseRestorer: SseRestorer,
  possibleTokenSuffixLength: possibleTokenSuffixLength,
  parseSseEvent: parseSseEvent,
  serializeSseEvent: serializeSseEvent,
  streamFields: streamFields,
  restoreCompleteStrings: restoreCompleteStrings,
  getAt: getAt,
  restoreSlotText: restoreSlotText
};
