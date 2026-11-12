'use strict';
// The runner for browser_script: the model's JavaScript, in a process of its own.
//
// Nothing here is a boundary, and nothing here needs to be. This process holds no
// secret, no pipe to Chrome and no socket. It runs on omni's pinned Node under Node's
// permission model, in omni's sandbox with no network and nothing of the person's
// to read, and the daemon starts it with an empty environment. Its one way out is
// stdout, to the daemon, which takes nothing from it but requests for steps, and
// runs each one through the same plan, policy and checks as a call of the tool.
//
// What is here keeps the model's code from the runner's own objects as far as it
// cheaply can: a context of its own, with no code generation from strings, given
// two closures that take and pass only strings. Escaping that gains nothing the
// script didn't have already, as everything the runner can do the daemon judges.
//
// The protocol is a JSON object per line. In: the job, then a reply per step. Out:
// a call per step, each line of console output, and done, once.

const vm = require('vm');

const out = process.stdout;
const send = (o) => out.write(`${JSON.stringify(o)}\n`);
// Lines of console output, and how big one may be: the daemon caps the whole.
const LINE_MAX = 4096;
const VALUE_MAX = 64 << 10;

let job = null;
let next = 1;
let finished = false;
const pending = new Map();

function finish(o) {
  if (finished) return;
  finished = true;
  out.write(`${JSON.stringify({ t: 'done', ...o })}\n`, () => process.exit(0));
}

// A promise nobody awaited fails quietly: the script's own result says how it went.
process.on('unhandledRejection', () => {});
process.on('uncaughtException', (e) => finish({ error: `the runner failed: ${String((e && e.message) || e).slice(0, 300)}` }));

let buf = '';
process.stdin.setEncoding('utf8');
process.stdin.on('data', (d) => {
  buf += d;
  for (let i = buf.indexOf('\n'); i >= 0; i = buf.indexOf('\n')) {
    const line = buf.slice(0, i);
    buf = buf.slice(i + 1);
    heard(line);
  }
});
// The daemon going is the end.
process.stdin.on('end', () => process.exit(3));

function heard(line) {
  let m;
  try {
    m = JSON.parse(line);
  } catch {
    process.exit(2);
  }
  if (!job) {
    job = m;
    run(String(m.code || ''), Number(m.timeout_ms) || 1000);
    return;
  }
  const cb = pending.get(m.id);
  if (!cb) return;
  pending.delete(m.id);
  if (typeof m.error === 'string') cb(m.error, null);
  else cb(null, String(m.value === undefined ? '' : m.value));
}

// call is the one way to the browser: a step, by name, with its arguments as JSON.
// Only strings cross, so nothing of this realm reaches the script's.
function call(op, args, cb) {
  try {
    const id = next++;
    pending.set(id, cb);
    send({ t: 'call', id, op: String(op), args: String(args) });
  } catch {
    // Nothing of a failure here is the script's to see.
  }
}

function log(text) {
  try {
    send({ t: 'log', text: String(text).slice(0, LINE_MAX) });
  } catch {
    // As above.
  }
}

// BOOT runs in the script's context, and makes browser and console there from the
// two closures, which nothing the script can name holds on to.
const BOOT = `(function (call, log) {
  'use strict';
  class BrowserRefusal extends Error {
    constructor(m) { super(m); this.name = 'BrowserRefusal'; }
  }
  const show = (v) => {
    if (typeof v === 'string') return v;
    try { const s = JSON.stringify(v); return s === undefined ? String(v) : s; } catch { return String(v); }
  };
  const say = (...a) => log(a.map(show).join(' '));
  const step = (op, args) => new Promise((resolve, reject) => {
    let json;
    try { json = JSON.stringify(args); } catch { reject(new TypeError('arguments must be plain data')); return; }
    call(op, json, (err, value) => (err === null ? resolve(value) : reject(new BrowserRefusal(err))));
  });
  const opts = (o, keys) => {
    const out = {};
    if (o && typeof o === 'object') for (const k of keys) if (o[k] !== undefined) out[k] = o[k];
    return out;
  };
  const browser = Object.freeze({
    navigate: (url) => step('navigate', { url: String(url) }),
    read: (o) => step('read', opts(o, ['ref', 'full', 'urls'])),
    find: (text, o) => step('find', { text: String(text), ...opts(o, ['role']) }),
    click: (ref) => step('click', { ref: String(ref) }),
    type: (ref, text, o) => step('type', { ref: String(ref), text: String(text), ...opts(o, ['submit']) }),
  });
  const console = Object.freeze({ log: say, info: say, warn: say, error: say, debug: say });
  Object.defineProperty(globalThis, 'browser', { value: browser });
  Object.defineProperty(globalThis, 'console', { value: console });
  Object.defineProperty(globalThis, 'BrowserRefusal', { value: BrowserRefusal });
})`;

// where is the line of the script an error comes from, if its stack says.
function where(stack) {
  const m = /script\.js:(\d+)/.exec(String(stack || ''));
  return m ? Number(m[1]) : 0;
}

function describe(e) {
  try {
    if (e && typeof e === 'object') return { error: `${String(e.name || 'Error')}: ${String(e.message)}`.slice(0, 2000), line: where(e.stack) };
  } catch {
    // A getter that throws says nothing.
  }
  try {
    return { error: `thrown: ${String(e)}`.slice(0, 2000), line: 0 };
  } catch {
    return { error: 'thrown: something that has no words', line: 0 };
  }
}

function run(code, timeout) {
  const ctx = vm.createContext(Object.create(null), {
    name: 'browser_script',
    codeGeneration: { strings: false, wasm: false },
  });
  vm.runInContext(BOOT, ctx)(call, log);
  // Code that is one expression is taken as its value, and a function as one to
  // call: models often send async () => { ... } for a body. Anything else is the
  // body of an async function. Either way the script's line numbers are its own.
  let script;
  let expression = false;
  try {
    script = new vm.Script(`(\n${code}\n)`, { filename: 'script.js', lineOffset: -1 });
    expression = true;
  } catch {
    try {
      script = new vm.Script(`(async () => {${code}\n})()`, { filename: 'script.js' });
    } catch (e) {
      finish(describe(e));
      return;
    }
  }
  let promise;
  try {
    // The timeout covers what runs before the first await. The daemon's clock
    // covers the rest.
    promise = script.runInContext(ctx, { timeout, breakOnSigint: false });
    if (expression && typeof promise === 'function') promise = promise();
  } catch (e) {
    finish(describe(e));
    return;
  }
  Promise.resolve(promise).then(
    (v) => {
      let value;
      try {
        value = v === undefined ? undefined : JSON.stringify(v);
      } catch (e) {
        finish({ error: `the return value isn't data: ${describe(e).error}`, line: 0 });
        return;
      }
      if (value !== undefined && value.length > VALUE_MAX) value = `${value.slice(0, VALUE_MAX)}…`;
      finish(value === undefined ? {} : { value });
    },
    (e) => finish(describe(e)),
  );
}
