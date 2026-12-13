import { $, node, live, me, people, join, action } from './room.js'
const questions = [
  [
    'Which city is home to the Golden Gate Bridge?',
    ['Portland', 'Seattle', 'San Diego', 'San Francisco'],
    3,
    'The Golden Gate Bridge connects San Francisco to Marin County.',
  ],
  [
    'Which state is home to the Grand Canyon?',
    ['Arizona', 'Nevada', 'Texas', 'Colorado'],
    0,
    'The Colorado River carved the Grand Canyon in Arizona.',
  ],
  [
    'What’s the capital of Texas?',
    ['Houston', 'Austin', 'Dallas', 'El Paso'],
    1,
    'The Texas State Capitol is in downtown Austin.',
  ],
  [
    'Which Great Lake borders Chicago?',
    ['Superior', 'Erie', 'Michigan', 'Ontario'],
    2,
    'Chicago sits on the western shore of Lake Michigan.',
  ],
  [
    'Which city is known as the Big Apple?',
    ['Boston', 'Miami', 'Atlanta', 'New York'],
    3,
    'The Big Apple is a nickname for New York City.',
  ],
  [
    'Which state would you visit to see Miami Beach?',
    ['Georgia', 'Florida', 'Alabama', 'Virginia'],
    1,
    'Miami Beach is on the Atlantic coast of Florida.',
  ],
]
const bots = [
  ['Sarah', [2, 0, 1, 2, 3, 2]],
  ['Arman', [3, 2, 1, 2, 1, 1]],
  ['Emily', [0, 2, 0, 2, 3, 1]],
  ['Jake', [3, 0, 2, 2, 3, 1]],
  ['Mahshid', [3, 0, 1, 2, 0, 3]],
]
const games = live('roadtrip-games'),
  ballots = live('roadtrip-answers')
const restart = $('restart')
let game,
  answers = [],
  busy = false
