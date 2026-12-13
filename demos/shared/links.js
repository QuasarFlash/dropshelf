// The installer supplies the instance's dashboard and available sites.
demo.link = (id) => demo.dashboard + '/drops/demo-' + id

document.addEventListener('DOMContentLoaded', () => {
  let step = 0
  for (const a of document.querySelectorAll('a[data-demo]')) {
    const id = a.dataset.demo
    if (!demo.sites[id]) {
      a.remove()
      continue
    }
    const number = a.querySelector('em')
    if (number) number.textContent = String(++step).padStart(2, '0')
    a.href = demo.link(id)
    a.target = '_top'
  }
})
