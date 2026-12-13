const get = (id) => document.getElementById(id)
const ns = 'http://www.w3.org/2000/svg'
const svg = (name) => document.createElementNS(ns, name)
const service = (id, name, team, x, y, icon, detail, tech, calls, latency) => ({
  id,
  name,
  team,
  x,
  y,
  icon,
  detail,
  tech,
  calls,
  latency,
})
const services = [
  service(
    'tv',
    'TV app',
    'Emily',
    1,
    1,
    '<rect x="2" y="5" width="20" height="14" rx="2"/><path d="m8 22 1-3m6 0 1 3M9 1l3 4 3-4"/>',
    'Shows a linking code and polls for a paired session. A linked TV can request a stream.',
    'tvOS · Swift',
    ['edge'],
    [145, 163, 157, 140],
  ),
  service(
    'mobile',
    'Mobile web',
    'Mike',
    1,
    3,
    '<rect x="5.5" y="2" width="13" height="20" rx="3"/><path d="M11 18h2"/>',
    'The viewer signs in here, then types the code from their TV. The web app submits both pieces of information to the gateway.',
    'TypeScript',
    ['edge'],
    [161, 195, 163, 156],
  ),
  service(
    'edge',
    'API gateway',
    'Jake',
    2,
    2,
    '<path d="m12 2 10 5-10 5L2 7zM2 12l10 5 10-5M2 17l10 5 10-5"/>',
    'Receives requests from both devices. It verifies the viewer’s session and routes code checks to the pairing service.',
    'Envoy · HTTP/2',
    ['auth', 'pair', 'stream'],
    [92, 115, 98, 88],
  ),
  service(
    'auth',
    'Identity',
    'Sarah',
    3,
    1,
    '<path d="M12 2 3 6v6q1 6 9 10 8-4 9-10V6zM8 12l3 3 5-6"/>',
    'Verifies the viewer’s identity before a pairing request or playback can begin. The account store supplies the subscription status.',
    'Go · OIDC',
    ['accounts'],
    [42, 48, 45, 42],
  ),
  service(
    'pair',
    'TV pairing',
    'Arman',
    3,
    2,
    '<path d="m9 15 6-6m-5-3 2-2a5.65 5.65 0 0 1 8 8l-3 3m-3 3-2 2a5.65 5.65 0 0 1-8-8l3-3"/>',
    'Issues a six-digit code and sets its lifetime in the session cache. Once confirmed, the code links the TV to the viewer’s account.',
    'Go · gRPC',
    ['cache'],
    [26, 38, 28, 25],
  ),
  service(
    'stream',
    'Playback',
    'Mahshid',
    3,
    3,
    '<circle cx="12" cy="12" r="10"/><path d="M10 7.5v9l7-4.5z"/>',
    'Checks the linked account and selects a stream. Requests for new streams continue to work on already paired TVs.',
    'Go · HLS',
    ['cdn'],
    [118, 120, 119, 119],
  ),
  service(
    'accounts',
    'Accounts',
    'Sarah',
    4,
    1,
    '<ellipse cx="12" cy="5" rx="9" ry="3"/><path d="M3 5v14a9 3 0 0 0 18 0V5M3 12a9 3 0 0 0 18 0"/>',
    'Stores viewer profiles, regions and subscriptions. The identity service reads these records for each new sign-in.',
    'PostgreSQL',
    [],
    [11, 13, 12, 10],
  ),
  service(
    'cache',
    'Sessions',
    'Arman',
    4,
    2,
    '<rect x="5" y="5" width="14" height="14" rx="2"/><rect x="9" y="9" width="6" height="6" rx="1"/><path d="M9 2v3m6-3v3M9 19v3m6-3v3M2 9h3m-3 6h3m14-6h3m-3 6h3"/>',
    'Keeps short-lived pairing codes in memory. The TV pairing service sets the expiration time when each code is created.',
    'Redis · TTL',
    [],
    [3, 4, 3, 3],
  ),
  service(
    'cdn',
    'Delivery',
    'Mahshid',
    4,
    3,
    '<circle cx="12" cy="12" r="10"/><ellipse cx="12" cy="12" rx="4.5" ry="10"/><path d="M2 12h20"/>',
    'Caches stream manifests and video segments near viewers. Existing playback is independent of the pairing service.',
    'CDN · HLS',
    [],
    [65, 68, 66, 66],
  ),
]
const byId = Object.fromEntries(services.map((s) => [s.id, s]))
const journeys = {
  all: services.map((s) => s.id),
  pair: ['tv', 'mobile', 'edge', 'auth', 'pair', 'accounts', 'cache'],
  play: ['tv', 'edge', 'auth', 'accounts', 'stream', 'cdn'],
}
const events = [
  ['9:00 AM', 'Before the release, viewers have ten minutes to enter the code on their phones.'],
  ['9:12 AM', 'A release cuts the code lifetime from 600 to 60 seconds. Many viewers run out of time.'],
  ['9:42 AM', 'Rollback restores the ten-minute lifetime for new codes. The team monitors pairing.'],
  ['10:04 AM', 'After 22 minutes without another spike in expired codes, the team closes the incident.'],
]
let active = byId.pair,
  journey = 'all',
  tick = 1,
  timer,
  paused = false
