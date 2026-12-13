const latest = 2
const $ = (id) => document.getElementById(id),
  days = ['Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday', 'Sunday']
const names = ['Web app', 'TV app', 'Pairing API', 'Streaming']
const ok = [
  [15, 18, 13, 20, 14, 8, 6],
  [13, 20, 11, 22, 15, 7, 4],
  [10, 13, 11, 14, 22, 6, 5],
  [14, 15, 9, 14, 7, 5, 3],
]
const fail = [
  [1, 1, 0, 3, 1, 0, 0],
  [1, 0, 2, 1, 2, 0, 1],
  [0, 1, 1, 1, 7, 0, 0],
  [1, 0, 0, 1, 1, 1, 0],
]
let day = 4,
  v = latest
const sum = (arr) => arr.reduce((a, b) => a + b, 0)
names.forEach((n, i) => $('filter').append(new Option(n, i)))
function render() {
  const ids = names.map((_, i) => i).filter((i) => +$('filter').value === -1 || +$('filter').value === i)
  const data = days.map((_, j) => [sum(ids.map((i) => ok[i][j])), v === 2 ? sum(ids.map((i) => fail[i][j])) : 0])
  const total = sum(data.flat()),
    bad = sum(data.map((d) => d[1])),
    max = Math.ceil(Math.max(...data.map(sum)) / 20) * 20
  $('metrics').innerHTML = [
    ['Successful', total - bad],
    ...(v === 2
      ? [
          ['Failed', bad],
          ['Success rate', ((1 - bad / total) * 100).toFixed(1) + '%'],
        ]
      : []),
  ]
    .map(([l, n]) => '<div><label>' + l + '</label><b>' + n + '</b></div>')
    .join('')
  $('bars').innerHTML = Array.from(
    { length: 5 },
    (_, i) => '<div class="tick" style="bottom:' + i * 25 + '%">' + (max * i) / 4 + '</div>',
  ).join('')
  data.forEach(([a, b], j) => {
    const btn = document.createElement('button')
    btn.className = 'day'
    btn.setAttribute('aria-label', days[j] + ', ' + a + ' successful' + (v === 2 ? ', ' + b + ' failed' : ''))
    btn.innerHTML =
      '<b>' +
      (a + b) +
      '</b>' +
      (b ? '<i class="failed" style="height:' + (100 * b) / max + '%"></i>' : '') +
      '<i style="height:' +
      (100 * a) / max +
      '%"></i><span>' +
      days[j].slice(0, 3) +
      '</span>'
    btn.onclick = () => {
      day = j
      details()
    }
    $('bars').append(btn)
  })
  function details() {
    document.querySelectorAll('.day').forEach((b, i) => b.setAttribute('aria-pressed', i === day))
    const [a, b] = data[day]
    $('detail').innerHTML =
      '<small id="date">' +
      days[day] +
      ' · ' +
      ['Nov 30', 'Dec 1', 'Dec 2', 'Dec 3', 'Dec 4', 'Dec 5', 'Dec 6'][day] +
      '</small><h2>' +
      (a + b) +
      ' deploys</h2>' +
      ids
        .map((i) => {
          let x = ok[i][day],
            y = v === 2 ? fail[i][day] : 0
          return (
            '<div class="service"><section class="row">' +
            names[i] +
            '<strong>' +
            x +
            (v === 2 ? ' ok · ' + y + ' failed' : '') +
            '</strong></section><div><i style="width:' +
            (100 * x) / (a + b) +
            '%"></i><i style="width:' +
            (100 * y) / (a + b) +
            '%"></i></div></div>'
          )
        })
        .join('') +
      '<p>' +
      (day === 4 && v === 2 && ids.includes(2)
        ? 'Seven deployments to the US pairing API failed on Friday.' +
          (demo.sites.incident ? ' <a href="' + demo.link('incident') + '" target="_top">View incident ↗</a>' : '')
        : a + ' successful deploys' + (v === 2 ? ' and ' + b + ' failures' : '') + ' on ' + days[day] + '.') +
      '</p>'
  }
  details()
  $('key').hidden = v === 1
  $('after').hidden = latest === 1
  $('before').setAttribute('aria-pressed', v === 1)
  $('after').setAttribute('aria-pressed', v === 2)
  $('change').textContent = v === 1 ? 'v1 · Successful deploys' : 'v2 · Failed deploys added'
  $('note').textContent =
    latest === 1
      ? 'Choose a day to inspect each service.'
      : '“Show failed deploys here too.” Compare the chart before and after the request.'
}
$('before').onclick = () => {
  v = 1
  render()
}
$('after').onclick = () => {
  v = latest
  render()
}
$('filter').onchange = render
render()
