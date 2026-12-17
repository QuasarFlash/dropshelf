// Runs the skill's dash-lite.js, over the client a drop is served, on a page that is only what it
// touches: `node dash-lite.test.mjs <script> <dropshelf.js as .mjs>`.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { pathToFileURL } from 'node:url';

const text = readFileSync(process.argv[2], 'utf8').replace("import('/_dropshelf/dropshelf.js')", `import(${JSON.stringify(pathToFileURL(process.argv[3]))})`);
const settle = () => new Promise((done) => setTimeout(done, 20));

function page(config, answers, names = [], files = {}) {
  const asked = [], events = {}, seen = {}, records = [];
  const elements = names.map((name) => ({
    name, dataset: { draw: name }, isConnected: true, hiddenBy: null, text: '', parentElement: { closest: () => null },
    getAttribute() { return this.hiddenBy ? '' : null; },
    // As in a browser, writing hidden is a change even when it was so already.
    set hidden(on) {
      records.push({ target: this, oldValue: this.getAttribute('hidden') });
      this.hiddenBy = on ? this : null;
      if (records.length === 1) queueMicrotask(() => seen.changed && seen.changed(records.splice(0)));
    },
    closest(sel) { return sel === '[hidden]' ? this.hiddenBy : null; },
    matches: (sel) => sel === '[data-draw]', querySelector: () => null,
    replaceChildren() { this.text = ''; },
  }));
  Object.assign(globalThis, {
    window: { DASH_CONFIG: config }, document: { querySelectorAll: () => elements, documentElement: {}, createElement: () => ({}), head: { prepend: (el) => { seen.style = el.textContent; } } }, location: { hash: '' },
    history: { replaceState: (a, b, url) => { seen.url = url; } },
    addEventListener: (name, fn) => { events[name] = fn; },
    MutationObserver: class { constructor(fn) { seen.changed = fn; } observe() {} },
    fetch: async (path) => {
      if (path in files) return new Response(files[path], { status: files[path] === null ? 404 : 200 });
      const url = new URL(path, 'http://drop.example.com'), [source, query] = url.pathname.split('/').slice(-2);
      asked.push([source, query, Object.fromEntries(url.searchParams)]);
      const a = typeof answers[query] === 'function' ? answers[query]() : answers[query];
      return new Response(JSON.stringify(a), { status: a.status || 200, headers: { 'Content-Type': a.status ? 'application/problem+json' : 'application/json' } });
    },
  });
  new Function(text)();
  events.DOMContentLoaded();
  return { dash: window.dash, el: Object.fromEntries(elements.map((e) => [e.name, e])), asked, events, seen };
}
const one = (name, more) => ({ queries: { [name]: { source: 's', params: [], ...more } }, params: {} });
const errors = [];
console.error = (...args) => errors.push(args);