const network = get('network')
const phone = matchMedia('(max-width:600px)')
function affected(s) {
  return tick === 1 && s === byId.pair
}
function visible(s) {
  return journeys[journey].includes(s.id)
}
function choose(s) {
  active = s
  if (!visible(s)) journey = 'all'
  draw()
}
for (const s of services) {
  s.incoming = services.filter((n) => n.calls.includes(s.id))
  s.btn = document.createElement('button')
  s.btn.className = 'node'
  s.btn.id = s.id
  s.btn.innerHTML =
    '<span class="icon"><svg aria-hidden="true" viewBox="0 0 24 24">' +
    s.icon +
    '</svg></span><span class="label">' +
    s.name +
    '<span class="meta"></span></span>'
  s.btn.onclick = () => choose(s)
  network.append(s.btn)
}
function curves() {
  const { width, height } = network.getBoundingClientRect()
  if (!width) return
  for (const s of services) {
    const first = (s.x - 0.5) / 4
    const second = (s.y - 0.5) / 3
    s.cx = width * (phone.matches ? second : first)
    s.cy = height * (phone.matches ? first : second) - 13
    s.btn.style.left = s.cx + 'px'
    s.btn.style.top = s.cy + 'px'
  }
  const links = get('links')
  links.replaceChildren()
  for (const s of services)
    for (const id of s.calls) {
      const d = byId[id],
        r = d.btn.offsetHeight / 2 + 6
      const group = svg('g')
      group.setAttribute('class', !visible(s) || !visible(d) ? 'dim' : '')
      const x1 = s.cx,
        y1 = s.cy,
        x2 = d.cx - (phone.matches ? 0 : r),
        y2 = d.cy - (phone.matches ? r : 0)
      const mx = (x1 + d.cx) / 2,
        my = (y1 + d.cy) / 2
      const path = svg('path')
      path.setAttribute(
        'd',
        'M' +
          x1 +
          ' ' +
          y1 +
          (phone.matches
            ? ' C' + x1 + ' ' + my + ' ' + x2 + ' ' + my + ' ' + x2 + ' ' + y2
            : ' C' + mx + ' ' + y1 + ' ' + mx + ' ' + y2 + ' ' + x2 + ' ' + y2),
      )
      const cls = 'link' + (affected(s) || affected(d) ? ' warn' : '')
      path.setAttribute('class', cls)
      const pulse = path.cloneNode()
      pulse.setAttribute('class', cls + ' pulse')
      path.setAttribute('marker-end', 'url(#direction)')
      group.append(path)
      if (visible(s) && visible(d)) group.append(pulse)
      links.append(group)
    }
}
function detail() {
  const s = active
  const ttl = tick === 1 ? '60 s' : '600 s'
  const metrics = [
    ['Maintainer', s.team],
    ['Stack', s.tech],
    ['P95 latency', s.latency[tick] + ' ms'],
  ]
  if ([byId.pair, byId.cache].includes(s)) metrics.push(['Code lifetime', ttl])
  get('detail').innerHTML =
    '<div class="overline">Service inspector</div><h2>' +
    s.name +
    '</h2>' +
    (affected(s) ? '<div class="health warn">Codes expiring early</div>' : '<div class="health">Healthy</div>') +
    '<p>' +
    s.detail +
    '</p><dl>' +
    metrics.map(([k, v]) => '<dt>' + k + '</dt><dd>' + v + '</dd>').join('') +
    '</dl>'
  const deps = get('depends')
  deps.replaceChildren()
  for (const [label, items] of [
    ['Calls', s.calls.map((id) => byId[id])],
    ['Called by', s.incoming],
  ]) {
    if (!items.length) continue
    const box = document.createElement('div')
    box.className = 'links'
    box.innerHTML = '<b>' + label + '</b>'
    items.forEach((n) => {
      const btn = document.createElement('button')
      btn.innerHTML = n.name + '<span aria-hidden="true">→</span>'
      btn.onclick = () => {
        choose(n)
        n.btn.focus({ preventScroll: true })
      }
      box.append(btn)
    })
    deps.append(box)
  }
}
function draw() {
  for (const s of services) {
    s.btn.classList.toggle('warn', affected(s))
    s.btn.classList.toggle('dim', !visible(s))
    s.btn.setAttribute('aria-pressed', s === active)
    s.btn.querySelector('.meta').textContent = affected(s) ? '60 s timeout' : s.latency[tick] + ' ms'
  }
  for (const b of document.querySelectorAll('[data-journey]'))
    b.setAttribute('aria-pressed', b.dataset.journey === journey)
  ;[...get('times').children].forEach((b, i) => b.setAttribute('aria-pressed', i === tick))
  get('event').textContent = events[tick][1]
  detail()
  curves()
}
for (const b of document.querySelectorAll('[data-journey]'))
  b.onclick = () => {
    journey = b.dataset.journey
    choose(journey === 'play' ? byId.stream : byId.pair)
  }
function stop(resume = false) {
  paused = resume
  clearInterval(timer)
  timer = null
  get('play').setAttribute('aria-label', paused ? 'Resume replay' : 'Replay incident')
  get('play').title = paused ? 'Resume replay' : 'Replay incident'
  get('play').querySelector('path').setAttribute('d', 'M6 3v18l15-9z')
}
events.forEach(([time], i) => {
  const b = document.createElement('button')
  b.textContent = time
  b.title = time + ' PT'
  b.onclick = () => {
    stop()
    tick = i
    choose(byId.pair)
  }
  get('times').append(b)
})
get('play').onclick = () => {
  if (timer) return stop(true)
  if (!paused) tick = 0
  paused = false
  journey = 'pair'
  choose(byId.pair)
  get('play').setAttribute('aria-label', 'Pause replay')
  get('play').title = 'Pause replay'
  get('play').querySelector('path').setAttribute('d', 'M5 4h5v16H5zM14 4h5v16h-5z')
  timer = setInterval(() => {
    tick++
    draw()
    if (tick === events.length - 1) stop()
  }, 4400)
}
get('home').onclick = (e) => {
  e.preventDefault()
  stop()
  tick = 1
  journey = 'all'
  choose(byId.pair)
}
new ResizeObserver(curves).observe(network)
draw()
