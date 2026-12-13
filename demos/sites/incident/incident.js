import dropshelf from '/_dropshelf/dropshelf.js'
const $ = (id) => document.getElementById(id)
const frames = [
  ['9:00 AM', 0.3, 'Normal', 'Baseline. Viewers have ten minutes to pair their TVs.'],
  ['9:12 AM', 38.7, 'Degraded', 'A release cuts code lifetime to one minute. Pairing failures spike.'],
  ['9:42 AM', 4.2, 'Recovering', 'The rollback restores the ten-minute window. The team is checking older TVs.'],
  ['10:04 AM', 0.4, 'Recovered', 'Pairing has been stable for 22 minutes. The incident lasted 52 minutes.'],
]
let timer,
  index = 1
function pause() {
  clearInterval(timer)
  timer = null
  $('replay').textContent = '▶  Replay incident'
}
function frame(i) {
  index = i
  const [time, rate, state, detail] = frames[i]
  $('rate').textContent = rate + '%'
  $('period').textContent = state + ' · ' + time
  $('caption').textContent = detail
  $('period').style.color = i === 1 ? 'var(--sun)' : 'var(--mint)'
  const x = i * 215 + 12
  const signal = Array.from({ length: 122 }, (_, k) => {
    const v = Math.sin(k * 0.62) * 9 + Math.sin(k * 1.5) * 8 + Math.cos(k * 3.64) * 11
    const y =
      k < 39 ? 131 + v * 0.18 : k < 77 ? 45 + v + 10 * Math.sin(k * 0.2) : k < 85 ? 107 + v * 0.45 : 130 + v * 0.13
    return [k * 5.5, y]
  })
  const path = 'M' + signal.map((p) => p.join(',')).join(' L')
  const cy = signal[Math.round(x / 5.5)][1]
  $('trace').innerHTML =
    '<defs><linearGradient id="heat" x2="0" y2="1"><stop stop-color="#ff8960" stop-opacity=".35"/><stop offset="1" stop-color="#fd7d54" stop-opacity=".02"/></linearGradient><pattern id="paper" width="27" height="24" patternUnits="userSpaceOnUse"><path d="M27 0H0V24" stroke="#ffffff22" fill="none"/></pattern></defs><rect width="100%" height="100%" fill="url(#paper)"/><path d="' +
    path +
    ' V145 H0 Z" fill="url(#heat)"/><path d="' +
    path +
    '" stroke="#ff9369" stroke-width="2.6" vector-effect="non-scaling-stroke" stroke-linejoin="round" fill="none"/><path stroke="#ffcbac" stroke-dasharray="4" d="M' +
    x +
    ' 0V145"/><circle cx="' +
    x +
    '" cy="' +
    cy +
    '" r="7" stroke="#fff0d5" fill="#ff8752" stroke-width="3"/>'
  Array.from($('stages').children).forEach((b, j) => b.setAttribute('aria-pressed', i === j))
}
frames.forEach(([time], i) => {
  const b = document.createElement('button')
  b.textContent = time
  b.onclick = () => {
    pause()
    frame(i)
  }
  $('stages').append(b)
})
$('replay').onclick = () => {
  if (timer) {
    pause()
    return
  }
  frame(0)
  $('replay').textContent = 'Ⅱ  Pause replay'
  timer = setInterval(() => {
    frame(index + 1)
    if (index === 3) pause()
  }, 2400)
}
frame(1)
const db = dropshelf.db.collection('response'),
  phases = ['Investigating', 'Monitoring', 'Resolved']
const initial = [
  ['9:23 AM', 'Arman', 'The code expires after 60 seconds. The intended lifetime is 600 seconds.'],
  ['9:18 AM', 'Mahshid', 'Confirmed on the office TV in San Francisco. Web signup still works.'],
  ['9:12 AM', 'Monitor', 'Pairing failures crossed 30%. The exercise has started.'],
]
const checks = [
  'Confirm the affected channel',
  'Restore the ten-minute lifetime',
  'Test pairing on a TV',
  'Watch failures for 22 minutes',
]
let events = [],
  people = {},
  stage = 0,
  busy = false
function row(t, author, text) {
  const li = document.createElement('li'),
    time = document.createElement('time'),
    who = document.createElement('b'),
    p = document.createElement('div')
  time.textContent = t
  who.textContent = author
  p.append(who, document.createTextNode(text))
  li.append(time, p)
  return li
}
function paint() {
  const checksNow = [true, false, false, false],
    feed = []
  stage = 0
  for (const e of events) {
    const author = people[e.createdBy]?.name || 'Member'
    if (e.kind === 'step' && Number.isInteger(e.step) && checks[e.step]) checksNow[e.step] = !!e.value
    if (e.kind === 'phase' && Number.isInteger(e.phase) && phases[e.phase]) {
      stage = e.phase
      if (stage === 0) checksNow.splice(0, 4, true, false, false, false)
    }
    const text =
      e.kind === 'note' && typeof e.message === 'string'
        ? e.message
        : e.kind === 'phase'
          ? 'Set the response to ' + phases[stage] + '.'
          : e.kind === 'step' && checks[e.step]
            ? (e.value ? 'Completed' : 'Reopened') + ' “' + checks[e.step] + '”.'
            : ''
    if (text)
      feed.push(
        row(
          new Date(e.createdAt).toLocaleTimeString('en-US', {
            hour: 'numeric',
            minute: '2-digit',
            timeZone: 'America/Los_Angeles',
          }),
          author,
          text,
        ),
      )
  }
  $('feed').replaceChildren(...feed.reverse(), ...initial.map((r) => row(...r)))
  $('state').textContent = phases[stage]
  $('state').style.color = stage === 2 ? 'var(--mint)' : 'var(--sun)'
  $('count').textContent = checksNow.filter(Boolean).length + ' / 4 complete'
  $('advance').textContent = ['Start monitoring', 'Mark resolved', 'Restart exercise'][stage]
  Array.from($('actions').querySelectorAll('input')).forEach((box, j) => {
    box.checked = checksNow[j]
    box.disabled = busy || stage === 2
  })
  $('advance').disabled = busy
}
async function save(data) {
  if (busy) return false
  busy = true
  $('error').textContent = ''
  paint()
  try {
    const created = await db.create(data)
    if (!events.some((d) => d.id === created.id)) events.push(created)
    return true
  } catch (err) {
    $('error').textContent = err.detail || err.message
    return false
  } finally {
    busy = false
    paint()
  }
}
checks.forEach((t, i) => {
  const label = document.createElement('label'),
    box = document.createElement('input')
  box.type = 'checkbox'
  box.onchange = () => save({ kind: 'step', step: i, value: box.checked })
  label.append(box, t)
  $('actions').append(label)
})
$('entry').onsubmit = async (e) => {
  e.preventDefault()
  const message = $('message').value.trim()
  if (message && (await save({ kind: 'note', message })) && message === $('message').value.trim())
    $('message').value = ''
}
$('advance').onclick = () => save({ kind: 'phase', phase: (stage + 1) % 3 })
paint()
db.sync({
  onChange: async (rows) => {
    events = rows
    paint()
    $('live').textContent = 'Live'
    $('live').style.color = 'var(--mint)'
    const missing = [...new Set(rows.map((e) => e.createdBy))].filter((id) => !people[id])
    for (let i = 0; i < missing.length; i += 100)
      Object.assign(people, await dropshelf.users(missing.slice(i, i + 100)).catch(() => ({})))
    paint()
  },
  onError: () => {
    $('live').textContent = 'Disconnected'
    $('live').style.color = 'var(--sun)'
  },
})
