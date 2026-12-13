import { $, node, live, me, people, join, action, warn } from './room.js'

const sample = [
  [0, 'Sarah', 5, 'We caught two TV signup bugs with support before launch.'],
  [0, 'Arman', 3, 'The signup chart saved me from sending screenshots every morning.'],
  [0, 'Mahshid', 2, 'We shipped the new welcome screen a day early.'],
  [1, 'Jake', 4, 'We missed the drop in TV signups. Only the API had alerts.'],
  [1, 'Emily', 3, 'We had three different copies of the release checklist.'],
  [1, 'Mike', 1, 'We lost the final TV screen design in a private chat.'],
  [2, 'Emily', 5, 'Test signup on a real TV before each release.'],
  [2, 'Mike', 2, 'Send an alert when signups fall below our usual range.'],
  [2, 'Sarah', 1, 'Keep one launch checklist and give every task an owner.'],
].map(([lane, author, votes, text], index) => ({ id: 'demo-' + index, lane, author, votes, text, sample: true }))
const icons = {
  vote: 'M5 15l7-7 7 7',
  task: 'M21 11v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5q0-2 2-2h12M7 11l5 5L22 4',
  edit: 'M4 20l5-1L21 7l-4-4L5 15zM14 6l4 4',
}
const cards = live('cards'),
  ballots = live('ballots')
let docs = [],
  votes = [],
  notes = [],
  tasks = [],
  mine = [],
  voting = false,
  editing = null
const canChange = (doc) => !doc.sample && (doc.createdBy === me.id || me.canEdit)
const author = (doc) =>
  doc.sample ? doc.author : doc.createdBy === me.id ? 'You' : people.get(doc.createdBy) || 'Teammate'
