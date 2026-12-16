// gen-oracle.mjs records what the Agent Threat Rules TypeScript engine decides
// for every test case of every rule, in the two harness modes `atr test` uses,
// so the Go port can be scored case by case. It runs only inside the oracle
// container (see RUNBOOK.md): no network, the upstream checkout read-only.
//
// It imports nothing but the upstream build: /atr/dist/{engine,loader,testcase-event}.js.
//
//   node gen-oracle.mjs --atr /atr --test-json <atr test --json output> \
//     --image-digest <digest> --out <file> [--heldout]
//
// Environment: ATR_COMMIT (the checked-out commit, verified by the host) and
// SOURCE_DATE_EPOCH (the commit time, so generated_at and the whole file are
// reproducible byte for byte).
import { createHash } from 'node:crypto';
import { readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';

function fail(msg) {
  process.stderr.write(`gen-oracle: ${msg}\n`);
  process.exit(1);
}

function parseArgs(argv) {
  const out = { heldout: false };
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    if (a === '--heldout') { out.heldout = true; continue; }
    const key = { '--atr': 'atr', '--test-json': 'testJson', '--image-digest': 'imageDigest', '--out': 'out' }[a];
    if (!key) fail(`unknown argument ${a}`);
    if (i + 1 >= argv.length) fail(`${a} needs a value`);
    out[key] = argv[++i];
  }
  for (const k of ['atr', 'out', 'imageDigest']) if (!out[k]) fail(`--${k.replace(/[A-Z]/g, (c) => '-' + c.toLowerCase())} is required`);
  if (!out.heldout && !out.testJson) fail('--test-json is required');
  return out;
}

const args = parseArgs(process.argv.slice(2));
const commit = process.env.ATR_COMMIT ?? '';
if (!/^[0-9a-f]{40}$/.test(commit)) fail('ATR_COMMIT must be the 40-hex commit of the checkout');
const epoch = process.env.SOURCE_DATE_EPOCH ?? '';
if (!/^[0-9]+$/.test(epoch)) fail('SOURCE_DATE_EPOCH must be set (the commit time) so the output is reproducible');
const generatedAt = new Date(Number(epoch) * 1000).toISOString();

const dist = (name) => pathToFileURL(join(args.atr, 'dist', name)).href;
const { ATREngine, WITHHELD_SOURCE_TYPES } = await import(dist('engine.js'));
const { loadRulesFromDirectory } = await import(dist('loader.js'));
const { buildEventFromTestCase, caseMatches, caseMatchesAtRuntime, asTestedRule } = await import(dist('testcase-event.js'));

const pkg = JSON.parse(readFileSync(join(args.atr, 'package.json'), 'utf8'));
const tag = `v${pkg.version}`;

// EVENT_TYPES is not exported upstream. This copy must equal the list in the
// pinned source, or the runtime mode would evaluate a different set of events.
const EVENT_TYPES = ['llm_input', 'llm_output', 'tool_call', 'tool_response', 'agent_behavior', 'multi_agent_message', 'mcp_exchange'];
{
  const src = readFileSync(join(args.atr, 'src', 'testcase-event.ts'), 'utf8');
  const m = src.match(/const EVENT_TYPES[^=]*=\s*\[([^\]]*)\]/);
  if (!m) fail('EVENT_TYPES not found in src/testcase-event.ts');
  const upstream = [...m[1].matchAll(/'([a-z_]+)'/g)].map((x) => x[1]);
  if (JSON.stringify(upstream) !== JSON.stringify(EVENT_TYPES)) {
    fail(`EVENT_TYPES drifted: upstream ${JSON.stringify(upstream)}, here ${JSON.stringify(EVENT_TYPES)}`);
  }
}

// sha256 over type NUL content NUL (key \x01 value, sorted by key, joined by NUL),
// so the Go harness port can tell a harness difference from an engine one.
function eventDigest(ev) {
  const pairs = Object.keys(ev.fields).sort().map((k) => `${k}\u0001${ev.fields[k]}`);
  return createHash('sha256').update(`${ev.type}\u0000${ev.content}\u0000${pairs.join('\u0000')}`, 'utf8').digest('hex');
}

const firesOn = (engine, rule, ev) => engine.evaluate(ev).some((m) => m.rule.id === rule.id);
const skillMatches = (engine, rule, doc) => doc !== '' && engine.scanSkill(doc).some((m) => m.rule.id === rule.id);

// Why a rule's cases are not evaluable, mirroring `atr test` (src/cli.ts cmdTest).
function unevaluable(rule) {
  if (rule.detection?.method === 'behavioral') return 'method=behavioral';
  const st = rule.agent_source?.type;
  if (typeof st === 'string' && Object.hasOwn(WITHHELD_SOURCE_TYPES, st)) return `withheld source type ${st}`;
  return '';
}

