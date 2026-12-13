// The pin script (design 2026-10-24 section 6). The drop host adds it to a page only when the
// browser says the page is framed, and it stays silent until the dashboard named in its own tag
// speaks to it. It never receives comment text: only ids, numbers, resolved flags and selectors
// (section 6.4). Pins are drawn here, inside the page, in a shadow root of our own, positioned in
// document coordinates so they move with the page as it scrolls (section 14).
;(() => {
  const me = document.currentScript
  // The dashboard's scheme and host. Its port may differ, as frame-ancestors allows (a development
  // dashboard on another port), so a message is accepted from that host on any port, and answers go
  // to the origin the dashboard's last message came from.
  let DASH = null
  try {
    DASH = new URL(me && me.dataset.dashboard)
  } catch {
    DASH = null
  }
  if (!DASH || !/^https?:$/.test(DASH.protocol) || window.parent === window) return
  const fromDashboard = (origin) => {
    try {
      const u = new URL(origin)
      return u.protocol === DASH.protocol && u.hostname === DASH.hostname
    } catch {
      return false
    }
  }
  let parentOrigin = null
  let dropLinks = false
  const post = (m) => {
    if (parentOrigin) window.parent.postMessage(m, parentOrigin)
  }
  // ?od-test=1 opens the shadow root so the browser tests can measure pins where they are drawn. A
  // page that sets it learns nothing it could not already read: it hears every od:pins message too.
  const TEST = new URLSearchParams(location.search).has('od-test')

  // ---- the page key (section 5.2) ----
  const pageKey = () => {
    let p = location.pathname.replace(/\/index\.html$/, '/')
    if (p.length > 1) p = p.replace(/\/+$/, '')
    if (p === '') p = '/'
    const route = /^#[/!]/.test(location.hash) ? p + location.hash : p
    // The server takes a page key of at most 1024 bytes; a route that long is left out.
    return new TextEncoder().encode(route).length > 1024 ? p : route
  }

  // ---- text, selectors and matching (section 6.3) ----
  const TAG = /^[a-z][a-z0-9-]{0,31}$/
  const tagOf = (el) => el.localName.toLowerCase()
  const textOf = (el) => {
    const s = (el.innerText ?? el.textContent ?? '').replace(/\s+/g, ' ').trim().replace(/[\u0000-\u001f\u007f]/g, '')
    return Array.from(s).slice(0, 200).join('')
  }
  const visible = (el) => {
    const r = el.getBoundingClientRect()
    return r.width > 0 && r.height > 0 && getComputedStyle(el).visibility !== 'hidden'
  }
  const bytes = (s) => new TextEncoder().encode(s).length
  // An id is a selector only when it is unique and short enough to leave room under the server's 512 bytes.
  const uniqueId = (el) => el.id && bytes(CSS.escape(el.id)) <= 200 && document.querySelectorAll('#' + CSS.escape(el.id)).length === 1

  function selectorOf(el) {
    if (el === document.documentElement || el === document.body) return el.localName
    if (uniqueId(el)) return '#' + CSS.escape(el.id)
    const parts = []
    for (let cur = el; cur && cur !== document.body && cur !== document.documentElement; cur = cur.parentElement) {
      if (uniqueId(cur)) {
        parts.unshift('#' + CSS.escape(cur.id))
        break
      }
      const same = Array.from(cur.parentElement ? cur.parentElement.children : []).filter((c) => c.localName === cur.localName)
      parts.unshift(same.length > 1 ? `${cur.localName}:nth-of-type(${same.indexOf(cur) + 1})` : cur.localName)
    }
    if (!parts[0].startsWith('#')) parts.unshift('body')
    // The server takes at most 512 bytes. A deep element keeps the end of its path, which still
    // names it, and the tag and text checks catch what a shorter path gets wrong.
    while (parts.length > 1 && bytes(parts.join(' > ')) > 512) parts.shift()
    return parts.join(' > ')
  }

  function directMatch(p) {
    let el = null
    try {
      el = document.querySelector(p.selector)
    } catch {
      el = null
    }
    if (el && el !== host && tagOf(el) === p.tag && (!p.text || textOf(el).startsWith(p.text))) return el
    return null
  }

  function find(p, group) {
    const direct = directMatch(p)
    if (direct) return direct
    if (p.text) {
      const same = Array.from(document.getElementsByTagName(p.tag)).filter((c) => c !== host && visible(c) && textOf(c) === p.text)
      // A repeated label can become unique when a spot disappears. Its surviving
      // sibling already owns that element, so the missing spot cannot borrow it.
      if (same.length === 1 && !group?.some((s) => s !== p && directMatch(s) === same[0])) return same[0]
    }
    return null
  }

  const clamp = (v, lo, hi) => Math.min(hi, Math.max(lo, Number.isFinite(v) ? v : lo))
  // pointIn is where in the element a click landed, as shares of its width and height, so the pin's
  // tip sits on that spot again however the element is resized.
  const share = (v) => Math.round(clamp(v, 0, 1) * 1e4) / 1e4
  const pointIn = (el, x, y) => {
    const r = el.getBoundingClientRect()
    return { x: share(r.width ? (x - r.left) / r.width : 0), y: share(r.height ? (y - r.top) / r.height : 0) }
  }
  function anchorOf(el, point) {
    const r = el.getBoundingClientRect()
    const dw = Math.max(1, document.documentElement.scrollWidth)
    return {
      path: pageKey(), selector: selectorOf(el), tag: tagOf(el), text: textOf(el),
      box: { x: clamp((r.left + scrollX) / dw, 0, 1), y: clamp(r.top + scrollY, 0, 1e7), w: clamp(r.width / dw, 0, 1), h: clamp(r.height, 0, 1e7) },
      width: clamp(Math.round(innerWidth), 1, 10000),
      point,
    }
  }

  // ---- a host of our own, last in <html>, in a shadow root the page cannot reach ----
  // A page may already define the name we prefer; then ours gets a suffix, so its class never runs on us.
  const name = window.customElements && customElements.get('dropshelf-pins') ? 'dropshelf-pins-' + Math.random().toString(36).slice(2, 8) : 'dropshelf-pins'
  const host = document.createElement(name)
  for (const [k, v] of Object.entries({ position: 'absolute', top: '0', left: '0', width: '0', height: '0', margin: '0', padding: '0', border: '0',
    display: 'block', overflow: 'visible', 'z-index': '2147483647', 'pointer-events': 'none', transform: 'none', opacity: '1', visibility: 'visible' })) {
    host.style.setProperty(k, v, 'important')
  }
  const root = host.attachShadow({ mode: TEST ? 'open' : 'closed' })
  root.innerHTML = `<style>
    .catch{position:fixed;inset:0;z-index:1;cursor:crosshair;pointer-events:auto;display:none;background:transparent}
    .outline{position:absolute;border:2px solid #0D9488;border-radius:6px;pointer-events:none;display:none;box-sizing:border-box;
      transition:left .12s ease-out,top .12s ease-out,width .12s ease-out,height .12s ease-out}
    .outline.jump{transition:none}
    .caret{position:fixed;display:none;width:2px;margin-left:-1px;border-radius:1px;background:#0D9488;pointer-events:none}
    @media (prefers-reduced-motion:reduce){.outline{transition:none}}
    .outline.sel{border-color:#2DD4BF;box-shadow:0 0 0 3px rgba(45,212,191,.18)}
    .draft{position:absolute;display:none;width:26px;height:26px;border-radius:4px 13px 13px 13px;background:#2DD4BF;
      box-shadow:inset 0 0 0 1.5px #fff,0 1px 2px rgba(15,23,42,.25),0 4px 10px rgba(15,23,42,.18);pointer-events:none;box-sizing:border-box}
    .draft.land{animation:land 1.2s cubic-bezier(.2,.8,.2,1) .1s 1}
    @keyframes land{0%{box-shadow:inset 0 0 0 1.5px #fff,0 1px 2px rgba(15,23,42,.25),0 4px 10px rgba(15,23,42,.18),0 0 0 0 rgba(45,212,191,.5)}
      100%{box-shadow:inset 0 0 0 1.5px #fff,0 1px 2px rgba(15,23,42,.25),0 4px 10px rgba(15,23,42,.18),0 0 0 10px rgba(45,212,191,0)}}
    @media (prefers-reduced-motion:reduce){.draft.land{animation:none}}
    .outline.fixed,.pin.fixed,.draft.fixed{position:fixed}
    .pin{position:absolute;display:block;width:26px;height:26px;margin:0;padding:0;border:0;border-radius:4px 13px 13px 13px;
      background:none;color:#fff;font:600 12px/26px ui-monospace,SFMono-Regular,Menlo,monospace;text-align:center;
      appearance:none;-webkit-appearance:none;outline:none;pointer-events:auto;cursor:pointer;box-sizing:border-box;
      user-select:none;-webkit-user-select:none;-webkit-tap-highlight-color:transparent;touch-action:manipulation}
    .pin:focus-visible{outline:2px solid #0D9488;outline-offset:5px}
    .g{display:block;width:26px;height:26px;border-radius:inherit;background:#115E59;
      box-shadow:inset 0 0 0 1.5px #fff,0 1px 2px rgba(15,23,42,.25),0 4px 10px rgba(15,23,42,.18);box-sizing:border-box}
    .pin.done .g{background:#94A3B8}
    .pin.remove{z-index:2}
    .pin.remove .g{display:grid;place-items:center;background:#C2261E}
    .pin.act .g{box-shadow:inset 0 0 0 1.5px #fff,0 0 0 3px #5EEAD4,0 4px 10px rgba(15,23,42,.18)}
    .pin.emph{box-shadow:0 0 0 3px #5EEAD4}
  </style><div class="catch"></div><div class="outline"></div><div class="caret"></div><div class="pins"></div><div class="draft"></div><div class="selection"></div>`
  const catcher = root.querySelector('.catch')
  const outline = root.querySelector('.outline')
  const caret = root.querySelector('.caret')
  const layer = root.querySelector('.pins')
  const draft = root.querySelector('.draft')
  const extras = root.querySelector('.selection')
  const attach = () => {
    if (host.parentNode !== document.documentElement || host.nextSibling) document.documentElement.appendChild(host)
  }
  attach()

  // An ordinary pick leaves a draft pin and ends picking. While editing a group the dashboard
  // sends the current selection after each toggle, and the page keeps catching picks.
  let grouping = false
  let acceptsGroups = false
  let selection = []
  let draftTarget = null
  // An edit round trip carries placement data, not DOM nodes. Keep the actual picks
  // for this draft, including spots that Undo or Cancel can bring back.
  const draftNodes = new Map()
  let draftRect = null
  let lastLabels = ''
  function remember(selector, el) {
    draftNodes.delete(selector)
    draftNodes.set(selector, el)
    // Eight current spots, eight before editing and up to 32 toggles of history.
    if (draftNodes.size > 48) draftNodes.delete(draftNodes.keys().next().value)
  }
  let hovered = null
  let pins = []
  let active = null
  // All spots share the comment id. Keep the marker that opened the card through updates to the
  // thread. If it disappears, another visible spot takes its place.
  const divs = new Map() // spot key -> button
  let preferred = new Map() // comment id -> spot key
  let held = null // a click holds the card at that spot until the dashboard stops tracking it
  const buttonFor = (id) => divs.get(preferred.get(id))
  // A marker is emphasised, with a ring in light teal and no motion, while it is pointed at: the pointer is on
  // it, the keyboard's focus is on it, the dashboard highlights it (its comment is pointed at in the
  // panel), or it was just tapped. The dashboard hears which one the pointer or the focus is on, one
  // id at a time, and only when it changes.
  let over = null // the marker under the pointer
  let focused = null // the marker with the keyboard's focus
  let highlighted = null
  let tapped = null
  let tapTimer = 0
  let refocusing = false // the dashboard is handing the focus back to a marker
  let told // the id last sent as od:hover
  let telling = false
  const emphasised = (id) => id === over?.dataset.id || id === focused?.dataset.id || id === highlighted || id === tapped
  // The focus leaves one marker before it reaches the next, and the pointer likewise, so the
  // dashboard is told once both have happened: it never hears "none" between two markers.
  const tell = () => {
    telling = false
    const now = (over ?? focused)?.dataset.id ?? null
    if (now === told || (told === undefined && now === null)) return
    told = now
    post({ type: 'od:hover', id: now })
  }
  const mark = () => {
    for (const d of divs.values()) d.classList.toggle('emph', emphasised(d.dataset.id))
    if (telling) return
    telling = true
    setTimeout(tell, 0)
  }

  // ---- where a marker is (the dashboard draws beside it) ----
  // The dashboard may track one marker, or the draft pin as 'draft'. It is told the marker's box in
  // this frame's viewport, and whether any of it is in view, once and then whenever either changes;
  // a marker that is not drawn has no box, and is reported again when it is drawn. Growing when
  // emphasised does not change the box. Only the dashboard says what is tracked: it stays tracked
  // through new pins and a new pick, and ends with od:track or when the page changes.
  let tracked = null
  let lastRect = ''
  let trackedMoves = false // the tracked marker is on a fixed or sticky element, measured every frame
  const trackedEl = () => tracked === 'draft' ? draftTarget : buttonFor(tracked)
  const inViewport = (r) => r.right > 0 && r.bottom > 0 && r.left < innerWidth && r.top < innerHeight
  const round = (v) => Math.round(v * 100) / 100
  const report = () => {
    if (tracked === null) return
    const d = trackedEl()
    let rect = null
    let inView = false
    if (d) {
      const r = d.getBoundingClientRect()
      rect = { left: round(r.left), top: round(r.top), width: round(r.width), height: round(r.height) }
      inView = inViewport(r)
      if (tracked === 'draft') draftRect = rect
    } else if (tracked === 'draft' && !grouping && selection.length) {
      // Keep the composer reachable if even the last element went away.
      rect = draftRect ?? { left: innerWidth / 2, top: innerHeight / 2, width: 0, height: 0 }
    }
    const s = JSON.stringify([tracked, rect, inView])
    if (s === lastRect) return
    lastRect = s
    post({ type: 'od:rect', id: tracked, rect, inView })
  }
  const track = (id) => {
    if (held !== id) held = null
    tracked = id
    lastRect = ''
    const d = trackedEl()
    trackedMoves = !!d && moving.some((m) => m[0] === d)
    report()
  }
  const moving = [] // markers on fixed or sticky elements, refreshed every animation frame

  // ---- placing markers (section 14) ----
  // Elements in normal flow get document coordinates, measured against our host, which sits at the
  // origin of whatever box positions it. Elements that are, or sit in, fixed or sticky ones move
  // against the page, so their markers are fixed and follow them every frame. A marker's tip, its
  // top left corner, sits on the spot of its element that was clicked (design 2026-10-24 section 16),
  // and the marker hangs to the bottom right of it, held inside the page's own width and height so
  // pins never widen or lengthen the page. One placed before spots were kept sits inside its
  // element's top right corner. The outline lies on the element's own edge.
  const stuck = (el) => {
    for (let c = el; c && c !== document.documentElement; c = c.parentElement) {
      const p = getComputedStyle(c).position
      if (p === 'fixed' || p === 'sticky') return true
    }
    return false
  }
  function place(div, el, dx, dy, origin, fixed) {
    const r = el.getBoundingClientRect()
    div.classList.toggle('fixed', fixed)
    div.style.left = r.left + dx(r) - (fixed ? 0 : origin.left) + 'px'
    div.style.top = r.top + dy(r) - (fixed ? 0 : origin.top) + 'px'
    return fixed
  }
  const PIN = 26
  // The page's own right and bottom edges in viewport coordinates: a fixed marker keeps inside the
  // viewport, one in the page inside the document, which no marker can grow since none passes it.
  const edge = (fixed) => {
    const d = document.documentElement
    return fixed ? { right: d.clientWidth, bottom: d.clientHeight } : { right: d.scrollWidth - scrollX, bottom: d.scrollHeight - scrollY }
  }
  const pinX = (pt, fixed) => (pt ? (r) => Math.min(pt.x * r.width, edge(fixed).right - PIN - r.left) : (r) => Math.max(0, r.width - 30))
  const pinY = (pt, fixed) => (pt ? (r) => Math.min(pt.y * r.height, edge(fixed).bottom - PIN - r.top) : () => 4)
  const box = (div, el) => {
    const r = el.getBoundingClientRect()
    div.style.width = r.width + 'px'
    div.style.height = r.height + 'px'
  }

  function placePin(d, el, point, origin) {
    const fixed = stuck(el)
    const dx = pinX(point, fixed)
    const dy = pinY(point, fixed)
    if (place(d, el, dx, dy, origin, fixed)) moving.push([d, el, dx, dy])
  }

  function placeOutline(o, el, selected, origin) {
    if (!el) {
      o.style.display = 'none'
      o.classList.remove('sel')
      return
    }
    const fixed = stuck(el)
    // Glide between hovered elements, but jump to selections and follow sticky elements at once.
    o.classList.toggle('jump', selected || o.style.display !== 'block' || o.classList.contains('sel') || fixed || o.classList.contains('fixed'))
    o.style.display = 'block'
    o.classList.toggle('sel', selected)
    box(o, el)
    const at0 = () => 0
    if (place(o, el, at0, at0, origin, fixed)) moving.push([o, el, at0, at0])
  }

  function removeButton({ selector, tag, text }) {
    const d = document.createElement('button')
    d.type = 'button'
    d.className = 'pin remove'
    d.setAttribute('aria-label', 'Remove spot')
    d.setAttribute('aria-description', text || tag)
    d.innerHTML = '<span class="g"><svg aria-hidden="true" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round"><path d="M5 5L19 19M19 5L5 19"/></svg></span>'
    d.addEventListener('click', (e) => {
      e.stopPropagation()
      // The pin may overlap a neighbour. Toggle the original spot without picking what lies beneath.
      const anchor = { path: pageKey(), selector, tag, text }
      post({ type: 'od:picked', anchor, at: { left: e.clientX, top: e.clientY } })
    }, { once: true })
    return d
  }

  function drawSelection(origin, full) {
    if (grouping || !selection.length) placeOutline(outline, hovered?.isConnected ? hovered : null, false, origin)
    if (!selection.length) return
    const spots = []
    for (const s of selection) {
      // A selector can start pointing at a sibling when a list shrinks. Once picked,
      // only the original node can bring this draft spot back without another pick.
      if (!s.el && full) {
        s.el = directMatch(s)
        if (s.el) remember(s.selector, s.el)
      }
      const el = s.el?.isConnected && visible(s.el) ? s.el : null
      if (acceptsGroups) {
        if (!el) s.label = null
        else if (full || s.label == null) s.label = textOf(el)
        spots.push({ selector: s.selector, text: s.label })
      }
      placeOutline(s.outline, el, true, origin)
      s.draft.style.display = el ? 'block' : 'none'
      if (el) placePin(s.draft, el, s.point, origin)
    }
    if (acceptsGroups) {
      const labels = JSON.stringify(spots)
      if (labels !== lastLabels) {
        lastLabels = labels
        post({ type: 'od:draft', path: pageKey(), spots })
      }
    }
    if (grouping) return
    // Anchor the composer to the most recent spot in view. Keep that spot as the reader scrolls.
    if (!draftTarget || draftTarget.style.display === 'none') {
      const drawn = selection.map((s) => s.draft).filter((d) => d.style.display === 'block')
      draftTarget = drawn.findLast((d) => inViewport(d.getBoundingClientRect())) ?? drawn.at(-1)
    }
  }

  function marker(id, key) {
    if (divs.has(key)) return divs.get(key)
    const d = document.createElement('button')
    d.type = 'button'
    d.dataset.id = id
    d.appendChild(document.createElement('span')).className = 'g'
    const prefer = () => {
      if (preferred.get(id) === key) return
      preferred.set(id, key)
      // Switching spots of the same comment needs no new od:track from the dashboard.
      if (tracked === id) track(id)
    }
    d.addEventListener('click', (e) => {
      e.stopPropagation()
      held = id
      prefer()
      // A tap has no pointer resting on the marker. Emphasise its comment briefly.
      if (e.detail > 0 && over !== d) {
        tapped = id
        clearTimeout(tapTimer)
        tapTimer = setTimeout(() => {
          tapped = null
          mark()
        }, 400)
        mark()
      }
      post({ type: 'od:clicked', id, key: e.detail === 0 })
    })
    d.addEventListener('pointerenter', (e) => {
      if (e.pointerType === 'touch') return
      over = d
      if (held !== id) prefer()
      mark()
    })
    d.addEventListener('pointerleave', () => {
      if (over === d) over = null
      mark()
    })
    d.addEventListener('focus', () => {
      // Only the keyboard's focus counts, which the browser tells apart from a press's.
      if (!refocusing && !d.matches(':focus-visible')) return
      focused = d
      if (held !== id) prefer()
      mark()
    })
    d.addEventListener('blur', () => {
      if (focused === d) focused = null
      mark()
    })
    divs.set(key, d)
    layer.appendChild(d)
    return d
  }

  // A full pass matches every pin again (section 6.3), which reads text and so forces layout per pin.
  // It runs when the document's content changes, when pins arrive and on navigation. Anything else (a
  // style attribute animating, a resize, an image arriving) only moves elements, so a light pass
  // reuses each pin's element and only measures it and its fixedness again.
  const matched = new Map() // spot key -> element, for the current pins only
  let lastLocated = ''
  function recompute(full = true) {
    attach()
    const origin = host.getBoundingClientRect()
    moving.length = 0
    const results = []
    const keep = new Set()
    const previous = preferred
    preferred = new Map()
    for (const p of pins) {
      const result = { id: p.id, found: false, visible: false }
      const drawn = p.spots.length > 1 ? new Set() : null
      for (const spot of p.spots) {
        const key = spot.key
        let el = matched.get(key)
        if (full || el === undefined || (el && !el.isConnected)) {
          el = find(spot, p.spots)
          matched.set(key, el)
        }
        if (!el || drawn?.has(el)) continue
        drawn?.add(el)
        result.found = true
        if (!visible(el)) continue
        result.visible = true
        keep.add(key)
        if (!preferred.has(p.id) || previous.get(p.id) === key) preferred.set(p.id, key)
        const d = marker(p.id, key)
        d.className = 'pin' + (p.resolved ? ' done' : '') + (active === p.id ? ' act' : '') + (emphasised(p.id) ? ' emph' : '')
        d.firstChild.textContent = String(p.number)
        d.setAttribute('aria-label', 'Comment ' + p.number)
        placePin(d, el, spot.point, origin)
      }
      results.push(result)
    }
    for (const [key, d] of divs) {
      if (!keep.has(key)) {
        d.remove()
        divs.delete(key)
        // A marker that goes takes the pointer's and the focus's claim on it along.
        if (over === d) over = null
        if (focused === d) focused = null
      }
    }
    mark()
    drawSelection(origin, full)
    const s = JSON.stringify(results)
    if (s !== lastLocated) {
      lastLocated = s
      post({ type: 'od:located', results })
    }
    const td = trackedEl()
    trackedMoves = !!td && moving.some((m) => m[0] === td)
    report()
    if (moving.length) follow()
  }

  let queued = false
  let queuedFull = false
  const schedule = (full = false) => {
    queuedFull = queuedFull || full === true
    if (queued) return
    queued = true
    requestAnimationFrame(() => {
      queued = false
      const f = queuedFull
      queuedFull = false
      recompute(f)
    })
  }
  let following = false
  function follow() {
    if (following) return
    following = true
    const step = () => {
      if (!moving.length) {
        following = false
        return
      }
      for (const [d, el, dx, dy] of moving) {
        if (!el.isConnected) continue
        const r = el.getBoundingClientRect()
        d.style.left = r.left + dx(r) + 'px'
        d.style.top = r.top + dy(r) + 'px'
      }
      if (trackedMoves) report()
      requestAnimationFrame(step)
    }
    requestAnimationFrame(step)
  }

  // Positions change when the page lays out again: a resize, a change to the document, an image or a
  // font arriving, a transition ending, or an inner scroll container scrolling. The page's own scroll
  // needs nothing, since document coordinates scroll with it.
  const move = () => schedule(false)
  new ResizeObserver(move).observe(document.documentElement)
  if (document.body) new ResizeObserver(move).observe(document.body)
  new MutationObserver((records) => {
    const theirs = records.filter((r) => r.target !== host)
    if (!theirs.length) return
    // A class or hidden attribute can change the visible label without a text mutation.
    for (const s of selection) s.label = null
    schedule(theirs.some((r) => r.type !== 'attributes'))
  }).observe(document.documentElement, { subtree: true, childList: true, attributes: true, characterData: true })
  addEventListener('resize', move)
  document.addEventListener('scroll', (e) => {
    if (e.target !== document) move()
  }, true)
  for (const type of ['load', 'transitionend', 'animationend']) addEventListener(type, move, true)
  // Scrolling moves the tracked marker relative to the viewport.
  addEventListener('scroll', report, true)
  // A press on the page, outside anything of ours, puts away what the dashboard has open beside the
  // tracked marker. It is said only while something is tracked, and says nothing of where.
  // A finger that goes down may be starting a scroll, so a touch is a press only once it is lifted
  // without the browser having taken it over.
  let touchDown = null
  // Shift may have been pressed in the dashboard's text box. Catch the gesture here before a
  // press can dismiss the draft or a link can open, even if this page never saw the key go down.
  const adding = (e) => acceptsGroups && !grouping && selection.length > 0 && e.shiftKey && e.button === 0
  addEventListener('pointerdown', (e) => {
    if (adding(e)) {
      e.preventDefault()
      e.stopImmediatePropagation()
      return
    }
    if (tracked === null || e.composedPath().includes(host)) return
    if (e.pointerType === 'touch') touchDown = e.pointerId
    else post({ type: 'od:press' })
  }, true)
  addEventListener('pointerup', (e) => {
    if (adding(e)) {
      e.stopImmediatePropagation()
      return
    }
    if (e.pointerId !== touchDown) return
    touchDown = null
    if (tracked !== null) post({ type: 'od:press' })
  }, true)
  addEventListener('pointercancel', (e) => {
    if (e.pointerId === touchDown) touchDown = null
  }, true)
  if (document.fonts) document.fonts.ready.then(move)

  // ---- picking a spot: a catcher over the page takes every pointer event (sections 3.2 and 16) ----
  const under = (x, y) => {
    for (const el of document.elementsFromPoint(x, y)) {
      if (el === host) continue
      // The server takes tags of letters, digits and hyphens; anything else pins its nearest such ancestor.
      for (let c = el; c; c = c.parentElement) if (TAG.test(tagOf(c))) return c
      return null
    }
    return null
  }
  // Over text, a caret between the characters under the pointer shows the exact spot a click picks,
  // and the pin hangs from the foot of that line. The catcher steps aside for the hit test, so the
  // browser finds the page's text under it.
  function caretAt(x, y, el) {
    let node = null
    let offset = 0
    catcher.style.pointerEvents = 'none'
    try {
      if (document.caretPositionFromPoint) {
        const c = document.caretPositionFromPoint(x, y)
        if (c) [node, offset] = [c.offsetNode, c.offset]
      } else if (document.caretRangeFromPoint) {
        const c = document.caretRangeFromPoint(x, y)
        if (c) [node, offset] = [c.startContainer, c.startOffset]
      }
    } finally {
      catcher.style.pointerEvents = ''
    }
    if (!node || node.nodeType !== Node.TEXT_NODE || !el.contains(node)) return null
    // Only over the text itself: the pointer is on the character just before or after the caret.
    const range = document.createRange()
    for (const [a, b] of [[offset - 1, offset], [offset, offset + 1]]) {
      if (a < 0 || b > node.length) continue
      range.setStart(node, a)
      range.setEnd(node, b)
      for (const c of range.getClientRects()) {
        if (c.width && y >= c.top && y <= c.bottom && x >= c.left - 2 && x <= c.right + 2) return { x: b === offset ? c.right : c.left, top: c.top, height: c.height }
      }
    }
    return null
  }
  let caretShown = null
  const showCaret = (c) => {
    caretShown = c
    catcher.style.cursor = c ? 'text' : ''
    caret.style.display = c ? 'block' : 'none'
    if (c) Object.assign(caret.style, { left: c.x + 'px', top: c.top + 'px', height: c.height + 'px' })
  }
  catcher.addEventListener('mousemove', (e) => {
    hovered = under(e.clientX, e.clientY)
    showCaret(hovered && caretAt(e.clientX, e.clientY, hovered))
    move()
  })
  catcher.addEventListener('mouseleave', () => {
    hovered = null
    showCaret(null)
    move()
  })
  // The caret is drawn in viewport coordinates, so a scroll under it puts it away until the pointer moves.
  addEventListener('scroll', () => caretShown && showCaret(null), true)
  catcher.addEventListener('mousedown', (e) => e.preventDefault())
  catcher.addEventListener('click', pick)
  addEventListener('click', (e) => {
    if (adding(e)) pick(e)
  }, true)
  function pick(e) {
    e.preventDefault()
    e.stopImmediatePropagation()
    const el = under(e.clientX, e.clientY)
    if (!el) return
    const c = caretAt(e.clientX, e.clientY, el)
    const point = c ? pointIn(el, c.x, c.top + c.height) : pointIn(el, e.clientX, e.clientY)
    const anchor = anchorOf(el, point)
    remember(anchor.selector, el)
    const shift = acceptsGroups && e.shiftKey
    if (!grouping) {
      if (shift) setMode(true, selection)
      else {
        setMode(false, [{ ...anchor, el }])
        draft.classList.add('land')
      }
    }
    post({ type: 'od:picked', anchor, at: { left: e.clientX, top: e.clientY }, ...(shift ? { shift: true } : {}) })
  }
  function setMode(on, spots = null) {
    grouping = on && spots !== null
    if (!on && !spots) {
      draftNodes.clear()
      draftRect = null
    }
    lastLabels = ''
    draftTarget = null
    draft.classList.remove('land')
    draft.style.display = 'none'
    extras.replaceChildren()
    selection = (spots || []).map((s, i) => {
      const o = grouping || i ? extras.appendChild(document.createElement('div')) : outline
      o.className = 'outline'
      let d
      if (grouping) {
        d = extras.appendChild(removeButton(s))
      } else {
        d = i ? extras.appendChild(document.createElement('div')) : draft
        d.className = 'draft'
      }
      const el = s.el || draftNodes.get(s.selector) || directMatch(s)
      if (el) remember(s.selector, el)
      return { ...s, el, outline: o, draft: d }
    })
    hovered = null
    showCaret(null)
    catcher.style.display = on ? 'block' : 'none'
    recompute(false)
  }

  // ---- keys the dashboard cannot hear while focus is in here ----
  addEventListener('keydown', (e) => {
    if (e.metaKey || e.ctrlKey || e.altKey || e.isComposing) return
    const t = e.composedPath()[0]
    if (t instanceof HTMLElement && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName))) return
    if (e.key === 'm' || e.key === 'M') post({ type: 'od:key', key: 'm' })
    else if (e.key === 'Escape') post({ type: 'od:key', key: 'Escape' })
  }, true)

  // ---- links that leave the drop ----
  // Only a live drop gets the link handshake. Its first host label is its slug.
  const currentSlug = location.hostname.split('.')[0]
  // Match the viewer's slugShape, including its separate double-hyphen check.
  const dropPath = /^\/drops\/([a-z0-9](?:[a-z0-9-]{0,51}[a-z0-9])?)$/

  // A link to another site would load in this frame, and most sites refuse to be framed, the
  // dashboard among them, so the frame would show an error. Once the dashboard has spoken, a plain
  // click on such a link opens a new tab instead. A _top link to a drop in this dashboard can
  // ask the viewer to switch drops. A link the page handled itself, one that already
  // names a window of its own, a download, a click with a modifier held and an address that is not a
  // web address are all left as they are. This listens on the window, after the page's own handlers.
  addEventListener('click', (e) => {
    if (!parentOrigin || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return
    const a = e.composedPath().find((n) => n instanceof Element && (n.localName === 'a' || n.localName === 'area') && n.hasAttribute('href'))
    if (!a || a.hasAttribute('download')) return
    const target = (a.getAttribute('target') || '').toLowerCase()
    if (target && target !== '_self' && target !== '_parent' && target !== '_top') return
    // An SVG link's href is an object with the address in baseVal.
    const href = typeof a.href === 'string' ? a.href : a.href && a.href.baseVal
    let url
    try {
      url = new URL(href, location.href)
    } catch {
      return
    }
    if (!/^https?:$/.test(url.protocol) || url.origin === location.origin) return
    e.preventDefault()
    if (dropLinks && target === '_top' && url.origin === parentOrigin && !url.search && !url.hash && !url.username && !url.password) {
      const slug = dropPath.exec(url.pathname)?.[1]
      if (slug && !slug.includes('--') && slug !== currentSlug && e.isTrusted && navigator.userActivation?.isActive) {
        post({ type: 'od:open-drop', slug })
        return
      }
    }
    window.open(url.href, '_blank', 'noopener')
  })

  // ---- navigation inside the page ----
  let lastKey = pageKey()
  const navigated = () => {
    const k = pageKey()
    if (k === lastKey) return
    lastKey = k
    // Pins belong to a page; the dashboard sends the new page's own.
    pins = []
    matched.clear()
    // What was pointed at and tracked belonged to the page that was showing: the marker is reported
    // gone, and the dashboard asks again for what it wants on the new page.
    highlighted = null
    active = null
    held = null
    setMode(false)
    tracked = null
    post({ type: 'od:navigated', path: k })
  }
  for (const m of ['pushState', 'replaceState']) {
    const orig = history[m].bind(history)
    history[m] = (...a) => {
      const r = orig(...a)
      navigated()
      return r
    }
  }
  addEventListener('popstate', navigated)
  addEventListener('hashchange', navigated)

  // ---- messages from the dashboard alone (section 6.2) ----
  const pointOf = (pt) => (pt && typeof pt === 'object' && Number.isFinite(pt.x) && Number.isFinite(pt.y) ? { x: clamp(pt.x, 0, 1), y: clamp(pt.y, 0, 1) } : null)
  const spotOf = (p) => ({
    selector: String(p && p.selector), tag: String(p && p.tag).toLowerCase(), text: String((p && p.text) || ''),
    point: pointOf(p && p.point),
  })
  const coerce = (p) => {
    const id = String(p && p.id)
    const more = Array.isArray(p?.additional) ? p.additional.slice(0, 7) : []
    return {
      id, number: Number(p && p.number) | 0, resolved: !!(p && p.resolved),
      spots: [p, ...more].map((spot, i) => ({ ...spotOf(spot), key: id + ':' + i })),
    }
  }
  addEventListener('message', (e) => {
    if (e.source !== window.parent || !fromDashboard(e.origin)) return
    const m = e.data
    if (!m || typeof m !== 'object') return
    parentOrigin = e.origin
    if (m.type === 'od:hello') {
      dropLinks = m.dropLinks === true
      // An older viewer always expects a click to end picking, even with Shift held.
      acceptsGroups = m.groups === true
      post({ type: 'od:ready', groups: true, path: pageKey(), width: innerWidth, height: document.documentElement.scrollHeight })
    } else if (m.type === 'od:mode') {
      const spots = m.group === true && Array.isArray(m.spots) ? m.spots.slice(0, 8).map(spotOf) : null
      setMode(!!m.on, spots)
    } else if (m.type === 'od:pins') {
      pins = (Array.isArray(m.pins) ? m.pins : []).slice(0, 1000).map(coerce)
      matched.clear()
      lastLocated = ''
      recompute()
    } else if (m.type === 'od:track') {
      track(typeof m.id === 'string' ? m.id.slice(0, 200) : null)
    } else if (m.type === 'od:refocus') {
      // The dashboard hands the focus back, say after Esc in what it drew beside the marker.
      const d = typeof m.id === 'string' ? buttonFor(m.id) : null
      if (d) {
        refocusing = true
        d.focus({ preventScroll: true, focusVisible: true })
        refocusing = false
      }
    } else if (m.type === 'od:highlight') {
      // Emphasis only: unlike od:focus it never scrolls the page.
      highlighted = typeof m.id === 'string' ? m.id : null
      mark()
    } else if (m.type === 'od:focus') {
      active = String(m.id)
      const el = matched.get(preferred.get(active))
      if (el) el.scrollIntoView({ block: 'center' })
      recompute()
    }
  })
})()