const gameID = () => game?.id || 'opening'
// Only advancing the game changes updatedBy, so an editor who steps in can keep hosting.
const isHost = () => game?.updatedBy === me.id || (me.canEdit && Date.now() - Date.parse(game?.updatedAt) >= 120000)
const canAdvance = () => game && (isHost() || Date.now() - Date.parse(game.updatedAt) >= 300000)
const myAnswers = () => answers.find((d) => d.id === me.id && d.game === gameID())?.picks || []
const score = (picks, end) => questions.slice(0, end).reduce((sum, q, k) => sum + (picks[k] === q[2] ? 100 : 0), 0)
function draw() {
  const index = game?.index || 0
  const finished = index === questions.length
  const shown = game?.shown,
    picked = myAnswers()[index]
  const members = answers.filter((d) => d.game === gameID() && Array.isArray(d.picks))
  const answered = members.filter((d) => Number.isInteger(d.picks[index])).length
  const played = index + (shown ? 1 : 0)
  const rows = members.filter((d) => d.id !== me.id).map((d) => [people.get(d.createdBy) || 'Member', d.picks])
  rows.unshift(['You', myAnswers(), true])
  const solo = rows.length === 1
  if (solo) rows.push(...bots)
  const ranked = rows
    .map(([name, picks, you]) => ({ name, you, points: score(picks, played) }))
    .sort((a, b) => b.points - a.points)
  let rank = 1,
    mine = 1
  $('ranks').replaceChildren(
    ...ranked.map(({ name, points, you }, k) => {
      const row = node('li', you ? 'mine' : '')
      if (k && ranked[k - 1].points !== points) rank = k + 1
      if (you) mine = rank
      row.append(
        node('span', 'rank', String(rank).padStart(2, '0')),
        node('span', 'avatar', name.slice(0, 1).toUpperCase()),
        node('span', 'player', name),
        node('span', 'points', points + ' pts'),
      )
      return row
    }),
  )
  $('notes').textContent = solo
    ? 'Playing solo with five practice rivals. Invite a teammate to switch to live scores.'
    : 'Everyone who answers joins the leaderboard. Each correct answer earns 100 points.'
  $('progress').replaceChildren(...questions.map((_, i) => node('span', i < played ? 'on' : i === index ? 'now' : '')))
  $('room').textContent =
    (!game
      ? 'First to answer hosts the quiz'
      : isHost()
        ? 'You’re hosting'
        : 'Hosted by ' + (people.get(game.updatedBy) || 'a teammate')) + '  ·  100 pts per correct answer'
  const next = $('advance')
  next.hidden = !canAdvance()
  next.disabled = busy
  // A host may have resumed the game while a player was deciding.
  if (restart.open && (next.hidden || finished || isHost())) restart.close()
  $('choices').replaceChildren()
  if (finished) {
    $('number').textContent = 'Final results  /  Place #' + mine
    $('question').textContent =
      (mine === 1 ? 'First place. ' : 'Well played. ') + score(myAnswers(), played) + ' points.'
    $('hint').textContent = 'You got ' + score(myAnswers(), played) / 100 + ' out of ' + questions.length + ' right.'
    next.hidden = false
    next.textContent = 'Play again ↻'
    return
  }
  const [q, opts, right, fact] = questions[index]
  $('number').textContent =
    'Question ' + String(index + 1).padStart(2, '0') + ' / ' + String(questions.length).padStart(2, '0')
  $('question').textContent = q
  opts.forEach((label, i) => {
    const chosen = picked === i,
      correct = shown && i === right
    const btn = node(
      'button',
      'choice' +
        (chosen ? ' picked' : '') +
        (correct ? ' correct' : shown || (!chosen && picked != null) ? ' dim' : ''),
    )
    btn.append(node('span', 'letter', 'ABCD'[i]), node('span', '', label))
    if (correct || chosen) btn.append(node('b', '', correct ? '✓' : shown ? '×' : '●'))
    btn.disabled = busy || shown || picked != null
    btn.onclick = action(() => write(() => pick(index, i)))
    $('choices').append(btn)
  })
  if (shown) $('hint').textContent = (picked === right ? 'Correct, +100. ' : '') + fact
  else if (picked != null)
    $('hint').textContent = 'Answer locked. ' + (solo ? 'Reveal to see how you did.' : answered + ' answered so far.')
  else $('hint').textContent = 'Choose an answer to play.' + (answered ? '  ' + answered + ' answered so far.' : '')
  next.textContent = !isHost()
    ? 'Start a new game'
    : !shown
      ? 'Reveal answer'
      : index === questions.length - 1
        ? 'See results →'
        : 'Next question →'
}
async function write(fn) {
  if (busy) return
  busy = true
  draw()
  try {
    await fn()
  } finally {
    busy = false
    draw()
  }
}
async function pick(index, i) {
  if (!game) {
    try {
      game = await games.create({ index: 0, shown: false }, { id: 'opening' })
    } catch (err) {
      if (err.status !== 409) throw err
      game = await games.get('opening')
    }
  }
  if (game.index !== index || game.shown) return
  const picks = [...myAnswers()]
  while (picks.length < index) picks.push(null)
  picks[index] = i
  const doc = await ballots.put(me.id, { game: gameID(), picks })
  answers = answers.filter((d) => d.id !== me.id).concat(doc)
}
async function newGame() {
  game = await games.create({ index: 0, shown: false })
}
$('advance').onclick = action(() => {
  if (game.index === questions.length) return write(newGame)
  if (!isHost()) return restart.showModal()
  return write(async () => {
    game = await games.patch(game.id, { index: game.index + (game.shown ? 1 : 0), shown: !game.shown })
  })
})
$('new-game').onclick = action(() => {
  restart.close()
  return write(newGame)
})
$('share').onclick = action(async () => {
  $('invite').showModal()
  $('address').textContent = location.href
  $('copy').textContent = 'Copy link'
  if (window.QRCode) {
    await window.QRCode.toCanvas($('qr'), location.href, { width: 220, margin: 3 })
    $('qr').hidden = false
  }
})
$('copy').onclick = action(async () => {
  if (navigator.clipboard) await navigator.clipboard.writeText(location.href)
  else {
    const selection = window.getSelection()
    selection.selectAllChildren($('address'))
    if (!document.execCommand('copy')) throw Error('Select the link and copy it.')
  }
  $('copy').textContent = 'Copied'
})
await join(
  [
    {
      collection: games,
      memberField: 'updatedBy',
      consume: (items) =>
        (game = items.filter((g) => Number.isInteger(g.index) && g.index >= 0 && g.index <= questions.length).at(-1)),
    },
    {
      collection: ballots,
      personal: true,
      consume: (items) => (answers = items.filter((d) => Array.isArray(d.picks))),
    },
  ],
  draw,
)
setInterval(() => {
  if (me && $('advance').hidden && canAdvance()) draw()
}, 10000)
