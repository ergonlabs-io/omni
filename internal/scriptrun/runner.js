'use strict';
// The runner for omni's script tools: the model's JavaScript, in a process of its own.
//
// Nothing here is a boundary, and nothing here needs to be. This process holds no
// secret, no pipe to a server and no socket. It runs on omni's pinned Node under
// Node's permission model, in omni's sandbox with no network and nothing of the
// person's to read, and the daemon starts it with an empty environment. Its one way
// out is stdout, to the daemon, which takes nothing from it but requests for steps,
// and runs each one through the same checks as a call of the tool it names.
//
// What is here keeps the model's code from the runner's own objects as far as it
// cheaply can: a context of its own, with no code generation from strings, given
// two closures that take and pass only strings. Escaping that gains nothing the
// script didn't have already, as everything the runner can do the daemon judges.
//
// The protocol is a JSON object per line. In: the job, then a reply per step. Out:
// a call per step, each line of console output, and done, once.
//
// The job says which objects the script gets. Each is fixed methods, which build a
// step's arguments from positional ones and an options object, or open, where any
// name is a step of that name taking one object: an MCP server's tools, which only
// the daemon knows the list of.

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
    run(m);
    return;
  }
  const cb = pending.get(m.id);
  if (!cb) return;
  pending.delete(m.id);
  if (typeof m.error === 'string') cb(m.error, null);
  else cb(null, String(m.value === undefined ? '' : m.value));
}

// call is the one way out: a step, by object and name, with its arguments as JSON.
// Only strings cross, so nothing of this realm reaches the script's.
function call(obj, op, args, cb) {
  try {
    const id = next++;
    pending.set(id, cb);
    send({ t: 'call', id, obj: String(obj), op: String(op), args: String(args) });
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

// BOOT runs in the script's context, and makes the objects, console and the refusal
// there from the two closures and the job's plain description of the objects, which
// nothing the script can name holds on to.
const BOOT = `(function (call, log, spec) {
  'use strict';
  const Refusal = class extends Error {
    constructor(m) { super(m); this.name = spec.refusal; }
  };
  Object.defineProperty(Refusal, 'name', { value: spec.refusal });
  const show = (v) => {
    if (typeof v === 'string') return v;
    try { const s = JSON.stringify(v); return s === undefined ? String(v) : s; } catch { return String(v); }
  };
  const say = (...a) => log(a.map(show).join(' '));
  const step = (obj, op, args) => new Promise((resolve, reject) => {
    let json;
    try { json = JSON.stringify(args === undefined ? {} : args); } catch { reject(new TypeError('arguments must be plain data')); return; }
    if (typeof json !== 'string') { reject(new TypeError('arguments must be plain data')); return; }
    call(obj, op, json, (err, value) => (err === null ? resolve(value) : reject(new Refusal(err))));
  });
  // build makes a fixed method's arguments: positional ones by name, then an
  // options object, of which only the names it lists are taken.
  const build = (m, a) => {
    const args = {};
    const params = m.params || [];
    for (let i = 0; i < params.length; i++) if (a[i] !== undefined) args[params[i]] = a[i];
    const o = a[params.length];
    if (o && typeof o === 'object' && !Array.isArray(o)) for (const k of m.opts || []) if (o[k] !== undefined) args[k] = o[k];
    return args;
  };
  const fixed = (o) => {
    const methods = {};
    for (const name of Object.keys(o.methods || {})) {
      const m = o.methods[name];
      methods[name] = (...a) => step(o.name, name, build(m, a));
    }
    return Object.freeze(methods);
  };
  // open is a server whose every tool is a method taking one object. Its list is
  // the daemon's: $tools() says what it has, and $describe(name) one tool's schema.
  // An answer that is JSON is given parsed, as a server's answer often is data.
  const parsed = (p) => p.then((v) => {
    try { const d = JSON.parse(v); if (d !== null && typeof d === 'object') return d; } catch {}
    return v;
  });
  const open = (o) => {
    const meta = Object.freeze({
      $tools: () => parsed(step(o.name, '$tools', {})),
      $describe: (tool) => parsed(step(o.name, '$describe', { tool: String(tool) })),
    });
    return new Proxy(Object.freeze(Object.create(null)), {
      get: (_, key) => {
        if (typeof key !== 'string' || key === 'then' || key === 'toJSON') return undefined;
        if (Object.prototype.hasOwnProperty.call(meta, key)) return meta[key];
        return (args) => parsed(step(o.name, key, args));
      },
      set: () => false,
      defineProperty: () => false,
      deleteProperty: () => false,
      setPrototypeOf: () => false,
      ownKeys: () => [],
      getOwnPropertyDescriptor: () => undefined,
    });
  };
  const byServer = Object.create(null);
  for (const o of spec.objects) {
    const made = o.open ? open(o) : fixed(o);
    Object.defineProperty(globalThis, o.name, { value: made });
    if (o.server) byServer[o.server] = made;
  }
  // Names a script is unlikely to take for a variable of its own: a model writes
  // const servers = await servers(), and that hides the function.
  if (spec.servers) {
    Object.defineProperty(globalThis, 'listServers', { value: () => parsed(step('', '$servers', {})) });
    Object.defineProperty(globalThis, 'serverNamed', { value: (name) => {
      const s = byServer[String(name)];
      if (!s) throw new Refusal('There is no server called ' + JSON.stringify(String(name)).slice(0, 80) + ': listServers() lists them.');
      return s;
    } });
  }
  const console = Object.freeze({ log: say, info: say, warn: say, error: say, debug: say });
  Object.defineProperty(globalThis, 'console', { value: console });
  for (const name of [spec.refusal, ...(spec.aliases || [])]) Object.defineProperty(globalThis, name, { value: Refusal });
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

function run(j) {
  const code = String(j.code || '');
  const timeout = Number(j.timeout_ms) || 1000;
  // Only plain data goes in: the spec is JSON, made again in the script's realm.
  const spec = JSON.stringify({
    refusal: String(j.refusal || 'StepRefusal'),
    aliases: Array.isArray(j.aliases) ? j.aliases.map(String) : [],
    objects: Array.isArray(j.objects) ? j.objects : [],
    servers: Boolean(j.servers),
  });
  const ctx = vm.createContext(Object.create(null), {
    name: 'script',
    codeGeneration: { strings: false, wasm: false },
  });
  const boot = vm.runInContext(BOOT, ctx);
  boot(call, log, vm.runInContext(`JSON.parse(${JSON.stringify(spec)})`, ctx));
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