const tests = {
  async 'a query and its filters have the names they have here'() {
    const p = page({ params: { teamName: 'web' }, queries: { 'open-issues': { source: 's', name: 'open_issues', params: { teamName: 'team_name' } } } }, { open_issues: { result: [{ id: 1 }] } });
    p.dash.data('open-issues');
    await settle();
    assert.deepEqual(p.asked, [['s', 'open_issues', { team_name: 'web' }]]);
    assert.deepEqual(p.dash.data('open-issues').data, [{ id: 1 }]);
  },
  async 'rows under rows, data or results are rows'() {
    for (const key of ['rows', 'data', 'results']) {
      const p = page(one('q'), { q: { result: { [key]: [{ n: 1 }], total: 1 } } });
      p.dash.data('q');
      await settle();
      assert.deepEqual(p.dash.data('q').data, [{ n: 1 }], key);
      assert.deepEqual(p.dash.data('q').columns, ['n']);
    }
  },
  async 'a query in SQL gives its rows'() {
    const p = page(one('q'), { q: { columns: [{ name: 'n' }], rows: [[1]] } });
    p.dash.data('q');
    await settle();
    assert.deepEqual(p.dash.data('q').data, [{ n: 1 }]);
  },
  async 'a loader gives rows, columns and rows, or a record'() {
    const outs = [[[{ n: 1 }], [{ n: 1 }]], [{ columns: ['n'], rows: [[1]], truncated: true }, [{ n: 1 }]], [{ data: { n: 1 } }, { n: 1 }]];
    for (const [out, want] of outs) {
      const p = page(one('q'), { q: { result: { x: 1 } } });
      p.dash.loader('q', { fn: async ({ answer }) => { assert.deepEqual(answer, { x: 1 }); return out; } });
      p.dash.data('q');
      await settle();
      assert.deepEqual(p.dash.data('q').data, want);
      assert.equal(!!p.dash.data('q').truncated, !!out.truncated);
    }
  },
  async 'a loader that needs another call says so'() {
    for (const fn of [({ call }) => call('next', {}), ({ read, answer }) => read.bigquery(answer)]) {
      const p = page(one('q'), { q: { result: {} } });
      p.dash.loader('q', { fn });
      p.dash.data('q');
      await settle();
      assert.equal(p.dash.data('q').status, 'error');
      assert.match(p.dash.data('q').message, /not in dash-lite/);
    }
  },
  async 'an attached file gives its rows'() {
    const rows = [{ team: 'Web, and more', n: '1,5', note: null }, { team: 'a "b"\nc', n: '2', note: 'x' }];
    const texts = {
      'data/a.csv': 'team,n,note\r\n"Web, and more","1,5",\r\n"a ""b""\nc",2,x\r\n',
      'data/b.csv': 'team;n;note\nWeb, and more;1,5;\n"a ""b""\nc";2;x',
      'data/c.tsv': 'team\tn\tnote\nWeb, and more\t1,5\t\n"a ""b""\nc"\t2\tx\n\n',
    };
    for (const file of Object.keys(texts)) {
      const p = page({ queries: { sales: { file } } }, {}, [], texts);
      assert.equal(p.dash.data('sales').status, 'loading');
      await settle();
      const got = p.dash.data('sales');
      assert.deepEqual([got.status, got.data, got.columns], ['ok', rows, ['team', 'n', 'note']], file);
      assert.deepEqual(p.asked, []);
    }
  },
  async 'what stands between the cells is found by the rows'() {
    const texts = {
      'Dato;"Sales (kr, net)"\n2026-01-01;5': { Dato: '2026-01-01', 'Sales (kr, net)': '5' },
      'Dato;Salg (kr, eks. mva)\n2026-01-01;5': { Dato: '2026-01-01', 'Salg (kr, eks. mva)': '5' },
      'Dato;Salg (kr, eks. mva)\n2026-01-01;5,0': { Dato: '2026-01-01', 'Salg (kr, eks. mva)': '5,0' },
      'a,"b;c"\n1,2': { a: '1', 'b;c': '2' },
      '\n\na;b\r1;2\r': { a: '1', b: '2' },
      'only\n1,2': { only: '1,2' },
    };
    for (const [text, row] of Object.entries(texts)) {
      const p = page({ queries: { a: { file: 'data/a.csv' } } }, {}, [], { 'data/a.csv': text });
      p.dash.data('a');
      await settle();
      assert.deepEqual(p.dash.data('a').data, [row], text);
    }
  },
  async 'an attached file that holds no rows has its columns'() {
    const p = page({ queries: { sales: { file: 'data/a.csv' } } }, {}, [], { 'data/a.csv': 'team,n\n' });
    p.dash.data('sales');
    await settle();
    assert.deepEqual([p.dash.data('sales').data, p.dash.data('sales').columns], [[], ['team', 'n']]);
  },
  async 'an attached JSON file gives its value, and a text its text'() {
    const files = { 'data/a.json': '{"rows":[{"n":1}],"meta":[{"label":"fit.py","value":"x"}]}', 'data/b.txt': 'hello' };
    const p = page({ queries: { a: { file: 'data/a.json' }, b: { file: 'data/b.txt' } } }, {}, [], files);
    p.dash.data('a');
    p.dash.data('b');
    await settle();
    assert.deepEqual([p.dash.data('a').data, p.dash.data('a').meta[0].label], [[{ n: 1 }], 'fit.py']);
    assert.equal(p.dash.data('b').data, 'hello');
  },
  async 'a loader reads an attached file'() {
    const p = page({ queries: { a: { file: 'data/a.csv' } } }, {}, [], { 'data/a.csv': '# made up\nn\n1' });
    p.dash.loader('a', { fn: ({ answer }) => answer.split('\n').slice(2).map((n) => ({ n: Number(n) })) });
    p.dash.data('a');
    await settle();
    assert.deepEqual(p.dash.data('a').data, [{ n: 1 }]);
  },
  async 'an attached file that is not there is an error'() {
    const p = page({ queries: { a: { file: 'data/a.csv' } } }, {}, [], { 'data/a.csv': null });
    p.dash.data('a');
    await settle();
    assert.equal(p.dash.data('a').status, 'error');
    assert.match(p.dash.data('a').message, /data\/a.csv/);
  },
  async 'an answer that is an error is one'() {
    const p = page(one('q'), { q: { result: { error: { message: 'No such team' } } } });
    p.dash.data('q');
    await settle();
    assert.equal(p.dash.data('q').message, 'No such team');
  },
  async 'a drawing that throws stops no other'() {
    const p = page(one('q'), { q: { result: [] } }, ['bad', 'good']);
    p.dash.draw('bad', () => { throw new Error('broken'); });
    p.dash.draw('good', (el) => { el.text = 'drawn'; });
    p.dash.onData(() => { throw new Error('broken too'); });
    await settle();
    assert.equal(p.el.good.text, 'drawn');
    assert.ok(errors.length >= 2);
  },
  async 'a drawing is set up once'() {
    const p = page(one('q'), { q: { result: [] } }, ['chart']);
    const calls = [];
    p.dash.draw('chart', { mount: () => { calls.push('mount'); return 7; }, update: (el, made) => calls.push(made), unmount: () => calls.push('unmount') });
    await settle();
    p.dash.draw('chart');
    await settle();
    assert.deepEqual(calls, ['mount', 7, 7]);
  },
  async 'a part that is shown is drawn'() {
    const p = page(one('q'), { q: { result: [] } }, ['tab']);
    p.el.tab.hidden = true;
    p.dash.draw('tab', (el) => { el.text = 'drawn'; });
    await settle();
    assert.equal(p.el.tab.text, '');
    p.el.tab.hidden = false;
    await settle();
    assert.equal(p.el.tab.text, 'drawn');
  },
  async 'what a drawing shows inside itself is its own'() {
    const p = page(one('q'), { q: { result: [] } }, ['chart']);
    let drawn = 0;
    p.dash.draw('chart', () => { drawn++; });
    await settle();
    const before = drawn;
    const shown = (more) => ({ target: { getAttribute: () => null, matches: () => false, querySelector: () => null, parentElement: { closest: () => null }, ...more }, oldValue: '' });
    // A tooltip, which a chart shows as the pointer moves over it: in the chart, or one beside them all.
    p.seen.changed([shown({ parentElement: { closest: () => p.el.chart } })]);
    p.seen.changed([shown()]);
    await settle();
    assert.equal(drawn, before);
    p.seen.changed([shown({ querySelector: () => p.el.chart })]);
    await settle();
    assert.equal(drawn, before + 1, 'a tab with a chart in it');
  },
  async 'a drawing that hides something is drawn once'() {
    const p = page(one('q'), { q: { result: [] } }, ['list', 'empty']);
    let drawn = 0;
    p.dash.draw('list', () => {
      if (++drawn > 20) throw new Error('drawn for ever');
      p.el.empty.hidden = true;
      p.el.empty.hidden = false;
      p.el.empty.hidden = true;
    });
    await settle();
    assert.ok(drawn < 5, `drawn ${drawn} times`);
  },
  async 'a refresh keeps what it showed until the answer'() {
    let n = 0;
    const p = page(one('q'), { q: () => ({ result: [{ n: ++n }] }) });
    p.dash.data('q');
    await settle();
    p.dash.refresh('q');
    const during = p.dash.data('q');
    assert.deepEqual([during.status, during.refreshing, during.data], ['ok', true, [{ n: 1 }]]);
    await settle();
    assert.deepEqual(p.dash.data('q').data, [{ n: 2 }]);
  },
  async 'a calc follows its inputs and the filters'() {
    const denied = { status: 403, title: 'no' };
    const p = page({ params: { by: 2 }, queries: { a: { source: 's', params: [] }, b: { source: 's', params: [] }, c: { source: 's', params: [] } } }, { a: { result: [{ n: 3 }] }, b: { result: [{ n: 4 }] }, c: denied });
    p.dash.calc('sum', { inputs: ['a', 'b'], fn: (a, b) => (a[0].n + b[0].n) * p.dash.params().by });
    p.dash.calc('none', { inputs: ['a', 'c'], fn: () => 1 });
    assert.deepEqual([p.dash.data('sum').status, p.dash.data('sum').data], ['loading', null]);
    p.dash.data('none');
    await settle();
    assert.deepEqual([p.dash.data('sum').status, p.dash.data('sum').data], ['ok', 14]);
    p.dash.setParams({ by: 1 });
    assert.equal(p.dash.data('sum').data, 7);
    assert.equal(p.dash.data('none').status, 'declined');
  },
  async 'the names a page styles itself with have values'() {
    const { seen, dash } = page(one('q'), {});
    const names = ['color-fg', 'color-fg-muted', 'color-bg', 'color-panel', 'color-border-line', 'color-ok', 'color-warn', 'color-bad',
      'font-anthropic-sans', 'font-anthropic-serif', 'cds-font-weight-medium', 'cds-radius', 'cds-border', 'cds-surface-popover', 'cds-shadow-popover', 'cds-text-secondary',
      'cds-chart-muted', 'cds-chart-status-critical', 'cds-chart-grid', 'cds-chart-axis', 'cds-chart-reference', 'cds-dur-slow', 'cds-ease-out',
      ...['caption', 'body', 'heading', 'title'].map((x) => `cds-font-size-${x}`), ...['xs', 'sm', 'md', 'lg', 'xl'].flatMap((x) => [`cds-gap-${x}`, `cds-pad-${x}`]),
      ...dash.colors.map((c) => c.slice('var(--'.length, -1))];
    for (const name of names) assert.match(seen.style, new RegExp(`--${name}: [^;]+;`), name);
    const [light, dark] = seen.style.split('prefers-color-scheme: dark');
    for (const name of names.filter((n) => n.startsWith('color-') || n.startsWith('dash-'))) {
      assert.ok(light.includes(`--${name}: `) && dark.includes(`--${name}: `), `${name} has a value in both themes`);
    }
  },
  async 'a label past the edge of a chart shows'() {
    assert.match(page(one('q'), {}).seen.style, /^:where\(\[data-draw\]\) svg \{ overflow: visible; \}$/m);
  },
  async 'a look of its own is the one that shows'() {
    const look = {
      light: { ground: '#f3f5f9', text: 'rgb(1 2 3)', good: '#1d7a4c', charts: ['#1d3f77', '#ee6a57'] }, dark: { card: '#000001' },
      corners: '4px', sizes: { title: '2.5rem' }, fonts: { text: "'Instrument Sans', system-ui" },
    };
    const { seen } = page({ ...one('q'), look }, {});
    const last = (text, name) => [...text.matchAll(new RegExp(`--${name}: ([^;]+);`, 'g'))].at(-1)[1];
    const [light, dark] = seen.style.split('prefers-color-scheme: dark');
    assert.deepEqual(['color-bg', 'color-fg', 'color-ok', 'dash-chart-1', 'dash-chart-2', 'cds-radius', 'cds-font-size-title', 'font-anthropic-sans'].map((n) => last(light, n)),
      ['#f3f5f9', 'rgb(1 2 3)', '#1d7a4c', '#1d3f77', '#ee6a57', '4px', '2.5rem', "'Instrument Sans', system-ui"]);
    assert.ok(!dark.includes('#000001'), 'a theme with no ground is left out whole');
  },
  async 'a look with many chart colours has one for each'() {
    const charts = Array.from({ length: 10 }, (_, i) => (i === 8 ? 'nonsense' : `#00000${i}`));
    const { seen, dash } = page({ ...one('q'), look: { light: { ground: '#fff', charts } } }, {});
    assert.equal(dash.colors.length, 10);
    for (const i of [9, 10]) assert.ok(seen.style.includes(`--dash-chart-${i}: #`), `slot ${i}`);
  },
  async 'a look cannot say more than a value'() {
    const bad = 'red; } body { display: none';
    const look = { light: { ground: '#fff', text: bad, muted: 'rgb(0;} body { display: none', charts: [bad] }, corners: bad, sizes: { title: 'calc(1px)' }, fonts: { text: `x', ${bad}`, display: 'url(x)' } };
    const { seen } = page({ ...one('q'), look }, {});
    for (const x of ['display: none', 'calc(', 'url(']) assert.ok(!seen.style.includes(x), x);
  },
  async 'colours given by hand are the ones used'() {
    assert.deepEqual(page({ ...one('q'), colors: ['#123456'] }, {}).dash.colors, ['#123456']);
  },
  async 'a link to a part is in the address'() {
    const p = page(one('q'), { q: { result: [] } });
    p.dash.setLink('teams');
    assert.equal(p.seen.url, '#teams');
    assert.ok(p.dash.colors.length >= 6);
  },
};
for (const [name, run] of Object.entries(tests)) {
  try { await run(); } catch (err) { process.exitCode = 1; console.log(`FAIL ${name}\n${err.stack}`); }
}