const control = (icon, cls, label, fn) => {
  const b = node('button', cls)
  b.type = 'button'
  b.setAttribute('aria-label', label)
  b.title = label
  const s = document.createElementNS('http://www.w3.org/2000/svg', 'svg')
  s.setAttribute('viewBox', '0 0 24 24')
  s.setAttribute('aria-hidden', 'true')
  s.setAttribute('fill', 'none')
  const path = document.createElementNS(s.namespaceURI, 'path')
  path.setAttribute('d', icons[icon])
  s.append(path)
  b.append(s)
  b.onclick = action(fn)
  return b
}
function sticky(doc) {
  const paper = node('article', 'sticky')
  const foot = node('div', 'sticky-foot')
  const owner = node('div', 'by')
  const name = author(doc)
  owner.append(node('span', 'avatar', name.charAt(0).toUpperCase()), node('span', '', name))
  const controls = node('div', 'controls')
  if (canChange(doc)) controls.append(control('edit', 'edit', 'Edit note', () => openEditor({ doc })))
  const convert = control('task', 'to-task', 'Create action', () => openEditor({ kind: 'action', source: doc }))
  convert.removeAttribute('title')
  convert.append(node('span', 'tip', 'Create action'))
  const selected = mine.includes(doc.id)
  const btn = control('vote', 'vote', (selected ? 'Remove vote' : 'Vote') + ' · ' + doc.votes, () => vote(doc))
  btn.setAttribute('aria-pressed', String(selected))
  btn.append(document.createTextNode(doc.votes))
  btn.disabled = voting
  for (const b of [convert, btn]) controls.append(b)
  for (const b of controls.children) b.dataset.key = doc.id + '-' + b.className
  foot.append(owner, controls)
  paper.append(node('p', '', doc.text), foot)
  return paper
}
async function vote(doc) {
  if (voting) return
  const next = mine.includes(doc.id) ? mine.filter((id) => id !== doc.id) : mine.concat(doc.id)
  if (next.length > 3) throw Error('You used all three votes. Tap a selected vote to move it.')
  voting = true
  try {
    const saved = await ballots.put(me.id, { keys: next })
    votes = votes.filter((d) => d.id !== me.id).concat(saved)
  } finally {
    voting = false
    draw()
  }
}
function taskRow(item) {
  const row = node('div', 'item')
  const checkbox = node('input', '')
  checkbox.type = 'checkbox'
  checkbox.disabled = !canChange(item)
  checkbox.checked = !!item.done
  checkbox.setAttribute('aria-label', item.text)
  checkbox.dataset.key = item.id + '-done'
  checkbox.onchange = action(async () => {
    checkbox.disabled = true
    try {
      await cards.patch(item.id, { done: checkbox.checked })
    } catch (err) {
      checkbox.checked = !checkbox.checked
      throw err
    } finally {
      checkbox.disabled = false
    }
  })
  const body = node('div', '')
  const source = notes.find((n) => n.id === item.source)
  body.append(
    node('div', 'description' + (item.done ? ' done' : ''), item.text),
    node(
      'div',
      'meta',
      author(item) +
        (source ? ' · From ' + (source.createdBy === me.id ? 'your note' : author(source) + '’s note') : ''),
    ),
  )
  row.append(checkbox, body)
  if (canChange(item))
    row.append(control('edit', 'edit', 'Edit action', () => openEditor({ kind: 'action', doc: item })))
  return row
}
function draw() {
  const active = document.activeElement.dataset?.key
  notes = docs
    .filter((d) => d.kind === 'note' && [0, 1, 2].includes(d.lane))
    .reverse()
    .map((d) => ({ ...d, sample: false, votes: 0 }))
    .concat(sample.map((n) => ({ ...n })))
  const byID = new Map(notes.map((note) => [note.id, note]))
  tasks = docs
    .filter((d) => d.kind === 'action')
    .reverse()
    .map((d) => ({ ...d, sample: false }))
  mine = []
  for (const ballot of votes) {
    if (!Array.isArray(ballot.keys)) continue
    const chosen = [...new Set(ballot.keys.filter((id) => byID.has(id)))].slice(0, 3)
    if (ballot.id === me.id) mine = chosen
    for (const id of chosen) byID.get(id).votes++
  }
  $('status').textContent = 'Live board'
  $('stats').textContent = notes.length + ' notes'
  $('balance').textContent = 3 - mine.length + (mine.length === 2 ? ' vote left' : ' votes left')
  $('dots').replaceChildren(...[0, 1, 2].map((i) => node('i', i < 3 - mine.length ? '' : 'used')))
  if ($('sort').value === 'top') notes.sort((a, b) => b.votes - a.votes)
  for (let i = 0; i < 3; i++) {
    const arr = notes.filter((d) => d.lane === i)
    $('n' + i).textContent = arr.length
    const add = node('button', 'add', '+ Add note')
    add.onclick = () => openEditor({ lane: i })
    $('lane' + i).replaceChildren(...arr.map(sticky), add)
  }
  $('tasks').disabled = $('export').disabled = false
  $('count').textContent = tasks.filter((t) => !t.done).length
  $('progress').textContent = tasks.length
    ? tasks.filter((t) => t.done).length + ' of ' + tasks.length + ' complete'
    : 'Turn a note into an action or add your first one here.'
  $('list').replaceChildren(...tasks.map(taskRow))
  if (active) document.querySelector('[data-key="' + CSS.escape(active) + '"]')?.focus({ preventScroll: true })
}
function openEditor({ kind = 'note', lane = 0, doc, source }) {
  const isTask = kind === 'action'
  editing = { kind, doc, source }
  $('editor-title').textContent = doc ? 'Edit ' + kind : isTask ? 'Create an action' : 'Add a note'
  $('lane-label').hidden = isTask
  $('lane').selectedIndex = doc?.lane ?? lane
  $('note-label').textContent = isTask ? 'Next step' : 'Your note'
  $('owner').textContent = isTask ? 'Owner · ' + (doc ? author(doc) : me.name) : ''
  $('text').value = doc?.text || source?.text || ''
  $('text').placeholder = isTask ? 'What will you do next?' : 'One idea per note…'
  $('remove').hidden = !doc
  $('remove').textContent = 'Delete'
  $('save').textContent = doc ? 'Save changes' : 'Add ' + kind
  $('edit').showModal()
  $('text').focus()
  if (source) $('text').select()
}
function finish() {
  $('edit').close()
  if (editing.kind === 'action' && !$('actions').open) $('actions').showModal()
}
async function change(fn) {
  for (const btn of $('editor').querySelectorAll('button')) btn.disabled = true
  try {
    await fn()
    finish()
  } catch (err) {
    $('owner').textContent = err.detail || err.message || 'Could not save your changes.'
  } finally {
    for (const btn of $('editor').querySelectorAll('button')) btn.disabled = false
  }
}
$('editor').onsubmit = (event) => {
  event.preventDefault()
  const { doc, kind, source } = editing
  const text = $('text').value.trim()
  if (!text) {
    $('text').focus()
    return
  }
  const data = { kind, text }
  if (kind === 'note') data.lane = $('lane').selectedIndex
  if (source) data.source = source.id
  change(() => (doc ? cards.patch(doc.id, data) : cards.create(data)))
}
$('remove').onclick = () => {
  if ($('remove').textContent === 'Delete') {
    $('remove').textContent = 'Confirm delete'
    return
  }
  change(() => cards.delete(editing.doc.id))
}
$('tasks').onclick = () => $('actions').showModal()
$('create').onclick = () => openEditor({ kind: 'action' })
document.querySelectorAll('.close').forEach((b) => (b.onclick = () => b.closest('dialog').close()))
$('sort').onchange = () => {
  if (me) draw()
}
$('export').disabled = true
$('export').onclick = action(() => {
  if (window.top !== window.self) {
    window.open(location.origin + '/#export', '_blank', 'noopener')
    return
  }
  const lines = ['Sprint 24 retro · Bayview', '']
  ;['Went well', 'Friction', 'Try next'].forEach((heading, i) => {
    lines.push(
      heading,
      ...notes.filter((n) => n.lane === i).map((n) => '- ' + n.text + ' (' + author(n) + ', ' + n.votes + ' votes)'),
      '',
    )
  })
  lines.push('Next sprint', ...tasks.map((t) => (t.done ? '[x] ' : '[ ] ') + t.text + ' (' + author(t) + ')'))
  const link = node('a', '')
  link.download = 'sprint-24-retro.txt'
  link.href = URL.createObjectURL(new Blob([lines.join('\n')], { type: 'text/plain' }))
  link.click()
  setTimeout(() => URL.revokeObjectURL(link.href), 3000)
})
document.querySelectorAll('.lane-head button').forEach(
  (b, i) =>
    (b.onclick = () => {
      if (!me) {
        warn(Error('Still connecting. Try again in a moment.'))
        return
      }
      openEditor({ lane: i })
    }),
)
await join(
  [
    { collection: cards, consume: (items) => (docs = items.filter((d) => typeof d.text === 'string')) },
    { collection: ballots, personal: true, consume: (items) => (votes = items) },
  ],
  draw,
)

if (window.top !== window.self) $('export').textContent = 'Open to export ↗'
