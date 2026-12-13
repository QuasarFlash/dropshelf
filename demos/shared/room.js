import dropshelf from '/_dropshelf/dropshelf.js'

export const $ = (id) => document.getElementById(id)
export const node = (tag, cls, text) => {
  const el = document.createElement(tag)
  el.className = cls
  if (text != null) el.textContent = text
  return el
}
export const live = (name) => dropshelf.db.collection(name)
export const people = new Map()
export let me
let timer
export function warn(error) {
  const alert = $('message')
  alert.textContent = error.detail || error.message || 'Connection interrupted. Check the drop and try again.'
  alert.hidden = false
  clearTimeout(timer)
  timer = setTimeout(() => (alert.hidden = true), 5500)
}
export function action(fn) {
  return async (event) => {
    try {
      await fn(event)
    } catch (error) {
      warn(error)
    }
  }
}
export async function join(collections, draw) {
  try {
    me = await dropshelf.me()
    people.set(me.id, me.name)
    const ready = new Set()
    const wait = new Set()
    const update = () => {
      if (ready.size === collections.length) draw()
    }
    for (const entry of collections) {
      entry.collection.sync({
        onChange: (docs) => {
          if (entry.personal) docs = docs.filter((d) => d.id === d.createdBy)
          entry.consume(docs)
          ready.add(entry)
          update()
          const members = docs.map((doc) => doc[entry.memberField || 'createdBy'])
          const ids = [...new Set(members)].filter((id) => !people.has(id) && !wait.has(id))
          while (ids.length) {
            const batch = ids.splice(0, 100)
            batch.forEach((id) => wait.add(id))
            dropshelf
              .users(batch)
              .then((users) => {
                for (const id of batch) people.set(id, users[id]?.name || 'Member')
                update()
              })
              .catch(warn)
              .finally(() => batch.forEach((id) => wait.delete(id)))
          }
        },
        onError: warn,
      })
    }
  } catch (error) {
    warn(error)
    $('message').textContent += ' Reload to reconnect.'
    clearTimeout(timer)
  }
}
