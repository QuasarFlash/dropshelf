const $ = (id) => document.getElementById(id)
const items = [
  [
    'all-hands',
    'All-hands Q&A',
    'Vote on a question or present the live queue.',
    'Team',
    'live database questions votes presenter',
  ],
  [
    'year',
    'Year in review',
    'Explore Bayview’s first million US households.',
    'Stories',
    'annual report films audience California charts',
  ],
  [
    'retro',
    'Team retrospective',
    'Collect ideas, vote and plan the next sprint.',
    'Team',
    'live database board voting sticky notes',
  ],
  [
    'signups',
    'Signups by channel',
    'Find out why TV signups dropped on Friday.',
    'Data',
    'warehouse SQL postgres charts',
  ],
  [
    'map',
    'Architecture explorer',
    'Trace a pairing request across nine services.',
    'Engineering',
    'dependencies graph network map',
  ],
  [
    'photo-wall',
    'Photo wall',
    'Pin a photo or leave a note on the office wall.',
    'Team',
    'assets database live upload slideshow',
  ],
  [
    'incident',
    'Incident room',
    'Replay the outage and try the recovery checklist.',
    'Engineering',
    'live database checklist timeline',
  ],
  [
    'review',
    'Design review',
    'Choose a pairing screen and pin feedback.',
    'Stories',
    'live database voting design comments feedback TV',
  ],
  [
    'deploys',
    'Deploys, last week',
    'See how one request changed a report.',
    'Engineering',
    'versions change request comparison',
  ],
  ['lunch', 'Lunch roulette', 'Spin for a lunch partner in San Francisco.', 'Team', 'pair draw live database'],
  [
    'issues',
    'Issues overview',
    'Check release progress or filter the live tracker.',
    'Data',
    'MCP engineering kanban workload',
  ],
  [
    'quiz',
    'Road trip USA',
    'Play six rounds of US trivia with your team.',
    'Team',
    'quiz trivia QR leaderboard game live database',
  ],
].filter(([id]) => demo.sites[id])
const find = (id) => items.find((r) => r[0] === id)
const tours = [
  {
    title: 'Launch week',
    summary: 'Follow the team working on the launch of the TV app.',
    steps: [
      ['all-hands', 'Vote on Sarah’s question about TV signups.'],
      ['signups', 'Select TV and look at the dip on Dec 4.'],
      ['map', 'Choose Pair TV and inspect the timeout.'],
      ['incident', 'Replay the outage with Arman and Mahshid.'],
      ['review', 'Pick the pairing screen you’d ship next.'],
    ],
  },
  {
    title: 'Team activities',
    summary: 'Open the same drop in a second tab to see your team’s updates as they happen.',
    steps: [
      ['lunch', 'Try the lunch draw with the sample guests.'],
      ['photo-wall', 'Add a note or react to a photo you like.'],
      ['quiz', 'Play six questions on a US road trip.'],
      ['retro', 'Vote on the most useful idea for the next sprint.'],
    ],
  },
  {
    title: 'Reports & data',
    summary: 'See how teams can turn numbers into stories and review the results together.',
    steps: [
      ['year', 'Explore the audience chart and compare states.'],
      ['issues', 'Switch from the sample board to the MCP tracker.'],
      ['signups', 'Compare seven days with the previous week.'],
      ['deploys', 'Switch from v1 to v2 to see the change request in action.'],
    ],
  },
]
  .map((tour) => ({ ...tour, steps: tour.steps.filter(([id]) => find(id)) }))
  .filter((tour) => tour.steps.length)
const base = demo.dashboard
const link = demo.link
const starter = (id) => demo.sites[id] + '/starter.zip'
const invite = find('all-hands')
  ? 'Vote in a live Q&A, explore data, or build your own.'
  : 'Explore the examples or build your own.'
$('summary').textContent =
  'Try ' + items.length + ' interactive drops from Bayview, a fictional streaming company. ' + invite
if (!items.length) {
  $('summary').textContent = 'No other demo drops are available on this instance.'
  for (const selector of ['.start', '.tools', '#empty']) document.querySelector(selector).hidden = true
}
const icon = (key) => '<svg class="icon" aria-hidden="true"><use href="#' + key + '"/></svg>'
const storage = 'bayview-gallery'
let progress = new Set(),
  selected = 'All',
  route = 0
