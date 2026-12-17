// The `dash` calls of a Claude data dashboard, on top of /_dropshelf/dropshelf.js, so the
// dashboard's own page can run in a drop. Copy it into the drop as dash-lite.js and load it with a
// plain <script src="dash-lite.js"></script> before the page's own scripts. Say before it which
// queries there are. The names on the left are those the page uses, and those on the right are the
// ones in _dropshelf/queries.yaml:
//
//   window.DASH_CONFIG = {
//     params: { status: 'open', teamName: 'all' },                      // each filter's default
//     queries: {
//       issues: { source: 'demo-tracker', params: ['status'] },         // the same names here
//       'open-issues': { source: 'demo-tracker', name: 'open_issues', params: { teamName: 'team_name' } },
//       sales: { file: 'data/sales.csv' },                              // an attached file, in the drop
//     },
//     look: { light: { ground: '#f3f5f9' } },                           // the data of dash/look, if it has one
//   };
//
// This is a start, to change as the page needs. It holds data, loader, calc, draw, onData, params,
// setParams, resetParams, refresh, setLink and colors, and values for the names the page styles itself
// with, such as var(--color-fg). They are near those it had there, and not the same. Set one in the
// page's own CSS to change it. It does not hold:
//   - d3. Put d3 v7 in the drop as a file, from https://cdn.jsdelivr.net/npm/d3@7/dist/d3.min.js, and
//     load it before the page's scripts.
//   - A loader's `call` and `read`. Declare a query for each call, and read the answer in the loader.
//   - A loader of a query in SQL. Its answer is rows already, and the loader is not run.
//   - Saved rows. Read them with dropshelf.db.
//   - Marks, the sources panel, and a page that edits itself.
//   - A filter set to null for "all", in a query's params. The query then takes its own default, so give
//     it a value that means all. A filter that only the page's own code reads can be null.
window.dash = (() => {
  const cfg = window.DASH_CONFIG;
  const lib = import('/_dropshelf/dropshelf.js').then((m) => m.default);
  let params = { ...cfg.params };
  const state = {}, loaders = {}, calcs = {}, draws = {}, listeners = [];
  const made = new Map(); // what a drawing's mount made, by element
  let queued = false;

  // What the page's CSS takes from the dashboard around it there. Each has [light, dark] or one value.
  const tokens = {
    'color-bg': ['#faf9f6', '#1b1b1a'], 'color-panel': ['#ffffff', '#262625'],
    'color-fg': ['#1f1f1d', '#ececea'], 'color-fg-muted': ['#62625e', '#a9a9a4'], 'color-border-line': ['#e3e2dc', '#3b3b38'],
    'color-ok': ['#1f7a4d', '#5cc08b'], 'color-warn': ['#9a6200', '#e0a94a'], 'color-bad': ['#b5352a', '#f0857a'],
    'font-anthropic-sans': ['system-ui, -apple-system, "Segoe UI", Roboto, sans-serif'], 'font-anthropic-serif': ['Georgia, "Times New Roman", serif'],
    'cds-font-size-caption': ['12px'], 'cds-font-size-body': ['14px'], 'cds-font-size-heading': ['16px'], 'cds-font-size-title': ['26px'],
    'cds-font-weight-medium': ['500'], 'cds-radius': ['8px'],
    'cds-gap-xs': ['4px'], 'cds-gap-sm': ['8px'], 'cds-gap-md': ['12px'], 'cds-gap-lg': ['16px'], 'cds-gap-xl': ['24px'],
    'cds-pad-xs': ['4px'], 'cds-pad-sm': ['8px'], 'cds-pad-md': ['12px'], 'cds-pad-lg': ['16px'], 'cds-pad-xl': ['24px'],
    'cds-border': ['var(--color-border-line)'], 'cds-text-secondary': ['var(--color-fg-muted)'], 'cds-surface-popover': ['var(--color-panel)'],
    'cds-shadow-popover': ['0 4px 16px rgb(0 0 0 / 14%)', '0 4px 16px rgb(0 0 0 / 50%)'],
    'cds-chart-grid': ['color-mix(in srgb, var(--color-border-line) 70%, transparent)'], 'cds-chart-axis': ['var(--color-border-line)'],
    'cds-chart-reference': ['var(--color-fg-muted)'], 'cds-chart-muted': ['#b9b8b1', '#5f5f5a'], 'cds-chart-status-critical': ['var(--color-bad)'],
    'cds-dur-slow': ['400ms'], 'cds-ease-out': ['cubic-bezier(0.2, 0, 0, 1)'],
  };
  const series = [['#3b6fd4', '#7ba3f0'], ['#d9822b', '#e8a35f'], ['#2f9e6e', '#5cc496'], ['#b8477f', '#e07fb1'], ['#7a5bc7', '#a893ea'], ['#8a8f3c', '#b9be6b'], ['#2b9ab3', '#5fc2d8'], ['#a3563a', '#d0876a']];
  const lookNames = { ground: 'color-bg', card: 'color-panel', text: 'color-fg', muted: 'color-fg-muted', border: 'color-border-line', good: 'color-ok', warning: 'color-warn', bad: 'color-bad' };
  const isColour = (v) => /^(#[0-9a-f]{3,8}|(rgb|hsl|oklch|oklab|lab|lch)a?\([0-9a-z.,%\s/+-]*\))$/i.test(v);
  const isLength = (v) => /^\d+(\.\d+)?(px|rem)$/.test(v);
  const isFont = (v) => typeof v === 'string' && v.split(',').every((f) => /^\s*(['"]?)[\p{L}\d _.-]+\1\s*$/u.test(f));

  // dress gives those names their values, and over them the dashboard's own look. Only what is a
  // colour, a length or a font is taken from a look, since it becomes CSS.
  function dress() {
    const look = cfg.look || {}, light = {}, dark = {};
    const put = (into, name, value, good) => { if (good(value)) into[name] = value; };
    for (const [name, [day, night]] of Object.entries(tokens)) {
      light[name] = day;
      if (night) dark[name] = night;
    }
    const charts = (theme) => [].concat((theme || {}).charts || []);
    const many = Math.max(series.length, charts(look.light).length, charts(look.dark).length);
    for (let i = 0; i < many; i++) [light[`dash-chart-${i + 1}`], dark[`dash-chart-${i + 1}`]] = series[i % series.length];
    for (const [theme, into] of [[look.light, light], [look.dark, dark]]) {
      if (!theme || !isColour(theme.ground)) continue;
      for (const [key, name] of Object.entries(lookNames)) put(into, name, theme[key], isColour);
      charts(theme).forEach((c, i) => put(into, `dash-chart-${i + 1}`, c, isColour));
    }
    put(light, 'cds-radius', look.corners, isLength);
    for (const size of ['caption', 'body', 'heading', 'title']) put(light, `cds-font-size-${size}`, (look.sizes || {})[size], isLength);
    put(light, 'font-anthropic-sans', (look.fonts || {}).text, isFont);
    put(light, 'font-anthropic-serif', (look.fonts || {}).display, isFont);
    const css = (values) => Object.entries(values).map(([n, v]) => `--${n}: ${v};`).join(' ');
    const el = document.createElement('style');
    el.textContent = `:root { color-scheme: light dark; ${css(light)} }
@media (prefers-color-scheme: dark) { :root { ${css(dark)} } }
body { margin: 0; background: var(--color-bg); color: var(--color-fg); font: var(--cds-font-size-body)/1.5 var(--font-anthropic-sans); }
#dash-root { padding: var(--dash-gutter, 24px); }
:where([data-draw]) svg { overflow: visible; }
.dash-select { font: inherit; color: inherit; background-color: var(--color-panel); border: 1px solid var(--color-border-line); border-radius: var(--cds-radius); padding: 4px 8px; }
.dash-skeleton:empty { min-height: 1em; border-radius: var(--cds-radius); background: var(--color-border-line); }`;
    document.head.prepend(el); // before the page's own CSS, which has the last word
    return Array.from({ length: many }, (_, i) => `var(--dash-chart-${i + 1})`);
  }
  const colors = dress();

  const isRow = (x) => x !== null && typeof x === 'object' && !Array.isArray(x);
  const missing = (what) => () => { throw new Error(`${what} is not in dash-lite.js: read the answer in the loader, or declare a query for it`); };

  function attempt(what, fn) {
    try { fn(); return true; } catch (err) { console.error(what, err); return false; }
  }

  function unmount(el) {
    const m = made.get(el);
    made.delete(el);
    if (m && m.def.unmount) attempt('unmount', () => m.def.unmount(el, m.value));
  }

  const inside = (el) => el.parentElement && el.parentElement.closest('[data-draw]');

  function drawOne(el) {
    const name = el.dataset.draw, def = draws[name];
    // Nothing is drawn while it is hidden, nor when it is inside another drawing.
    if (!def || el.closest('[hidden]') || inside(el)) return;
    const ok = attempt(`dash.draw ${name}`, () => {
      if (typeof def === 'function') return def(el);
      if (!made.has(el)) {
        el.replaceChildren();
        made.set(el, { def, value: def.mount && def.mount(el) });
      }
      if (def.update) def.update(el, made.get(el).value);
    });
    if (!ok) unmount(el);
  }

  function redraw() {
    if (queued) return;
    queued = true;
    queueMicrotask(() => {
      queued = false;
      listeners.forEach((fn) => attempt('dash.onData', fn));
      [...made.keys()].filter((el) => !el.isConnected).forEach(unmount);
      document.querySelectorAll('[data-draw]').forEach(drawOne);
    });
  }

  // rowsOf is the rows of what a tool or a loader gave, or all of it when it holds none.
  function rowsOf(out, loaded) {
    if (!isRow(out)) return { data: out };
    const { columns, truncated, meta } = out;
    if (Array.isArray(out.rows) && Array.isArray(columns) && out.rows.every(Array.isArray)) {
      const names = columns.map((c) => (isRow(c) ? c.name : c));
      return { data: out.rows.map((r) => Object.fromEntries(names.map((n, i) => [n, r[i]]))), columns: names, truncated, meta };
    }
    const key = ['rows', 'data', 'results'].find((k) => Array.isArray(out[k]) && out[k].every(isRow));
    if (key) return { data: out[key], columns, truncated, meta };
    return loaded && 'data' in out ? { data: out.data, columns, truncated, meta } : { data: out };
  }

  // loaded is what the page's own loader makes of an answer.
  async function loaded(id, answer, args) {
    const parsers = new Proxy({}, { get: (_, name) => missing(`read.${String(name)}`) });
    return rowsOf(await loaders[id].fn({ answer, items: [answer], args, call: missing('A loader\'s call'), read: parsers }), true);
  }

  // lines is the cells of each line of a CSV or TSV file that is not empty.
  function lines(text, mark) {
    const all = [[]];
    let cell = '', quoted = false;
    const end = () => { all[all.length - 1].push(cell); cell = ''; };
    for (let i = 0; i < text.length; i++) {
      const c = text[i];
      if (quoted && c === '"' && text[i + 1] === '"') cell += text[++i];
      else if (c === '"' && (quoted || cell === '')) quoted = !quoted;
      else if (quoted) cell += c;
      else if (c === mark) end();
      else if (c === '\n') { end(); all.push([]); } else cell += c;
    }
    end();
    return all.filter((l) => l.length > 1 || l[0] !== '');
  }

  // table is the rows of one: every cell is text, and an empty one is null.
  function table(text, mark) {
    const [columns = [], ...rows] = lines(text, mark);
    return { columns, rows: rows.map((r) => Object.fromEntries(columns.map((n, i) => [n, r[i] || null]))) };
  }

  // markOf is what stands between the cells: what gives the first rows as many cells as the header has.
  function markOf(text) {
    const start = text.slice(0, 20000), whole = start.length === text.length;
    const fit = (mark) => {
      const [header = [], ...rows] = lines(start, mark), all = whole ? rows : rows.slice(0, -1);
      return header.length < 2 ? [-1, 0] : [all.length ? all.filter((r) => r.length === header.length).length / all.length : 0, header.length];
    };
    const marks = [';', '\t', ','].map((mark) => [mark, ...fit(mark)]);
    return marks.reduce((a, b) => (b[1] > a[1] || (b[1] === a[1] && b[2] > a[2]) ? b : a))[0];
  }

  async function readFile(id, { file }) {
    const res = await fetch(file);
    if (!res.ok) throw Object.assign(new Error(`${file} could not be read: HTTP ${res.status}`), { status: res.status });
    const text = (await res.text()).replace(/\r\n?/g, '\n');
    const kind = file.split('.').pop().toLowerCase();
    const answer = kind === 'json' ? JSON.parse(text) : text;
    if (loaders[id]) return loaded(id, answer, {});
    if (kind !== 'csv' && kind !== 'tsv') return rowsOf(answer);
    return rowsOf(table(text, kind === 'tsv' ? '\t' : markOf(text)));
  }

  async function read(id, res, args) {
    if (!('result' in res)) return { data: res.objects(), columns: res.columns.map((c) => c.name), truncated: res.truncated };
    let answer = res.result;
    if (isRow(answer) && Object.keys(answer).length === 1 && 'result' in answer) answer = answer.result;
    if (isRow(answer) && answer.error) throw new Error(answer.error.message || String(answer.error));
    return loaders[id] ? loaded(id, answer, args) : rowsOf(answer);
  }

  function load(id) {
    const q = cfg.queries[id];
    if (!q) {
      state[id] = { status: 'missing', data: [], message: `DASH_CONFIG has no query ${id}` };
      return;
    }
    const names = Array.isArray(q.params) ? Object.fromEntries(q.params.map((n) => [n, n])) : q.params || {};
    const args = Object.fromEntries(Object.entries(names).map(([there, here]) => [here, params[there]]));
    const key = JSON.stringify(args);
    const before = state[id];
    if (before && before.key === key) return;
    // Until the answer is here, the page keeps what it showed.
    const had = before && before.status === 'ok';
    const mine = { ...(had ? before : { status: 'loading', data: [] }), key, refreshing: !!had };
    state[id] = mine;
    const ask = async () => {
      if (q.file) return readFile(id, q);
      const res = await (await lib).connect(q.source).run(q.name || id, args);
      return { fetchedAt: res.fetchedAt, ...await read(id, res, args) };
    };
    ask().then((got) => {
      if (state[id] !== mine) return; // a filter changed since, and its answer is the one to show
      const first = Array.isArray(got.data) && got.data[0];
      state[id] = { key, status: 'ok', refreshing: false, ...got, columns: got.columns || (isRow(first) ? Object.keys(first) : []) };
    }).catch((err) => {
      if (state[id] !== mine) return;
      // 401 and 403 mean this visitor may not read the source.
      state[id] = { key, status: err.status === 401 || err.status === 403 ? 'declined' : 'error', data: [], message: err.detail || err.message };
    }).then(redraw);
  }

  function data(id) {
    const calc = calcs[id];
    if (!calc) {
      load(id);
      return state[id];
    }
    const inputs = [].concat(calc.inputs || []).map(data);
    const not = inputs.find((s) => s.status !== 'ok');
    if (not) return { status: not.status, data: null, message: not.message };
    try {
      const got = rowsOf(calc.fn(...inputs.map((s) => s.data)), false);
      return { status: 'ok', ...got, refreshing: inputs.some((s) => s.refreshing), truncated: inputs.some((s) => s.truncated) };
    } catch (err) {
      return { status: 'error', data: null, message: err.message };
    }
  }

  const start = () => {
    redraw();
    // A part that is shown is drawn then. A drawing that sets hidden itself would start another round,
    // so only what was hidden before and is not now counts. What is inside a drawing is the drawing's
    // own, and what holds none is not drawn, such as a tooltip, which a new round would take away again.
    const holds = (el) => !inside(el) && (el.matches('[data-draw]') || el.querySelector('[data-draw]'));
    new MutationObserver((changes) => {
      const was = new Map();
      changes.forEach((c) => { if (!was.has(c.target)) was.set(c.target, c.oldValue); });
      if ([...was].some(([el, old]) => old !== null && el.getAttribute('hidden') === null && holds(el))) redraw();
    }).observe(document.documentElement, { subtree: true, attributes: true, attributeFilter: ['hidden'], attributeOldValue: true });
  };
  addEventListener('DOMContentLoaded', start);
  addEventListener('resize', redraw);
  return {
    data,
    loader: (id, def) => { loaders[id] = def; },
    calc: (id, def) => { calcs[id] = def; },
    draw: (name, def) => { if (def) draws[name] = def; redraw(); },
    onData: (fn) => { listeners.push(fn); redraw(); },
    params: () => ({ ...params }),
    setParams: (p) => { params = { ...params, ...p }; redraw(); },
    resetParams: () => { params = { ...cfg.params }; redraw(); },
    refresh: (id) => { if (state[id]) state[id].key = null; redraw(); },
    setLink: (name) => history.replaceState(null, '', `#${name}`),
    colors: cfg.colors || colors,
  };
})();
