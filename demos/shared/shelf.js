;(() => {
  const { id, name, tryit, prompt, sample } = demoGuide
  const base = demo.dashboard
  const needs = {
    welcome: 'This gallery links to other demos on this instance.',
    'photo-wall': 'Requires the drop database and assets. Visitor uploads stay in the original.',
    issues: 'Requires the demo-tracker MCP source. See _dropshelf/queries.yaml in the download.',
    signups: 'Requires the demo-warehouse SQL source. See _dropshelf/queries.yaml in the download.',
  }
  const container = document.createElement('demo-tools')
  document.body.append(container)
  const s = container.attachShadow({ mode: 'open' })
  s.innerHTML = `<style>
 :host{all:initial;font:15px/1.5 "Instrument Sans",sans-serif;color:#122739;--sea:#08665d;color-scheme:light}*{box-sizing:border-box}button,a{cursor:pointer;font:inherit;color:inherit;outline-offset:4px}button{background:transparent;border:0}
 .tab{position:fixed;z-index:1000;left:14px;bottom:14px;box-shadow:0 3px 18px #0c253528,0 0 0 1px #8ca1ac44;display:flex;gap:8px;align-items:center;color:#15334a;background:#fffc;border-radius:40px;padding:9px;backdrop-filter:blur(14px);font-size:13px;font-weight:600}
 .tab span{display:none}.tab:hover span,.tab:focus-visible span{display:block;padding-right:6px}
 dialog{color:inherit;position:fixed;inset:0 0 0 auto;background:#f8fbfc;padding:28px;max-width:100%;width:440px;border:0;height:100%;max-height:none;margin:0;box-shadow:-20px 0 100px #102b3d22;overscroll-behavior:contain}dialog::backdrop{background:#07192b77}header,.links{display:flex;gap:10px;align-items:center;justify-content:space-between}
 h2{font-size:31px;letter-spacing:-1.2px;line-height:1.15;margin:28px 0 10px}h3{margin:24px 0 6px;font-size:17px}p{margin:0 0 12px;color:#455d6c}a{color:var(--sea);text-underline-offset:3px}header button{font-size:24px}pre{padding:15px;border-radius:12px;background:#102938;color:#c0f6db;font:12px/1.7 "Geist Mono",monospace;white-space:pre-wrap;overflow-wrap:anywhere}
 textarea{width:100%;font:inherit;line-height:1.42;resize:vertical;padding:12px;border:1px solid #bacad1;border-radius:10px;min-height:140px;color:inherit} .cta{border-radius:8px;background:var(--sea);color:white;padding:9px 13px;font-weight:600}.links{margin:9px 0 15px;font-size:14px}small{display:block;color:#496174}svg{display:block} @media(max-width:500px){dialog{padding:18px}.tab{bottom:7px;left:7px;padding:7px}}@media print{.tab{display:none}}</style>
 <button type="button" class="tab" title="Explore this demo" aria-label="Explore this demo"><svg viewBox="0 0 24 24" width="21" height="21" aria-hidden="true"><rect x="1" y="1" width="22" height="22" rx="6" fill="#112e40"/><circle cx="12" cy="10" r="4" fill="#4be1be"/><path d="M7 16H17" stroke="#fff" stroke-width="2" stroke-linecap="round"/></svg><span>Explore this demo</span></button>
 <dialog aria-labelledby="demo-title"><header><a id="home" target="_blank" rel="noopener">← All demos</a><button aria-label="Close" id="close">×</button></header>
 <h2 id="demo-title"></h2><p id="try"></p><a id="viewer" target="_blank" rel="noopener">Open the drop page ↗</a>
 <h3>Make your own</h3><p>Copy this prompt into a connected agent, or download the site and publish it as a new drop.</p>
 <textarea aria-label="Agent prompt"></textarea><div class="links"><button class="cta" id="copy">Copy prompt</button><a id="starter" href="./starter.zip" download>Download site ↓</a></div><small></small>
 <h3>How it works</h3><p id="intro"></p><pre></pre><a id="guide" target="_blank" rel="noopener">Platform guide ↗</a></dialog>`
  const q = (x) => s.querySelector(x),
    d = q('dialog')
  q('#home').href = demo.link('welcome')
  if (!demo.sites.welcome) q('#home').remove()
  q('#viewer').href = demo.link(id) + (id === 'deploys' || id === 'review' ? '#comments' : '')
  q('#guide').href = base + '/docs/platform.md'
  q('h2').textContent = name
  q('#try').textContent = tryit
  q('textarea').value = prompt + ' Publish it to dropshelf as a new drop with a new address.'
  q('#intro').textContent = demoGuide.intro
  q('pre').textContent = sample
  if (window.self !== window.top) {
    const starter = q('#starter')
    starter.removeAttribute('download')
    starter.href = location.origin + '/#explore'
    starter.target = '_blank'
    starter.rel = 'noopener'
    starter.textContent = 'Open to download ↗'
  }
  if (id === 'welcome') {
    q('#home').href = base + '/'
    q('#home').textContent = '← Dashboard'
  }
  q('small').textContent = needs[id] || 'The site includes sample content. Your own copy starts without visitor data.'
  q('.tab').onclick = () => d.showModal()
  q('#close').onclick = () => d.close()
  d.onclick = (e) => {
    if (e.target === d && e.clientX < d.getBoundingClientRect().left) d.close()
  }
  q('#copy').onclick = async () => {
    const t = q('textarea')
    try {
      await navigator.clipboard.writeText(t.value)
      q('#copy').textContent = 'Copied'
    } catch {
      t.select()
      q('#copy').textContent = 'Select and copy'
    }
    setTimeout(() => (q('#copy').textContent = 'Copy prompt'), 1900)
  }
  if (location.hash === '#explore') d.showModal()
})()
