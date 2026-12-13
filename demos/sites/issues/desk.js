import dropshelf from '/_dropshelf/dropshelf.js'
const tracker = dropshelf.connect('demo-tracker')
const $ = (id) => document.getElementById(id)
const states = { open: 'Open', in_progress: 'In progress', closed: 'Closed' }
const rank = { high: 0, medium: 1, low: 2 }
const colors = ['#bdec88', '#85b5ff', '#e9acff', '#ffbb96', '#7cdbc7', '#f7d786']
const sample = [
  [
    'TV-81',
    'Add one-tap retry for West Coast viewers',
    'server',
    'high',
    'open',
    'Arman',
    'Allow a viewer to request a fresh code without leaving the pairing screen. Check repeated attempts on a slow connection.',
  ],
  [
    'TV-80',
    'Revise the QR sign-in guide',
    'docs',
    'medium',
    'open',
    'Mahshid',
    'Show the ten-minute sign-in window and explain what to do if a code expires.',
  ],
  [
    'TV-79',
    'Add Spanish captions for US viewers',
    'web',
    'low',
    'open',
    'Emily',
    'Prepare captions for the recorded launch demo in US English and Spanish.',
  ],
  [
    'TV-78',
    'Test pairing retries in San Jose',
    'web',
    'high',
    'in_progress',
    'Jake',
    'Test the retry button with expired and invalid codes before the next rollout.',
  ],
  [
    'TV-77',
    'Alert on failed US activations',
    'server',
    'medium',
    'in_progress',
    'Arman',
    'Compare the percentage of successful activations with the previous seven days.',
  ],
  [
    'TV-76',
    'Write up Friday’s incident',
    'docs',
    'medium',
    'in_progress',
    'Sarah',
    'Document how the shortened pairing window affected West Coast signups and how the San Francisco team rolled it back.',
  ],
  [
    'TV-75',
    'Restore the ten-minute pairing window',
    'server',
    'high',
    'closed',
    'Mike',
    'On Friday, Dec 4, 2026 at 9:12 AM PT, a release shortened the pairing timeout from 600 seconds to 60. The San Francisco team rolled back at 9:42 AM PT and monitored recovery for 22 minutes. By 10:04 AM PT the service was stable.',
  ],
  [
    'TV-74',
    'Add TV to the signup report',
    'web',
    'medium',
    'closed',
    'Emily',
    'Break out the TV channel and annotate the signup dip on Friday.',
  ],
  [
    'TV-73',
    'Record the first-run experience',
    'docs',
    'low',
    'closed',
    'Mahshid',
    'Capture a walkthrough of the onboarding flow from the living room.',
  ],
  ['TV-72', 'Cache device profiles', 'server', 'medium', 'closed', 'Mike', 'Reduce the startup time on older TV sets.'],
  [
    'TV-71',
    'Check remote navigation',
    'web',
    'medium',
    'closed',
    'Jake',
    'Verify the focus outline and keyboard order.',
  ],
].map(([id, title, team, priority, status, assignee, description]) => ({
  id,
  title,
  team,
  priority,
  status,
  assignee,
  description,
  updated: '2026-12-04',
}))
const el = (tag, cls = '', text = '') =>
  Object.assign(document.createElement(tag), { className: cls, textContent: text })
const cap = (value) => String(value).charAt(0).toUpperCase() + String(value).slice(1)
const status = (s) => {
  const x = el('span', 'state ' + s)
  x.title = states[s]
  x.setAttribute('aria-label', states[s])
  return x
}
let story = !['#tracker', '#mcp'].includes(location.hash),
  view = 'board',
  all = [],
  subset = [],
  ready = false,
  request = 0,
  timer
const params = new URLSearchParams(location.search)
if (params.get('view') === 'list') view = 'list'
for (const id of ['team', 'status', 'priority'])
  if ([...$(id).options].some((o) => o.value === params.get(id))) $(id).value = params.get(id)
