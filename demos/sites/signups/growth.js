import dropshelf from '/_dropshelf/dropshelf.js'
const $ = (id) => document.getElementById(id)
const channels = ['web', 'app', 'tv'],
  colour = { web: '#127e73', app: '#475db0', tv: '#d35a3f', all: '#133d3b' },
  name = { web: 'Web', app: 'App', tv: 'TV', all: 'All channels' }
const add = (date, n) => new Date(Date.parse(date) + 86400000 * n).toISOString().slice(0, 10)
const short = (date) => new Date(date).toLocaleDateString('en-US', { day: 'numeric', month: 'short', timeZone: 'UTC' })
const fmt = (n) => n.toLocaleString('en-US')
const warehouse = dropshelf.connect('demo-warehouse')
let original = [],
  set = [],
  story = true,
  focus = 'all',
  range = 30,
  days = [],
  previous = [],
  pointer = 0,
  mark
const visible = () => (focus === 'all' ? channels : [focus])
const sum = (arr, c) => arr.reduce((s, d) => s + d[c], 0)
function mode(show) {
  story = show
  set = original.map((r, i) => {
    const n = original.length - 1 - i,
      date = show ? add('2026-12-06', -n) : r.date
    const values = { ...r, date }
    if (show) {
      values.tv = n === 2 ? 6 : r.tv + (n <= 6 ? 37 + (n === 1 ? 13 : 0) : 0)
      values.web += n <= 6 ? 13 : 0
    }
    values.all = channels.reduce((s, k) => s + values[k], 0)
    return values
  })
  $('scenario').setAttribute('aria-pressed', show)
  $('raw').setAttribute('aria-pressed', !show)
  $('origin').textContent = show
    ? 'US TV launch · Simulated incident using demo warehouse data.'
    : 'Original signup counts and dates from the demo warehouse.'
  $('tag').textContent = show ? 'DEC 4 · 9:12 AM PT' : 'DATA SOURCE'
  $('story').textContent = show ? 'Why did TV signups drop?' : 'Inside the warehouse'
  $('explain').textContent = show
    ? 'Bayview launched its US TV app on Monday. On Friday, pairing codes expired in one minute. Only six viewers signed up that day.'
    : 'The demo reads daily totals for Web, App and TV from Postgres. Choose a channel to isolate it and compare it with the previous period.'
  if ($('follow')) $('follow').hidden = !show
  for (const key of ['from', 'to']) {
    $(key).min = set[0].date
    $(key).max = set.at(-1).date
  }
  preset(range || 30)
}
function preset(n) {
  range = n
  $('from').value = set.at(-Math.min(n, set.length)).date
  $('to').value = set.at(-1).date
  refresh()
}
function refresh() {
  const a = set.findIndex((d) => d.date === $('from').value),
    b = set.findIndex((d) => d.date === $('to').value)
  $('error').hidden = a >= 0 && b >= a
  if (!$('error').hidden) {
    $('error').textContent =
      'Choose a valid range between ' +
      short(set[0].date) +
      ' and ' +
      short(set.at(-1).date) +
      '. The chart still shows the last valid range.'
    return
  }
  days = set.slice(a, b + 1)
  previous = a >= days.length ? set.slice(a - days.length, a) : []
  $('compare').disabled = !previous.length
  $('compare').parentElement.title = previous.length ? '' : 'Choose fewer days to allow a full comparison period.'
  document.querySelectorAll('[data-n]').forEach((btn) => btn.setAttribute('aria-pressed', +btn.dataset.n === range))
  mark = story ? days.findIndex((d) => d.date === '2026-12-04') : -1
  pointer = mark < 0 ? days.length - 1 : mark
  $('scrub').max = days.length - 1
  $('scrub').value = pointer
  stats()
  draw()
}
function stats() {
  $('stats').replaceChildren()
  for (const k of ['all', ...channels]) {
    const tile = document.createElement('button')
    tile.className = 'tile'
    tile.style.setProperty('--c', colour[k])
    tile.setAttribute('aria-pressed', focus === k)
    const n = sum(days, k),
      prev = sum(previous, k),
      pct = prev ? 100 * (n / prev - 1) : 0
    const data = days.map((d) => d[k]),
      max = Math.max(...data),
      min = Math.min(...data)
    const line = data
      .map(
        (n, i) =>
          (i === 0 ? 'M' : 'L') +
          (100 * i) / Math.max(1, data.length - 1) +
          ',' +
          (42 - (38 * (n - min)) / (max - min || 1)),
      )
      .join('')
    tile.innerHTML =
      '<span>' +
      name[k] +
      '</span><b>' +
      fmt(n) +
      '</b><small>' +
      (prev ? (pct > 0 ? '+' : '') + pct.toFixed(1) + '% vs prior' : 'No prior period') +
      '</small><svg viewBox="0 0 100 48" aria-hidden="true"><path d="' +
      line +
      ' L100,48 H0Z" fill="var(--c)" opacity=".09"/><path fill="none" stroke="var(--c)" stroke-width="2.5" stroke-linejoin="round" d="' +
      line +
      '"/></svg>'
    tile.onclick = () => {
      focus = k
      stats()
      draw()
      $('stats').querySelector('[aria-pressed=true]').focus({ preventScroll: true })
    }
    $('stats').append(tile)
  }
}
function draw() {
  if (!days.length) return
  const compare = previous.length && $('compare').checked,
    series = visible()
  const width = $('plot').clientWidth,
    height = $('plot').clientHeight,
    W = width - 55,
    H = height - 58
  const x = (i) => 31 + W * (days.length === 1 ? 0.5 : i / (days.length - 1)),
    max =
      20 *
      Math.ceil(Math.max(1, ...[...days, ...(compare ? previous : [])].flatMap((d) => series.map((k) => d[k]))) / 20),
    y = (n) => 24 + H * (1 - n / max)
  const label = (a, b, t, anchor = 'middle', fill = '#627b7f') =>
    '<text x="' + a + '" y="' + b + '" fill="' + fill + '" text-anchor="' + anchor + '" font-size="11">' + t + '</text>'
  let svg = ''
  for (let n = 0; n <= 4; n++)
    svg +=
      '<path stroke="#dde7e4" stroke-dasharray="4 3" d="M31 ' +
      y((max * n) / 4) +
      'h' +
      W +
      '"/>' +
      label(23, y((max * n) / 4) + 4, (max * n) / 4, 'end')
  const count = Math.min(days.length, width > 580 ? 7 : 4)
  for (let n = 0; n < count; n++) {
    let i = Math.round((n * (days.length - 1)) / Math.max(1, count - 1))
    svg += label(x(i), height - 8, short(days[i].date))
  }
  for (const k of series) {
    for (const arr of compare ? [previous, days] : [days]) {
      const path = arr.map((r, i) => (i === 0 ? 'M' : 'L') + x(i) + ' ' + y(r[k])).join('')
      if (series.length === 1 && arr === days)
        svg +=
          '<path d="' +
          path +
          ' L' +
          x(days.length - 1) +
          ' ' +
          y(0) +
          ' H31Z" fill="' +
          colour[k] +
          '" opacity=".07"/>'
      svg +=
        '<path d="' +
        path +
        '" fill="none" stroke="' +
        colour[k] +
        '" stroke-width="2.6" stroke-linejoin="round" ' +
        (arr === days ? '' : 'stroke-dasharray="5 5" opacity=".42"') +
        '/>'
    }
  }
  if (mark >= 0)
    svg +=
      label(Math.min(x(mark), width - 52), 14, 'Pairing issue', 'middle', '#b23b27') +
      '<path d="M' +
      x(mark) +
      ' 20V' +
      y(0) +
      '" stroke="#ca5640" stroke-dasharray="3 4"/>'
  if (pointer !== mark) svg += '<path d="M' + x(pointer) + ' 20V' + y(0) + '" stroke="#799498"/>'
  for (const k of series)
    svg +=
      '<circle cx="' +
      x(pointer) +
      '" cy="' +
      y(days[pointer][k]) +
      '" r="5" stroke="white" stroke-width="2" fill="' +
      colour[k] +
      '"/>'
  $('graph').innerHTML = svg
  $('series').textContent = focus === 'all' ? 'Daily signups' : name[focus] + ' signups'
  $('inspect').innerHTML =
    short(days[pointer].date) +
    series
      .map(
        (k) =>
          '<b style="--c:' +
          colour[k] +
          '">' +
          name[k] +
          ' ' +
          days[pointer][k] +
          (compare ? ' / ' + previous[pointer][k] : '') +
          '</b>',
      )
      .join('') +
    (compare ? ' (current / previous)' : '')
  $('scrub').setAttribute('aria-valuetext', $('inspect').innerText)
}
async function load() {
  try {
    let [bounds] = (await warehouse.run('signup_bounds')).objects()
    if (!bounds?.last_day) throw Error('No data available.')
    let data = await warehouse.run('daily_signups', { from: bounds.first_day, to: bounds.last_day })
    const rows = new Map()
    for (const row of data.objects()) {
      if (!/^\d{4}-\d{2}-\d{2}$/.test(row.day) || !Number.isFinite(Number(row.signups)))
        throw Error('Unexpected warehouse data.')
      if (!rows.has(row.day)) rows.set(row.day, { date: row.day, web: 0, app: 0, tv: 0 })
      if (channels.includes(row.channel)) rows.get(row.day)[row.channel] = Number(row.signups)
    }
    original = [...rows.values()]
    $('source').textContent =
      'Postgres · demo-warehouse · ' +
      original.length +
      ' days read at ' +
      new Date(data.fetchedAt).toLocaleTimeString('en-US', {
        timeZone: 'America/Los_Angeles',
        hour: 'numeric',
        minute: '2-digit',
      }) +
      ' PT' +
      '. The launch story maps those days to the weeks ending Dec 6, 2026.'
    mode(true)
    $('raw').onclick = () => mode(false)
    $('scenario').onclick = () => mode(true)
    $('compare').onchange = draw
    $('scrub').oninput = (e) => {
      pointer = +e.target.value
      draw()
    }
    $('plot').onpointermove = $('plot').onclick = (e) => {
      pointer = Math.max(
        0,
        Math.min(
          days.length - 1,
          Math.round(
            ((e.clientX - $('plot').getBoundingClientRect().left - 31) / ($('plot').clientWidth - 55)) *
              (days.length - 1),
          ),
        ),
      )
      $('scrub').value = pointer
      draw()
    }
    document.querySelectorAll('[data-n]').forEach((b) => (b.onclick = () => preset(+b.dataset.n)))
    $('from').onchange = $('to').onchange = () => {
      range = 0
      refresh()
    }
    new ResizeObserver(draw).observe($('plot'))
  } catch (e) {
    $('origin').textContent = 'Could not read signups. ' + (e.detail || e.message)
  }
}
load()