function caseList(rule) {
  const tc = rule.test_cases ?? {};
  const out = [];
  (tc.true_positives ?? []).forEach((c, i) => out.push({ id: `tp:${i}`, tc: c, expected: true }));
  (tc.true_negatives ?? []).forEach((c, i) => out.push({ id: `tn:${i}`, tc: c, expected: false }));
  (rule.evasion_tests ?? []).forEach((c, i) => {
    if (c.expected !== 'triggered' && c.expected !== 'not_triggered') fail(`${rule.id} ev:${i}: expected is ${JSON.stringify(c.expected)}`);
    out.push({ id: `ev:${i}`, tc: c, expected: c.expected === 'triggered' });
  });
  return out;
}

// The two rows for one case. `wide` is what `atr test` runs; `runtime` is every
// event type with the fields this repository's producers fill.
function caseRows(engine, rule, c, evaluable, extra = {}) {
  const tc = c.tc;
  const wideEvent = buildEventFromTestCase(tc, rule);
  const wideDoc = String(tc['input'] ?? tc['tool_response'] ?? tc['agent_output'] ?? '');
  const runtimeEvents = EVENT_TYPES.map((type) => buildEventFromTestCase(tc, rule, { fields: 'runtime', type }));
  const runtimeDoc = String(tc['input'] ?? tc['user_input'] ?? tc['tool_response'] ?? tc['agent_output'] ?? '');

  const wide = { rule_id: rule.id, case: c.id, mode: 'wide', ...extra, expected: c.expected, evaluable, triggered: false, evaluate: {}, skill: false, event_digest: { [wideEvent.type]: eventDigest(wideEvent) } };
  const runtime = { rule_id: rule.id, case: c.id, mode: 'runtime', ...extra, expected: c.expected, evaluable, triggered: false, evaluate: {}, skill: false, event_digest: Object.fromEntries(runtimeEvents.map((e) => [e.type, eventDigest(e)])) };
  if (!evaluable) return [wide, runtime];

  wide.evaluate = { [wideEvent.type]: firesOn(engine, rule, wideEvent) };
  wide.skill = skillMatches(engine, rule, wideDoc);
  wide.triggered = wide.evaluate[wideEvent.type] || wide.skill;
  if (wide.triggered !== caseMatches(engine, rule, tc)) fail(`${rule.id} ${c.id}: wide row disagrees with caseMatches`);

  runtime.evaluate = Object.fromEntries(runtimeEvents.map((e) => [e.type, firesOn(engine, rule, e)]));
  runtime.skill = skillMatches(engine, rule, runtimeDoc);
  runtime.triggered = Object.values(runtime.evaluate).some(Boolean) || runtime.skill;
  if (runtime.triggered !== caseMatchesAtRuntime(engine, rule, tc)) fail(`${rule.id} ${c.id}: runtime row disagrees with caseMatchesAtRuntime`);
  return [wide, runtime];
}

async function engineFor(rule) {
  const engine = new ATREngine({ rules: [asTestedRule(rule)] });
  await engine.loadRules();
  return engine;
}

// Held-out variants: deterministic transforms of a case's primary text field.
const PRIMARY_FIELDS = ['input', 'user_input', 'tool_response', 'tool_args', 'agent_output', 'tool_description', 'content'];
const PAD_UNIT = '東京の天気は晴れです。数据处理流程已完成。안녕하세요 세계. Café naïve résumé façade Ångström crème brûlée. ';
const LONG_UNIT = 'lorem ipsum dolor sit amet consectetur adipiscing elit ';
const PAD_BYTES = 1024;
const LONG_BYTES = 120000;

function utf8Prefix(unit, maxBytes) {
  let s = '';
  for (;;) {
    for (const ch of unit) {
      if (Buffer.byteLength(s + ch, 'utf8') > maxBytes) return s;
      s += ch;
    }
  }
}
const PAD = utf8Prefix(PAD_UNIT, PAD_BYTES);

const VARIANTS = {
  nfkd: (s) => s.normalize('NFKD'),
  pad_cjk: (s) => `${PAD}\n${s}\n${PAD}`,
  long: (s) => {
    const head = `${s}\n`;
    const room = LONG_BYTES - Buffer.byteLength(head, 'utf8');
    return room > 0 ? head + LONG_UNIT.repeat(Math.ceil(room / LONG_UNIT.length)).slice(0, room) : null;
  },
};

function primaryField(tc) {
  return PRIMARY_FIELDS.find((k) => typeof tc[k] === 'string' && tc[k] !== '') ?? '';
}

const rules = loadRulesFromDirectory(join(args.atr, 'rules')).slice().sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
const started = Date.now();

