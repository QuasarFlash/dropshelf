const all = (s) => [...document.querySelectorAll(s)]
const get = (id) => document.getElementById(id)
const designs = all('.action')
const initial = designs.map((el) => el.innerHTML)
function renderState(state) {
  designs.forEach((el, i) => {
    el.innerHTML =
      state === 'code'
        ? initial[i]
        : state === 'expired'
          ? '<h2>Code expired</h2><span>Press OK for a new code.</span>'
          : '<h2>You’re connected</h2><span>Welcome to Bayview.</span>'
  })
}
for (const key of ['state', 'view']) {
  const group = all('[data-' + key + ']')
  group.forEach(
    (button) =>
      (button.onclick = () => {
        group.forEach((b) => b.setAttribute('aria-pressed', b === button))
        const mode = button.dataset[key]
        if (key === 'state') renderState(mode)
        else for (const s of all('.screens section')) s.hidden = mode !== 'both' && s.id !== mode
      }),
  )
}
const status = get('connection')
const buttons = all('[data-vote]')
let selected,
  busy = false,
  latest = [],
  votes,
  me
function update(items) {
  latest = items.filter((i) => i.createdBy === i.id && ['a', 'b'].includes(i.choice))
  selected = latest.find((i) => i.id === me.id)?.choice
  buttons.forEach((btn) => {
    const choice = btn.dataset.vote
    const n = latest.filter((i) => i.choice === choice).length
    const mine = selected === choice
    btn.setAttribute('aria-pressed', mine)
    btn.textContent = (mine ? '✓ Voted for ' : 'Vote for ') + choice.toUpperCase()
    btn.title = mine ? 'Withdraw your vote' : ''
    btn.disabled = busy
    const sum = get('sum-' + choice)
    sum.textContent = n + (n === 1 ? ' vote' : ' votes')
    sum.parentElement.querySelector('i').style.width = (100 * n) / (latest.length || 1) + '%'
  })
}
function failure(e) {
  status.classList.remove('on')
  status.textContent = 'Offline'
  get('message').textContent = e.detail || 'Voting needs a connection to dropshelf. You can still compare the designs.'
}
buttons.forEach(
  (btn) =>
    (btn.onclick = async () => {
      if (busy || !me) return
      const choice = btn.dataset.vote
      busy = true
      update(latest)
      try {
        if (selected === choice) {
          await votes.delete(me.id)
          latest = latest.filter((i) => i.id !== me.id)
          get('message').textContent = 'Vote withdrawn.'
        } else {
          const vote = await votes.put(me.id, { choice })
          latest = [...latest.filter((i) => i.id !== me.id), vote]
          get('message').textContent = 'Vote saved. Select it again to withdraw.'
        }
      } catch (err) {
        failure(err)
      } finally {
        busy = false
        update(latest)
      }
    }),
)
async function connect() {
  const { default: shelf } = await import('/_dropshelf/dropshelf.js')
  me = await shelf.me()
  votes = shelf.db.collection('votes')
  votes.sync({
    onChange(items) {
      status.textContent = 'Live vote'
      status.classList.add('on')
      update(items)
    },
    onError: failure,
  })
}
connect().catch(failure)