try {
  const state = JSON.parse(localStorage.getItem(storage) || '{}')
  progress = new Set((state.progress || []).filter(find))
  if (Number.isInteger(state.route) && tours[state.route]) route = state.route
} catch {}
function store() {
  try {
    localStorage.setItem(storage, JSON.stringify({ progress: [...progress], route }))
  } catch {}
}
const groups = ['All', 'Team', 'Engineering', 'Data', 'Stories']
const match = (g, row) => g === 'All' || g === row[3]
function render() {
  document
    .querySelectorAll('.tabs button')
    .forEach((btn) => btn.setAttribute('aria-pressed', selected === btn.dataset.name))
  const query = $('search').value.toLowerCase().trim()
  const results = items.filter((r) => match(selected, r) && r.join(' ').toLowerCase().includes(query))
  $('collection').replaceChildren()
  for (const [id, title, desc] of results) {
    const node = document.createElement('article')
    node.className = 'item'
    node.innerHTML =
      '<a target="_top"><span class="pic"><img alt="" width="900" height="563" src="./' +
      id +
      '.webp"></span><h2>' +
      title +
      icon('arrow') +
      '</h2><p>' +
      desc +
      '</p></a>'
    node.querySelector('a').href = link(id)
    $('collection').append(node)
  }
  $('empty').hidden = !!results.length
}
for (const g of groups) {
  if (!items.some((r) => match(g, r))) continue
  const btn = document.createElement('button')
  btn.innerHTML = (g === 'All' ? 'All demos' : g) + ' <small>' + items.filter((r) => match(g, r)).length + '</small>'
  btn.dataset.name = g
  btn.onclick = () => {
    selected = g
    render()
  }
  document.querySelector('.tabs').append(btn)
}
$('search').oninput = render
$('reset').onclick = () => {
  selected = 'All'
  $('search').value = ''
  render()
  $('search').focus()
}
document.addEventListener('keydown', (e) => {
  if (e.key === '/' && !$('guide').open && document.activeElement !== $('search') && !e.metaKey && !e.ctrlKey) {
    e.preventDefault()
    $('search').focus()
  }
})
if (items.length) $('surprise').href = link(items[Math.floor(Math.random() * items.length)][0])
function tourCount() {
  return tours[route].steps.filter(([id]) => progress.has(id)).length
}
function indicator() {
  const done = tourCount(),
    n = tours[route].steps.length
  $('tour').querySelector('span').textContent =
    done === 0 ? 'Take a tour' : done === n ? 'Explore tours' : 'Resume tour'
  $('greeting').textContent = done + ' of ' + n + ' opened'
  $('restart').hidden = done === 0
}
function dialog(view) {
  const guided = view === 'tour'
  $('guide').dataset.view = view
  $('dialogtitle').textContent = guided ? 'Choose a tour' : 'Build your own'
  $('routes').hidden = !guided
  $('kit').hidden = guided
  $('list').hidden = !guided
  $('restart').hidden = true
  $('list').replaceChildren()
  if (guided) indicator()
  else $('greeting').textContent = 'Starter kit'
  $('explain').textContent = guided
    ? tours[route].summary
    : 'Copy a prompt for your connected agent, or download the site and publish it as a new drop.'
  document.querySelectorAll('#routes button').forEach((b, i) => b.setAttribute('aria-pressed', i === route))
  if (guided)
    tours[route].steps.forEach(([id, desc], i) => {
      const el = document.createElement('a')
      el.className = 'step'
      el.href = link(id)
      el.target = '_top'
      el.innerHTML =
        '<strong>' +
        (progress.has(id) ? '✓' : '0' + (i + 1)) +
        '</strong><img src="' +
        id +
        '.webp" alt=""><div>' +
        find(id)[1] +
        '<small>' +
        desc +
        '</small></div>' +
        icon('arrow')
      el.onclick = () => {
        progress.add(id)
        store()
        el.querySelector('strong').textContent = '✓'
        indicator()
      }
      $('list').append(el)
    })
  if (!$('guide').open) $('guide').showModal()
}
for (const [i, tour] of tours.entries()) {
  const btn = document.createElement('button')
  btn.textContent = tour.title
  btn.onclick = () => {
    route = i
    store()
    dialog('tour')
  }
  $('routes').append(btn)
}
$('tour').onclick = () => dialog('tour')
$('close').onclick = () => $('guide').close()
$('guide').onclick = (e) => {
  if (e.target === $('guide')) $('guide').close()
}
$('restart').onclick = () => {
  for (const [id] of tours[route].steps) progress.delete(id)
  store()
  dialog('tour')
}
const drafts = {}
const prompts = fetch('./prompts.json')
  .then((r) => r.json())
  .catch(() => ({}))
for (const [id, title] of items) $('template').add(new Option(title, id))
async function kit() {
  const id = $('template').value,
    [, name, description] = find(id)
  $('preview').src = id + '.webp'
  $('tryit').href = link(id)
  $('kitTitle').textContent = name
  $('kitText').textContent = description
  $('download').href = starter(id)
  $('note').textContent =
    id === 'signups' || id === 'issues'
      ? 'The ZIP requires access to the ' + (id === 'signups' ? 'demo warehouse' : 'demo tracker') + ' connector.'
      : 'The ZIP contains the site and sample content. Visitor data stays here.'
  const all = await prompts
  if (id !== $('template').value) return
  $('prompt').value =
    drafts[id] ?? (all[id] || 'Create a site like ' + name + '.') + ' Publish it to dropshelf at a new address.'
}
$('template').onchange = kit
$('prompt').oninput = () => {
  drafts[$('template').value] = $('prompt').value
}
$('build').onclick = () => {
  kit()
  dialog('build')
}
$('copyPrompt').onclick = async () => {
  const text = $('prompt'),
    button = $('copyPrompt').querySelector('span')
  try {
    await navigator.clipboard.writeText(text.value)
    button.textContent = 'Copied'
  } catch {
    text.focus()
    text.select()
    button.textContent = document.execCommand('copy') ? 'Copied' : 'Press Ctrl/Cmd + C'
  }
  setTimeout(() => (button.textContent = 'Copy prompt'), 2200)
}
if (window.self === window.top) $('dashboard').href = base + '/'
else $('dashboard').remove()
$('agents').href = base + '/docs/agents.md'
$('platform').href = base + '/docs/platform.md'
if (items.length) {
  render()
  indicator()
}
import('/_dropshelf/dropshelf.js')
  .then((m) => m.default.me())
  .then((me) => {
    const first = me.name.trim().split(' ')[0]
    $('user').textContent = first.slice(0, 1).toUpperCase()
    $('user').title = me.name
    $('user').hidden = !first
  })
  .catch(() => {})