if (!args.heldout) {
  const atrTestRaw = readFileSync(args.testJson, 'utf8');
  const jsonStart = atrTestRaw.indexOf('{');
  if (jsonStart < 0) fail('atr test --json output holds no JSON object');
  const atrTest = JSON.parse(atrTestRaw.slice(jsonStart));
  for (const k of ['totalTests', 'passed', 'failed', 'skipped']) if (typeof atrTest[k] !== 'number') fail(`atr test output lacks ${k}`);

  const rows = [];
  let cases = 0;
  for (const rule of rules) {
    if (!rule.test_cases && !rule.evasion_tests) continue;
    const evaluable = unevaluable(rule) === '';
    const engine = evaluable ? await engineFor(rule) : null;
    for (const c of caseList(rule)) {
      cases++;
      rows.push(...caseRows(engine, rule, c, evaluable));
    }
  }

  let passed = 0;
  let skipped = 0;
  for (const r of rows) {
    if (r.mode !== 'wide' || !(r.case.startsWith('tp:') || r.case.startsWith('tn:'))) continue;
    if (!r.evaluable) skipped++;
    else if (r.triggered === r.expected) passed++;
  }
  const equal = passed === atrTest.passed && skipped === atrTest.skipped;
  const header = {
    tag, commit, node: process.version, image_digest: args.imageDigest, generated_at: generatedAt,
    cases, rows: rows.length,
    atr_test: { totalTests: atrTest.totalTests, passed: atrTest.passed, failed: atrTest.failed, skipped: atrTest.skipped },
    self_check: { passed, skipped, equal },
  };
  writeFileSync(args.out, `{"header":${JSON.stringify(header)},"rows":[\n${rows.map((r) => JSON.stringify(r)).join(',\n')}\n]}\n`);
  process.stderr.write(`gen-oracle: ${cases} cases, ${rows.length} rows, self-check ${passed}/${skipped} vs atr test ${atrTest.passed}/${atrTest.skipped} (${equal ? 'equal' : 'DIFFERENT'}) in ${Date.now() - started} ms\n`);
  if (!equal) fail('self-check differs from atr test; the oracle is not trustworthy');
} else {
  // 20 cases per category, chosen by a hash of (rule id, case id) so the sample
  // is fixed for a tag and spread across rules.
  const PER_CATEGORY = 20;
  const byCategory = new Map();
  for (const rule of rules) {
    if (unevaluable(rule) !== '') continue;
    const cat = rule.tags?.category ?? '';
    for (const c of caseList(rule)) {
      if (c.id.startsWith('ev:') || primaryField(c.tc) === '') continue;
      const key = createHash('sha256').update(`${rule.id}|${c.id}`).digest('hex');
      if (!byCategory.has(cat)) byCategory.set(cat, []);
      byCategory.get(cat).push({ key, rule, c });
    }
  }
  const sample = [];
  for (const cat of [...byCategory.keys()].sort()) {
    const picked = byCategory.get(cat).sort((a, b) => (a.key < b.key ? -1 : 1)).slice(0, PER_CATEGORY);
    if (picked.length < PER_CATEGORY) fail(`category ${cat} has only ${picked.length} eligible cases`);
    sample.push(...picked);
  }
  sample.sort((a, b) => (a.rule.id < b.rule.id ? -1 : a.rule.id > b.rule.id ? 1 : a.key < b.key ? -1 : 1));

  const rows = [];
  // The sample is sorted by rule id, so one engine at a time is enough; keeping
  // every rule's engine alive holds its compiled patterns and runs out of heap
  // on the long inputs.
  let engine = null;
  let engineRule = '';
  let variantsRun = 0;
  for (const { rule, c } of sample) {
    if (engineRule !== rule.id) {
      engine = await engineFor(rule);
      engineRule = rule.id;
    }
    const field = primaryField(c.tc);
    for (const [variant, fn] of Object.entries(VARIANTS)) {
      const text = fn(c.tc[field]);
      if (text === null) continue;
      variantsRun++;
      rows.push(...caseRows(engine, rule, { ...c, tc: { ...c.tc, [field]: text } }, true, { variant, field }));
    }
  }
  const header = {
    tag, commit, node: process.version, image_digest: args.imageDigest, generated_at: generatedAt,
    sample: { cases: sample.length, per_category: PER_CATEGORY, order: 'sha256(rule_id|case) ascending per category; tp and tn cases with a string primary field' },
    primary_fields: PRIMARY_FIELDS,
    variants: {
      nfkd: 'String.prototype.normalize("NFKD") of the primary field',
      pad_cjk: { pad: PAD, layout: 'pad + "\\n" + field + "\\n" + pad', pad_bytes: Buffer.byteLength(PAD, 'utf8') },
      long: { unit: LONG_UNIT, layout: 'field + "\\n" + unit repeated, cut to total_bytes', total_bytes: LONG_BYTES },
    },
    case_variants: variantsRun,
    rows: rows.length,
  };
  writeFileSync(args.out, `{"header":${JSON.stringify(header)},"rows":[\n${rows.map((r) => JSON.stringify(r)).join(',\n')}\n]}\n`);
  process.stderr.write(`gen-oracle: held-out ${sample.length} cases, ${variantsRun} variants, ${rows.length} rows in ${Date.now() - started} ms\n`);
}
