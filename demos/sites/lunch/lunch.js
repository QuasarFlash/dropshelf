import { $, node, live, me, people, join, action } from './room.js'
const seed = ['Sarah', 'Arman', 'Mahshid', 'Jake', 'Emily', 'Mike']
const places = [
  'Mission tacos',
  'North Beach pizza',
  'Pier 39 chowder',
  'SoMa burgers',
  'Sunset burritos',
  'Chinatown noodles',
]
const topics = [
  'What do you reach for as a late-night snack?',
  'What show would you recommend to a friend?',
  'What’s your ideal California road trip?',
  'Which movie could you watch every year?',
  'What’s your go-to spot in the city?',
  'Which song starts your road trip playlist?',
]
const shades = ['#ffd971', '#f9ad91', '#bcded2', '#fff5d8', '#ffa88d', '#afd8c2', '#ffdf78', '#f6c7a7']
const icons = [
  '<path fill="#f2b84d" d="M-25-28Q0-39 25-28L0 33Z"/><path d="M-29-28Q0-42 29-28l-5 9q-24-9-48 0z" fill="#dc8f4a"/><g fill="#e95332"><circle cx="-8" cy="-11" r="6"/><circle cx="10" cy="-8" r="5"/><circle cy="9" r="5"/></g>',
  '<path fill="#fff8ef" d="M-34 0q0-27 24-27 13-12 27 2 22 5 14 25 5 22-17 24-20 14-31 1Q-40 20-34 0Z"/><circle r="17" fill="#feb32c"/><path d="M-9-4q2-6 9-6" stroke="white" fill="none"/>',
  '<path fill="#ff7445" d="M-30-6Q-28-28 0-23q29-6 31 21 0 29-30 29-31 0-31-33Z"/><path d="m0-21-15-9 5 11-9 4 15 1 4 9 2-11 15 1-8-6 5-9z" fill="#419d67"/><path d="M-21-7q5-3 8-2" stroke="white"/>',
  '<path d="M-26 6h52v9Q23 31-22 23L-26 13Z" fill="#eda750"/><rect x="-29" y="-5" width="58" height="17" rx="8" fill="#80553c"/><path d="M-27 0q5 10 13 1 12 10 28 0 7 10 14-3v-6h-55Z" fill="#9dcb51"/><path d="M-27-7Q-26-29 0-27q26 0 27 20Z" fill="#efad4c"/><path d="M-12-16h1m13-3h1m10 5h1"/>',
  '<path fill="#9cce74" d="M-21-2Q-13-35 0-35 15-35 23-2q16 33-23 34-39-3-21-34Z"/><circle r="14" cy="9" fill="#ba734d"/><path d="M-7 6q2-4 7-4" stroke="#fff6d1" fill="none"/>',
  '<path d="M-33 0q0 30 33 30T33 0Z" fill="#85ba74"/><path d="M-28 0q0 23 28 23T28 0Z" fill="#ff7051"/><path d="M-15 8v1M0 15v1M15 8v1M0 6v1"/>',
]
const ns = 'http://www.w3.org/2000/svg'
const svg = (tag, attrs = {}) => {
  const el = document.createElementNS(ns, tag)
  for (const key in attrs) el.setAttribute(key, String(attrs[key]))
  return el
}
function plate(entries) {
  const shape = svg('svg', { viewBox: '-252 -252 504 504', 'aria-hidden': 'true' })
  const step = 360 / entries.length,
    angle = Math.PI / entries.length
  const x = 250 * Math.sin(angle),
    y = -250 * Math.cos(angle)
  entries.forEach(({ name }, i) => {
    const piece = svg('g', {
      transform: 'rotate(' + i * step + ')',
      stroke: '#153f36',
      'stroke-width': 2.8,
      'stroke-linejoin': 'round',
      'stroke-linecap': 'round',
    })
    piece.append(
      svg('path', {
        d: 'M0 0 L' + -x + ' ' + y + ' A250 250 0 0 1 ' + x + ' ' + y + 'Z',
        fill: shades[i % shades.length],
      }),
    )
    const icon = svg('g', { transform: 'translate(0,-125) scale(' + Math.min(1.18, 8 / entries.length) + ')' })
    // All artwork comes from the fixed list above. Names are plain text.
    icon.innerHTML = icons[i % icons.length]
    const label = svg('text', {
      x: 0,
      y: -187,
      stroke: 'none',
      'text-anchor': 'middle',
      fill: '#153f36',
      'font-size': Math.min(29, 240 / entries.length),
      'font-weight': 665,
    })
    label.textContent = name.length > 9 ? name.slice(0, 8) + '…' : name
    piece.append(icon, label)
    shape.append(piece)
  })
  $('plate').replaceChildren(shape)
}
const localDate = new Date()
const timeZone = 'America/Los_Angeles'
function dayKey(date) {
  const parts = new Intl.DateTimeFormat('en-US', {
    timeZone,
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).formatToParts(date)
  const fields = Object.fromEntries(parts.map(({ type, value }) => [type, value]))
  return [fields.year, fields.month, fields.day].join('-')
}
const today = dayKey(localDate)
$('date').textContent = localDate.toLocaleDateString('en-US', {
  timeZone,
  weekday: 'short',
  day: 'numeric',
  month: 'short',
})
const guests = live('guests')
let members = [],
  rotation = 0,
  lastKey = '',
  busy = false,
  ready = false,
  first = true,
  timer
const nameOf = (id) => (id === me.id ? 'You' : id.startsWith('demo-') ? id.slice(5) : people.get(id) || 'Teammate')
function groups(pool, seed) {
  const order = pool.slice().sort()
  let n = seed
  for (let i = order.length - 1; i > 0; i--) {
    n = (Math.imul(1664525, n) + 1013904223) >>> 0
    const j = n % (i + 1)
    ;[order[i], order[j]] = [order[j], order[i]]
  }
  const result = []
  while (order.length) result.push(order.splice(0, order.length === 3 ? 3 : 2))
  return result
}
function draw() {
  const ids = members.map((d) => d.id)
  const joined = ids.includes(me.id)
  const pool = ids.length >= 2 ? ids : [...ids, ...seed.map((name) => 'demo-' + name)]
  const inDraw = members.filter((d) => d.draw > 0).sort((a, b) => b.rev - a.rev)[0]
  const current = inDraw?.draw
  const tables = current ? groups(pool, current) : []
  const mine = tables.find((t) => t.includes(me.id))
  const targets = mine?.filter((id) => id !== me.id)
  const others = pool.filter((id) => id !== me.id)
  $('pool').textContent = pool.length + ' at the table   /   ' + (ids.length >= 2 ? 'Live draw' : 'Practice draw')
  $('summary').textContent = ids.length >= 2 ? 'Live team draw' : 'Practice with six demo guests'
  $('guestrows').replaceChildren()
  for (const [idx, group] of (current ? tables : pool.map((p) => [p])).entries()) {
    const row = node('div', 'person')
    row.append(
      node('strong', '', group.map(nameOf).join(' + ')),
      node('span', '', current ? 'Table ' + (idx + 1) : group[0].startsWith('demo-') ? 'Demo' : 'Joined'),
    )
    $('guestrows').append(row)
  }
  const wheel =
    others.length > 8
      ? [targets?.[0] || others[0], ...others.filter((id) => id !== (targets?.[0] || others[0])).slice(0, 7)]
      : others
  if (wheel.length === 1) wheel.push(wheel[0], wheel[0], wheel[0], wheel[0], wheel[0])
  if (wheel.length === 2) wheel.push(...wheel, ...wheel)
  if (wheel.length === 3) wheel.push(...wheel)
  plate(wheel.map((id) => ({ name: nameOf(id) })))
  const key = current && mine ? current + '-' + pool.slice().sort().join(',') : ''
  const rotating = !first && key && key !== lastKey && !matchMedia('(prefers-reduced-motion:reduce)').matches
  if (key !== lastKey) {
    const offset = mine ? (360 - (360 * wheel.indexOf(targets[0])) / wheel.length) % 360 : 0
    rotation += (rotating ? 1080 : 0) + ((offset - (rotation % 360) + 360) % 360)
    $('plate').style.transform = 'rotate(' + rotation + 'deg)'
  }
  first = false
  lastKey = key
  $('join').textContent = joined ? 'Leave the table' : 'Join without spinning'
  $('info').textContent =
    ids.length < 2
      ? 'Try it with six demo guests. When two teammates join, the draw switches to real people.'
      : 'The table updates for everyone. Joining or leaving reshuffles pairs. Odd numbers make one trio.'
  function receipt() {
    $('order').replaceChildren()
    if (mine) {
      const venue = (current + tables.indexOf(mine)) % places.length
      $('order').append(
        node('div', 'label', 'Your lunch ' + (targets.length > 1 ? 'trio' : 'partner') + '  /  ' + places[venue]),
        node('div', 'match', targets.map(nameOf).join(' & ')),
        node('p', 'topic', '“' + topics[(venue + 2) % topics.length] + '”'),
      )
    } else {
      $('order').append(
        node('div', 'match', joined ? 'Your seat is saved.' : 'Who’s for lunch?'),
        node(
          'p',
          '',
          joined
            ? 'Spin now or let someone else go first.'
            : 'Find a lunch buddy, a local spot, and something to talk about.',
        ),
      )
    }
    $('spin-label').textContent = mine ? 'Reshuffle the table' : joined ? 'Spin the wheel' : 'Join and spin'
    $('spin').disabled = $('join').disabled = busy
    document.querySelector('.stamp').classList.remove('active')
  }
  if (rotating) {
    clearTimeout(timer)
    document.querySelector('.stamp').classList.add('active')
    $('spin').disabled = $('join').disabled = true
    $('spin-label').textContent = 'Spinning…'
    $('order').replaceChildren(node('div', 'match', 'Round we go…'), node('p', '', 'Drawing today’s lunch partners.'))
    timer = setTimeout(() => {
      timer = null
      draw()
    }, 2770)
  } else if (!timer || !mine) {
    clearTimeout(timer)
    timer = null
    receipt()
  }
  ready = true
}
async function update(spin) {
  if (!ready || busy || timer) return
  if (dayKey(new Date()) !== today) {
    location.reload()
    return
  }
  busy = true
  $('spin').disabled = $('join').disabled = true
  try {
    const joined = members.some((d) => d.id === me.id)
    if (!spin && joined) {
      await guests.delete(me.id)
      members = members.filter((d) => d.id !== me.id)
    } else {
      let draw = 0
      if (spin) {
        const pool = members
          .map((d) => d.id)
          .filter((id) => id !== me.id)
          .concat(me.id)
        if (pool.length === 1) pool.push(...seed.map((name) => 'demo-' + name))
        const current = members.filter((d) => d.draw > 0).sort((a, b) => b.rev - a.rev)[0]?.draw
        const partner = (n) =>
          groups(pool, n)
            .find((group) => group.includes(me.id))
            .find((id) => id !== me.id)
        for (let i = 0; i < 20; i++) {
          draw = 1 + Math.floor(Math.random() * 1e8)
          if (!current || pool.length < 4 || partner(draw) !== partner(current)) break
        }
      }
      const saved = await guests.put(me.id, { date: today, draw })
      members = members.filter((d) => d.id !== me.id).concat(saved)
    }
  } finally {
    busy = false
    if (!timer) draw()
  }
}
$('join').onclick = action(() => update(false))
$('spin').onclick = action(() => update(true))
$('list').onclick = () => $('guestlist').showModal()
await join(
  [{ collection: guests, personal: true, consume: (docs) => (members = docs.filter((d) => d.date === today)) }],
  draw,
)
