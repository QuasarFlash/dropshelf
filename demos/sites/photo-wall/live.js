// Four EventSource connections per tab can exhaust the browser's HTTP/1.1
// connection pool. One tab keeps the subscriptions. The others get only the
// name of the changed collection and read it with their own session.
export function watchWall(collections, onChange, onError) {
  const names = Object.keys(collections)
  const subscribe = (notify) =>
    names.map((name) =>
      collections[name].sync({
        onChange(docs) {
          onChange(name, docs)
          notify(name)
        },
        onError: (error) => onError(name, error),
      }),
    )

  if (!navigator.locks || !window.BroadcastChannel) {
    const stops = subscribe(() => {})
    window.addEventListener('pagehide', () => stops.forEach((stop) => stop()), { once: true })
    return
  }

  const controller = new AbortController()
  const { signal } = controller
  const channel = new BroadcastChannel('photo-wall')
  const pending = new Map()
  let watching = false
  async function refresh(name) {
    if (signal.aborted || watching || !names.includes(name)) return
    const read = collections[name].all()
    pending.set(name, read)
    try {
      const docs = await read
      if (pending.get(name) === read) onChange(name, docs)
    } catch (error) {
      if (pending.get(name) !== read) return
      onError(name, error)
      if (!error.status || error.status >= 500) setTimeout(() => refresh(name), 3000)
    }
  }

  channel.onmessage = ({ data }) => refresh(data)
  window.addEventListener('pagehide', () => {
    controller.abort()
    pending.clear()
    channel.close()
  }, { once: true })
  async function watch() {
    if (signal.aborted) return
    watching = true
    pending.clear()
    const stops = subscribe((name) => channel.postMessage(name))
    await new Promise((resolve) => signal.addEventListener('abort', resolve, { once: true }))
    stops.forEach((stop) => stop())
  }

  const key = 'photo-wall-streams'
  navigator.locks.request(key, { ifAvailable: true }, (lock) => {
    if (lock) return watch()
    names.forEach(refresh)
    // Take over the subscriptions when the first tab closes.
    return navigator.locks.request(key, { signal }, watch)
  }).catch(() => {
    if (!signal.aborted) watch()
  })
}