$('term').value = params.get('q') || ''
function address() {
  const url = new URL(location.href)
  for (const [k, v] of Object.entries({
    team: $('team').value,
    status: $('status').value,
    priority: $('priority').value,
    view,
    q: $('term').value,
  })) {
    if (!v || (v === 'all' && k !== 'q') || (k === 'view' && v === 'board')) url.searchParams.delete(k)
    else url.searchParams.set(k, v)
  }
  url.hash = story ? '' : 'mcp'
  history.replaceState(null, '', url)
}
function summary() {
  const closed = all.filter((i) => i.status === 'closed').length
  const overdue = all.filter((i) => i.priority === 'high' && i.status !== 'closed')
  const ratio = closed / Math.max(1, all.length)
  $('closed').replaceChildren(String(closed), el('small', '', ' / ' + all.length))
  $('pct').textContent = Math.round(ratio * 100) + '%'
  $('ring').replaceChildren()
  for (let i = 0; i < 60; i++) {
    const tick = document.createElementNS('http://www.w3.org/2000/svg', 'path')
    tick.setAttribute('d', 'M0 -52V-65')
    tick.setAttribute('stroke', i < Math.round(60 * ratio) ? 'var(--accent)' : '#3d5550')
    tick.setAttribute('stroke-width', '3.2')
    tick.setAttribute('transform', 'rotate(' + i * 6 + ')')
    $('ring').append(tick)
  }
  $('state').textContent = overdue.length ? 'At risk' : all.length ? 'On track' : 'No issues'
  $('critical').classList.toggle('ready', !overdue.length)
  $('critical').disabled = !all.length
  $('critical').title = 'Filter to high priority issues'
  $('reason').textContent = overdue.length
    ? overdue.length +
      ' high priority ' +
      (overdue.length === 1 ? 'issue still needs' : 'issues still need') +
      ' attention.'
    : 'No high priority issues remain open.'
  $('teams').replaceChildren()
  ;['web', 'server', 'docs'].forEach((t, n) => {
    const team = all.filter((i) => i.team === t)
    const count = team.filter((i) => i.status !== 'closed').length
    const row = el('button', 'teamRow', cap(t))
    row.dataset.team = t
    row.title = 'Filter by ' + cap(t)
    row.onclick = () => {
      $('team').value = $('team').value === t ? 'all' : t
      load(false)
    }
    const meter = el('div', 'meter')
    meter.style.setProperty('--fill', colors[n])
    for (let j = 0; j < 24; j++)
      meter.append(el('i', j < Math.round((24 * count) / Math.max(1, team.length)) ? 'active' : ''))
    row.append(meter, el('b', '', count + ' / ' + team.length))
    $('teams').append(row)
  })
}
function person(name) {
  const p = el('span', 'person')
  const a = el('span', 'avatar', name.slice(0, 1).toUpperCase())
  a.style.setProperty('--fill', colors[(name.charCodeAt(0) || 0) % colors.length])
  p.append(a, document.createTextNode(name))
  return p
}
function priority(value) {
  const p = el('span', 'priority ' + value)
  const bars = el('span', 'bars')
  bars.append(el('i'), el('i'), el('i'))
  p.append(bars, document.createTextNode(cap(value)))
  return p
}
function detail(i) {
  $('code').textContent = i.id
  $('issueTitle').textContent = i.title
  $('description').textContent = i.description || ''
  $('description').hidden = !i.description
  $('properties').replaceChildren()
  for (const [k, v] of Object.entries({
    Status: [status(i.status), states[i.status]],
    Priority: [priority(i.priority)],
    Team: [cap(i.team)],
    Assignee: [person(i.assignee)],
    Updated: [
      new Date(i.updated + 'T12:00:00Z').toLocaleDateString('en-US', {
        timeZone: 'America/Los_Angeles',
        day: 'numeric',
        month: 'short',
        year: 'numeric',
      }),
    ],
    Source: [story ? 'Bayview TV sample' : 'demo-tracker · MCP'],
  })) {
    const dd = el('dd')
    dd.append(...v)
    $('properties').append(el('dt', '', k), dd)
  }
  $('links').replaceChildren()
  if (story) {
    for (const [slug, text] of [
      ['incident', 'Replay Friday’s incident ↗'],
      ['signups', 'Explore signups ↗'],
    ]) {
      if (!demo.sites[slug]) continue
      const a = el('a', '', text)
      a.target = '_top'
      a.href = demo.link(slug)
      $('links').append(a)
    }
  }
  $('detail').showModal()
}
function issue(i) {
  const card = el('button', 'issue')
  card.type = 'button'
  const title = el('div', 'issueTitle', i.title)
  const team = el('span', 'team', cap(i.team))
  card.onclick = () => detail(i)
  if (view === 'board') {
    const meta = el('div', 'issueMeta', i.id)
    const foot = el('div', 'issueFoot')
    meta.append(priority(i.priority))
    foot.append(team, person(i.assignee))
    card.append(meta, title, foot)
  } else
    card.append(status(i.status), el('span', 'issueMeta', i.id), title, team, priority(i.priority), person(i.assignee))
  return card
}
function draw() {
  address()
  const term = $('term').value.trim().toLowerCase()
  const items = subset
    .filter(
      (i) =>
        ($('priority').value === 'all' || i.priority === $('priority').value) &&
        [i.id, i.title, i.assignee, i.team].join(' ').toLowerCase().includes(term),
    )
    .sort((a, b) => rank[a.priority] - rank[b.priority] || String(b.updated).localeCompare(String(a.updated)))
  const out = $('results')
  out.className = view
  out.replaceChildren()
  for (const id of ['board', 'list']) $(id).setAttribute('aria-pressed', String(id === view))
  for (const row of document.querySelectorAll('.teamRow'))
    row.classList.toggle('selected', row.dataset.team === $('team').value)
  $('matches').textContent = items.length + ' of ' + all.length + ' issues'
  $('filterNote').hidden = !term && ['team', 'status', 'priority'].every((id) => $(id).value === 'all')
  if (!items.length) {
    out.append(el('p', 'empty', 'No matching issues.'))
    return
  }
  if (view === 'list') out.append(...items.map(issue))
  else
    for (const [key, label] of Object.entries(states)) {
      const lane = el('section', 'lane')
      const rows = items.filter((i) => i.status === key)
      const heading = el('h3')
      heading.append(status(key), label, el('span', 'num', rows.length))
      lane.append(heading, ...rows.map(issue))
      if (!rows.length) lane.append(el('div', 'empty', 'No issues'))
      out.append(lane)
    }
}
async function load(full = true) {
  const current = ++request
  const filter = { team: $('team').value, status: $('status').value }
  $('results').setAttribute('aria-busy', 'true')
  $('tracker').setAttribute('aria-pressed', String(!story))
  $('story').setAttribute('aria-pressed', String(story))
  $('refresh').hidden = story
  $('refresh').disabled = true
  if (!story) $('synced').textContent = 'Reading the tracker…'
  try {
    if (story) {
      all = sample
      subset = all.filter((i) => Object.entries(filter).every(([k, v]) => v === 'all' || v === i[k]))
      $('synced').textContent = 'San Francisco, CA · Dec 4, 2026'
    } else {
      const filtered = filter.team !== 'all' || filter.status !== 'all'
      const [overall, filteredData] = await Promise.all([
        full || !ready || !filtered ? tracker.run('issues', { status: 'all', team: 'all' }) : null,
        filtered ? tracker.run('issues', filter) : null,
      ])
      if (current !== request) return
      if (overall) all = overall.result.issues
      subset = filteredData ? filteredData.result.issues : all
      ready = true
      $('synced').textContent =
        'MCP · ' +
        new Date((filteredData || overall).fetchedAt).toLocaleString('en-US', {
          timeZone: 'America/Los_Angeles',
          day: 'numeric',
          month: 'short',
          hour: 'numeric',
          minute: '2-digit',
          hour12: true,
        }) +
        ' PT'
    }
    $('error').hidden = true
    summary()
    draw()
  } catch (e) {
    if (current !== request) return
    if (story) throw e
    story = true
    ready = false
    await load()
    $('error').hidden = false
    $('error').textContent = 'We couldn’t read the tracker. Showing the TV launch sample. Choose MCP tracker to retry.'
  } finally {
    if (current === request) {
      $('results').setAttribute('aria-busy', 'false')
      $('refresh').disabled = false
    }
  }
}
function reset(high = false) {
  for (const id of ['team', 'status', 'priority']) $(id).value = 'all'
  $('term').value = ''
  if (high) $('priority').value = 'high'
}
$('reset').onclick = () => {
  reset()
  load(false)
}
$('critical').onclick = () => {
  reset(true)
  load(false)
}
$('term').oninput = draw
$('priority').onchange = draw
$('team').onchange = $('status').onchange = () => load(false)
$('refresh').onclick = () => load()
for (const id of ['board', 'list'])
  $(id).onclick = () => {
    view = id
    draw()
  }
for (const id of ['story', 'tracker'])
  $(id).onclick = () => {
    story = id === 'story'
    reset()
    load()
  }
$('share').onclick = async () => {
  try {
    await navigator.clipboard.writeText(location.href)
    $('toast').hidden = false
    clearTimeout(timer)
    timer = setTimeout(() => ($('toast').hidden = true), 1700)
  } catch {
    prompt('Copy this link', location.href)
  }
}
$('detail').onclick = (e) => {
  if (e.target === $('detail') && e.target === e.currentTarget) {
    const r = e.target.getBoundingClientRect()
    if (e.clientX < r.left || e.clientY < r.top || e.clientX > r.right || e.clientY > r.bottom) e.target.close()
  }
}
addEventListener('hashchange', () => {
  story = !['#tracker', '#mcp'].includes(location.hash)
  load()
})
await load()
